package transport

import (
    "encoding/json"
    "net/http"
    "strconv"
    "fmt"
    "regexp"
    "strings"
    "time"
    "log"
    "github.com/gorilla/mux"
    "eff/internal/app/projects/domain"
    "eff/internal/app/projects/service"
)

type Handler struct {
    svc service.Service
}

func New(svc service.Service) *Handler {
    return &Handler{svc: svc}
}

// -------------------------
// CREATE PROJECT
// -------------------------
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
    var dto CreateProjectDTO
    json.NewDecoder(r.Body).Decode(&dto)

    userID := r.Context().Value("user_id").(int)

    id, err := h.svc.Create(r.Context(), domain.Project{
        UserID: userID,
        Name:   dto.Name,
    })
    if err != nil {
        http.Error(w, err.Error(), 400)
        return
    }

    json.NewEncoder(w).Encode(map[string]any{"id": id})
}


// -------------------------
// LIST PROJECTS
// -------------------------
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
    log.Println("=== LIST PROJECTS HANDLER ===")

    uid := r.Context().Value("user_id")
    log.Println("user_id in context =", uid)

    if uid == nil {
        log.Println("❌ user_id is NIL — middleware did not set it")
        http.Error(w, "unauthorized", 401)
        return
    }

    userID := uid.(int)
    log.Println("✔ user_id =", userID)

    list, err := h.svc.List(r.Context(), userID)
    if err != nil {
        log.Println("❌ ERROR LIST:", err)
        http.Error(w, err.Error(), 500)
        return
    }

    log.Println("✔ RETURNING PROJECTS:", list)
    json.NewEncoder(w).Encode(list)
}

// -------------------------
// GET PROJECT
// -------------------------
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
    userID := r.Context().Value("user_id").(int)
    id, _ := strconv.Atoi(mux.Vars(r)["id"])

    p, err := h.svc.GetByID(r.Context(), userID, id)
    if err != nil {
        http.Error(w, err.Error(), 404)
        return
    }
    json.NewEncoder(w).Encode(p)
}

// -------------------------
// DELETE PROJECT
// -------------------------
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
    userID := r.Context().Value("user_id").(int)
    id, _ := strconv.Atoi(mux.Vars(r)["id"])

    err := h.svc.Delete(r.Context(), userID, id)
    if err != nil {
        http.Error(w, err.Error(), 500)
        return
    }
    w.WriteHeader(204)
}

// -------------------------
// SAVE PROJECT DATA (kubeconfig, promURL, dates)
// -------------------------
func (h *Handler) SaveData(w http.ResponseWriter, r *http.Request) {
    userID := r.Context().Value("user_id").(int)
    id, _ := strconv.Atoi(mux.Vars(r)["id"])

    var dto SaveDataDTO
    if err := json.NewDecoder(r.Body).Decode(&dto); err != nil {
        http.Error(w, "invalid request body", http.StatusBadRequest)
        return
    }

    // Парсим даты: сначала пробуем RFC3339 (ISO с временем), затем date-only "2006-01-02"
    var start, end time.Time
    var err error

    if dto.AnalysisStart != "" {
        // пробуем RFC3339
        start, err = time.Parse(time.RFC3339, dto.AnalysisStart)
        if err != nil {
            // пробуем date-only (interpreted as UTC midnight)
            if matched, _ := regexp.MatchString(`^\d{4}-\d{2}-\d{2}$`, dto.AnalysisStart); matched {
                start, err = time.Parse("2006-01-02", dto.AnalysisStart)
                if err == nil {
                    start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
                }
            }
        }
        if err != nil {
            http.Error(w, "invalid analysis_start format", http.StatusBadRequest)
            return
        }
    }

    if dto.AnalysisEnd != "" {
        end, err = time.Parse(time.RFC3339, dto.AnalysisEnd)
        if err != nil {
            if matched, _ := regexp.MatchString(`^\d{4}-\d{2}-\d{2}$`, dto.AnalysisEnd); matched {
                end, err = time.Parse("2006-01-02", dto.AnalysisEnd)
                if err == nil {
                    end = time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, time.UTC)
                }
            }
        }
        if err != nil {
            http.Error(w, "invalid analysis_end format", http.StatusBadRequest)
            return
        }
    }

    err = h.svc.SaveData(r.Context(), userID, id, dto.Kubeconfig, dto.PrometheusURL, start, end)
    if err != nil {
        http.Error(w, err.Error(), http.StatusInternalServerError)
        return
    }

    w.WriteHeader(http.StatusOK)
}


// -------------------------
// START ANALYSIS
// -------------------------
func (h *Handler) StartAnalysis(w http.ResponseWriter, r *http.Request) {
    uid := r.Context().Value("user_id")
    if uid == nil {
        http.Error(w, "unauthorized", http.StatusUnauthorized)
        return
    }
    userID, ok := uid.(int)
    if !ok {
        http.Error(w, "invalid user id", http.StatusUnauthorized)
        return
    }
    id, _ := strconv.Atoi(mux.Vars(r)["id"])

    log.Printf("StartAnalysis request: user=%d project=%d", userID, id)

    // optional: run in background (see ниже) or call synchronously
    err := h.svc.StartAnalysis(r.Context(), userID, id)
    if err != nil {
        log.Printf("StartAnalysis error: user=%d project=%d err=%v", userID, id, err)
        http.Error(w, err.Error(), 500)
        return
    }

    json.NewEncoder(w).Encode(map[string]string{"status": "analysis started"})
}


// -------------------------
// DOWNLOAD RECOMMENDATIONS AS TXT FILE
// -------------------------
func (h *Handler) DownloadRecommendations(w http.ResponseWriter, r *http.Request) {
    userID := r.Context().Value("user_id").(int)
    id, _ := strconv.Atoi(mux.Vars(r)["id"])

    p, err := h.svc.GetByID(r.Context(), userID, id)
    if err != nil {
        http.Error(w, "project not found", 404)
        return
    }

    if p.Recommendations == "" {
        http.Error(w, "no recommendations generated", 404)
        return
    }

    filename := fmt.Sprintf("recommendations_%s.txt", sanitizeFilename(p.Name))

    w.Header().Set("Content-Type", "text/plain; charset=utf-8")
    w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
    _, _ = w.Write([]byte(p.Recommendations))
}

// -------------------------
// HELPERS
// -------------------------
func sanitizeFilename(name string) string {
    var b strings.Builder
    for _, r := range name {
        if (r >= 'a' && r <= 'z') ||
           (r >= 'A' && r <= 'Z') ||
           (r >= '0' && r <= '9') ||
           r == '-' || r == '_' {
            b.WriteRune(r)
        } else {
            b.WriteByte('_')
        }
    }
    if b.Len() == 0 {
        return "project"
    }
    return b.String()
}
