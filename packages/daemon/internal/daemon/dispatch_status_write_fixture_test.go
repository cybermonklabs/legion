package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// keepEvent retains an event under the caller's lock. Status requests and explicitly retained
// history use the same envelope and ascending sequence rule.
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

// trackStatusWrites retains subsequent status requests of key, starting after seq, which is the
// sequence of its last echo the proof delivered. Each answer then names its actual sequence.
func (b *liveDispatch) trackStatusWrites(key string, seq int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue := b.issues[key]
	issue.listedSeq = seq
	b.issues[key] = issue
	b.retainedWrites[key] = true
}

// showResults supplies the checks a real close read will receive over the results route.
func (b *liveDispatch) showResults(answer dispatch.IssueResults) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.results[answer.Issue] = answer
}

// serveVerification answers the close read's two reads of the Verification document a shown
// results answer names (dispatch.Client's ApprovedVersionBefore and PlanDocument), as Dispatch
// answers for a document whose version 1 a person approved and that holds no check block, and
// says whether it did; every other request is the caller's. The close read reads the document's
// approval (approve) first.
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

// retainCue appends a non-issue event, such as a result or comment, at the sequence after the
// issue's newest (lastSeq) without changing its status. The proof can publish that same retained
// envelope.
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

// holdStatusReply holds the next write of status to key after its real request has changed the
// board, but before its HTTP answer lets the route apply the write to the daemon's record.
func (b *liveDispatch) holdStatusReply(key, status string) (<-chan liveDispatchEvent, func()) {
	hold := &liveStatusReplyHold{written: make(chan liveDispatchEvent, 1), release: make(chan struct{})}
	b.mu.Lock()
	b.replyHolds[key+"/"+status] = hold
	b.mu.Unlock()
	release := sync.OnceFunc(func() { close(hold.release) })
	b.t.Cleanup(release)
	return hold.written, release
}

// takeStatusWrite takes the actual status request. A marked write always retains its event and
// UUID; other writes retain history only for an issue trackStatusWrites opted in. That mode also
// checks the request's real sequence fence and returns the whole written issue, as Dispatch does.
// Every write it takes is one event of the issue (appendEvent): every reader of the issue answers
// the sequence after it, and each event log the board serves of the issue keeps it, as Dispatch
// appends one for every write it takes.
func (b *liveDispatch) takeStatusWrite(key string, marked bool, req *http.Request, w http.ResponseWriter) {
	var write struct {
		Status           string         `json:"status"`
		ExpectedSequence int64          `json:"expected_sequence"`
		WriteID          string         `json:"write_id"`
		Actor            dispatch.Actor `json:"actor"`
	}
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the Dispatch status write of %s: %v", key, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if marked && (write.WriteID == "" || write.Actor.ID != dispatch.DaemonSession(key)) {
		b.t.Errorf("marked status request of %s lacks its actual UUID or daemon actor: %+v", key, write)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	issue := b.issues[key]
	retain := marked || b.retainedWrites[key]
	if retain && write.ExpectedSequence != b.lastSeq(key) {
		b.mu.Unlock()
		answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "the issue changed after the status request's reading")
		return
	}
	changed := issue.status != write.Status
	issue.status = write.Status
	b.issues[key] = issue
	if marked {
		b.retainedWrites[key] = true
	}
	event := b.appendEvent(key, "issue.updated", map[string]string{"kind": write.Actor.Kind, "id": write.Actor.ID}, func() map[string]any {
		payload := b.issueBody(key)
		if changed {
			payload["changed"] = []string{"status"}
		}
		if marked {
			payload["write_id"] = write.WriteID
		}
		return payload
	})
	b.posted = append(b.posted, liveDispatchWrite{Issue: key, Status: write.Status})
	var answer map[string]any
	if retain {
		answer = b.issueBody(key)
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
	// Dispatch's keyed response echoes its key; without it the client treats the result as unsettled.
	if idempotencyKey := req.Header.Get(dispatch.IdempotencyKeyHeader); idempotencyKey != "" {
		w.Header().Set(dispatch.IdempotencyKeyHeader, idempotencyKey)
	}
	if !retain {
		_, _ = io.WriteString(w, `{}`)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch status answer of %s: %v", key, err)
	}
}

// liveDispatchLabels is an issue's labels: Legion's when it is handed to Legion, none otherwise.
func liveDispatchLabels(handed bool) []string {
	if handed {
		return []string{dispatch.LegionLabel}
	}
	return []string{}
}

func TestLiveDispatchIssueReadSeesRetainedStatusChangeSequence(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ABC")
	board.show("ABC-1", "retro")
	board.retainStatusChange("ABC-1", 2, "testing", "", true)
	shown, err := dispatch.New(board.url, nil).IssueRow(t.Context(), "ABC-1")
	if err != nil {
		t.Fatal(err)
	}
	if shown.LastSeq != 2 {
		t.Fatalf("the retained status change's issue read has sequence %d, want 2", shown.LastSeq)
	}
	if shown.Rank != "U" {
		t.Fatalf("the retained event's issue rank = %q, want the default U", shown.Rank)
	}
	board.retainIssueUpdate("ABC-1", 4, "testing", "", false, "title")
	shown, err = dispatch.New(board.url, nil).IssueRow(t.Context(), "ABC-1")
	if err != nil {
		t.Fatal(err)
	}
	if shown.LastSeq != 4 {
		t.Fatalf("the retained non-status update's issue read has sequence %d, want 4", shown.LastSeq)
	}
}

