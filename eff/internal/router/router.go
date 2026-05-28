package router

import (
    "net/http"

    "github.com/gorilla/mux"
    "log"
    auth "eff/internal/app/auth/transport"
    projects "eff/internal/app/projects/transport"
)

func New(authHandler *auth.Handler, projectHandler *projects.Handler) *mux.Router {
    r := mux.NewRouter()
    
    // auth
    r.HandleFunc("/auth/register", authHandler.Register).Methods("POST")
    r.HandleFunc("/auth/login", authHandler.Login).Methods("POST")

    // защищённые маршруты
    api := r.PathPrefix("/api").Subrouter()
    api.Use(authHandler.AuthMiddleware)

    api.HandleFunc("/projects", projectHandler.Create).Methods("POST")
    api.HandleFunc("/projects", projectHandler.List).Methods("GET")
    api.HandleFunc("/projects/{id}", projectHandler.Get).Methods("GET")
    api.HandleFunc("/projects/{id}", projectHandler.Delete).Methods("DELETE")
    api.HandleFunc("/projects/{id}/data", projectHandler.SaveData).Methods("PUT")
    api.HandleFunc("/projects/{id}/start-analysis", projectHandler.StartAnalysis).Methods("POST")
    api.HandleFunc("/projects/{id}/recommendations", projectHandler.DownloadRecommendations).Methods("GET")

    r.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
        w.Write([]byte("OK"))
    }).Methods("GET")

    r.Use(func(next http.Handler) http.Handler {
        return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
            defer func() {
                if rec := recover(); rec != nil {
                    log.Printf("PANIC recovered: %v", rec)
                    http.Error(w, "internal server error", http.StatusInternalServerError)
                }
            }()
            next.ServeHTTP(w, req)
        })
    })


    return r
}
