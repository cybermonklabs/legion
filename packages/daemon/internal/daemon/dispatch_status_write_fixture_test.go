package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (b *liveDispatch) keepEvent(key string, seq int64, kind string, actor any, payload any) liveDispatchEvent {
	log := b.retained[key]
	if last := len(log) - 1; last >= 0 && seq <= log[last].seq {
		b.t.Fatalf("retain an event of %s at %d, which is not after its last event at %d", key, seq, log[last].seq)
	}
	raw, err := json.Marshal(map[string]any{
		"id": seq, "issue_key": key, "project": b.project, "seq": seq, "type": kind,
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload,
	})
	if err != nil {
		b.t.Fatalf("encode the Dispatch event of %s at %d: %v", key, seq, err)
	}
	event := liveDispatchEvent{seq: seq, raw: raw}
	b.retained[key] = append(log, event)
	return event
}

func (b *liveDispatch) trackStatusWrites(key string, seq int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue := b.issues[key]
	issue.listedSeq = seq
	b.issues[key] = issue
	b.retainedWrites[key] = true
}

func (b *liveDispatch) showResults(answer dispatch.IssueResults) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.results[answer.Issue] = answer
}

func (b *liveDispatch) serveVerification(w http.ResponseWriter, req *http.Request) bool {
	rest, ok := strings.CutPrefix(req.URL.Path, "/api/v1/artifacts/")
	if req.Method != http.MethodGet || !ok {
		return false
	}
	artifact, route, _ := strings.Cut(rest, "/")
	b.mu.Lock()
	shown := false
	for _, answer := range b.results {
		shown = shown || answer.VerificationArtifactID != "" && answer.VerificationArtifactID == artifact
	}
	b.mu.Unlock()
	if !shown {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case route == "reviews":
		_, _ = io.WriteString(w, `[{"version":1,"state":"approved","actor":{"kind":"user","id":"operator"},"reason":null,"created_at":"2026-10-27T00:00:00Z"}]`)
	case route == "versions/1" && req.URL.Query().Get("blocks") == "true":
		_, _ = io.WriteString(w, `{"markdown":"","number":1,"blocks":[]}`)
	default:
		return false
	}
	return true
}

func (b *liveDispatch) retainCue(key, kind string, payload any) liveDispatchEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue := b.issues[key]
	issue.listedSeq = b.lastSeq(key) + 1
	b.issues[key] = issue
	return b.keepEvent(key, issue.listedSeq, kind, map[string]string{"kind": "user", "id": "operator"}, payload)
}

type liveStatusReplyHold struct {
	written chan liveDispatchEvent
	release chan struct{}
}

func (b *liveDispatch) holdStatusReply(key, status string) (<-chan liveDispatchEvent, func()) {
	hold := &liveStatusReplyHold{written: make(chan liveDispatchEvent, 1), release: make(chan struct{})}
	b.mu.Lock()
	b.replyHolds[key+"/"+status] = hold
	b.mu.Unlock()
	release := sync.OnceFunc(func() { close(hold.release) })
	b.t.Cleanup(release)
	return hold.written, release
}

// liveCloseRefusal is one refusal the stand-in gives the next close request of an issue, as
// Dispatch's verified close refuses a close its own basis blocks.
type liveCloseRefusal struct {
	status  int
	code    string
	message string
}

// refuseNextCloseRequest arms the stand-in to refuse the next close request of the issue once.
func (b *liveDispatch) refuseNextCloseRequest(key string, status int, code, message string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeRefusals[key] = append(b.closeRefusals[key], liveCloseRefusal{status: status, code: code, message: message})
}

// closeRequestsOf is every close request the stand-in took of the issue, in the order it took them.
func (b *liveDispatch) closeRequestsOf(key string) []dispatch.CloseRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.closeAsks[key])
}

// askedClose says whether the daemon has asked Dispatch's verified close for the issue. That ask
// is what the daemon's own close reaches Dispatch as: the daemon writes no done of its own.
func (b *liveDispatch) askedClose(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.closeAsks[key]) > 0
}

