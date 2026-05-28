package repository

import (
    "context"

    "eff/internal/app/auth/domain"


    "github.com/jackc/pgx/v5/pgxpool"
)

type Repo struct {
    db *pgxpool.Pool
}

func New(db *pgxpool.Pool) *Repo {
    return &Repo{db: db}
}

func (r *Repo) CreateUser(ctx context.Context, email, passwordHash string) (int, error) {
    var id int
    err := r.db.QueryRow(ctx,
        `INSERT INTO users (email, password_hash)
         VALUES ($1, $2)
         RETURNING id`,
        email, passwordHash,
    ).Scan(&id)
    return id, err
}

func (r *Repo) GetByEmail(ctx context.Context, email string) (*domain.User, error) {
    var u domain.User
    err := r.db.QueryRow(ctx,
        `SELECT id, email, password_hash FROM users WHERE email=$1`,
        email,
    ).Scan(&u.ID, &u.Email, &u.Password)
    if err != nil {
        return nil, err
    }
    return &u, nil
}

func (r *Repo) GetByID(ctx context.Context, id int) (*domain.User, error) {
    var u domain.User
    err := r.db.QueryRow(ctx,
        `SELECT id, email, password_hash FROM users WHERE id=$1`,
        id,
    ).Scan(&u.ID, &u.Email, &u.Password)
    if err != nil {
        return nil, err
    }
    return &u, nil
}
