package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// pendingCloseBoard uses the listing rig's real engine, admission and history. The child has
// merged, but its checks have not been read. Its phase echo and a later title edit are withheld
// from intake, so they can reach the mirror before the actual closing fact.
func pendingCloseBoard(t *testing.T) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
	t.Helper()
	w, rows, logs := writeBoard(t, noIdentity, "", "testing", 3,
		[]json.RawMessage{liveChildStatusEvent(2, "daemon", "testing", "status"), liveChildStatusEvent(3, "person", "testing", "title")}, nil)
	child := closedWriteChild()
	child.Phase, child.Status = phase.Merging, "retro"
	putOutboxIssue(t, w.pool, w.records, child)
	seedLinks(t, w.pool, writeChild, nil, record.PullRequest{Issue: writeChild, Repo: "acme/widgets", Number: 87,
		Branch: "legion/" + writeChild, HeadSHA: "child-head", State: record.PullRequestOpen, Generation: int64(child.Generation)})
	w.handlers = []intake.Handler{blockers.NewMirror(w.records, "CAPTURE"), w.engine, w.admission}
	if result, err := intake.ApplyFact(t.Context(), w.pool, "github", "child-merged",
		intake.PullRequestMerged{Repo: "acme/widgets", Number: 87, HeadSHA: "child-head", MergeSHA: "child-merge", Base: "main"}, w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("merge the child: refusal %+v, error %v", result.Refusal, err)
	}
	if got := recordOf(t, w.pool, w.records, writeChild); got.Phase != phase.Verifying || got.Status != "testing" {
		t.Fatalf("the merged child is %+v, want verifying before its checks read", got)
	}
	return w, rows, logs
}

func readyCloseRead(t *testing.T, w *workflowRuntime) intake.CloseChecksRead {
	t.Helper()
	child := recordOf(t, w.pool, w.records, writeChild)
	return intake.CloseChecksRead{Issue: writeChild, Generation: child.Generation, ReadAt: time.Now().Add(time.Hour),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: writeChild}}}
}

// keepReadyCloseRead leaves the ordinary check answer ready for a sweep or an ancestor judgement.
func keepReadyCloseRead(t *testing.T, w *workflowRuntime) {
	t.Helper()
	read := readyCloseRead(t, w)
	answer, err := json.Marshal(read.Answer)
	if err != nil {
		t.Fatal(err)
	}
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.PutCheckRead(ctx, tx, record.CheckRead{Issue: read.Issue, Generation: read.Generation,
			ReadAt: read.ReadAt, RecordedAt: read.ReadAt, Answer: answer})
		return err
	})
}

func mirrorPendingClose(t *testing.T, w *workflowRuntime, summary dispatch.IssueSummary) {
	t.Helper()
	if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return blockers.Reconcile(ctx, tx, w.records, "CAPTURE", []dispatch.IssueSummary{summary})
	}); err != nil {
		t.Fatalf("mirror the withheld phase reading: %v", err)
	}
}

func assertCloseAndParent(t *testing.T, w *workflowRuntime, before record.Issue) {
	t.Helper()
	child := recordOf(t, w.pool, w.records, writeChild)
	if child.Phase != phase.Done || child.Status != record.DoneStatus {
		t.Fatalf("the independent close was not kept: %+v", child)
	}
	if row := tickMirrored(t, w.pool)[writeChild]; record.ChildOpen(row, &child) {
		t.Fatalf("the proven phase reading still holds the parent: child %+v, mirror %+v", child, row)
	}
	parent := recordOf(t, w.pool, w.records, writeRoot)
	if parent.Phase != before.Phase || parent.Status != before.Status || parent.Generation != before.Generation || parent.ChildrenWait != nil ||
		!slices.Contains(tickSlotted(t, w.pool), writeRoot) {
		t.Fatalf("the child's proven echo interrupted its parent: before %+v, after %+v, slots %v", before, parent, tickSlotted(t, w.pool))
	}
}

// Boot's IssueRow reads run concurrently. Serialize just this fixture's map-backed row reader;
// the existing countedTodoLog still records and rejects in-transaction history reads.
type closeRows struct {
	*eventLogDispatch
	mu sync.Mutex
}

