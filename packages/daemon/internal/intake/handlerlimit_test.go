package intake

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// maxTimerWindow is the largest worker_rpc_timeout_seconds a legion.yaml may carry: the largest
// whole number of seconds whose milliseconds fit a signed 32-bit timer, the bound both daemons
// hold every duration key to (maxTimerSeconds in
// packages/daemon/internal/config/config.go, and the Positive rows of topLevelKeys in
// packages/daemon/internal/config/keytable.go, which carry each duration key's own default). The table below ends on it
// because the derivation multiplies its window by three and nothing refuses the product: a legal
// configuration must still yield a limit a caller can hold, so the largest legal window is the
// one row that says the arithmetic does not overflow or wrap.
const maxTimerWindow = 2_147_483 * time.Second

// What this row proves is the whole of HandlerLimitFor's contract, over every window a deployment
// can reach it with: both of its answers exactly, and, for every row alike, the relation those
// answers exist for — each of a fact's bounded reads has a whole window of the limit, and a whole
// window is still left over for the part nothing bounds. Asserting the relation beside the exact
// values is what keeps the row honest if the derivation is ever rewritten: a new formula that
// happens to agree with one table entry still has to leave the reads their windows for every
// other.
//
// It then drives normalizedSpec, because that, not HandlerLimitFor, is what the daemon's own
// configuration reaches: a caller of OpenConsumers that sets no HandlerLimit gets the derivation,
// and one that sets its own keeps exactly what it set, which is what the package's own rigs rely
// on when they cut a handler in under a second (ackprogress_test.go:175, :535, :601, :666).
func TestTheIntakeHandlerLimitCoversTheReadsItsWindowBounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		// name says which deployment the window belongs to, since the number alone does not.
		name    string
		window  time.Duration
		limit   time.Duration
		derived bool
	}{
		{"the daemon's default worker_rpc_timeout_seconds", 5 * time.Second, defaultHandlerLimit, false},
		{"the widest window any caller in this tree passes today", 30 * time.Second, defaultHandlerLimit, false},
		{"the last window the floor covers", 200 * time.Second, defaultHandlerLimit, false},
		{"a window just above the floor", 300 * time.Second, 900 * time.Second, true},
		{"a window of a quarter of an hour", 15 * time.Minute, 45 * time.Minute, true},
		{"the largest window a legion.yaml may carry", maxTimerWindow, 3 * maxTimerWindow, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			limit, derived := HandlerLimitFor(row.window)
			if limit != row.limit || derived != row.derived {
				t.Fatalf("HandlerLimitFor(%s) = %s, %t; want %s, %t", row.window, limit, derived, row.limit, row.derived)
			}
			// The relation itself, which is what the two numbers above are for. A fact's bounded
			// reads run one after another inside handleMessage, each cut at one window, so the
			// limit has to hold all of them end to end.
			reads := boundedReadsPerFact * row.window
			if limit < reads {
				t.Errorf("a window of %s derives a limit of %s, which is less than the %d bounded reads of %s it has to hold (%s)",
					row.window, limit, boundedReadsPerFact, row.window, reads)
			}
			// And one whole window more, for the part of the handling nothing bounds: ApplyFact's
			// wait on the one advisory lock, and the fact's own transaction. A limit that left
			// the reads no headroom would cut the transaction of every fact whose reads were slow
			// but inside their own bounds.
			if limit-reads < row.window {
				t.Errorf("a window of %s derives a limit of %s, which leaves %s above its bounded reads, less than the one whole window the unbounded part is owed",
					row.window, limit, limit-reads)
			}
			// No window makes the limit shorter than the ten minutes this daemon has always had,
			// which is what leaves every deployment on a small window exactly where it was.
			if limit < defaultHandlerLimit {
				t.Errorf("a window of %s derives a limit of %s, below the floor of %s", row.window, limit, defaultHandlerLimit)
			}
		})
	}

	// The derivation only matters where the daemon meets it, and that is normalizedSpec: every
	// caller of OpenConsumers passes through it, and the daemon passes worker_rpc_timeout_seconds
	// as AckWait and sets no HandlerLimit of its own.
	withWindow := func(ackWait, handlerLimit time.Duration) ConsumerSpec {
		spec := consumerSpec(&lockedBuffer{})
		spec.AckWait, spec.HandlerLimit = ackWait, handlerLimit
		return spec
	}
	for _, row := range []struct {
		name string
		spec ConsumerSpec
		want time.Duration
	}{
		{"a window above the floor derives the limit the daemon runs under", withWindow(300*time.Second, 0), 900 * time.Second},
		{"a window the floor covers leaves the floor in place", withWindow(5*time.Second, 0), defaultHandlerLimit},
		// A rig that cuts a handler in well under a second is the reason a caller-set limit is
		// kept rather than widened to the derivation: those rows would wait out the floor.
		{"a caller that sets a limit keeps exactly what it set", withWindow(300*time.Second, 600*time.Millisecond), 600 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			normalized, err := normalizedSpec(row.spec)
			if err != nil {
				t.Fatalf("normalizedSpec: %v", err)
			}
			if normalized.HandlerLimit != row.want {
				t.Errorf("a spec with AckWait %s and HandlerLimit %s normalizes to a handler limit of %s, want %s",
					row.spec.AckWait, row.spec.HandlerLimit, normalized.HandlerLimit, row.want)
			}
		})
	}
}

