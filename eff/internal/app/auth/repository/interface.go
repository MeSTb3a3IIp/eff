package repository
import (
    "context"
    "eff/internal/app/auth/domain"
)

type Repository interface {
    CreateUser(ctx context.Context, email, passwordHash string) (int, error)
    GetByEmail(ctx context.Context, email string) (*domain.User, error)
    GetByID(ctx context.Context, id int) (*domain.User, error)
}