func (d *closeRows) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.eventLogDispatch.IssueRow(ctx, key)
}

func TestTheClosingTickReusesItsCompleteListingReading(t *testing.T) {
	t.Parallel()
	w, rows, _ := pendingCloseBoard(t)
	keepReadyCloseRead(t, w)
	before := recordOf(t, w.pool, w.records, writeRoot)
	rows.listed[1].Title = "the complete listing's title"
	history := &countedTodoLog{Client: rows}
	w.dispatch = history

	w.applyControllerTick(t.Context(), time.Now())

	assertCloseAndParent(t, w, before)
	child := recordOf(t, w.pool, w.records, writeChild)
	if child.Title != rows.listed[1].Title || child.LastDispatchSeq != 3 || rows.reads[writeChild] != 0 ||
		!slices.Equal(history.keys, []string{writeChild}) || !slices.Equal(history.afters, []int64{0}) {
		t.Fatalf("the closing tick did not reuse its full reading: child %+v, detail reads %v, history %v after %v", child, rows.reads, history.keys, history.afters)
	}
}

func TestTheClosingTickReusesItsCompleteSingleIssueReading(t *testing.T) {
	t.Parallel()
	w, rows, _ := pendingCloseBoard(t)
	keepReadyCloseRead(t, w)
	before := recordOf(t, w.pool, w.records, writeRoot)
	rows.issues = map[string]dispatch.Issue{writeChild: {Key: writeChild, Project: "CAPTURE", Title: "the single issue reading's title",
		Parent: record.ParentOf(writeRoot), Status: "testing", ResolvedRepo: "acme/widgets", LastSeq: 3, LinksKnown: true}}
	history := &countedTodoLog{Client: rows}
	w.dispatch = history
	readings := map[string]intake.DispatchIssue{}
	status, ok := w.readBlocker(t.Context(), writeChild, readings)
	if !ok {
		t.Fatal("the tick's single issue read failed")
	}
	if _, err := intake.ApplyFact(workflow.WithCloseReadings(t.Context(), readings), w.pool, "controller", "single-reading-close",
		intake.ControllerTick{Observed: []intake.IssueStatus{status}}, w.handlers...); err != nil {
		t.Fatalf("apply the closing tick's single reading: %v", err)
	}
	assertCloseAndParent(t, w, before)
	child := recordOf(t, w.pool, w.records, writeChild)
	if child.Title != rows.issues[writeChild].Title || rows.reads[writeChild] != 1 || !slices.Equal(history.afters, []int64{0}) {
		t.Fatalf("the closing tick discarded its single issue reading: child %+v, details %v, history after %v", child, rows.reads, history.afters)
	}
}

func TestTheClosingBootReusesItsCompleteDetailReading(t *testing.T) {
	t.Parallel()
	w, rows, _ := pendingCloseBoard(t)
	keepReadyCloseRead(t, w)
	before := recordOf(t, w.pool, w.records, writeRoot)
	mirrorPendingClose(t, w, rows.listed[1])
	rows.issues = map[string]dispatch.Issue{
		writeRoot: {Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress", HandedOver: true,
			ResolvedRepo: "acme/widgets", LastSeq: 1, LinksKnown: true},
		writeChild: {Key: writeChild, Project: "CAPTURE", Title: "the complete boot detail's title", Status: "testing", Parent: record.ParentOf(writeRoot),
			ResolvedRepo: "acme/widgets", LastSeq: 3, LinksKnown: true},
	}
	history := &countedTodoLog{Client: &closeRows{eventLogDispatch: rows}}
	w.dispatch = history

	if err := w.booted(t.Context(), 73); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	assertCloseAndParent(t, w, before)
	child := recordOf(t, w.pool, w.records, writeChild)
	if child.Title != rows.issues[writeChild].Title || child.LastDispatchSeq != 3 || rows.reads[writeChild] != 1 ||
		!slices.Equal(history.keys, []string{writeChild}) || !slices.Equal(history.afters, []int64{0}) {
		t.Fatalf("the closing boot discarded or re-fetched its detail: child %+v, detail reads %v, history %v after %v", child, rows.reads, history.keys, history.afters)
	}
}