// boundedFactReads take an acknowledgement window inside the handling of a fact.
var boundedFactReads = map[string]string{
	"PrepareRepository":        "prepare the repository for an issue event after read-back",
	"PrepareArtifact":          "prepare the issue for an artifact event after read-back",
	"ReadDispatchEvent":        "read back an issue event before preparation",
	"ReadDispatchProjectEvent": "read back a project event without preparation",
	"ReadHeadCommits":          "read the recorded head and compare the commits before applying a head move",
}

// consumerSpecOutsideFactBudget lists hooks that do not take a fact's acknowledgement window.
var consumerSpecOutsideFactBudget = map[string]string{
	"RankWatch":          "check the in-process rank watch",
	"WakeOutbox":         "signal the outbox after a give-up commits",
	"DispatchGivenUp":    "wake issue reconciliation after a give-up commits",
	"DispatchGap":        "signal a gap while opening a consumer",
	"Connect":            "dial a consumer's NATS connection outside fact handling",
	"WatchedRunReplaced": "read a failed workflow run under its own fixed bound, outside the fact path",
}

// A new callback must say whether it spends a window in the fact path. Otherwise
// adding a read that the budget does not cover would leave the derivation tests green.
func TestEveryConsumerSpecReadIsCountedInTheHandlerLimit(t *testing.T) {
	t.Parallel()
	tables := map[string]map[string]string{
		"boundedFactReads":              boundedFactReads,
		"consumerSpecOutsideFactBudget": consumerSpecOutsideFactBudget,
	}
	spec := reflect.TypeFor[ConsumerSpec]()
	seen := map[string]bool{}
	for i := range spec.NumField() {
		field := spec.Field(i)
		// Only a function field can be a read: every other field the spec carries is a value the
		// caller sets. Alerts is the one of them a handling waits on, and it is a publish rather
		// than a read: a failed watched run's alert, which alertline bounds itself, in the handling
		// that makes the WatchedRunReplaced read.
		if field.Type.Kind() != reflect.Func {
			continue
		}
		seen[field.Name] = true
		var in []string
		for name, table := range tables {
			if _, ok := table[field.Name]; ok {
				in = append(in, name)
			}
		}
		switch len(in) {
		case 1:
		case 0:
			t.Errorf("ConsumerSpec.%s is unclassified: say whether it takes a window in the fact path", field.Name)
		default:
			t.Errorf("ConsumerSpec.%s appears in multiple classifications: %v", field.Name, in)
		}
	}
	for name, table := range tables {
		for field := range table {
			if !seen[field] {
				t.Errorf("%s names %s, which is no function field of ConsumerSpec", name, field)
			}
		}
	}
}

// recordedDeadline is what one step of a fact's handling saw of the context it was handed: that
// it ran at all, whether that context carried a deadline, and how much of the deadline was left
// when it was called. The row below reads these instead of waiting on anything, so it asserts the
// whole shape of the derived limit — a window for each read, the limit for the handling — while
// the fact itself is handled at once. Each step records from the consumer's own goroutine while
// the test body reads afterwards, so the three values are kept under a lock.
type recordedDeadline struct {
	mu          sync.Mutex
	called      bool
	hasDeadline bool
	remaining   time.Duration
}

func (r *recordedDeadline) record(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.called = true
	deadline, ok := ctx.Deadline()
	r.hasDeadline = ok
	if ok {
		r.remaining = time.Until(deadline)
	}
}

