package api

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAMissingReaderIsNoReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	if _, err := callerMissesProject(context.Background(), nil); !errors.Is(err, errNoRequestViewer) {
		t.Errorf("a context that carries no reader: %v, want %v", err, errNoRequestViewer)
	}
	if misses, err := callerMissesProject(withHeldViewer(context.Background(), *model.ServerViewer), nil); misses || err != nil {
		t.Errorf("the server's own work misses a project: %t (%v), want none missed", misses, err)
	}
}
