package acphub_test

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/acphub"
)

func TestNoClientOfARoleMeansTheRoleIsNotKnownToBeHeld(t *testing.T) {
	t.Parallel()
	h := acphub.New(t.TempDir(), nil, slog.New(slog.DiscardHandler))
	if held, err := h.HoldsRole(t.Context(), "lead", 1); held || !errors.Is(err, acphub.ErrNoRoleClient) {
		t.Fatalf("HoldsRole without a client of a role = %t, %v; want false, %v", held, err, acphub.ErrNoRoleClient)
	}
}
