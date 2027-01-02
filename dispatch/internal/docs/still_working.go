package docs

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type stillWorking func() error

const stillWorkingEvery = time.Second

func notInTransaction() error { return nil }

func (s *Service) stillWorkingIn(ctx context.Context) stillWorking {
	tx, joined := txFromContext(ctx)
	if !joined {
		return notInTransaction
	}
	var said time.Time
	var lost error
	return func() error {
		if said.IsZero() {
			said = time.Now()
		}
		s.serviceSeams.runWhileComputing()
		if lost != nil || time.Since(said) < stillWorkingEvery {
			return lost
		}
		if err := store.AllowIdle(ctx, tx, coldReadTimeout); err != nil {
			lost = fmt.Errorf("keep the session of a write that computes: %w", err)
		}
		said = time.Now()
		return lost
	}
}
