// widget.js – lightweight chat widget
document.addEventListener('DOMContentLoaded', () => {
    // Delay loading of the widget UI by 5 seconds
    setTimeout(initializeWidget, 5000);
});

function initializeWidget() {
    // Create chat button
    const btn = document.createElement('button');
    btn.id = 'chatBtn';
    btn.innerText = '💬';
    document.body.appendChild(btn);

    // Create chat container (hidden by default)
    const chat = document.createElement('div');
    chat.id = 'chatContainer';
    // Изначально скрываем чат через inline-стиль на случай проблем с CSS
    chat.style.display = 'none'; 
    chat.innerHTML = `
        <div id="chatHeader">Консультант</div>
        <div id="chatMessages"></div>
        <div id="chatInputWrapper">
            <input type="text" id="chatInput" placeholder="Введите сообщение..." />
            <button id="sendBtn">Отправить</button>
        </div>
    `;
    document.body.appendChild(chat);

    // Toggle visibility when button clicked
    btn.addEventListener('click', () => {
        chat.style.display = chat.style.display === 'none' ? 'flex' : 'none';
    });

    // Send message handler
    const sendBtn = document.getElementById('sendBtn');
    const input = document.getElementById('chatInput');
    const messagesDiv = document.getElementById('chatMessages');
    const history = [];

    sendBtn.addEventListener('click', async () => {
        const userMsg = input.value.trim();
        if (!userMsg) return;
        
        appendMessage('user', userMsg);
        history.push({ role: 'user', content: userMsg });
        input.value = '';
        
        try {
            const res = await fetch('http://localhost:8080/api/chat', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ history })
            });
            const data = await res.json();
            
            // Если бэкенд вернул ошибку (например, тайм-аут оператора)
            if (data.error) {
                appendMessage('assistant', data.error);
                return;
            }

            // Читаем стандартизированный ответ из поля text
            const assistantMsg = data.text || "Не удалось получить ответ.";
            appendMessage('assistant', assistantMsg);
            history.push({ role: 'assistant', content: assistantMsg });
            
        } catch (e) {
            appendMessage('assistant', 'Ошибка подключения к серверу.');
        }
    });

    // Optional: send on Enter key
    input.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') sendBtn.click();
    });

    function appendMessage(sender, text) {
        const msgEl = document.createElement('div');
        msgEl.className = sender === 'user' ? 'userMsg' : 'assistantMsg';
        msgEl.textContent = text;
        messagesDiv.appendChild(msgEl);
        messagesDiv.scrollTop = messagesDiv.scrollHeight;
    }
}