// takeCloseRequest answers POST /api/v2/issues/{key}/close, Dispatch's verified close. It refuses
// a request whose expected revision is not the issue's current one, as the real route does, and
// otherwise commits done itself and publishes the issue.closed event under the daemon's own
// session, since the daemon takes the close from that event and writes no status of its own.
func (b *liveDispatch) takeCloseRequest(key string, req *http.Request, w http.ResponseWriter) {
	var ask dispatch.CloseRequest
	if err := json.NewDecoder(req.Body).Decode(&ask); err != nil {
		b.t.Errorf("decode the close request of %s: %v", key, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	issue, held := b.issues[key]
	if !held {
		b.mu.Unlock()
		answerRefusal(w, http.StatusNotFound, dispatch.IssueNotFound, "issue "+key+" is not on the board")
		return
	}
	b.closeAsks[key] = append(b.closeAsks[key], ask)
	if armed := b.closeRefusals[key]; len(armed) > 0 {
		refusal := armed[0]
		b.closeRefusals[key] = armed[1:]
		b.mu.Unlock()
		answerRefusal(w, refusal.status, refusal.code, refusal.message)
		return
	}
	if ask.ExpectedRevision != b.lastSeq(key) {
		b.mu.Unlock()
		answerRefusal(w, http.StatusConflict, dispatch.CloseRevisionStale,
			fmt.Sprintf("the close request names revision %d; %s is at revision %d", ask.ExpectedRevision, key, b.lastSeq(key)))
		return
	}
	outcome := closedOutcome
	if issue.status == record.DoneStatus {
		outcome = "already_closed"
	}
	changed := issue.status != record.DoneStatus
	issue.status = record.DoneStatus
	b.issues[key] = issue
	b.appendEvent(key, "issue.closed", map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}, func() map[string]any {
		payload := b.issueBody(key)
		if changed {
			payload["changed"] = []string{"status"}
		}
		if changed && b.verifiedCloses[key] {
			payload["close"] = map[string]any{"disposition": "verified", "request_id": ask.RequestID}
			payload["closed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		}
		return payload
	})
	// A close request is not a status write: Dispatch commits done itself, so it is kept apart
	// from the writes the daemon PATCHes, which statusWritesOf reads.
	answer := dispatch.CloseRecord{Issue: key, RequestID: ask.RequestID, ExpectedRevision: ask.ExpectedRevision,
		Outcome: outcome, Revision: b.lastSeq(key)}
	b.closeRecords[key] = answer
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the close record of %s: %v", key, err)
	}
}

func (b *liveDispatch) verifyCloses(keys ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.verifiedCloses == nil {
		b.verifiedCloses = map[string]bool{}
	}
	for _, key := range keys {
		b.verifiedCloses[key] = true
	}
}

// showCloseState answers GET /api/v2/issues/{key}/close, which the daemon reads when it finds the
// issue already closed in Dispatch and asks whether its own request closed it.
func (b *liveDispatch) showCloseState(key string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	issue, held := b.issues[key]
	if !held {
		b.mu.Unlock()
		answerRefusal(w, http.StatusNotFound, dispatch.IssueNotFound, "issue "+key+" is not on the board")
		return
	}
	state := dispatch.CloseState{Issue: key, Revision: b.lastSeq(key), State: "open"}
	if issue.status == record.DoneStatus {
		state.State = "closed"
	}
	if answer, asked := b.closeRecords[key]; asked {
		kept := answer
		state.Request = &kept
		if issue.status == record.DoneStatus && answer.Outcome == closedOutcome {
			state.Disposition = "verified"
		}
	}
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(state); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the close state of %s: %v", key, err)
	}
}

// takeRunReport answers PUT /api/v2/issues/{key}/runs/{run}/report, the submit of a worker's
// handoff report, with an accepted receipt, and keeps it for the read of the same run.
func (b *liveDispatch) takeRunReport(key, run string, req *http.Request, w http.ResponseWriter) {
	var submitted report.Submission
	if err := json.NewDecoder(req.Body).Decode(&submitted); err != nil {
		b.t.Errorf("decode the run report of %s: %v", key, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	receipt := report.Receipt{ID: uuid.NewString(), Issue: key, Run: run, Launch: submitted.Launch,
		Session: submitted.Session, Status: report.Accepted, Facts: submitted.Facts}
	b.mu.Lock()
	if b.runReports == nil {
		b.runReports = map[string]report.Receipt{}
	}
	b.runReports[key+"/"+run] = receipt
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(receipt); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the run report receipt of %s: %v", key, err)
	}
}

// showRunReport answers GET /api/v2/issues/{key}/runs/{run}/report with the receipt the run's
// submit left, or Dispatch's refusal when no report was submitted for it.
func (b *liveDispatch) showRunReport(key, run string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	receipt, submitted := b.runReports[key+"/"+run]
	b.mu.Unlock()
	if !submitted {
		answerRefusal(w, http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no report was submitted for this run")
		return
	}
	if err := json.NewEncoder(w).Encode(receipt); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the run report of %s: %v", key, err)
	}
}

func (b *liveDispatch) takeStatusWrite(key string, req *http.Request, w http.ResponseWriter) {
	var write struct {
		Status           string         `json:"status"`
		ExpectedSequence int64          `json:"expected_sequence"`
		CheckAdmission   bool           `json:"check_admission"`
		Actor            dispatch.Actor `json:"actor"`
	}
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the Dispatch status write of %s: %v", key, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	issue := b.issues[key]
	if write.Status == "" {
		if write.ExpectedSequence != b.lastSeq(key) {
			b.mu.Unlock()
			answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "the issue changed after its admission read")
			return
		}
		answer := b.issueBody(key)
		answer["admission_checked"] = write.CheckAdmission
		b.mu.Unlock()
		if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
			b.t.Errorf("write the Dispatch admission revision of %s: %v", key, err)
		}
		return
	}
	retain := b.retainedWrites[key]
	if retain && write.ExpectedSequence != b.lastSeq(key) {
		b.mu.Unlock()
		answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "the issue changed after the status request's reading")
		return
	}
	changed := issue.status != write.Status
	issue.status = write.Status
	b.issues[key] = issue
	event := b.appendEvent(key, "issue.updated", map[string]string{"kind": write.Actor.Kind, "id": write.Actor.ID}, func() map[string]any {
		payload := b.issueBody(key)
		if changed {
			payload["changed"] = []string{"status"}
		}
		return payload
	})
	b.posted = append(b.posted, liveDispatchWrite{Issue: key, Status: write.Status, CheckAdmission: write.CheckAdmission})
	var answer map[string]any
	if retain || write.CheckAdmission {
		answer = b.issueBody(key)
	}
	if write.CheckAdmission {
		// Dispatch confirms the admission it checked with the status it wrote (dispatch.CheckIssueAdmission).
		answer["admission_checked"] = true
	}
	holdKey := key + "/" + write.Status
	hold := b.replyHolds[holdKey]
	delete(b.replyHolds, holdKey)
	b.mu.Unlock()
	if hold != nil {
		hold.written <- event
		select {
		case <-hold.release:
		case <-req.Context().Done():
			return
		}
	}
	if idempotencyKey := req.Header.Get(dispatch.IdempotencyKeyHeader); idempotencyKey != "" {
		w.Header().Set(dispatch.IdempotencyKeyHeader, idempotencyKey)
	}
	if answer == nil {
		_, _ = io.WriteString(w, `{}`)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch status answer of %s: %v", key, err)
	}
}

