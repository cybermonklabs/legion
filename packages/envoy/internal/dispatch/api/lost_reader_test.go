package api

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var lostReaders struct {
	sync.Mutex
	asked map[string]bool
}

type expectsLostReader struct{}

func recordLostReader(ctx context.Context, asked, reason string) {
	if expected, _ := ctx.Value(expectsLostReader{}).(*atomic.Pointer[string]); expected != nil {
		expected.Store(new(asked + ": " + reason))
		return
	}
	lostReaders.Lock()
	defer lostReaders.Unlock()
	if lostReaders.asked == nil {
		lostReaders.asked = map[string]bool{}
	}
	lostReaders.asked[asked+": "+reason] = true
}

<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
func asServer(ctx context.Context) context.Context {
	return withHeldViewer(ctx, *model.ServerViewer)
}

=======
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
func askedWithNoReader() []string {
	lostReaders.Lock()
	defer lostReaders.Unlock()
	return slices.Sorted(maps.Keys(lostReaders.asked))
}

func TestALostReaderSeesNothingAndIsReported(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		ctx    func(context.Context) context.Context
		reason string
	}{
		"no reader":                {func(ctx context.Context) context.Context { return ctx }, "carries no reader"},
		"the server's own work":    {store.WithSystemWork, "carries no reader"},
		"a reader nobody resolved": {func(ctx context.Context) context.Context { return withRequestViewer(ctx, model.BrowserActor("alice")) }, "nobody has resolved"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reported := new(atomic.Pointer[string])
			ctx := row.ctx(context.WithValue(t.Context(), expectsLostReader{}, reported))
			if !viewerHidesRows(ctx) || projectSeen(ctx)("PUB") || referenceSeen(ctx)("PUB") {
				t.Error("a context with no reader sees an issue")
			}
			if _, limited := restrictedPersonViewer(ctx); !limited {
				t.Error("a context with no reader names everybody")
			}
			if place := reported.Load(); place == nil || !strings.Contains(*place, "TestALostReaderSeesNothingAndIsReported") || !strings.Contains(*place, row.reason) {
				t.Errorf("the report is %v, want the function that asked and %q", place, row.reason)
			}
		})
	}
	server := asServer(t.Context())
	if _, limited := restrictedPersonViewer(server); limited || viewerHidesRows(server) || !projectSeen(server)("PRIV") {
		t.Error("the server's own reader does not see everything")
	}
}

func TestAReaderNobodyResolvedIsReadOnceNoConnectionIsHeld(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	reported := new(atomic.Pointer[string])
	ctx := withRequestViewer(served.requestContext(context.WithValue(t.Context(), expectsLostReader{}, reported)), model.BrowserActor("alice"))
	tx, err := served.deps.System.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if !viewerHidesRows(ctx) || reported.Load() == nil {
		t.Fatalf("a reader nobody resolved sees every row while a connection is held (reported %v)", reported.Load())
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	reported.Store(nil)
	if viewerHidesRows(ctx) || reported.Load() != nil {
		t.Fatalf("the reader sees nothing once no connection is held (reported %v), want what alice sees: every public project", reported.Load())
	}
}
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
=======

func TestALostReaderIsLoggedOnceForEachPlaceThatAsks(t *testing.T) {
	// Not parallel: it reads the process's default log, and starts the record of the places logged anew.
	logged := captureLog(t)
	loggedLostReaders.Clear()
	ctx := context.WithValue(t.Context(), expectsLostReader{}, new(atomic.Pointer[string]))
	for range 2 {
		viewerHidesRows(ctx)
	}
	line := logged.String()
	if strings.Count(line, "an answer has no reader") != 1 || !strings.Contains(line, "level=ERROR") || !strings.Contains(line, "TestALostReaderIsLoggedOnceForEachPlaceThatAsks") {
		t.Errorf("two answers with no reader, asked at one place, log %q, want one error that names the place", line)
	}
}
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
