package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// observedPull is the existing REST fixture at another head, with the lifecycle and merge
// metadata the authoritative readers must carry through their real decoding and apply paths.
func observedPull(t *testing.T, answer pullAnswer, head string, updated time.Time, merged bool) pullAnswer {
	t.Helper()
	var pull map[string]any
	if err := json.Unmarshal([]byte(answer.body), &pull); err != nil {
		t.Fatal(err)
	}
	pull["head"] = map[string]any{"ref": "legion/CAPTURE-1", "sha": head}
	pull["base"] = map[string]any{"ref": "main", "sha": answeredBase, "repo": map[string]string{"full_name": "acme/widgets"}}
	pull["body"], pull["updated_at"] = "Dispatch: CAPTURE-1", updated
	if merged {
		pull["state"], pull["merged"] = "closed", true
		pull["merge_commit_sha"], pull["merged_at"] = "merged-code", updated
	}
	body, err := json.Marshal(pull)
	if err != nil {
		t.Fatal(err)
	}
	answer.body = string(body)
	return answer
}

func readObservationLadder(t *testing.T, w *workflowRuntime) {
	t.Helper()
	if follow := w.climbMergeState(context.Background(), ownWork("CAPTURE-1")); follow != nil {
		t.Fatalf("the computed answer still needs a follow: %+v", follow)
	}
}

func readObservationBatch(w *workflowRuntime) {
	w.queueBaseMergeStates("acme/widgets", "main", []workflow.BaseRead{{PullRequestKey: workflow.PullRequestKey{Repo: "acme/widgets", Number: 86}}})
	w.readBase(context.Background(), baseReadKey(ghrepo.MustParse("acme/widgets"), "main"))
}

// readObservationReader drives the real reader without failing a test from its goroutine.
// Its caller checks the returned error, including a read that still owes a climb or follow.
func readObservationReader(ctx context.Context, rig *readRig, reader string) error {
	switch reader {
	case "per-issue":
		pending, err := rig.w.readIssuePullRequest(ctx, "CAPTURE-1", "")
		if err != nil {
			return err
		}
		if pending {
			return fmt.Errorf("the per-issue answer still needs a climb")
		}
	case "ladder":
		if follow := rig.w.climbMergeState(ctx, ownWork("CAPTURE-1")); follow != nil {
			return fmt.Errorf("the computed answer still needs a follow: %+v", follow)
		}
	case "batch":
		readObservationBatch(rig.w)
	case "conflict":
		var due time.Time
		if err := rig.pool.QueryRow(ctx, "select next_at from outbox where issue = 'CAPTURE-1' and kind = 'conflict_confirm'").Scan(&due); err != nil {
			return fmt.Errorf("read the second read's due time: %w", err)
		}
		rig.runner.now = func() time.Time { return due }
		rows, err := rig.runner.listDue(ctx, "CAPTURE-1", []record.OutboxKind{record.OutboxKindConflictConfirm}, due)
		if err != nil {
			return fmt.Errorf("list the due second reads: %w", err)
		}
		if len(rows) != 1 {
			return fmt.Errorf("found %d due second reads, want one", len(rows))
		}
		return rig.runner.runRow(ctx, rows[0])
	default:
		return fmt.Errorf("unknown observation reader %q", reader)
	}
	return nil
}

func TestTheMergeStateLadderFollowsANewerHead(t *testing.T) {
	t.Parallel()
	updated := captureHeadUpdated.Add(time.Minute)
	answer := observedPull(t, cleanPull, "pushed", updated, false)
	rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return answer })
	readObservationLadder(t, rig.w)
	_, pr := capturePhase(t, rig.pool)
	if pr.HeadSHA != "pushed" || !pr.HeadUpdatedAt.Equal(updated) || pr.MergeState != record.MergeStateClean || pr.StateReadAt.IsZero() {
		t.Fatalf("the ladder left %+v, want the new head and its merge state", pr)
	}
	if got := headReads(t, rig.pool, "head-read"); got != 1 {
		t.Fatalf("the ladder applied %d synchronizes, want one", got)
	}
}

