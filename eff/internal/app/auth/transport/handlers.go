package transport

import (
    "context"
    "encoding/json"
    "net/http"
    "strings"
    "log"

    "eff/internal/app/auth/service"

)

type Handler struct {
    svc service.Service
}

func New(svc service.Service) *Handler {
    return &Handler{svc: svc}
}

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
    var dto RegisterDTO
    if err := json.NewDecoder(r.Body).Decode(&dto); err != nil {
        http.Error(w, "invalid json", 400)
        return
    }

    id, err := h.svc.Register(r.Context(), dto.Email, dto.Password)
    if err != nil {
        http.Error(w, err.Error(), 400)
        return
    }

    json.NewEncoder(w).Encode(map[string]any{"id": id})
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
    var dto LoginDTO
    if err := json.NewDecoder(r.Body).Decode(&dto); err != nil {
        http.Error(w, "invalid json", 400)
        return
    }

    token, err := h.svc.Login(r.Context(), dto.Email, dto.Password)
    if err != nil {
        http.Error(w, err.Error(), 401)
        return
    }

    json.NewEncoder(w).Encode(map[string]any{"token": token})
}

// кладём user_id в контекст, чтобы проекты могли его читать
type ctxKey string

const userIDKey ctxKey = "user_id"

func (h *Handler) AuthMiddleware(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

        // 🔥 ЛОГИРУЕМ ВСЕ ЗАГОЛОВКИ
        log.Println("=== NEW REQUEST ===")
        log.Println("Method:", r.Method, "URL:", r.URL.Path)
        log.Println("HEADERS:")
        for k, v := range r.Header {
            log.Println(" ", k, "=", v)
        }

        // 🔥 ЛОГИРУЕМ Authorization
        log.Println("Authorization (Get):", r.Header.Get("Authorization"))
        log.Println("authorization (Get):", r.Header.Get("authorization"))

        authHeader := r.Header.Get("Authorization")
        if authHeader == "" {
            authHeader = r.Header.Get("authorization")
        }

        if authHeader == "" {
            log.Println("❌ NO AUTH HEADER FOUND")
            http.Error(w, "missing authorization header", 401)
            return
        }

        log.Println("✔ AUTH HEADER FOUND:", authHeader)

        parts := strings.SplitN(authHeader, " ", 2)
        if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
            log.Println("❌ INVALID AUTH HEADER FORMAT:", parts)
            http.Error(w, "invalid authorization header", 401)
            return
        }

        userID, err := h.svc.ParseToken(parts[1])
        if err != nil {
            log.Println("❌ TOKEN PARSE ERROR:", err)
            http.Error(w, "invalid token", 401)
            return
        }

        log.Println("✔ TOKEN OK, USER ID =", userID)

        ctx := context.WithValue(r.Context(), "user_id", userID)
        next.ServeHTTP(w, r.WithContext(ctx))
    })
}
