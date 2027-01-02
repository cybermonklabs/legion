package acphub_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/acphub"
)

func TestNoClientOfARoleMeansTheRoleIsNotKnownToBeHeld(t *testing.T) {
	t.Parallel()
	h := acphub.New(t.TempDir(), nil, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if held, err := h.HoldsRole(ctx, "lead", 1); held || !errors.Is(err, acphub.ErrNoRoleClient) {
		t.Fatalf("HoldsRole without a client of a role = %t, %v; want false, %v", held, err, acphub.ErrNoRoleClient)
	}
}