func TestTheBaseBatchFollowsANewerHead(t *testing.T) {
	t.Parallel()
	updated := captureHeadUpdated.Add(time.Minute)
	answer := observedPull(t, cleanPull, "pushed", updated, false)
	rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return answer })
	readObservationBatch(rig.w)
	_, pr := capturePhase(t, rig.pool)
	if pr.HeadSHA != "pushed" || !pr.HeadUpdatedAt.Equal(updated) || pr.Base != "main" || pr.MergeState != record.MergeStateClean || pr.StateReadAt.IsZero() {
		t.Fatalf("the batch left %+v, want the new head, clock, base and merge state", pr)
	}
}

func TestAConflictConfirmAtANewHeadStartsAFirstRead(t *testing.T) {
	t.Parallel()
	answer := observedPull(t, conflictingPull, "pushed", captureHeadUpdated.Add(time.Minute), false)
	rig := newReadRig(t, captureInImplementing, func(int32) pullAnswer { return answer })
	first := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Microsecond)
	rig.firstRead(t, first)
	if ran := runSecondReads(t, rig.runner, first.Add(time.Minute)); ran != 1 {
		t.Fatalf("ran %d confirms, want the old head's one confirm", ran)
	}
	_, pr := capturePhase(t, rig.pool)
	if pr.HeadSHA != "pushed" || pr.ConflictRead == nil || pr.ConflictRead.Head != "pushed" || pr.ConflictingHead != "" || pr.MergeForward != nil {
		t.Fatalf("the confirm left %+v, want a first conflict read at pushed and no confirmed conflict or merge forward", pr)
	}
	if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", record.OutboxKindConflictConfirm); got != 1 {
		t.Fatalf("%d confirms remain, want the new head's own confirm", got)
	}
}

func TestAMergeStateReadOfAnOlderHeadMovesNothing(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"ladder", "per-issue", "batch", "conflict"} {
		t.Run(reader, func(t *testing.T) {
			answer := observedPull(t, conflictingPull, "B", captureHeadUpdated.Add(time.Second), false)
			answered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			rig := newReadRig(t, captureInTesting, func(int32) pullAnswer {
				close(answered)
				<-release
				return answer
			})
			t.Cleanup(letGo)
			if reader == "conflict" {
				rig.firstRead(t, time.Now().UTC().Add(-3*time.Minute).Truncate(time.Microsecond))
			}
			done := make(chan error, 1)
			go func() {
				done <- readObservationReader(context.Background(), rig, reader)
			}()
			testwait.Receive(t, "GitHub's answer before the webhook moves the record", answered)
			applyFact(t, rig.pool, "github", "webhook-newer-than-answer", intake.PullRequestSynchronized{
				Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "C",
				UpdatedAt: captureHeadUpdated.Add(2 * time.Second)}, rig.w.handlers...)
			_, before := capturePhase(t, rig.pool)
			letGo()
			if err := testwait.Receive(t, "the older answer being applied after the webhook", done); err != nil {
				t.Fatal(err)
			}
			_, after := capturePhase(t, rig.pool)
			if after.HeadSHA != "C" || !reflect.DeepEqual(before, after) {
				t.Fatalf("an older answer changed the record:\nbefore %+v\nafter %+v", before, after)
			}
		})
	}
}