func TestAWrappedChecksCloseConsumesItsSourceBeforeAdmission(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			w, rows, _ := pendingCloseBoard(t)
			before := recordOf(t, w.pool, w.records, writeRoot)
			mirrorPendingClose(t, w, rows.listed[1])
			rows.issues = map[string]dispatch.Issue{writeChild: {Key: writeChild, Project: "CAPTURE", Title: writeChild, Status: "testing",
				Parent: record.ParentOf(writeRoot), ResolvedRepo: "acme/widgets", LastSeq: 3, LinksKnown: true}}
			history := &countedTodoLog{Client: rows}
			w.dispatch = history
			drops := 0
			w.dropConsumedEvent = func(fact intake.Fact) bool {
				drops++
				if _, ok := fact.(intake.CloseChecksRead); !ok || rows.logReads[writeChild] != 1 {
					t.Errorf("drop ran before source preparation or on another fact: %T, reads %v", fact, rows.logReads)
				}
				return dropped
			}
			if result, err := intake.ApplyFact(t.Context(), w.pool, "outbox", "wrapped-checks-close", readyCloseRead(t, w), w.consumerHandlers()...); err != nil || result.Refusal != nil {
				t.Fatalf("apply the wrapped closing fact: refusal %+v, error %v", result.Refusal, err)
			}
			if drops != 1 || !slices.Equal(history.afters, []int64{0}) {
				t.Fatalf("drop calls %d, history after %v; want one transactional drop decision after one source preparation", drops, history.afters)
			}
			if dropped {
				if child := recordOf(t, w.pool, w.records, writeChild); child.Phase != phase.Verifying || child.LastDispatchSeq != 1 {
					t.Fatalf("a dropped closing fact ran its handlers: %+v", child)
				}
				return
			}
			assertCloseAndParent(t, w, before)
		})
	}
}

const closeGrandchild = "CAPTURE-872"

func closeDepartureBoard(t *testing.T) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
	t.Helper()
	w, rows, logs := pendingCloseBoard(t)
	child := recordOf(t, w.pool, w.records, writeChild)
	grandchild := child
	grandchild.Key, grandchild.Title, grandchild.Parent = closeGrandchild, closeGrandchild, record.ParentOf(writeChild)
	grandchild.Phase, grandchild.Status, grandchild.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	grandchild.Merge = record.Merge{}
	putOutboxIssue(t, w.pool, w.records, grandchild)
	keepReadyCloseRead(t, w)
	mirrorPendingClose(t, w, rows.listed[1])
	rows.listed = append(rows.listed, dispatch.IssueSummary{Key: closeGrandchild, Title: closeGrandchild, Status: "backlog",
		Parent: record.ParentOf(writeChild), Rank: "D", ResolvedRepo: "acme/widgets", LastSeq: 2})
	rows.logs[closeGrandchild] = []json.RawMessage{json.RawMessage(fmt.Sprintf(
		`{"id":2,"issue_key":%q,"project":"CAPTURE","seq":2,"type":"issue.updated","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":{"key":%q,"status":"backlog","title":%q,"parent":%q,"rank":"D","resolved_repo":"acme/widgets","external_links":[],"changed":["status"]}}`,
		closeGrandchild, closeGrandchild, closeGrandchild, writeChild))}
	return w, rows, logs
}

func TestARetryDepartureClosesAnAncestorOutsideItsKeptSet(t *testing.T) {
	t.Parallel()
	w, rows, _ := closeDepartureBoard(t)
	before := recordOf(t, w.pool, w.records, writeRoot)
	history := &countedTodoLog{Client: rows}
	w.dispatch = history
	w.oweListedWrites(map[string]listedWriteOwed{closeGrandchild: {seq: 2, inWorkflow: true}})

	w.retryListedWritesOnce(t.Context())

	assertCloseAndParent(t, w, before)
	if w.owesListedWrites() || rows.reads[writeChild] != 0 || !slices.Equal(history.keys, []string{closeGrandchild, writeChild}) ||
		!slices.Equal(history.afters, []int64{1, 0}) {
		t.Fatalf("retry did not prepare the omitted ancestor from its own listing once: owed %t, details %v, history %v after %v", w.owesListedWrites(), rows.reads, history.keys, history.afters)
	}
	if child := recordOf(t, w.pool, w.records, writeChild); child.LastDispatchSeq != 3 {
		t.Fatalf("the ancestor did not consume its full reading: %+v", child)
	}
}

