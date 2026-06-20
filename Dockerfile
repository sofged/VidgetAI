FROM golang:alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -o clinic-widget .

FROM alpine:3.19

WORKDIR /app

COPY --from=builder /app/clinic-widget .
COPY knowledge_base.md .

EXPOSE 8080

CMD ["./clinic-widget"]
