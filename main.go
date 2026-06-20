package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/gofiber/fiber/v2/middleware/logger"
	"github.com/gofiber/websocket/v2"
)

/* ---------- Глобальные переменные ---------- */
var (
	knowledgeBase       string
	systemPrompt        string
	isOperatorConnected bool
	isEscalated         bool
	operatorConn        *websocket.Conn
	operatorMsgChan     = make(chan string)
	mu                  sync.Mutex
)

/* ---------- Типы для взаимодействия ---------- */
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatRequest struct {
	History []Message `json:"history"`
}

type OllamaRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature float64   `json:"temperature"`
	Stream      bool      `json:"stream"`
}

type OllamaResponse struct {
	Message Message `json:"message"`
}

func loadKnowledgeBase() {
	data, err := os.ReadFile("knowledge_base.md")
	if err != nil {
		log.Printf("⚠️  could not read knowledge_base.md: %v", err)
		knowledgeBase = ""
	} else {
		knowledgeBase = string(data)
	}

	// ЖЕСТКИЙ ПРОМПТ С ПРИМЕРАМИ (FEW-SHOT)
	systemPrompt = "Ты — цифровой помощник клиники ROSH (Москва).\n\n" +
		"БАЗА ЗНАНИЙ:\n" + knowledgeBase + "\n\n" +
		"ИНСТРУКЦИЯ (ВЫПОЛНЯТЬ СТРОГО):\n" +
		"1. ЗАПРЕЩЕНО использовать английские слова (никаких Specifically, dermatolog, following).\n" +
		"2. На вопрос о цене отвечай СТРОГО по шаблону: '[Услуга] стоит [Цена]. Предварительно так, более точно вам сообщит специалист.'\n" +
		"3. На просьбу записаться отвечай СТРОГО: 'Мы принимаем очно в Москве. Напишите ваше имя, номер телефона и суть проблемы, чтобы я мог оформить заявку.'\n" +
		"4. Если в сообщении клиента есть цифры (номер телефона), отвечай СТРОГО ОДНОЙ ФРАЗОЙ: 'Ваша заявка принята'.\n" +
		"5. Отвечай коротко. Не выдумывай адреса, станции метро и контактные данные.\n\n" +
		"ПРИМЕР ИДЕАЛЬНОГО ДИАЛОГА:\n" +
		"- Клиент: сколько стоит чистка?\n" +
		"- Ты: Механическая чистка лица стоит от 6 000 ₽. Предварительно так, более точно вам сообщит специалист.\n" +
		"- Клиент: хочу записаться\n" +
		"- Ты: Мы принимаем очно в Москве. Напишите ваше имя, номер телефона и суть проблемы, чтобы я мог оформить заявку.\n" +
		"- Клиент: Евгений 89612756531 проблемы с лицом\n" +
		"- Ты: Ваша заявка принята."
}

