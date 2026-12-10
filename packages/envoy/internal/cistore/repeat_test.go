package cistore

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A head that settled and is re-armed by a change that leaves its settlement's content as it was
// settles again with nothing published: the record keeps the digest of the settlement it published
// (PublishedDigest) through the re-arm, and the settlement of the same digest is marked settled in
// its place, counting no emission, with one line saying so. Each row's change is one such: a later
// observation of the head's one run, which moves nothing a settlement carries, and GitHub Actions'
// check suite recorded once the head had settled, which moves the record's snapshot alone. The
// control is a failing run recorded after that, which changes the content and is published, as
// one that supersedes the first. The loop runs at cmd/listener's debounce and tick on a fake clock
// the test moves through each pass the loop arms (RunSummaryLoopTo).
func TestAnIdenticalSettlementIsNotPublishedTwice(t *testing.T) {
	for _, row := range []struct {
		name string
		// rearm makes the change that re-arms the settled head h.
		rearm     func(store *Store, h head) error
		movesHash bool
	}{
		{
			name: "a later observation of the same run",
			rearm: func(store *Store, h head) error {
				return recordCheck(store, h.owner, h.repo, h.number, h.sha, "build", "820", "https://example.test/820", "completed", "success", "2026-09-07T03:00:30Z")
			},
		},
		{
			name: "a check suite recorded after the settlement",
			rearm: func(store *Store, h head) error {
				return recordSuite(store, h.owner, h.repo, h.number, h.sha, "900", "completed", "success", contracts.GithubActionsAppID, "2026-09-07T03:00:30Z")
			},
			movesHash: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := clocktest.New(loopStart)
			passes := &SummaryPasses{}
			store := openStore(t, conn, WithClock(fake), WithSummaryObserver(passes))
			pub, logs := &recPub{}, &logtest.Buffer{}
			h := head{owner: "example-org", repo: "example-repo", number: "42", sha: "abcdef1234567890abcdef1234567890abcdef12"}
			if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "build", "820", "https://example.test/820", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
				t.Fatalf("record the build: %v", err)
			}
			waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 1)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.NewWithWriter("test", logs))
			fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))

			// settleAt runs the loop to the pass at the head's debounce after its last event, and to
			// its look at the record after that pass, once the cache holds what the pass wrote.
			settleAt := func(what string) {
				t.Helper()
				dueAt := gridInstant(loopStart, loopTick, getState(t, store, h.owner, h.repo, h.number, h.sha).LastEventAt+loopDebounce.Milliseconds())
				RunSummaryLoopAt(t, fake, passes, dueAt, what)
				cachedAsStored(t, store, h)
				RunSummaryLoopAt(t, fake, passes, dueAt.Add(loopTick), what+": the loop's look at the record after it")
			}
			// change records a change of the head by record and waits for the loop's wake for it.
			change := func(what string, record func() error) {
				t.Helper()
				at := fake.Now()
				if err := record(); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				cachedAsStored(t, store, h)
				fake.AwaitArmedAt(t, "the loop's wake for "+what, at.Add(loopTick))
			}

			settleAt("the first settlement")
			if got := pub.count(); got != 1 {
				t.Fatalf("the head published %d settlements, want 1", got)
			}
			first := getState(t, store, h.owner, h.repo, h.number, h.sha)
			if !first.SettledEmitted || first.EmittedCount != 1 || first.PublishedDigest == "" {
				t.Fatalf("the settled record = %+v, want it settled once with the published settlement's digest", first)
			}

			change(row.name, func() error { return row.rearm(store, h) })
			rearmed := getState(t, store, h.owner, h.repo, h.number, h.sha)
			if rearmed.SettledEmitted || rearmed.Generation <= first.Generation || rearmed.PublishedDigest != first.PublishedDigest {
				t.Fatalf("the change left the record %+v, want it re-armed at a later generation than %d with the digest %s kept", rearmed, first.Generation, first.PublishedDigest)
			}
			if movedHash := rearmed.Hash() != first.Hash(); movedHash != row.movesHash {
				t.Fatalf("the change moved the record's snapshot: %t, want %t", movedHash, row.movesHash)
			}
			settleAt("the repeated settlement")
			if got := pub.count(); got != 1 {
				t.Fatalf("the repeated settlement published: %d settlements, want the first alone", got)
			}
			repeated := getState(t, store, h.owner, h.repo, h.number, h.sha)
			if !repeated.SettledEmitted || repeated.Claim != nil || repeated.EmittedCount != 1 || repeated.Generation != rearmed.Generation || repeated.PublishedDigest != first.PublishedDigest {
				t.Fatalf("the repeated settlement left the record %+v, want it settled at generation %d with no claim, one emission and the digest %s", repeated, rearmed.Generation, first.PublishedDigest)
			}
			lines := logtest.JSONLines(t, logs.Lines(`"msg":"checks settlement repeat not published"`))
			if len(lines) != 1 || lines[0]["sha"] != h.sha || lines[0]["generation"] != float64(rearmed.Generation) {
				t.Fatalf("the repeat logged %d lines %v, want one naming %s at generation %d:\n%s", len(lines), lines, h.sha, rearmed.Generation, logs.String())
			}

			change("a failing lint run", func() error {
				return recordCheck(store, h.owner, h.repo, h.number, h.sha, "lint", "821", "https://example.test/821", "completed", "failure", "2026-09-07T03:01:00Z")
			})
			settleAt("the settlement of the failing lint run")
			if got := pub.count(); got != 2 {
				t.Fatalf("the failing lint run's settlement published: %d settlements, want 2", got)
			}
			var sum Summary
			if err := json.Unmarshal([]byte(pub.last().Payload), &sum); err != nil {
				t.Fatalf("decode the settlement: %v", err)
			}
			if strings.Join(sum.Failed.Checks, ",") != "lint" || sum.SupersededSettlement != "true" {
				t.Fatalf("the second settlement = %+v, want lint failed, superseding the first", sum)
			}
			if last := getState(t, store, h.owner, h.repo, h.number, h.sha); last.EmittedCount != 2 || last.PublishedDigest == first.PublishedDigest {
				t.Fatalf("the published settlement left the record %+v, want two emissions and its own digest", last)
			}
		})
	}
}
