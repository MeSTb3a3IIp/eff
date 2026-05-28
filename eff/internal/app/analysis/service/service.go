package service

import (
    "context"
    "errors"
    "fmt"
    "net/http"
    "time"

    pservice "eff/internal/app/projects/domain"
)

// -----------------------------
// service.go
//
// В этом файле — только минимальное определение ServiceImpl и метод Run.
// Run объединяет уже реализованные вспомогательные функции:
//   - normalize(ctx, p) ([]Container, error)         // собирает и нормализует метрики контейнеров
//   - Seasonality(ctx, p) (SeasonalData, error)     // вычисляет сезонность приложения
//   - AnalyzeStability(containers, seasonal, name, projectStart, projectEnd)  // генерирует текстовый отчёт
//
// Контракт:
//   func (s *ServiceImpl) Run(ctx context.Context, p pservice.Project) (string, error)
// Возвращает готовый текстовый отчёт (human-readable) и ошибку.
//
// Примечание:
// - В этом файле НЕ реализованы normalize/Seasonality/AnalyzeStability — они должны быть
//   реализованы в других файлах пакета (как у тебя уже есть).
// - ServiceImpl содержит минимальные зависимости; при необходимости расширяй поля.
// -----------------------------

// ServiceImpl — минимальная реализация сервиса для анализа.
// Поля можно расширять: логгер, DB, кастомный HTTP клиент, кэш и т.д.
type ServiceImpl struct {
    // HTTPClient используется для вызовов внешних сервисов (Prometheus, Python seasonality service и т.д.).
    // Если nil — внутри Run/вспомогательных функций должен использоваться http.DefaultClient или создаётся новый.
    HTTPClient *http.Client

    // Дополнительные зависимости (логгер, репозитории и т.д.) можно добавить здесь.
    // Logger LoggerInterface
    // DB     *sql.DB
}

// NewServiceImpl создаёт ServiceImpl с разумными дефолтами.
func NewServiceImpl() *ServiceImpl {
    return &ServiceImpl{
        HTTPClient: &http.Client{Timeout: 30 * time.Second},
    }
}

// Run — главная функция анализа: собирает метрики, вычисляет сезонность и генерирует отчёт.
// Порядок:
//  1) Проверка входного проекта и подстановка дефолтного интервала анализа (если нужно).
//  2) Вызов normalize для получения []Container.
//  3) Вызов Seasonality для получения SeasonalData.
//  4) Вызов AnalyzeStability для генерации текстового отчёта.
//  5) Возврат reportText и error.
//
// Важно:
//  - normalize и Seasonality должны быть реализованы в пакете (как у тебя).
//  - AnalyzeStability должен принимать контейнеры, seasonal и project window (start/end) и возвращать string (report).
func (s *ServiceImpl) Run(ctx context.Context, p pservice.Project) (string, error) {
    // Валидация входных данных
    if p.Kubeconfig == "" {
        return "", errors.New("project is not configured: kubeconfig is missing")
    }
    if p.PrometheusURL == "" {
        return "", errors.New("project is not configured: prometheus_url is missing")
    }

    // Если в проекте не задан интервал для сезонного анализа, подставляем последние 7 дней.
    // Seasonality ожидает AnalysisStart/AnalysisEnd в pservice.Project.
    if p.AnalysisStart.IsZero() || p.AnalysisEnd.IsZero() || !p.AnalysisEnd.After(p.AnalysisStart) {
        now := time.Now().UTC()
        p.AnalysisEnd = now
        p.AnalysisStart = now.Add(-7 * 24 * time.Hour)
    }

    // 1) Собираем и нормализуем контейнерные метрики.
    containers, err := s.normalize(ctx, p)
    if err != nil {
        return "", fmt.Errorf("normalize failed: %w", err)
    }
    if len(containers) == 0 {
        return "", errors.New("no containers found or no metrics available for project")
    }

    // 2) Вычисляем сезонность приложения (агрегированная hourly RPS + внешняя модель).
    seasonal, err := s.Seasonality(ctx, p)
    if err != nil {
        // Вариант поведения: можно продолжить с conservative defaults, но здесь возвращаем ошибку,
        // чтобы вызывающий код мог принять решение. При желании можно заменить на:
        // seasonal = SeasonalData{IsSeasonal:false, Slots168: make([]bool,168), TrendFactor:1.0, GlobalConf:0.0}
        return "", fmt.Errorf("seasonality analysis failed: %w", err)
    }

    // 3) Генерируем текстовый отчёт с рекомендациями.
    // Передаём project window (AnalysisStart/AnalysisEnd) в AnalyzeStability, чтобы она могла
    // корректно оценивать coverage/confidence относительно запрошенного интервала.
    reportText, err := AnalyzeStability(containers, seasonal, p.Name, p.AnalysisStart, p.AnalysisEnd)
    if err != nil {
        return "", fmt.Errorf("stability analysis failed: %w", err)
    }

    // 4) Возвращаем готовый текст отчёта.
    return reportText, nil
}
