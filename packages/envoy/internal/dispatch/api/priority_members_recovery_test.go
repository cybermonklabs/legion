package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *projectionSQLTrace) count(state string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, code := range r.states {
		if code == state {
			n++
		}
	}
	return n
}

func TestTheBootParentStatusFixRetriesRealProjectionRowRefusals(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{false, true} {
		t.Run(fmt.Sprintf("release_after_second_refusal=%t", release), func(t *testing.T) {
			trace := &projectionSQLTrace{}
			rig := newRuleRigOn(t, testServerOptions{tracer: trace})
			p := rig.file(t, "Done parent", "done", "")
			c := rig.file(t, "Open child the boot must unlink", "todo", p)
			d := rig.file(t, "Target under the child, not a step of the fix", "todo", c)
			writer := beginProjectionTx(t, rig.database)
			projectionExec(t, writer, `select 1 from issues where key = $1 for no key update`, d)
			before := projectionIssueState(t, rig.database, c)
			start := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			rig.deps.Clock = fake
			var attempts atomic.Int32
			rig.deps.beforeStatusStep = func(key string) error {
				if key == c {
					attempts.Add(1)
				}
				return nil // The refusal itself comes only from PostgreSQL's target lock.
			}
			leases := storetest.Leases(t, rig.database.Pool)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			type bootAnswer struct {
				rule ParentStatusRule
				err  error
			}
			answered := make(chan bootAnswer, 1)
			var running sync.WaitGroup
			t.Cleanup(func() { cancel(); running.Wait() })
			running.Go(func() {
				rule, err := RunParentStatusFixAtBoot(ctx, rig.deps, leases, true)
				answered <- bootAnswer{rule, err}
			})
			retries := parentStatusFixRetries
			if release {
				retries = 2
			}
			for refusal := 1; refusal <= retries; refusal++ {
				at := start.Add(time.Duration(refusal) * time.Second)
				fake.AwaitArmedAt(t, "boot's Retry-After after a real target-row refusal", at)
				if got := attempts.Load(); got != int32(refusal) {
					t.Fatalf("before retry %d the step ran %d times", refusal, got)
				}
				if got := trace.count("40001"); got != refusal {
					t.Fatalf("before retry %d PostgreSQL refused %d times, want %d", refusal, got, refusal)
				}
				requireProjectionState(t, rig.database, c, before)
				if recorded, err := parentStatusFixRecorded(t.Context(), rig.database.Pool); err != nil || recorded {
					t.Fatalf("before retry %d completion recorded=%t, error=%v", refusal, recorded, err)
				}
				if release && refusal == 2 {
					if err := writer.Commit(t.Context()); err != nil {
						t.Fatalf("release target after the second refusal: %v", err)
					}
				}
				fake.Set(at)
			}
			answer := testwait.Receive(t, "the boot fix to finish its real target-row retries", answered)
			if got := attempts.Load(); got != int32(retries+1) {
				t.Fatalf("step attempts=%d, want %d", got, retries+1)
			}
			recorded, err := parentStatusFixRecorded(t.Context(), rig.database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if release {
				if answer.err != nil || !answer.rule.On() || !recorded {
					t.Fatalf("released target: rule on=%t, error=%v, recorded=%t", answer.rule.On(), answer.err, recorded)
				}
				rig.requireIssue(t, c, "todo", "")
				rig.requireIssue(t, d, "todo", c)
				var unlinked, moved int
				if err := rig.database.Pool.QueryRow(t.Context(), `select unlinked, moved from parent_status_fix`).Scan(&unlinked, &moved); err != nil || unlinked != 1 || moved != 0 {
					t.Fatalf("completion unlinked=%d moved=%d error=%v; want 1, 0", unlinked, moved, err)
				}
			} else {
				var refusal *apiError
				var cause *pgconn.PgError
				if answer.rule.On() || recorded || !errors.As(answer.err, &refusal) || refusal.code != apicode.WriteConflict ||
					!errors.As(answer.err, &cause) || cause.Code != "40001" {
					t.Fatalf("held target: rule on=%t, error=%v, recorded=%t; want WRITE_CONFLICT with its 40001 and no record", answer.rule.On(), answer.err, recorded)
				}
				requireProjectionState(t, rig.database, c, before)
				if err := writer.Commit(t.Context()); err != nil {
					t.Fatalf("commit the writer held across every retry: %v", err)
				}
			}
			trace.requireDeadlock(t, false)
		})
	}
}

// Keep the actual lock refusal but remove its recognized SQLSTATE. The API must
// answer this uncoded recompute failure 500, not turn every database error into
// WRITE_CONFLICT merely because the close settled a document first.
func uncodeProjectionRefusal(t *testing.T, rig *dependencyRaceRig) {
	t.Helper()
	var definition string
	if err := rig.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('priority_members_recompute(text[],text,boolean)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if strings.Count(definition, "errcode = 'serialization_failure'") != 1 {
		t.Fatal("projection refusal's SQLSTATE is not unique")
	}
	execDependencySQL(t, rig, strings.Replace(definition, "errcode = 'serialization_failure'", "errcode = 'raise_exception'", 1))
}

func raceProjectionCloseAfterSettlement(t *testing.T, keyed, uncoded bool) {
	t.Helper()
	trace := &projectionSQLTrace{}
	// Timers never settle the browser's edit; only the closing PATCH does.
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		documentClock: clocktest.Held(), browserPeers: true, tracer: trace,
	})
	rig := &dependencyRaceRig{handler: handler, database: database}
	documents := deps.Docs.(*docs.Service)
	x := createInteractionIssue(t, handler, "CLOSE", "An issue closed and reparented", "Context\n")
	q := seedDependencyIssue(t, rig, "CLOSE", "New parent", "", nil)
	d := seedDependencyIssue(t, rig, "CLOSE", "Target under X", x.Key, nil)
	settleIssue(t, documents, x.Key)
	awaitSettled(t, database, x.PrimaryArtifactID)
	versions := len(documentVersions(t, handler, x.PrimaryArtifactID))
	peer := connectBrowserPeer(t, documents, x.PrimaryArtifactID)
	t.Cleanup(peer.close)
	stored := storedUpdateCount(t, database, x.PrimaryArtifactID)
	const edited = "Context edited before the close refuses"
	peer.edit(t, func(tree *pmdoc.Node) error { return replaceFirstParagraph("Context", edited)(tree) })
	peer.barrier(t)
	awaitStoredUpdates(t, database, x.PrimaryArtifactID, stored+1)
	awaitOwedSettlement(t, database, x.PrimaryArtifactID)
	writer := beginProjectionTx(t, database)
	projectionExec(t, writer, `select 1 from issues where key = $1 for no key update`, d)
	if uncoded {
		uncodeProjectionRefusal(t, rig)
	}
	beforeQ := projectionIssueState(t, database, q)
	var settledState string
	wrapper := &afterCloseSettlementDocs{API: served.deps.Docs, after: func() {
		settledState = projectionIssueState(t, database, x.Key)
	}}
	served.deps.Docs = wrapper
	body := map[string]any{"status": "done", "parent": q, "title": "The closing PATCH must roll back"}
	const key = "close-settlement-projection-conflict"
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+x.Key, body, "alice")
	if keyed {
		request.Header.Set("Idempotency-Key", key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if uncoded {
		if response.Code != http.StatusInternalServerError || trace.count("P0001") != 1 {
			t.Fatalf("uncoded recompute answered %d %s; PostgreSQL P0001 count=%d", response.Code, response.Body, trace.count("P0001"))
		}
	} else {
		requireProjectionConflict(t, response)
		if refusals := trace.count("40001"); refusals != 1 {
			t.Fatalf("closing PATCH made %d target-lock attempts after durable settlement; want one", refusals)
		}
	}
	if settledState == "" {
		t.Fatal("the closing PATCH did not run its real document settlement")
	}
	requireProjectionState(t, database, x.Key, settledState)
	requireProjectionState(t, database, q, beforeQ)
	if got := len(documentVersions(t, handler, x.PrimaryArtifactID)); got != versions+1 {
		t.Fatalf("after refusal document has %d versions, want %d: the owed settlement must commit", got, versions+1)
	}
	if _, version := documentTexts(t, handler, x.PrimaryArtifactID); !strings.Contains(version, edited) || documentOwesSettlement(t, database, x.PrimaryArtifactID) {
		t.Fatalf("settlement was not kept after refused close: version=%q", version)
	}
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatalf("commit target writer after the close's response: %v", err)
	}
	if keyed && !uncoded {
		repeat := keyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+x.Key, body, "alice", key)
		if got := dependencyAnswerOf(t, repeat); got != (dependencyAnswer{http.StatusConflict, "KEY_COMMITTED"}) {
			t.Fatalf("keyed repeat after durable settlement: %d %s; want 409 KEY_COMMITTED", repeat.Code, repeat.Body)
		}
		requireProjectionState(t, database, x.Key, settledState)
	} else if !uncoded {
		resent := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+x.Key, body, "alice")
		if resent.Code != http.StatusOK {
			t.Fatalf("unkeyed resend after writer commits: %d %s", resent.Code, resent.Body)
		}
		var status, parent, title string
		if err := database.Pool.QueryRow(t.Context(), `select status, parent_key, title from issues where key = $1`, x.Key).Scan(&status, &parent, &title); err != nil || status != "done" || parent != q || title != body["title"] {
			t.Fatalf("resend left status=%q parent=%q title=%q error=%v", status, parent, title, err)
		}
	}
	requirePriorityMembersCensus(t, rig)
	requireIssueResolvedCensus(t, rig, "")
	trace.requireDeadlock(t, false)
}