func (r *recordedDeadline) read() (called, hasDeadline bool, remaining time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.called, r.hasDeadline, r.remaining
}

// readSlack is how much less than a whole acknowledgement window a bounded read may be left with
// before this row calls the window broken. A read's context is made with
// context.WithTimeout(work, spec.AckWait) at the moment the read is reached, so what it loses is
// only the work the consumer does between making the context and calling the resolver — a type
// switch and a function call, microseconds of it. Five seconds is therefore not a measurement of
// anything: it is slack far above what a loaded, shared machine can add to that path, chosen so
// the row cannot fail for the pod's load, while remaining small enough that a read bounded at
// anything other than the window (a third of it, say, or the limit itself) fails the row.
const readSlack = 5 * time.Second

// Dispatch read-back and repository preparation give two real reads on a single fact.
// Observe their deadlines without using elapsed time to decide whether they fit.
func TestADispatchIssueFactsBoundedReadsFitTheDerivedLimit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	// A window of ten minutes derives a limit of thirty, well above the floor, so what the
	// consumer runs under is the derivation and not defaultHandlerLimit. HandlerLimit is left
	// unset for the same reason: the daemon sets none either.
	spec.AckWait = 10 * time.Minute
	limit, derived := HandlerLimitFor(spec.AckWait)
	if want := 30 * time.Minute; limit != want || !derived {
		t.Fatalf("HandlerLimitFor(%s) = %s, %t; want %s and a derived limit, which is what this row runs the consumer under", spec.AckWait, limit, derived, want)
	}

	feed := newDispatchFeed()
	payload := dispatchEventEnvelope(t, feed, 1, "issue.updated", map[string]any{
		"key": "CAPTURE-3", "status": "todo", "title": "widgets", "rank": "A", "labels": []string{},
		"resolved_repo": "sjawhar/legion", "blocked_by": []string{},
	})
	var readBack, preparation, handler recordedDeadline
	spec.ReadDispatchEvent = func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
		readBack.record(ctx)
		return feed.read(ctx, key, id)
	}
	spec.PrepareRepository = func(ctx context.Context, issue DispatchIssue) (DispatchIssue, error) {
		preparation.record(ctx)
		return issue, nil
	}

	stop := startConsume(t, js, spec, pool, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		handler.record(ctx)
		return Result{}, nil
	}))
	defer stop()

	published := publishAt(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", payload)
	waitAcknowledged(t, stream, dispatchConsumerName(spec.Project), published)

	reads := []struct {
		name     string
		recorded *recordedDeadline
	}{
		{"Dispatch's stored event", &readBack},
		{"the issue's repository preparation", &preparation},
	}
	if len(reads) != boundedReadsPerFact {
		t.Fatalf("a Dispatch issue uses %d bounded reads, want the budget of %d", len(reads), boundedReadsPerFact)
	}
	for _, read := range reads {
		called, hasDeadline, remaining := read.recorded.read()
		if !called {
			t.Fatalf("%s was never read: the row cannot say what window a read it did not make was given", read.name)
		}
		if !hasDeadline {
			t.Errorf("%s was read under a context with no deadline, where the acknowledgement window bounds nothing", read.name)
			continue
		}
		if remaining > spec.AckWait {
			t.Errorf("%s was given %s, more than the acknowledgement window of %s that is supposed to bound it", read.name, remaining, spec.AckWait)
		}
		if remaining < spec.AckWait-readSlack {
			t.Errorf("%s was given %s, less than the acknowledgement window of %s it is owed (slack %s)", read.name, remaining, spec.AckWait, readSlack)
		}
	}

	called, hasDeadline, remaining := handler.read()
	if !called {
		t.Fatalf("the fact was never applied: the row cannot say what limit a handling that did not happen ran under")
	}
	if !hasDeadline {
		t.Fatalf("the fact was applied under a context with no deadline, so nothing cuts a wedged handler")
	}
	// Past both reads, the handler still has more than the two windows they could have taken: that
	// headroom is the whole point of the third window, since the transaction it runs in and its
	// wait on the apply lock are what nothing else bounds.
	if reads := boundedReadsPerFact * spec.AckWait; remaining <= reads {
		t.Errorf("the handler was given %s, which is no more than the %s a fact's %d bounded reads may take: the derived limit leaves one window above them",
			remaining, reads, boundedReadsPerFact)
	}
	if remaining > limit {
		t.Errorf("the handler was given %s, more than the derived limit of %s the consumer is supposed to run under", remaining, limit)
	}
}
