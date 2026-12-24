package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A resolution of an open ask and the close of its issue, released together, serialise on the
// issue's row. Either the resolution commits first, so the ask keeps the resolver's record and the
// close has nothing of it to withdraw, or the close commits first, so the resolution is refused
// 409 ISSUE_CLOSED and the ask reads withdrawn naming the closer. Either way the ask has exactly
// one ask.resolved event, and an ask block's block reads resolved, as its row does.
func TestClosingAnIssueAgainstAConcurrentResolveLeavesOneRecord(t *testing.T) {
	t.Parallel()
	resolver := model.Actor{Kind: "session", ID: sessionActor()["id"].(string)}
	for _, block := range []bool{false, true} {
		name := "a plain ask"
		if block {
			name = "an ask block's ask"
		}
		t.Run(name, func(t *testing.T) {
			f := newCloseAsksFixture(t)
			ask := f.personAsk
			if block {
				ask = f.blockAsk
			}
			closer := closers[0]

			start := make(chan struct{})
			var resolved, closed *httptest.ResponseRecorder
			var requests sync.WaitGroup
			requests.Add(2)
			go func() {
				defer requests.Done()
				<-start
				resolved = resolveAsSession(t, f.handler, ask)
			}()
			go func() {
				defer requests.Done()
				<-start
				closed = closer.send(t, f.handler, f.issue, map[string]any{"status": "done"})
			}()
			awaitRequests(t, &requests, start, "the resolve and the close")

			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			closedBy := latestEventActor(t, f.database, f.issue, "issue.closed")
			recorded := readBlockAsk(t, f.handler, ask)
			switch {
			case resolved.Code == http.StatusOK:
				t.Log("the resolve committed first")
				if recorded.State != "resolved" || recorded.Resolution == nil || recorded.Resolution.Kind != "resolved" ||
					recorded.Resolution.Reason != sessionResolution ||
					recorded.Resolution.Actor.Kind != resolver.Kind || recorded.Resolution.Actor.ID != resolver.ID {
					t.Fatalf("ask %s after its resolve answered 200 = %s %#v, want the resolver's record", ask, recorded.State, recorded.Resolution)
				}
				if actor := latestAskEventActor(t, f.database, ask, "ask.resolved"); actor.Kind != resolver.Kind || actor.ID != resolver.ID {
					t.Fatalf("ask %s ask.resolved actor = %#v, want the resolver", ask, actor)
				}
			case resolved.Code == http.StatusConflict && strings.Contains(resolved.Body.String(), `"code":"ISSUE_CLOSED"`):
				t.Log("the close committed first")
				requireWithdrawn(t, f.handler, f.issue, ask, closedBy)
				if actor := latestAskEventActor(t, f.database, ask, "ask.resolved"); actor.Kind != closedBy.Kind || actor.ID != closedBy.ID {
					t.Fatalf("ask %s ask.resolved actor = %#v, want the closer", ask, actor)
				}
			default:
				t.Fatalf("resolve: status=%d body=%s, want 200 or 409 ISSUE_CLOSED", resolved.Code, resolved.Body.String())
			}
			if count := askEventCount(t, f.database, ask, "ask.resolved"); count != 1 {
				t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
			}
			if detail := readIssueDetail(t, f.handler, f.issue); len(detail.OpenAsks) != 0 {
				t.Fatalf("open asks after the close = %v, want none", openAskIDs(detail))
			}
			if block {
				requireLiveText(t, f.handler, f.spec, `#close-decision state="resolved"`+"\n")
				requireLiveText(t, f.handler, f.copy, `#close-decision state="resolved" copied_from="`+f.blockAsk+`"`)
			}
		})
	}
}

type afterCloseSettlementDocs struct {
	docs.API
	after func()
	once  sync.Once
}

func (d *afterCloseSettlementDocs) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	err := d.API.SettleIssueDocuments(ctx, issueKey)
	if d.after != nil {
		d.once.Do(d.after)
	}
	return err
}