func TestAReadDoesNotUndoAHeadRecordedWhileItRan(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"ladder", "per-issue"} {
		for _, aba := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ABA=%t", reader, aba), func(t *testing.T) {
				pool := isolatedOutboxPool(t)
				captureInTesting(t, pool)
				updated := captureHeadUpdated.Add(time.Second)
				answer := observedPull(t, conflictingPull, "B", updated, false)
				lookedUp, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				letGo := func() { once.Do(func() { close(release) }) }
				api := githubtest.Server(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/repos/acme/widgets/pulls/86":
						w.Write([]byte(answer.body))
					case "/repos/acme/widgets/activity":
						close(lookedUp)
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
						w.Write([]byte(`[]`))
					case "/repos/acme/widgets/pulls/86/reviews", "/repos/acme/widgets/rules/branches/main":
						w.Write([]byte(`[]`))
					case "/repos/acme/widgets/branches/main":
						w.Write([]byte(`{"name":"main","protected":false}`))
					default:
						githubtest.Unexpected(t, w, r)
					}
				}})
				t.Cleanup(letGo)
				w := readRuntime(pool, api, quietLogger())
				done := make(chan error, 1)
				go func() {
					if reader == "per-issue" {
						_, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", "")
						done <- err
					} else {
						_, _, _, err := w.readMergeState(context.Background(), ownWork("CAPTURE-1"))
						done <- err
					}
				}()
				// Activity is requested only after followHead's fresh lookup, not merely after
				// the reader's initial lookup or its pull-request GET.
				testwait.Receive(t, "followHead's activity request after its own record lookup", lookedUp)
				applyFact(t, pool, "github", "webhook-C", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86,
					Branch: "legion/CAPTURE-1", HeadSHA: "C", UpdatedAt: updated}, w.handlers...)
				want := "C"
				if aba {
					want = "code"
					applyFact(t, pool, "github", "webhook-A-again", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86,
						Branch: "legion/CAPTURE-1", HeadSHA: want, UpdatedAt: updated}, w.handlers...)
				}
				_, before := capturePhase(t, pool)
				letGo()
				if err := testwait.Receive(t, "the read's fenced synchronize and mergeability apply", done); err != nil {
					t.Fatal(err)
				}
				_, after := capturePhase(t, pool)
				if after.HeadSHA != want || !after.HeadUpdatedAt.Equal(updated) || !reflect.DeepEqual(before, after) {
					t.Fatalf("the read undid a webhook after its lookup:\nbefore %+v\nafter %+v", before, after)
				}
			})
		}
	}
}