// The kept child's own testing row applies before the grandchild's departure closes it (admission's
// parents-first order), so its close needs no prospective source: its one movement read is the
// ordinary walk after its record's sequence, and a failure of that read keeps its listing type.
func TestARetryListingReadsAKeptClosingChildOnceAndKeepsItsTypedFailure(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed=%t", failed), func(t *testing.T) {
			w, rows, logs := closeDepartureBoard(t)
			before := recordOf(t, w.pool, w.records, writeRoot)
			if failed {
				rows.logErrs[writeChild] = &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "the source read failed"}
			}
			history := &countedTodoLog{Client: rows}
			w.dispatch = history
			_, leftOut, err := w.reconcileListing(t.Context(), rows.listed, func(_ map[string]*record.Issue, summary dispatch.IssueSummary) bool {
				return summary.Key == writeChild || summary.Key == closeGrandchild
			}, false)
			if err != nil {
				t.Fatalf("a kept child's failed read failed the whole listing: %v", err)
			}
			if rows.logReads[writeChild] != 1 || rows.reads[writeChild] != 0 || !slices.Equal(history.keys, []string{closeGrandchild, writeChild}) ||
				!slices.Equal(history.afters, []int64{1, 1}) {
				t.Fatalf("the kept child was not read once after its record: details %v, history %v after %v", rows.reads, history.keys, history.afters)
			}
			_, omitted := leftOut[writeChild]
			if omitted != failed {
				t.Fatalf("the kept child's failure lost its typed listing omission: left out %v, failed %t; logs %s", leftOut, failed, logs.String())
			}
			child := recordOf(t, w.pool, w.records, writeChild)
			if child.Phase != phase.Done || child.Status != record.DoneStatus {
				t.Fatalf("the independent close was lost: %+v", child)
			}
			if !failed {
				assertCloseAndParent(t, w, before)
				return
			}
			if !record.ChildOpen(tickMirrored(t, w.pool)[writeChild], &child) ||
				len(loggedLines(t, logs.String(), "a closed member's newer reading has no valid prepared source")) == 0 {
				t.Fatalf("an unread kept child did not leave an explicit parent hold and Warn: child %+v, logs %s", child, logs.String())
			}
		})
	}
}

func TestARetryListingStillAppliesAFreshPersonsDeparture(t *testing.T) {
	t.Parallel()
	w, rows, _ := pendingCloseBoard(t)
	rows.listed[1].Status, rows.listed[1].LastSeq = "backlog", 2
	rows.logs[writeChild] = []json.RawMessage{liveChildStatusEvent(2, "person", "backlog", "status")}
	history := &countedTodoLog{Client: rows}
	w.dispatch = history
	w.oweListedWrites(map[string]listedWriteOwed{writeChild: {seq: 2, inWorkflow: true}})

	w.retryListedWritesOnce(t.Context())

	child := recordOf(t, w.pool, w.records, writeChild)
	if child.Phase != phase.Done || child.Status != "backlog" || child.DispatchStatus != "backlog" || child.LastDispatchSeq != 2 || w.owesListedWrites() ||
		!slices.Equal(history.keys, []string{writeChild}) || !slices.Equal(history.afters, []int64{1}) {
		t.Fatalf("a fresh person's departure lost ordinary provenance or movement: child %+v, owed %t, reads %v after %v", child, w.owesListedWrites(), history.keys, history.afters)
	}
}

