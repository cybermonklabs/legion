package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ActorLauncherProofs implements Cipher's replay store for the worker endpoint.
// It stores only the signed request ID and target, never the proof or token.
type ActorLauncherProofs struct{ Store *Store }

func (p ActorLauncherProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, expiry time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var spent bool
	err := p.Store.pool.QueryRow(ctx, `INSERT INTO actor_launcher_proofs(jti,htu,expires_at) VALUES ($1,$2,$3)
		ON CONFLICT (jti,htu) DO UPDATE SET expires_at=excluded.expires_at
		WHERE actor_launcher_proofs.expires_at<=now() RETURNING true`, jti, htu, expiry.Add(time.Minute)).Scan(&spent)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return false, err
}

func (p ActorLauncherProofs) Sweep(ctx context.Context) error {
	_, err := p.Store.pool.Exec(ctx, `DELETE FROM actor_launcher_proofs WHERE expires_at<=now()`)
	return err
}
