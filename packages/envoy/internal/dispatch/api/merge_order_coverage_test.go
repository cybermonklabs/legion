package api

// A merge order is held to the rules observation the merge window's own reconcile and evaluator
// record (merge_window_rules_observations, read through delivery.WindowRulesSource), and a write
// that changes one wakes the window's evaluator. The tests need DISPATCH_TEST_DATABASE_URL, as
// every test of this package that opens a store.

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMergeOrderRequiresEnforcedWindow's rows on the source cmd/dispatch wires, over the table the
// reconcile and the evaluator write: an enforced row takes the conversion of a start wait into a
// merge order; a read older than CoverageFresh, a writer not seen for as long, a rule bound to
// another App, a row with no writer half, a read of a trunk that is no longer the default branch,
// and a read that failed each refuse it 409 MERGE_ORDER_UNAVAILABLE naming the reason, changing
// neither list.
func TestMergeOrderRequiresEnforcedWindowReadsTheReconcile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		branch string
		change func(*windowRulesRow)
		reason string
	}{
		{name: "an enforcing window", change: func(*windowRulesRow) {}},
		{name: "a stale read", change: func(row *windowRulesRow) {
			read := time.Now().Add(-mergewindow.CoverageFresh - time.Minute)
			row.observedAt = &read
		}, reason: "(stale)"},
		{name: "a stale writer", change: func(row *windowRulesRow) {
			seen := time.Now().Add(-mergewindow.CoverageFresh - time.Minute)
			row.writerSeenAt = &seen
		}, reason: "(no_writer)"},
		{name: "a rule bound to another App", change: func(row *windowRulesRow) { row.integration = 99 }, reason: "(wrong_app)"},
		{name: "no writer half", change: func(row *windowRulesRow) {
			row.writerApp, row.writerRevision, row.writerSeenAt = 0, "", nil
		}, reason: "(wrong_app)"},
		{name: "a read of another trunk", branch: "release", change: func(*windowRulesRow) {}, reason: "(wrong_trunk)"},
		{name: "a read that failed", change: func(row *windowRulesRow) {
			row.known, row.required, row.integration, row.unread = false, false, 0, "branch rules of main: GitHub answered 502"
		}, reason: "(unread)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			source := delivery.NewWindowRulesSource(database.Pool, nil)
			rig := newMergeOrderRigWith(t, testServerOptions{store: database, mergeWindowRepos: []string{mergeOrderRepo},
				mergeWindowRules: source, mergeWindowTrunks: source})
			observed := enforcedRules(mergeOrderRepo, time.Now())
			row.change(&observed)
			seedWindowRules(t, database, map[string]string{mergeOrderRepo: cmp.Or(row.branch, "main")}, observed)
			start := rig.create(t, "CORE", "Start prerequisite", nil)
			dependent := rig.create(t, "CORE", "Dependent", map[string]any{"blocked_by": []string{start.Key}})
			response := rig.patch(t, dependent.Key, map[string]any{"blocked_by": []string{}, "merge_after": []string{start.Key}})
			if row.reason == "" {
				if response.Code != http.StatusOK {
					t.Fatalf("a conversion under an enforcing window: status=%d body=%s", response.Code, response.Body.String())
				}
				if read := rig.read(t, dependent.Key); len(read.BlockedBy) != 0 || !slices.Equal(read.MergeAfter, []string{start.Key}) {
					t.Fatalf("after the conversion %s, want merge_after=[%s] alone", read.both(), start.Key)
				}
				return
			}
			refusedWithCode(t, "a conversion", response, http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
			if !strings.Contains(response.Body.String(), row.reason) {
				t.Fatalf("the refusal %s names no %s", response.Body.String(), row.reason)
			}
			if read := rig.read(t, dependent.Key); !slices.Equal(read.BlockedBy, []string{start.Key}) || len(read.MergeAfter) != 0 {
				t.Fatalf("after the refused conversion %s, want blocked_by=[%s] and no merge_after", read.both(), start.Key)
			}
		})
	}
}

// A write that adds or removes a merge order notifies the merge window's channel
// (mergewindow.MergeWindowChannel) at its commit, naming the issue, so the evaluator judges the
// order at once, whatever else wakes it: a create that names merge_after, a PATCH that adds one and
// a PATCH that clears it. A write that changes no merge order notifies nothing: the retitle written
// first is not what the first wake names.
func TestAMergeOrderWriteWakesTheMergeWindow(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	predecessor := rig.create(t, "CORE", "Predecessor", nil)
	unordered := rig.create(t, "CORE", "Unordered", nil)
	dependent := rig.create(t, "CORE", "Dependent", nil)

	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, rig.database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	if _, err := conn.Exec(ctx, "listen "+mergewindow.MergeWindowChannel); err != nil {
		t.Fatalf("listen %s: %v", mergewindow.MergeWindowChannel, err)
	}
	wakes := make(chan string, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			wakes <- notification.Payload
		}
	}()
	t.Cleanup(func() {
		<-done
		_ = conn.Close(context.Background())
	})

	if response := rig.patch(t, unordered.Key, map[string]any{"title": "Unordered, retitled"}); response.Code != http.StatusOK {
		t.Fatalf("a retitle: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := rig.patch(t, dependent.Key, map[string]any{"merge_after": []string{predecessor.Key}}); response.Code != http.StatusOK {
		t.Fatalf("a merge order added: status=%d body=%s", response.Code, response.Body.String())
	}
	if woke := testwait.Receive(t, "the wake of the merge order added", wakes); woke != dependent.Key {
		t.Fatalf("the first wake names %q, want the merge order added to %s", woke, dependent.Key)
	}
	created := rig.create(t, "CORE", "Created ordered", map[string]any{"merge_after": []string{predecessor.Key}})
	if woke := testwait.Receive(t, "the wake of the create naming a merge order", wakes); woke != created.Key {
		t.Fatalf("the wake after the create names %q, want %s", woke, created.Key)
	}
	if response := rig.patch(t, dependent.Key, map[string]any{"merge_after": []string{}}); response.Code != http.StatusOK {
		t.Fatalf("a merge order cleared: status=%d body=%s", response.Code, response.Body.String())
	}
	if woke := testwait.Receive(t, "the wake of the merge order cleared", wakes); woke != dependent.Key {
		t.Fatalf("the wake after the clear names %q, want %s", woke, dependent.Key)
	}
}