func TestAmbiguousSynchronizeReadsTheHeadOnceAfterTheDelay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		supersede bool
		replace   bool
		retry     bool
		stale     bool
	}{
		{name: "uses an unconditional read"},
		{name: "newer synchronize wins", supersede: true},
		{name: "newer ambiguous synchronize replaces the pending read", replace: true},
		{name: "a failed read starts the ordinary ladder", retry: true},
		{name: "an older GitHub answer cannot move the head", stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			if tc.supersede || tc.replace || tc.stale {
				seedCapture(t, pool, phase.Done, "done")
			} else {
				captureInTesting(t, pool)
			}
			clock := clocktest.New(captureHeadUpdated.Add(time.Hour))
			due := clock.Now().Add(30 * time.Second)
			cached := observedPull(t, cleanPull, "code", captureHeadUpdated, false)
			updated := captureHeadUpdated
			if tc.stale {
				updated = updated.Add(-time.Second)
			} else if tc.replace {
				updated = updated.Add(time.Second)
			}
			fresh := observedPull(t, cleanPull, "read-head", updated, false)
			headers := make(chan string, 8)
			api := githubtest.Server(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/pulls/86":
					condition := r.Header.Get("If-None-Match")
					select {
					case headers <- condition:
					default:
						t.Error("too many pull request reads")
					}
					body, etag := cached.body, `"kept"`
					if !clock.Now().Before(due) {
						if tc.retry && condition == "" {
							http.Error(w, "read failed", http.StatusBadGateway)
							return
						}
						body, etag = fresh.body, `"fresh"`
					}
					w.Header().Set("ETag", etag)
					if condition == etag {
						w.WriteHeader(http.StatusNotModified)
					} else {
						w.Write([]byte(body))
					}
				case "/repos/acme/widgets/activity":
					if !tc.retry {
						githubtest.Unexpected(t, w, r)
						return
					}
					w.Write([]byte(`[]`))
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			w := readRuntime(pool, api, quietLogger())
			w.mergeStateClock = clock
			_, pr := capturePhase(t, pool)
			for _, want := range []string{"", `"kept"`} {
				if _, got, err := w.readPullRequest(t.Context(), *pr); err != nil || got.Head.SHA != "code" {
					t.Fatalf("prime the cache: head = %s, error = %v", got.Head.SHA, err)
				}
				if got := <-headers; got != want {
					t.Fatalf("cache control request used If-None-Match %q, want %q", got, want)
				}
			}
			go w.readMergeStates(t.Context())
			synchronize := func(id, before, after string, updated time.Time) {
				t.Helper()
				applyFact(t, pool, "github", id, intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86,
					Branch: "legion/CAPTURE-1", Before: before, HeadSHA: after, UpdatedAt: updated}, w.handlers...)
			}
			synchronize("ambiguous", "unseen", "webhook-head", captureHeadUpdated)
			if _, pr := capturePhase(t, pool); pr.HeadSHA != "code" {
				t.Fatalf("head before the delayed read = %s, want code", pr.HeadSHA)
			}
			waitForLadderTimer(t, clock, "the delayed head read", due)
			clock.Advance(29 * time.Second)
			if got := len(headers); got != 0 {
				t.Fatalf("%d GitHub reads before the delay ended, want none", got)
			}
			if tc.replace {
				secondDue := clock.Now().Add(30 * time.Second)
				synchronize("newer-ambiguous", "unseen", "newer-head", updated)
				if _, pr := capturePhase(t, pool); pr.HeadSHA != "newer-head" {
					t.Fatalf("head after the newer synchronize = %s, want newer-head", pr.HeadSHA)
				}
				waitForLadderTimer(t, clock, "the replacement delayed head read", secondDue)
				clock.Set(due)
				if got := len(headers); got != 0 {
					t.Fatalf("%d GitHub reads at the first deadline, want none", got)
				}
				clock.Set(secondDue.Add(-time.Second))
				if got := len(headers); got != 0 {
					t.Fatalf("%d GitHub reads before the second deadline, want none", got)
				}
				clock.Set(secondDue)
				if got := len(headers); got != 1 {
					t.Fatalf("%d GitHub reads at the second deadline, want one", got)
				}
				if got := <-headers; got != "" {
					t.Fatalf("the replacement read used If-None-Match %q, want no condition", got)
				}
				if _, pr := capturePhase(t, pool); pr.HeadSHA != "read-head" {
					t.Fatalf("head after the replacement read = %s, want read-head", pr.HeadSHA)
				}
				return
			}
			if tc.supersede {
				synchronize("newer", "code", "newer-head", captureHeadUpdated.Add(time.Second))
			}
			clock.Advance(time.Second)
			if tc.supersede {
				if got := len(headers); got != 0 {
					t.Fatalf("%d GitHub reads for the superseded synchronize, want none", got)
				}
				if _, pr := capturePhase(t, pool); pr.HeadSHA != "newer-head" {
					t.Fatalf("head after supersession = %s, want newer-head", pr.HeadSHA)
				}
				return
			}
			if got := testwait.Receive(t, "the delayed pull request GET", headers); got != "" {
				t.Fatalf("the delayed read used If-None-Match %q, want no condition", got)
			}
			if tc.stale {
				if _, pr := capturePhase(t, pool); pr.HeadSHA != "code" {
					t.Fatalf("head after stale GitHub answer = %s, want code", pr.HeadSHA)
				}
				return
			}
			what := "ordinary merge-state GET after recovered head"
			if tc.retry {
				what = "ordinary retry GET after delayed read failed"
			}
			if got := testwait.ReceiveWithin(t, 10*time.Second, what, "the ordinary ladder must read the new head", headers); got != `"kept"` {
				t.Fatalf("%s used If-None-Match %q, want the saved ETag", what, got)
			}
			testwait.Until(t, "GitHub's merge state recorded on the recovered head", func() (record.PullRequest, bool) {
				_, pr := capturePhase(t, pool)
				return *pr, pr.HeadSHA == "read-head" && pr.MergeState == record.MergeStateClean
			})
			clock.Advance(time.Minute)
			for len(headers) != 0 {
				got := <-headers
				if got == "" || !tc.retry {
					t.Fatalf("additional GET with If-None-Match %q after the ordinary merge-state read", got)
				}
			}
		})
	}
}

func seedObservationMerge(t *testing.T, pool *store.Pool) {
	t.Helper()
	seedCapture(t, pool, phase.Merging, "retro", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleMerger,
		Claim: "merge-claim", HandoffCommit: "code", Summary: "READY #86 at code"})
}

func TestTheMergeQueueReadAppliesNoSynchronize(t *testing.T) {
	t.Parallel()
	answer := observedPull(t, cleanPull, "pushed", captureHeadUpdated.Add(time.Minute), false)
	rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
	if err := rig.runner.mergeQueueRead(context.Background(), record.OutboxRow{ID: 123, Issue: "CAPTURE-1"},
		record.MergeQueueRead{Repo: "acme/widgets", Number: 86, Head: "code"}); err != nil {
		t.Fatal(err)
	}
	_, pr := capturePhase(t, rig.pool)
	if pr.HeadSHA != "code" || headReads(t, rig.pool, "head-read") != 0 || headReads(t, rig.pool, "push-read") != 0 {
		t.Fatalf("the merge-queue read followed a head: %+v", pr)
	}
}