// A decision resolved after the close's settlement ran and before the close took the issue's row
// is the order a resolve released beside a close commits in when it wins. The resolution marks
// the decision's copy in the issue's other document owed a settlement, which the settle delay of
// an hour keeps from running here, and the close withdraws nothing of an ask already resolved.
// The close's sweep writes the copy from its source's row instead, so it reads resolved, as the
// source does, without waiting for that settlement.
func TestADecisionResolvedJustBeforeTheCloseTakesTheIssueLeavesItsCopyResolved(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	wrapper := &afterCloseSettlementDocs{}
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		wrapper.API = documents
		return wrapper
	})
	issue, decision, copied := decisionWithCopy(t, handler, documents)

	wrapper.after = func() {
		if resolved := resolveAsSession(t, handler, decision); resolved.Code != http.StatusOK {
			t.Errorf("resolve between the close's settlement and its transaction: status=%d body=%s", resolved.Code, resolved.Body.String())
		}
	}
	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	requireResolvedDecisionAndCopy(t, handler, database, issue.PrimaryArtifactID, decision, copied)
}

// A decision resolved within the settle delay before a release older than the withdrawal closed
// its issue leaves its copy in the issue's other document owing the settlement that shows the
// resolution, which the settle delay of an hour keeps from running here. The repair's sweep of
// that closed issue writes the copy from its source's row, as the close's own sweep does, so it
// reads resolved without waiting for that settlement. A block holds its ask's state only while
// another build serves, for that build's pages (docs' rollWindowAskAttributes), so the test
// registers a process of each of two builds and reads the copy's live tree.
func TestTheRepairSweepLeavesTheCopyOfAResolvedDecisionResolved(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, f.database)
	issue, decision, copied := decisionWithCopy(t, f.handler, f.documents)
	if resolved := resolveAsSession(t, f.handler, decision); resolved.Code != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	closer := repairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now())
	requireLiveTree(t, f.documents, copied, `#close-decision urgency="med" multiple="false" state="open" copied_from="`+decision+`"`)

	if repair := repairNow(t, f); repair.Withdrawn != 0 || repair.Restored != 0 || repair.Swept != 0 {
		t.Fatalf("repair = %+v, want no ask withdrawn or restored and no unindexed block swept", repair)
	}
	requireResolvedDecisionAndCopy(t, f.handler, f.database, issue.PrimaryArtifactID, decision, copied)
	requireLiveTree(t, f.documents, copied, `#close-decision urgency="med" multiple="false" state="resolved" copied_from="`+decision+`"`)
}

// A decision answered after the close's settlement ran and before the close took the issue's row
// is the order an answer released beside a close commits in when it wins. While another build
// serves, the answer writes the decision's own block and marks its copy in the issue's other
// document owed a settlement, which the settle delay of an hour keeps from running here, and the
// close withdraws nothing of an ask already answered. The close's sweep writes the copy from its
// source's row instead, as settlement keeps any copy in step with its source
// (docs' rollWindowAskAttributes), so it reads answered, naming who answered and when, without
// waiting for that settlement; the answer's words, which no write of the sweep weighs for size,
// are left to the copy's own settlement (docs' answeredCopyWrite), which writes them once it
// runs. The decision's own block is left as the answer route wrote it. A block holds its ask's
// state only while another build serves, so the test registers a process of each of two builds and
// reads the copy's live tree.
func TestADecisionAnsweredJustBeforeTheCloseTakesTheIssueLeavesItsCopyAnswered(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	wrapper := &afterCloseSettlementDocs{}
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		wrapper.API = documents
		return wrapper
	})
	registerTwoBuilds(t, database)
	issue, decision, copied := decisionWithCopy(t, handler, documents)

	var answered answeredDecision
	wrapper.after = func() {
		answered = answerDecision(t, handler, database, issue.PrimaryArtifactID, decision)
	}
	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	requireAnsweredDecisionAndCopy(t, handler, database, documents, issue.PrimaryArtifactID, decision, copied, answered)

	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the reopened issue's documents: %v", err)
	}
	requireLiveTree(t, documents, copied, `state="answered"`, `answered_by="alice"`, decisionSelected, `answer="`+decisionAnswer+`"`, `copied_from="`+decision+`"`)
}