/* ---------- Обработчик /api/chat ---------- */
func chatHandler(c *fiber.Ctx) error {
	var req ChatRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(http.StatusBadRequest).JSON(fiber.Map{"error": "invalid JSON"})
	}

	if len(req.History) == 0 {
		return c.Status(http.StatusBadRequest).JSON(fiber.Map{"error": "empty history"})
	}

	usrMsg := req.History[len(req.History)-1].Content
	lowerMsg := strings.ToLower(usrMsg)

	// 1. Проверяем, не хочет ли клиент отменить вызов оператора
	mu.Lock()
	currentEscalated := isEscalated
	mu.Unlock()

	if currentEscalated && (strings.Contains(lowerMsg, "назад") || strings.Contains(lowerMsg, "отмена")) {
		mu.Lock()
		isEscalated = false
		wsConn := operatorConn
		mu.Unlock()

		if wsConn != nil {
			wsConn.WriteJSON(map[string]string{"from": "system", "content": "ВНИМАНИЕ: Клиент отменил вызов и вернулся к боту."})
		}
		return c.JSON(fiber.Map{"text": "Режим оператора отключен. Я — ИИ-ассистент, снова с вами! Чем могу помочь?"})
	}

	// 2. Триггер на вызов оператора
	var newlyEscalated bool
	if !currentEscalated && strings.Contains(lowerMsg, "оператор") {
		mu.Lock()
		isEscalated = true
		newlyEscalated = true
		mu.Unlock()
	}

	mu.Lock()
	canRouteToOperator := isOperatorConnected && isEscalated && operatorConn != nil
	wsConn := operatorConn
	mu.Unlock()

	// Если только что попросили позвать человека
	if newlyEscalated {
		if wsConn != nil {
			wsConn.WriteJSON(map[string]string{"from": "system", "content": "ВНИМАНИЕ: Клиент просит оператора! Дождитесь его вопроса."})
		}
		return c.JSON(fiber.Map{"text": "Переключаю на специалиста. Пожалуйста, напишите ваш вопрос, и живой оператор вам ответит! (Для возврата к боту напишите «отмена»)"})
	}

	// Если диалог перехвачен
	if canRouteToOperator {
		if err := wsConn.WriteJSON(map[string]string{"from": "user", "content": usrMsg}); err != nil {
			log.Printf("⚠️  WS send failed: %v", err)
		} else {
			select {
			case reply := <-operatorMsgChan:
				return c.JSON(fiber.Map{"text": reply})
			case <-time.After(60 * time.Second):
				return c.Status(http.StatusGatewayTimeout).JSON(fiber.Map{"error": "Оператор не ответил вовремя. Пожалуйста, напишите позже или введите «отмена» для возврата к боту."})
			}
		}
	}

	// Запрос к ИИ (Ollama)
	ollamaHost := os.Getenv("OLLAMA_HOST")
	if ollamaHost == "" {
		ollamaHost = "http://localhost:11434"
	}

	payload := OllamaRequest{
		Model:       "llama3.2",
		Temperature: 0.1,
		Stream:      false,
		Messages:    append([]Message{{Role: "system", Content: systemPrompt}}, req.History...),
	}

	bodyBytes, _ := json.Marshal(payload)
	resp, err := http.Post(ollamaHost+"/api/chat", "application/json", bytes.NewReader(bodyBytes))

	if err != nil || resp.StatusCode != http.StatusOK {
		log.Printf("⚠️  Ollama request failed: %v", err)
		return c.Status(http.StatusBadGateway).JSON(fiber.Map{"error": "Ошибка ИИ-ассистента"})
	}
	defer resp.Body.Close()

	var ollamaResp OllamaResponse
	respData, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(respData, &ollamaResp); err != nil {
		log.Printf("⚠️  Failed to parse Ollama JSON: %v", err)
		return c.Status(http.StatusInternalServerError).JSON(fiber.Map{"error": "Ошибка обработки ответа ИИ"})
	}

	responseText := ollamaResp.Message.Content
	lowerResp := strings.ToLower(responseText)

	// ЖЕСТКИЙ GO-ФИЛЬТР
	if strings.Contains(lowerResp, "заявка принята") || strings.Contains(lowerResp, "принята") {
		responseText = "Ваша заявка принята! Наш администратор свяжется с вами в ближайшее время."
		leadContent := req.History[len(req.History)-1].Content
		leadData := time.Now().Format("2006-01-02 15:04:05") + " | ЗАЯВКА: " + leadContent + "\n"

		f, err := os.OpenFile("leads.txt", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err == nil {
			f.WriteString(leadData)
			f.Close()
			log.Printf("✅ Новая заявка сохранена: %s", leadContent)
		} else {
			log.Printf("⚠️ Ошибка записи в leads.txt: %v", err)
		}
	}

	return c.JSON(fiber.Map{"text": responseText})
}

/* ---------- Основная функция ---------- */
func main() {
	loadKnowledgeBase()

	app := fiber.New(fiber.Config{AppName: "Clinic Widget API"})
	app.Use(logger.New())
	app.Use(cors.New(cors.Config{AllowOrigins: "*", AllowHeaders: "Origin, Content-Type, Accept", AllowMethods: "GET, POST, OPTIONS"}))

	app.Get("/ping", func(c *fiber.Ctx) error { return c.SendString("pong") })
	app.Post("/api/chat", chatHandler)

	app.Get("/ws/operator", websocket.New(func(conn *websocket.Conn) {
		mu.Lock()
		operatorConn = conn
		isOperatorConnected = true
		mu.Unlock()

		defer func() {
			mu.Lock()
			isOperatorConnected = false
			isEscalated = false
			operatorConn = nil
			operatorMsgChan = make(chan string)
			mu.Unlock()
		}()

		for {
			var inbound struct {
				Content string `json:"content"`
			}
			if err := conn.ReadJSON(&inbound); err != nil {
				break
			}
			select {
			case operatorMsgChan <- inbound.Content:
			default:
			}
		}
	}))

	ollamaHost := os.Getenv("OLLAMA_HOST")
	if ollamaHost == "" {
		ollamaHost = "http://localhost:11434"
	}
	log.Printf("🔗 Ollama host: %s", ollamaHost)
	log.Fatal(app.Listen(":8080"))
}
