package core

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A write may let go of its locks to wait for one it tried as many times as lockBackOffs allows; the
// next back-off refuses it with WRITE_CONFLICT, which applied nothing and may be sent again, and says
// so in its own words and log line, before it waits for anything. A write that ended after backing
// off logs how many times it did.
func TestAWriteThatKeepsLosingItsLocksIsAWriteConflict(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	s := &Server{}
	s.Deps.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	ctx := context.Background()
	backOffs := lockBackOffs
	held := &rankOrderOwnersHeld{}
	var refused *apicode.Refused
	if err := s.backOff(ctx, "AA-1", &backOffs, held); !errors.As(err, &refused) || refused.Code != apicode.WriteConflict || refused.RetryAfter != 1 {
		t.Fatalf("the back-off after %d answered %v, want WRITE_CONFLICT with Retry-After 1", lockBackOffs, err)
	}
	if backOffs != lockBackOffs+1 {
		t.Errorf("the refused back-off left the count at %d, want %d", backOffs, lockBackOffs+1)
	}
	if strings.Contains(refused.Message, "dependency graph") {
		t.Errorf("the refusal speaks of the dependency graph: %q", refused.Message)
	}
	if !strings.Contains(logged.String(), "refused with WRITE_CONFLICT after its lock back-offs") {
		t.Errorf("the refusal logged %q, want its own line", logged.String())
	}
	logged.Reset()
	s.noteBackOffs(ctx, "AA-1", 3)
	if line := logged.String(); !strings.Contains(line, `msg="dispatch: lock back-offs"`) || !strings.Contains(line, "back_offs=3") || !strings.Contains(line, "write=AA-1") {
		t.Errorf("a write that backed off 3 times logged %q", line)
	}
	logged.Reset()
	s.noteBackOffs(ctx, "AA-1", 0)
	if logged.Len() != 0 {
		t.Errorf("a write that never backed off logged %q", logged.String())
	}
}