// A decision answered within the settle delay before a release older than the withdrawal closed
// its issue leaves its copy in the issue's other document owing the settlement that shows the
// answer, which the settle delay of an hour keeps from running here. The repair's sweep of that
// closed issue writes the copy from its source's row, as the close's own sweep does, so it reads
// answered, naming who answered and when, and leaves the decision's own block as the answer route
// wrote it; the copy's own settlement then writes the answer's words, which the sweep leaves out
// (docs' answeredCopyWrite). A block holds its ask's state only while another build serves (docs'
// rollWindowAskAttributes), so the test registers a process of each of two builds and reads the
// copy's live tree.
func TestTheRepairSweepLeavesTheCopyOfAnAnsweredDecisionAnswered(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	registerTwoBuilds(t, f.database)
	issue, decision, copied := decisionWithCopy(t, f.handler, f.documents)
	answered := answerDecision(t, f.handler, f.database, issue.PrimaryArtifactID, decision)
	closer := repairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now())
	requireLiveTree(t, f.documents, copied, `#close-decision urgency="med" multiple="false" state="open" copied_from="`+decision+`"`)

	if repair := repairNow(t, f); repair.Withdrawn != 0 || repair.Restored != 0 || repair.Swept != 0 {
		t.Fatalf("repair = %+v, want no ask withdrawn or restored and no unindexed block swept", repair)
	}
	requireAnsweredDecisionAndCopy(t, f.handler, f.database, f.documents, issue.PrimaryArtifactID, decision, copied, answered)
	if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the copy the sweep left owed: %v", err)
	}
	requireLiveTree(t, f.documents, copied, `state="answered"`, `answered_by="alice"`, decisionSelected, `answer="`+decisionAnswer+`"`, `copied_from="`+decision+`"`)
}

// A decision answered and settled before its issue's close has a copy reading the answer in full,
// as the asks member of the text an agent reads shows it from the store, and the close leaves that
// text as it was.
func TestClosingAnIssueLeavesTheSettledAnswerInADecisionsCopy(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		return documents
	})
	issue, decision, copied := decisionWithCopy(t, handler, documents)
	answerDecision(t, handler, database, issue.PrimaryArtifactID, decision)
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the answer's copy: %v", err)
	}
	settled := agentText(t, handler, copied)
	if !contains(`#close-decision state="answered" answered_by="alice"`, `selected=["Yes"] answer="`+decisionAnswer+`"`)(settled) {
		t.Fatalf("copy %s after the answer's settlement:\n%s\nwant it to hold the answer", copied, settled)
	}

	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if live := agentText(t, handler, copied); live != settled {
		t.Fatalf("copy %s after the close:\n%s\nwant it as settled:\n%s", copied, live, settled)
	}
}

const decisionAnswer = "Ship it this week."

const decisionSelected = `selected="[&#x22;Yes&#x22;]"`

type answeredDecision struct {
	row, spec string
}

func answerDecision(t *testing.T, handler http.Handler, database *store.Store, spec, decision string) answeredDecision {
	t.Helper()
	read := readBlockAsk(t, handler, decision)
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+decision+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": decisionAnswer, "expected_edited_at": read.EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer the decision: status=%d body=%s", answered.Code, answered.Body.String())
	}
	live, _ := documentTexts(t, handler, spec)
	requireLiveText(t, handler, spec, `#close-decision state="answered" answered_by="alice"`, `answer="`+decisionAnswer+`"`)
	return answeredDecision{row: askRowTexts(t, database, decision)[0], spec: live}
}

