package service

import (
    "context"
    "errors"
    "os"
    "time"

    "eff/internal/app/auth/repository"

    "github.com/golang-jwt/jwt/v5"
    "golang.org/x/crypto/bcrypt"
)


type ServiceImpl struct {
    repo repository.Repository
    key  []byte
}

func New(repo repository.Repository) *ServiceImpl {
    secret := os.Getenv("JWT_SECRET")
    if secret == "" {
        secret = "dev-secret" // для локалки, в проде обязательно задать
    }
    return &ServiceImpl{
        repo: repo,
        key:  []byte(secret),
    }
}

func (s *ServiceImpl) Register(ctx context.Context, email, password string) (int, error) {
    if email == "" || password == "" {
        return 0, errors.New("email and password are required")
    }

    hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
    if err != nil {
        return 0, err
    }

    return s.repo.CreateUser(ctx, email, string(hash))
}

func (s *ServiceImpl) Login(ctx context.Context, email, password string) (string, error) {
    u, err := s.repo.GetByEmail(ctx, email)
    if err != nil {
        return "", errors.New("invalid email or password")
    }

    if err := bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(password)); err != nil {
        return "", errors.New("invalid email or password")
    }

    token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
        "sub": u.ID,
        "exp": time.Now().Add(24 * time.Hour).Unix(),
    })

    return token.SignedString(s.key)
}

func (s *ServiceImpl) ParseToken(tokenStr string) (int, error) {
    t, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
        if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
            return nil, errors.New("unexpected signing method")
        }
        return s.key, nil
    })
    if err != nil || !t.Valid {
        return 0, errors.New("invalid token")
    }

    claims, ok := t.Claims.(jwt.MapClaims)
    if !ok {
        return 0, errors.New("invalid token claims")
    }

    sub, ok := claims["sub"].(float64)
    if !ok {
        return 0, errors.New("invalid subject")
    }

    return int(sub), nil
}
