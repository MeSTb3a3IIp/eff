package main

import (
    "log"
    "net/http"
    "os"

    "github.com/gorilla/handlers"

    "eff/internal/db"
    "eff/internal/router"

    "github.com/joho/godotenv"

    authRepo "eff/internal/app/auth/repository"
    authService "eff/internal/app/auth/service"
    authTransport "eff/internal/app/auth/transport"

    projectsRepo "eff/internal/app/projects/repository"
    projectsService "eff/internal/app/projects/service"
    projectsTransport "eff/internal/app/projects/transport"

    analysisService "eff/internal/app/analysis/service"
)

func main() {
    if err := godotenv.Load(); err != nil {
        log.Println("No .env file found, using system environment")
    }

    pool, err := db.New()
    if err != nil {
        log.Fatalf("DB init error: %v", err)
    }
    defer pool.Close()

    aRepo := authRepo.New(pool)
    aSvc := authService.New(aRepo)
    aHandler := authTransport.New(aSvc)

    analysis := analysisService.NewServiceImpl()

    pRepo := projectsRepo.New(pool)
    pSvc := projectsService.New(pRepo, analysis)
    pHandler := projectsTransport.New(pSvc)

    r := router.New(aHandler, pHandler)

    cors := handlers.CORS(
        handlers.AllowedOrigins([]string{"http://localhost:5173"}),
        handlers.AllowedMethods([]string{"GET", "POST", "PUT", "DELETE", "OPTIONS"}),
        handlers.AllowedHeaders([]string{
            "Content-Type",
            "Authorization",
            "X-Requested-With",
            "Accept",
            "Origin",
        }),
        handlers.ExposedHeaders([]string{
            "Authorization",
        }),
        handlers.AllowCredentials(),
    )

    addr := os.Getenv("HTTP_ADDR")
    if addr == "" {
        addr = ":8080"
    }

    log.Printf("listening on %s", addr)
    log.Fatal(http.ListenAndServe(addr, cors(r)))
}