func liveDispatchLabels(handed bool) []string {
	if handed {
		return []string{dispatch.LegionLabel}
	}
	return []string{}
}

func TestTheDaemonsStatusWritesOfOneIssueEachLandOnTheLiveBoard(t *testing.T) {
	t.Parallel()
	setUp := func(t *testing.T, issue string) (*liveDispatch, *outbox) {
		t.Helper()
		board := newLiveDispatch(t, "LEGION")
		board.show(issue, "todo")
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		seedPlanningRoot(t, pool, records, issue)
		return board, &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(board.url, api.DaemonAPIVersion(), nil),
			now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	}
	write := func(t *testing.T, runner *outbox, issue, status, observed string) {
		t.Helper()
		enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue, record.OrdinaryStatusWrite(status, observed, ""), time.Now()))
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatalf("run the status write of %s to %s: %v", issue, status, err)
		}
	}
	messages := func(board *liveDispatch, issue string) []string {
		var bodies []string
		for _, posted := range board.writes() {
			if posted.Issue == issue && posted.Body != "" {
				bodies = append(bodies, posted.Body)
			}
		}
		return bodies
	}
	landed := func(t *testing.T, board *liveDispatch, pool *store.Pool, issue string, statuses ...string) {
		t.Helper()
		if got := board.statusWritesOf(issue); !slices.Equal(got, statuses) {
			t.Fatalf("the board took the status writes %q of %s, want %q", got, issue, statuses)
		}
		if rows := statusRowsOf(t, pool, issue); rows != 0 {
			t.Fatalf("the outbox still holds %d status rows of %s, want every one finished", rows, issue)
		}
	}

	t.Run("one after another", func(t *testing.T) {
		t.Parallel()
		const issue = "LEGION-1"
		board, runner := setUp(t, issue)
		write(t, runner, issue, "in_progress", "todo")
		write(t, runner, issue, "testing", "in_progress")
		write(t, runner, issue, "needs_review", "in_progress")
		write(t, runner, issue, "retro", "in_progress")
		landed(t, board, runner.pool, issue, "in_progress", "retro")
		if got := messages(board, issue); len(got) != 0 {
			t.Fatalf("the daemon posted %q on %s, want no message: neither write held the other", got, issue)
		}
		if got, want := ownWriteRowsIn(t, runner.pool, issue), []string{`(1,in_progress,"","")`, `(2,retro,"","")`}; !slices.Equal(got, want) {
			t.Fatalf("the rows of the daemon's writes = %q, want each at the sequence it read, %q", got, want)
		}
	})
	t.Run("past a write that never landed", func(t *testing.T) {
		t.Parallel()
		const issue = "LEGION-2"
		board, runner := setUp(t, issue)
		unlanded := record.OwnWriteAsker{Issue: issue, ReadingSeq: 1, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:" + issue + ":unlanded"}
		recordOwnWriteIn(t, runner.pool, unlanded)
		write(t, runner, issue, "in_progress", "todo")
		landed(t, board, runner.pool, issue, "in_progress")
		if got, want := messages(board, issue), []string{unlanded.Fence()}; !slices.Equal(got, want) {
			t.Fatalf("the daemon posted %q on %s, want the unlanded write's fence once, %q", got, issue, want)
		}
		if got, want := ownWriteRowsIn(t, runner.pool, issue), []string{`(1,todo,controller,"")`, `(2,in_progress,"","")`}; !slices.Equal(got, want) {
			t.Fatalf("the rows of the writes = %q, want the unlanded one's and the daemon's own past its fence, %q", got, want)
		}
	})
}

func ownWriteRowsIn(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select row(reading_seq, status, requester, person)::text from own_write_askers where issue = $1 order by reading_seq`, issue)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	return held
}

func recordOwnWriteIn(t *testing.T, pool *store.Pool, write record.OwnWriteAsker) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, write)
		if err == nil && !recorded {
			err = fmt.Errorf("a row stands at sequence %d of %s", write.ReadingSeq, write.Issue)
		}
		return err
	}); err != nil {
		t.Fatalf("record the write %+v: %v", write, err)
	}
}
