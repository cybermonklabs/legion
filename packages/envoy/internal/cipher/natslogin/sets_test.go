package natslogin

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
)

func TestTheLoginIsPendingBeforeItStarts(t *testing.T) {
	t.Parallel()
	if err := new(Sets).LoginReady(); !errors.Is(err, natscallout.ErrLoginPending) {
		t.Fatalf("the health check before the auth service starts: %v, want %v", err, natscallout.ErrLoginPending)
	}
}
