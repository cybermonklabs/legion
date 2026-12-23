package enroll

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

var ErrNoEnrollment = errors.New("no such enrollment")

func (s *Service) EnrollmentOperator(ctx context.Context, id string) (string, error) {
	var operator string
	err := s.Store.Pool.QueryRow(ctx, `select coalesce(operator, '') from enrollments where id = $1`, id).Scan(&operator)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", ErrNoEnrollment, id)
	}
	return operator, err
}