func TestACloseWithOwedSettlementAndAProjectionConflictKeepsOnlyTheSettlement(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("keyed=%t", keyed), func(t *testing.T) { raceProjectionCloseAfterSettlement(t, keyed, false) })
	}
}

func TestAnUncodedRecomputeFailureAfterCloseSettlementAnswersInternalError(t *testing.T) {
	t.Parallel()
	raceProjectionCloseAfterSettlement(t, false, true)
}

func TestAStatusChangesSecondUnlinkWithARealTargetWriterKeepsItsRecoveryPoint(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("keyed=%t", keyed), func(t *testing.T) {
			trace := &projectionSQLTrace{}
			rig := newRepeatRigOn(t, testServerOptions{tracer: trace})
			named := rig.file(t, "Parent closed after its children unlink", "in_progress", "")
			first := rig.file(t, "First child unlinks", "todo", named)
			c := rig.file(t, "Second child C", "todo", named)
			d := rig.file(t, "Target under C", "todo", c)
			seq := rig.seqs(t, named, first, c)
			before := projectionIssueState(t, rig.database, c)
			writer := beginProjectionTx(t, rig.database)
			projectionExec(t, writer, `select 1 from issues where key = $1 for no key update`, d)
			const key = "status-projection-conflict-recovery"
			write := statusChangeOf(named, map[string]any{"status": "done", "unlink_children": true, "expected_sequence": seq[named]})
			var response *httptest.ResponseRecorder
			if keyed {
				response = rig.keyedStatusChange(t, write, key)
			} else {
				response = rig.send(t, write)
			}
			firstChange := wantChange{first, "todo", "", seq[first], seq[first] + 2}
			requireProjectionConflict(t, response)
			requireStatusChange(t, write.String()+" refused by real target row", response, http.StatusServiceUnavailable,
				wantRefusal("WRITE_CONFLICT", "a target issue is being updated by another write; nothing was applied", firstChange))
			rig.requireIssue(t, first, "todo", "")
			rig.requireIssue(t, c, "todo", named)
			rig.requireIssue(t, named, "in_progress", "")
			requireProjectionState(t, rig.database, c, before)
			if keyed {
				held := rig.keyRow(t, key)
				if held.status != nil || !held.released || held.point == nil || held.point.Finished || !slices.Equal(held.pointKeys(), []string{first}) {
					t.Fatalf("refused second unlink kept %+v; want only step 1, not finished, released", held)
				}
			}
			if err := writer.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if keyed {
				repeat := rig.keyedStatusChange(t, write, key)
				closed := wantChange{named, "done", "", seq[named] + 2, seq[named] + 3}
				requireStatusChange(t, "repeat resumes at second unlink", repeat, http.StatusOK,
					wantAnswer(closed, firstChange, wantChange{c, "todo", "", seq[c], seq[c] + 2}, closed))
				if held := rig.keyRow(t, key); held.attempt != 2 || held.point == nil || !held.point.Finished || !slices.Equal(held.pointKeys(), []string{first, c, named}) {
					t.Fatalf("repeat key holds %+v; want all steps once, finished on attempt 2", held)
				}
				rig.requireIssue(t, c, "todo", "")
				requireEachClosedOnce(t, rig.database, named)
				requireComments(t, rig.database, []string{first, c, named}, unlinkComment(first, named), unlinkComment(c, named),
					namedComment(named, "alice", "`unlink_children`", removedLine(first, named), removedLine(c, named)))
			}
			requirePriorityMembersCensus(t, &dependencyRaceRig{handler: rig.handler, database: rig.database})
			trace.requireDeadlock(t, false)
		})
	}
}
