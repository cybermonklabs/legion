package store

import "context"

func (s *Store) LivePersonSignIns(ctx context.Context, person string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `select count(*) from person_signins where person = $1 and revoked_at is null`, person).Scan(&n)
	return n, err
}
