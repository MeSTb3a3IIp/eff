package repository

import (
    "context"
    "eff/internal/app/projects/domain"
    "time"
    "database/sql"
    "github.com/jackc/pgx/v5/pgxpool"
)

type Repo struct {
    db *pgxpool.Pool
}

func New(db *pgxpool.Pool) *Repo {
    return &Repo{db: db}
}

func (r *Repo) Create(ctx context.Context, p domain.Project) (int, error) {
    var id int
    err := r.db.QueryRow(ctx,
        `INSERT INTO projects (user_id, name)
         VALUES ($1, $2)
         RETURNING id`,
        p.UserID, p.Name,
    ).Scan(&id)
    return id, err
}

func (r *Repo) GetByID(ctx context.Context, userID, projectID int) (*domain.Project, error) {
    var p domain.Project
    var kubeconfig sql.NullString
    var promURL sql.NullString
    var recommendations sql.NullString
    var analysisStart sql.NullTime
    var analysisEnd sql.NullTime

    err := r.db.QueryRow(ctx,
        `SELECT id, user_id, name, kubeconfig, prometheus_url,
                analysis_start, analysis_end, recommendations
         FROM projects WHERE id=$1 AND user_id=$2`,
        projectID, userID,
    ).Scan(
        &p.ID, &p.UserID, &p.Name, &kubeconfig, &promURL,
        &analysisStart, &analysisEnd, &recommendations,
    )

    if err != nil {
        return nil, err
    }

    if kubeconfig.Valid {
        p.Kubeconfig = kubeconfig.String
    } else {
        p.Kubeconfig = ""
    }
    if promURL.Valid {
        p.PrometheusURL = promURL.String
    } else {
        p.PrometheusURL = ""
    }
    if recommendations.Valid {
        p.Recommendations = recommendations.String
    } else {
        p.Recommendations = ""
    }

    if analysisStart.Valid {
        p.AnalysisStart = analysisStart.Time
    } else {
        p.AnalysisStart = time.Time{}
    }
    if analysisEnd.Valid {
        p.AnalysisEnd = analysisEnd.Time
    } else {
        p.AnalysisEnd = time.Time{}
    }

    return &p, nil
}

func (r *Repo) List(ctx context.Context, userID int) ([]domain.Project, error) {
    rows, err := r.db.Query(ctx, `
        SELECT id, user_id, name, kubeconfig, prometheus_url,
               analysis_start, analysis_end, recommendations
        FROM projects
        WHERE user_id=$1
        ORDER BY id
    `, userID)
    if err != nil {
        return nil, err
    }
    defer rows.Close()

    var list []domain.Project
    for rows.Next() {
        var p domain.Project
        var kubeconfig sql.NullString
        var promURL sql.NullString
        var recommendations sql.NullString
        var analysisStart sql.NullTime
        var analysisEnd sql.NullTime

        if err := rows.Scan(
            &p.ID, &p.UserID, &p.Name, &kubeconfig, &promURL,
            &analysisStart, &analysisEnd, &recommendations,
        ); err != nil {
            return nil, err
        }

        // nullable strings
        if kubeconfig.Valid {
            p.Kubeconfig = kubeconfig.String
        } else {
            p.Kubeconfig = ""
        }
        if promURL.Valid {
            p.PrometheusURL = promURL.String
        } else {
            p.PrometheusURL = ""
        }
        if recommendations.Valid {
            p.Recommendations = recommendations.String
        } else {
            p.Recommendations = ""
        }

        // nullable times
        if analysisStart.Valid {
            p.AnalysisStart = analysisStart.Time
        } else {
            p.AnalysisStart = time.Time{} // zero value
        }
        if analysisEnd.Valid {
            p.AnalysisEnd = analysisEnd.Time
        } else {
            p.AnalysisEnd = time.Time{}
        }

        list = append(list, p)
    }

    if err := rows.Err(); err != nil {
        return nil, err
    }

    return list, nil
}

func (r *Repo) Delete(ctx context.Context, userID, projectID int) error {
    _, err := r.db.Exec(ctx,
        `DELETE FROM projects WHERE id=$1 AND user_id=$2`,
        projectID, userID,
    )
    return err
}

func (r *Repo) SaveData(ctx context.Context, userID, projectID int, kubeconfig, promURL string, start, end time.Time) error {
    var kube sql.NullString
    var prom sql.NullString
    var startNT sql.NullTime
    var endNT sql.NullTime

    if kubeconfig != "" {
        kube = sql.NullString{String: kubeconfig, Valid: true}
    } else {
        kube = sql.NullString{Valid: false}
    }

    if promURL != "" {
        prom = sql.NullString{String: promURL, Valid: true}
    } else {
        prom = sql.NullString{Valid: false}
    }

    if !start.IsZero() {
        startNT = sql.NullTime{Time: start, Valid: true}
    } else {
        startNT = sql.NullTime{Valid: false}
    }

    if !end.IsZero() {
        endNT = sql.NullTime{Time: end, Valid: true}
    } else {
        endNT = sql.NullTime{Valid: false}
    }

    _, err := r.db.Exec(ctx,
        `UPDATE projects
         SET kubeconfig = $1,
             prometheus_url = $2,
             analysis_start = $3,
             analysis_end = $4
         WHERE id = $5 AND user_id = $6`,
        kube, prom, startNT, endNT, projectID, userID,
    )
    return err
}

func (r *Repo) SaveRecommendations(ctx context.Context, userID, projectID int, recommendations string) error {
    _, err := r.db.Exec(ctx,
        `UPDATE projects SET recommendations=$1
         WHERE id=$2 AND user_id=$3`,
        recommendations, projectID, userID,
    )
    return err
}