func assertObservedMerge(t *testing.T, pool *store.Pool, head string, mergedAt time.Time) {
	t.Helper()
	at, pr := capturePhase(t, pool)
	if pr.State != record.PullRequestMerged || pr.HeadSHA != head || pr.MergeSHA != "merged-code" || pr.Base != "main" || !pr.MergedAt.Equal(mergedAt) {
		t.Fatalf("the read recorded %+v, want GitHub's merge at %s, merged-code, main, %s", pr, head, mergedAt)
	}
	if at == phase.Merging {
		t.Fatal("the merge left the issue in merging")
	}
	issue := readIssue(t, pool, "CAPTURE-1")
	if issue.Merge.Head != head || issue.Merge.SHA != "merged-code" || !issue.Merge.MergedAt.Equal(mergedAt) {
		t.Fatalf("the durable merge snapshot = %+v, want GitHub's head, merge commit and time", issue.Merge)
	}
	if got := outboxRowsOfKind(t, pool, "CAPTURE-1", record.OutboxKindCloseRead); got != 1 {
		t.Fatalf("the merge owes %d close reads, want one durable settlement", got)
	}
}

func TestAReadThatFindsAMergeRecordsIt(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"per-issue", "ladder", "batch", "conflict"} {
		t.Run(reader, func(t *testing.T) {
			mergedAt := captureHeadUpdated.Add(time.Minute)
			answer := observedPull(t, cleanPull, "merged-head", mergedAt, true)
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
			if reader == "conflict" {
				rig.firstRead(t, time.Now().UTC().Add(-3*time.Minute).Truncate(time.Microsecond))
			}
			facts := &outboxFactHandler{}
			rig.w.handlers = append(rig.w.handlers, facts)
			rig.runner.handlers = rig.w.handlers
			if err := readObservationReader(context.Background(), rig, reader); err != nil {
				t.Fatal(err)
			}
			assertObservedMerge(t, rig.pool, "merged-head", mergedAt)
			if applied := facts.facts(); len(applied) != 1 {
				t.Fatalf("the merged answer applied %+v, want only its merge, no synchronize or mergeability", applied)
			} else if _, ok := applied[0].(intake.PullRequestMerged); !ok {
				t.Fatalf("the answer applied %T, want a merge", applied[0])
			}
			if headReads(t, rig.pool, "head-read") != 0 {
				t.Fatal("a merged answer applied a synchronize before its merge")
			}
			requests := rig.requests.counts()
			if requests["/repos/acme/widgets/pulls/86/reviews"] != 0 || requests["/repos/acme/widgets/activity"] != 0 ||
				requests["/repos/acme/widgets/rules/branches/main"] != 0 {
				t.Fatalf("the merged answer made follow-up reads: %v", requests)
			}
			if reader == "conflict" {
				lines := rig.lines(t, secondReadLine)
				if len(lines) != 1 || lines[0]["readHead"] != "merged-head" || lines[0]["mergeCommit"] != "merged-code" ||
					lines[0]["attempt"] != float64(1) || lines[0]["issue"] != "CAPTURE-1" {
					t.Fatalf("the merged confirm logged %v, want its one contextual attempt diagnostic", lines)
				}
			}
		})
	}
}