func TestARetryListingFailsOnARefusedReadOfAKeptClosingChildWithoutReadingAgain(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{
		&dispatch.Error{Status: http.StatusForbidden, Code: "FORBIDDEN", Message: "the event log is refused"},
		&dispatch.TransientError{Err: context.DeadlineExceeded},
	} {
		t.Run(fmt.Sprintf("%T", failure), func(t *testing.T) {
			w, rows, _ := closeDepartureBoard(t)
			rows.logErrs[writeChild] = failure
			history := &countedTodoLog{Client: rows}
			w.dispatch = history
			_, _, err := w.reconcileListing(t.Context(), rows.listed, func(_ map[string]*record.Issue, summary dispatch.IssueSummary) bool {
				return summary.Key == writeChild || summary.Key == closeGrandchild
			}, false)
			if !errors.Is(err, failure) || rows.logReads[writeChild] != 1 || !slices.Equal(history.afters, []int64{1, 1}) {
				t.Fatalf("the kept child's read lost its original failure or read again: error %v, reads %v after %v", err, history.keys, history.afters)
			}
			if child := recordOf(t, w.pool, w.records, writeChild); child.Phase != phase.Verifying {
				t.Fatalf("a refused preparation committed the listing: %+v", child)
			}
		})
	}
}

func TestARecoveryListingKeepsGoingAfterASelectedCloseSourceProofFails(t *testing.T) {
	t.Parallel()
	w, rows, logs := closeDepartureBoard(t)
	// The partial listing omits the intermediate member, so parents-first cannot order the
	// departure after its verifying ancestor. Preparation must select that ancestor first.
	const middle = "CAPTURE-873"
	intermediate := closedWriteChild()
	intermediate.Key, intermediate.Title, intermediate.Parent = middle, middle, record.ParentOf(writeChild)
	putOutboxIssue(t, w.pool, w.records, intermediate)
	departing := recordOf(t, w.pool, w.records, closeGrandchild)
	departing.Parent = record.ParentOf(middle)
	putOutboxIssue(t, w.pool, w.records, departing)
	rows.listed[3].Parent = record.ParentOf(middle)
	var event map[string]any
	if err := json.Unmarshal(rows.logs[closeGrandchild][0], &event); err != nil {
		t.Fatal(err)
	}
	event["payload"].(map[string]any)["parent"] = middle
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	rows.logs[closeGrandchild] = []json.RawMessage{raw}
	// The movement is readable, but the log cannot prove the complete reading at 3.
	// Its person's author must survive the separate after-record movement read.
	rows.logs[writeChild] = []json.RawMessage{liveChildStatusEvent(2, "person", "testing", "status")}
	history := &countedTodoLog{Client: rows}
	w.dispatch = history

	_, leftOut, err := w.reconcileListing(t.Context(), rows.listed, nil, false)
	if err != nil {
		t.Fatalf("a selected member's proof failure failed the recovery listing: %v", err)
	}

	if len(leftOut) != 0 || readIssue(t, w.pool, writeTodo) == nil {
		t.Fatalf("the proof failure omitted issues or stopped the other summaries: left out %v", leftOut)
	}
	if got := recordOf(t, w.pool, w.records, closeGrandchild); got.Phase != phase.Done || got.Status != "backlog" || got.LastDispatchSeq != 2 {
		t.Fatalf("the other member's departure did not apply: %+v", got)
	}
	child := recordOf(t, w.pool, w.records, writeChild)
	if child.Phase != phase.Done || child.Status != "testing" || child.DispatchStatus != "testing" || child.LastDispatchSeq != 3 ||
		!record.ChildOpen(tickMirrored(t, w.pool)[writeChild], &child) {
		t.Fatalf("the unproved reading lost its person's movement or bypassed the parent hold: %+v", child)
	}
	failure := fmt.Sprintf("the event log of %s ends at 2, before its reading at 3", writeChild)
	if lines := loggedMessages(t, logs.String(), unprovedListedCloseSourceLine); len(lines) != 1 || lines[0]["level"] != "WARN" ||
		lines[0]["issue"] != writeChild || lines[0]["seq"] != float64(3) || lines[0]["recorded"] != float64(1) || lines[0]["error"] != failure {
		t.Fatalf("the failed prepared proof lacks its issue-named Warn: %v; logs %s", lines, logs.String())
	}
	if !slices.Equal(history.keys, []string{closeGrandchild, writeChild, writeChild}) || !slices.Equal(history.afters, []int64{1, 0, 1}) {
		t.Fatalf("the listing did not fall back from the selected proof to ordinary movement: history %v after %v", history.keys, history.afters)
	}
}