func requireAnsweredDecisionAndCopy(t *testing.T, handler http.Handler, database *store.Store, documents *docs.Service, spec, decision, copied string, answered answeredDecision) {
	t.Helper()
	if row := askRowTexts(t, database, decision)[0]; row != answered.row {
		t.Fatalf("decision row = %s, want it as the answer left it: %s", row, answered.row)
	}
	if count := askEventCount(t, database, decision, "ask.resolved"); count != 0 {
		t.Fatalf("decision has %d ask.resolved events, want none", count)
	}
	if live, _ := documentTexts(t, handler, spec); live != answered.spec {
		t.Fatalf("spec %s live text:\n%s\nwant it as the answer left it:\n%s", spec, live, answered.spec)
	}
	if line := askDirective(t, liveTree(t, documents, copied), "close-decision"); !contains(`state="answered"`, `answered_by="alice"`, `answered_at="`,
		`copied_from="`+decision+`"`)(line) || strings.Contains(line, "selected=") || strings.Contains(line, "answer=") {
		t.Fatalf("copy %s opens its block %s, want it answered by alice, naming its source, without the selection or the answer", copied, line)
	}
}

const sessionResolution = "Settled in the meeting."

func decisionWithCopy(t *testing.T, handler http.Handler, documents *docs.Service) (issue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}, decision, copied string) {
	t.Helper()
	issue = createInteractionIssue(t, handler, "TEST", "A decision with a copy", closeDecision)
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the spec: %v", err)
	}
	decision = requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "spec-record.md", "content": closeDecision,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied = decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the copy: %v", err)
	}
	requireLiveText(t, handler, copied, `#close-decision state="open" copied_from="`+decision+`"`)
	return issue, decision, copied
}

func resolveAsSession(t *testing.T, handler http.Handler, ask string) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{
		"kind": "resolved", "reason": sessionResolution, "actor": sessionActor(),
	})
}

func requireResolvedDecisionAndCopy(t *testing.T, handler http.Handler, database *store.Store, spec, decision, copied string) {
	t.Helper()
	if recorded := readBlockAsk(t, handler, decision); recorded.State != "resolved" || recorded.Resolution == nil ||
		recorded.Resolution.Kind != "resolved" || recorded.Resolution.Reason != sessionResolution {
		t.Fatalf("decision = %s %#v, want the resolver's record", recorded.State, recorded.Resolution)
	}
	if count := askEventCount(t, database, decision, "ask.resolved"); count != 1 {
		t.Fatalf("decision has %d ask.resolved events, want 1", count)
	}
	requireLiveText(t, handler, spec, `#close-decision state="resolved"`+"\n")
	requireLiveText(t, handler, copied, `#close-decision state="resolved" copied_from="`+decision+`"`)
}

func versionMarkdowns(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number
	`, document)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document, err)
	}
	markdowns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document, err)
	}
	return markdowns
}

func awaitRequests(t *testing.T, requests *sync.WaitGroup, start chan struct{}, what string) {
	t.Helper()
	answered := make(chan struct{})
	go func() {
		requests.Wait()
		close(answered)
	}()
	close(start)
	testwait.Receive(t, what+" both to answer", answered)
}

func holdLock(t *testing.T, database *store.Store, lock string, args ...any) (release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the holding transaction: %v", err)
	}
	if _, err := tx.Exec(context.Background(), lock, args...); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("take %q: %v", lock, err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			_ = tx.Rollback(context.Background())
		}
	}
	testcleanup.Add(t, release)
	return release
}

func lockWaiters(t *testing.T, database *store.Store) int {
	t.Helper()
	var waiting int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and pid <> pg_backend_pid()
	`).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting
}

func awaitLockWaiters(t *testing.T, database *store.Store, count int) {
	t.Helper()
	testwait.UntilPolling(t, 5*time.Millisecond, fmt.Sprintf("%d request(s) to wait on a lock (the count waiting)", count), func() (int, bool) {
		waiting := lockWaiters(t, database)
		return waiting, waiting >= count
	})
}

func awaitAnswer(t *testing.T, answered <-chan *httptest.ResponseRecorder, what string) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.Receive(t, what+" to answer", answered)
}