// Dispatch appends an event for each status write it takes and each message posted on an issue,
// the daemon's own included, and answers the issue at its newest event; the board does the same,
// whether or not it keeps the event. The daemon fences each status write on the sequence it read
// and records the write at that reading (intake.WriteOwnStatus), and the fence it posts on a write
// that has not settled (intake.FenceOwnWrite) clears that write's reading only because the post
// moves the sequence.
func TestTheLiveBoardMovesAnIssuePastEachStatusWriteAndMessage(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ABC")
	board.show("ABC-1", "todo")
	client := dispatch.New(board.url, nil)
	read := func(after string, want int64) dispatch.Issue {
		t.Helper()
		shown, err := client.IssueRow(t.Context(), "ABC-1")
		if err != nil {
			t.Fatalf("read ABC-1 after %s: %v", after, err)
		}
		if shown.LastSeq != want {
			t.Fatalf("the read of ABC-1 after %s answers sequence %d, want %d", after, shown.LastSeq, want)
		}
		return shown
	}
	shown := read("nothing", 1)
	if _, err := client.SetStatusAt(t.Context(), shown, "in_progress"); err != nil {
		t.Fatalf("write ABC-1's status: %v", err)
	}
	read("the status write", 2)
	if err := client.PostMessage(t.Context(), "ABC-1", "a message", ""); err != nil {
		t.Fatalf("post a message on ABC-1: %v", err)
	}
	read("the message", 3)
}

// Every reader of the board answers an issue's one sequence (lastSeq), as every Dispatch read
// answers an issue at its newest event: the issue's row, the project listing, the delivery rank's
// read set and, where the board feeds it, the issue's event log, whose newest event is the one the
// row answers. A status write and a message each move all four to the same new sequence, and a
// test's later move of the board sequence moves the row, the listing and the rank together. A
// reader left behind (a rank or a listing at the older sequence, a log with no event there) would
// tell the daemon two sequences of one issue.
func TestTheLiveBoardsReadersAgreeOnAnIssuesSequence(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ABC")
	board.show("ABC-1", "todo")
	board.sequence("ABC-1", "M", 5)
	board.feed("ABC-1", 5)
	board.listing()
	client := dispatch.New(board.url, nil)
	agree := func(after string, want int64, withLog bool) dispatch.Issue {
		t.Helper()
		row, err := client.IssueRow(t.Context(), "ABC-1")
		if err != nil {
			t.Fatalf("read ABC-1 after %s: %v", after, err)
		}
		listed, err := client.ListIssues(t.Context(), "ABC", nil)
		if err != nil {
			t.Fatalf("list ABC after %s: %v", after, err)
		}
		got := map[string]int64{"row": row.LastSeq, "listing": -1, "rank": board.rankIssue("ABC-1").LastSeq}
		for _, summary := range listed {
			if summary.Key == "ABC-1" {
				got["listing"] = summary.LastSeq
			}
		}
		if withLog {
			page, err := client.EventsPage(t.Context(), "ABC-1", 0)
			if err != nil {
				t.Fatalf("read ABC-1's event log after %s: %v", after, err)
			}
			got["event log"] = page.Last
		}
		for reader, seq := range got {
			if seq != want {
				t.Errorf("after %s the %s answers sequence %d of ABC-1, want %d: every reader answers one sequence, and they answered %v", after, reader, seq, want, got)
			}
		}
		if t.Failed() {
			t.FailNow()
		}
		return row
	}
	row := agree("the seeding", 5, false)
	if _, err := client.SetStatusAt(t.Context(), row, "in_progress"); err != nil {
		t.Fatalf("write ABC-1's status: %v", err)
	}
	agree("the status write", 6, true)
	if err := client.PostMessage(t.Context(), "ABC-1", "a message", ""); err != nil {
		t.Fatalf("post a message on ABC-1: %v", err)
	}
	agree("the message", 7, true)
	board.sequence("ABC-1", "M", 9)
	agree("a later move of the board sequence", 9, false)
}

// The outbox's status writes of one issue each go fenced on the sequence the board answers, and
// each records its row at that reading (the outbox's ownWrite). The board moves the issue past each
// write and each message, as Dispatch does, so neither the daemon's own earlier write nor a write
// that never landed holds the next one for good. On a board whose sequence stood at 1, the second
// write found the first's row at its reading, fenced it, read sequence 1 again, and gave up after
// three reads: the retro-after-close proof's status writes and sign-offs failed so.
func TestTheDaemonsStatusWritesOfOneIssueEachLandOnTheLiveBoard(t *testing.T) {
	t.Parallel()
	setUp := func(t *testing.T, issue string) (*liveDispatch, *outbox) {
		t.Helper()
		board := newLiveDispatch(t, "LEGION")
		board.show(issue, "todo")
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		seedPlanningRoot(t, pool, records, issue)
		return board, &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(board.url, nil),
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
		landed(t, board, runner.pool, issue, "in_progress", "testing")
		if got := messages(board, issue); len(got) != 0 {
			t.Fatalf("the daemon posted %q on %s, want no message: neither write held the other", got, issue)
		}
		if got, want := ownWriteRowsIn(t, runner.pool, issue), []string{`(1,in_progress,"","")`, `(2,testing,"","")`}; !slices.Equal(got, want) {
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