func TestAWholeMergeAnswerRecordsTheMergeAndStopsTheReader(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"per-issue", "ladder", "conflict"} {
		for _, head := range []string{"code", "unrecorded-merged-head"} {
			for _, verdict := range []struct {
				name   string
				answer pullAnswer
			}{
				{name: "unknown", answer: unknownPull},
				{name: "conflicting", answer: conflictingPull},
			} {
				t.Run(reader+"/"+head+"/"+verdict.name, func(t *testing.T) {
					mergedAt := captureHeadUpdated.Add(time.Minute)
					rest := pullAnswer{body: `{"number":86,"state":"open","base":{"ref":"rest-base","sha":"rest-tip"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`}
					merged := observedPull(t, verdict.answer, head, mergedAt, true)
					rig := newReadRig(t, seedObservationMerge, func(read int32) pullAnswer {
						if read == 1 {
							return rest
						}
						return merged
					})
					if reader == "conflict" {
						rig.firstRead(t, time.Now().UTC().Add(-3*time.Minute).Truncate(time.Microsecond))
					}
					if err := readObservationReader(context.Background(), rig, reader); err != nil {
						t.Fatal(err)
					}
					assertObservedMerge(t, rig.pool, head, mergedAt)
					if got := headReads(t, rig.pool, "head-read"); got != 0 {
						t.Fatalf("the merged whole answer applied %d synchronizes, want none", got)
					}
					requests := rig.requests.counts()
					if requests["/repos/acme/widgets/pulls/86"] != 1 || requests["/graphql"] != 1 || rig.reads.Load() != 2 {
						t.Fatalf("the reader made %v (%d pull-request answers), want one REST read and one whole GraphQL answer", requests, rig.reads.Load())
					}
					for path, count := range requests {
						if path != "/repos/acme/widgets/pulls/86" && path != "/graphql" && count != 0 {
							t.Fatalf("the merged whole answer made a follow-up read: %s (%d); all requests: %v", path, count, requests)
						}
					}
					if running, waiting := ladders(rig.w); running != 0 || waiting != 0 {
						t.Fatalf("the merged whole answer left %d running and %d pending climbs or follows, want none", running, waiting)
					}
					if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", record.OutboxKindConflictConfirm); got != 0 {
						t.Fatalf("the merged whole answer left %d conflict confirms, want none", got)
					}
					if reader == "conflict" {
						lines := rig.lines(t, secondReadLine)
						if len(lines) != 1 || lines[0]["readHead"] != head || lines[0]["base"] != "main" ||
							lines[0]["mergeCommit"] != "merged-code" || lines[0]["attempt"] != float64(1) {
							t.Fatalf("the whole merged answer logged %v, want one diagnostic of its actual merge", lines)
						}
					}
				})
			}
		}
	}
}

func TestAConflictConfirmMergeApplyFailureIsContextualAndRetried(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mergedAt := captureHeadUpdated.Add(time.Minute)
	answer := observedPull(t, unknownPull, "unrecorded-merged-head", mergedAt, true)
	rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
	first := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Microsecond)
	rig.firstRead(t, first)
	failed := errors.New("the merge fact was not stored")
	facts := &outboxFactHandler{err: failed}
	rig.runner.handlers = append(rig.runner.handlers, facts)
	row := record.OutboxRow{ID: 123, Issue: "CAPTURE-1", Attempts: 1}
	payload := record.ConflictConfirm{Repo: "acme/widgets", Number: 86, Head: "code", FirstReadAt: first}
	err := rig.runner.conflictConfirm(ctx, row, payload)
	if !errors.Is(err, failed) || !strings.Contains(err.Error(), "CAPTURE-1") || !strings.Contains(err.Error(), "#86") {
		t.Fatalf("the failed merge returned %v, want the original error with the issue and read context", err)
	}
	at, pr := capturePhase(t, rig.pool)
	if at != phase.Merging || pr.State != record.PullRequestOpen || pr.HeadSHA != "code" {
		t.Fatalf("the failed merge changed the record: %s, %+v", at, pr)
	}
	if lines := rig.lines(t, secondReadLine); len(lines) != 1 || lines[0]["row"] != float64(123) ||
		lines[0]["attempt"] != float64(2) || lines[0]["readHead"] != "unrecorded-merged-head" || lines[0]["mergeCommit"] != "merged-code" {
		t.Fatalf("the failed merged confirm logged %v, want its one contextual attempt diagnostic", lines)
	}
	facts.err = nil
	if err := rig.runner.conflictConfirm(ctx, row, payload); err != nil {
		t.Fatal(err)
	}
	assertObservedMerge(t, rig.pool, "unrecorded-merged-head", mergedAt)
	if lines := rig.lines(t, secondReadLine); len(lines) != 2 {
		t.Fatalf("the failed attempt and its retry logged %v, want one diagnostic per read", lines)
	}
}

