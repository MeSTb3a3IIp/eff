FROM golang:1.22 AS build
WORKDIR /app
COPY . .
RUN go build -o backend cmd/web/main.go

FROM debian:stable-slim
WORKDIR /app
COPY --From=build /app/backend .
CMD ["./backend"]