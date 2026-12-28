package appops

import (
	"bytes"
	"errors"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestAnUndecidedOperationSaysWhyInTheLog: an operation Cedar could not be asked about logs one line
// that says why, whether or not its decision is recorded. The control is a refusal Cedar decided,
// which logs none.
func TestAnUndecidedOperationSaysWhyInTheLog(t *testing.T) {
	// Not parallel: it replaces the process's default logger.
	var logged bytes.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	const why, workload, profile = "no agent secret has this name", "google:caller@example.com", "APP.app-operations.dispatch"
	route := &Route{}
	refused := func(reason string, err error) ghrequest.Outcome {
		return ghrequest.Outcome{Revision: 7, Refusal: &ghrequest.Refusal{Reason: reason, Revision: 7}, Err: err}
	}
	route.write(workload, profile, Call{Operation: "getApp"}, refused("none", nil))
	route.write(workload, profile, Call{Operation: "getApp"}, refused("error", errors.New(why)))
	lines := logtest.JSONLines(t, logged.String())
	if len(lines) != 1 {
		t.Fatalf("the log holds %v; want one line, for the operation Cedar failed on", lines)
	}
	for field, want := range map[string]any{
		"msg": UndecidedMessage, "error": why, "workload": workload, "profile": profile, "operation": "getApp", "revision": float64(7),
	} {
		if got := lines[0][field]; got != want {
			t.Errorf("the line's %s = %v; want %v", field, got, want)
		}
	}
}