func TestALostMergeEventIsRecordedFromTheNextRead(t *testing.T) {
	t.Parallel()
	mergedAt := captureHeadUpdated.Add(time.Minute)
	answer := observedPull(t, cleanPull, "code", mergedAt, true)
	rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
	if at, pr := capturePhase(t, rig.pool); at != phase.Merging || pr.State != record.PullRequestOpen {
		t.Fatalf("before the read: %s, %+v", at, pr)
	}
	readCapture(t, rig.w)
	assertObservedMerge(t, rig.pool, "code", mergedAt)
}

func TestADuplicatedMergeEventRecordsOneMerge(t *testing.T) {
	t.Parallel()
	for _, webhookFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("webhook-first=%t", webhookFirst), func(t *testing.T) {
			mergedAt := captureHeadUpdated.Add(time.Minute)
			answer := observedPull(t, cleanPull, "code", mergedAt, true)
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
			webhook := func(id string) {
				applyFact(t, rig.pool, "github", id, intake.PullRequestMerged{Repo: "acme/widgets", Number: 86,
					HeadSHA: "code", MergeSHA: "merged-code", Base: "main", MergedAt: mergedAt}, rig.w.handlers...)
			}
			// Keep the originally read open row: a webhook may commit while the GET is in flight.
			_, open := capturePhase(t, rig.pool)
			if webhookFirst {
				webhook("merge-webhook")
			} else {
				readCapture(t, rig.w)
			}
			_, before := capturePhase(t, rig.pool)
			var closeID int64
			if err := rig.pool.QueryRow(context.Background(), "select id from outbox where issue = 'CAPTURE-1' and kind = 'close_read'").Scan(&closeID); err != nil {
				t.Fatal(err)
			}
			if webhookFirst {
				if _, err := rig.w.readRecordedPullRequest(context.Background(), *open); err != nil {
					t.Fatal(err)
				}
			} else {
				webhook("merge-webhook")
			}
			webhook("merge-webhook-redelivery")
			assertObservedMerge(t, rig.pool, "code", mergedAt)
			_, after := capturePhase(t, rig.pool)
			var afterID int64
			if err := rig.pool.QueryRow(context.Background(), "select id from outbox where issue = 'CAPTURE-1' and kind = 'close_read'").Scan(&afterID); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) || closeID != afterID {
				t.Fatalf("the duplicate changed the durable merge or its settlement: %+v -> %+v, close read %d -> %d", before, after, closeID, afterID)
			}
		})
	}
}

func TestAMergeAtAnUnrecordedHeadIsRecordedFromARead(t *testing.T) {
	t.Parallel()
	mergedAt := captureHeadUpdated.Add(time.Minute)
	answer := observedPull(t, cleanPull, "unrecorded-head", mergedAt, true)
	rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
	readCapture(t, rig.w)
	assertObservedMerge(t, rig.pool, "unrecorded-head", mergedAt)
	if headReads(t, rig.pool, "head-read") != 0 {
		t.Fatal("the read synchronized a head before recording GitHub's merge")
	}
}

func TestASettlementOfANewerHeadMovesTheRecord(t *testing.T) {
	t.Parallel()
	answer := observedPull(t, cleanPull, "pushed", captureHeadUpdated.Add(time.Minute), false)
	rig := newReadRig(t, captureInImplementing, func(int32) pullAnswer { return answer })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); rig.w.readMergeStates(ctx) }()
	checks := settledChecksOnCode()
	checks.HeadSHA = "pushed"
	applyFact(t, rig.pool, "github", "checks-on-unrecorded-head", checks, rig.w.handlers...)
	testwait.Eventually(t, "the settlement's ladder recorded GitHub's new head and merge state", func() bool {
		_, pr := capturePhase(t, rig.pool)
		return pr.HeadSHA == "pushed" && pr.MergeState == record.MergeStateClean && !pr.StateReadAt.IsZero()
	})
	cancel()
	testwait.Receive(t, "the settlement's merge-state reader stopping", done)
	_, pr := capturePhase(t, rig.pool)
	if pr.MergeForward != nil {
		t.Fatalf("a merge forward is still owed: %+v", pr.MergeForward)
	}
	if n := headReads(t, rig.pool, "head-read"); n == 0 {
		t.Fatal("the settlement moved no head through a synchronize")
	}
}
