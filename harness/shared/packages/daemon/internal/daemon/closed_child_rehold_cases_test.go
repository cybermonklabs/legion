package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The cases of the closed-child re-hold (INFRA-3570) beyond its reproduction, in the reproduction's
// rig (closed_child_rehold_repro_test.go): the notice kept with the published key, a child moved
// and Dispatch down at the exception, duplicate exceptions, an altered attempt count, the key's
// lifetime, and an exception whose body is not the kept notice. Each closed-child case has an
// ordinary notice's sibling, or names the case it is the sibling of.

var errClosedReholdBoardDown = errors.New("the Dispatch board does not answer")

// closedReholdDownBoard is the rig's board while Dispatch is down: each read it serves fails.
type closedReholdDownBoard struct{ *closedReholdBoard }

func (closedReholdDownBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, errClosedReholdBoardDown
}

func (closedReholdDownBoard) IssueEvent(context.Context, string, int64) (json.RawMessage, bool, error) {
	return nil, false, errClosedReholdBoardDown
}

func (closedReholdDownBoard) EventsPage(context.Context, string, int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, errClosedReholdBoardDown
}

// offer queues the closed-child check notice task_reconcile.go offers for the child's failed result,
// after the defect its fact transaction keeps, and returns its plain notice.
func (r closedReholdRig) offer(t *testing.T) record.Notice {
	t.Helper()
	r.keepCheckFailure(t)
	notice := record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: closedReholdReason}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, closedReholdChild,
		record.ClosedChildCheckNotice{Notice: notice, Proof: closedReholdProof}, time.Now()))
	return notice
}

// offerOrdinary queues an ordinary notice of the same child, which deliverNotice publishes.
func (r closedReholdRig) offerOrdinary(t *testing.T) record.Notice {
	t.Helper()
	r.keepCheckFailure(t)
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, closedReholdChild, notice, time.Now()))
	return notice
}

// exceptAs hands the outbox the exception of the publish sent, as except does, with summary and
// payload in place of what the publish carried: a sender's altered copy of them.
func (r closedReholdRig) exceptAs(t *testing.T, sent outboxPublish, summary string, payload any) {
	t.Helper()
	report := laneReport{"evt-altered", "delivery_failed", sent.topic, summary, payload, sent.key, "ses_live"}
	if err := r.runner.rehold(context.Background(), report.envelope(t)); err != nil {
		t.Fatalf("handle the altered exception of the publish under %s: %v", sent.key, err)
	}
}

// attempt hands the outbox the exception of the publish sent as attempt n of it: the notice the
// publish carried, counted as n copies.
func (r closedReholdRig) attempt(t *testing.T, sent outboxPublish, n int) {
	t.Helper()
	notice, ok := sent.payload.(record.Notice)
	if !ok {
		t.Fatalf("UNKNOWN: the publish under %s carried %+v, not a notice, so no attempt of it can be named", sent.key, sent.payload)
	}
	notice.Resends = n
	r.exceptAs(t, sent, sent.message, notice)
}

// closedCopies returns the closed-child check notices the outbox queues, and fails on any other notice.
func (r closedReholdRig) closedCopies(t *testing.T) []record.ClosedChildCheckNotice {
	t.Helper()
	copies := []record.ClosedChildCheckNotice{}
	for _, queued := range r.queued(t) {
		copied, ok := queued.(record.ClosedChildCheckNotice)
		if !ok {
			t.Fatalf("the outbox queues %+v beside the closed-child check notices; want those alone", queued)
		}
		copies = append(copies, copied)
	}
	return copies
}

// ordinaryCopies returns the plain notices the outbox queues, and fails on any other notice.
func (r closedReholdRig) ordinaryCopies(t *testing.T) []record.Notice {
	t.Helper()
	copies := []record.Notice{}
	for _, queued := range r.queued(t) {
		copied, ok := queued.(record.Notice)
		if !ok {
			t.Fatalf("the outbox queues %+v beside the plain notices; want those alone", queued)
		}
		copies = append(copies, copied)
	}
	return copies
}

// resendsOf returns the count of copies each closed-child copy names, in the order they were queued.
func resendsOf(copies []record.ClosedChildCheckNotice) []int {
	counts := []int{}
	for _, copied := range copies {
		counts = append(counts, copied.Resends)
	}
	return counts
}

// keptNotice reads the notice kept with the published key, "" for a key kept with none. It fails
// when the store keeps no such key.
func (r closedReholdRig) keptNotice(t *testing.T, key string) string {
	t.Helper()
	var payload string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(payload::text, '') from processed_events
		where source = 'outbox-notice-published' and event_id = $1`, key).Scan(&payload); err != nil {
		t.Fatalf("read the notice kept with the published key %s: %v", key, err)
	}
	return payload
}

// ageKey moves the keep of the published key back by age, as if its last publish were that long ago.
func (r closedReholdRig) ageKey(t *testing.T, key string, age time.Duration) {
	t.Helper()
	moved, err := r.pool.Exec(context.Background(), `update processed_events set processed_at = processed_at - make_interval(secs => $2)
		where source = 'outbox-notice-published' and event_id = $1`, key, age.Seconds())
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("UNKNOWN: moved %d keeps of %s back %s (%v); want the key's one keep, so the age tests nothing", moved.RowsAffected(), key, age, err)
	}
}

// moveChild moves the child, in the daemon's own record, under LEGION-3, a new child of the root:
// the child's parent is no longer the parent its notice's proof names.
func (r closedReholdRig) moveChild(t *testing.T) {
	t.Helper()
	root, sibling := closedReholdRoot, "LEGION-3"
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: sibling, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Sibling", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: closedReholdChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &sibling, Title: "Child", Phase: phase.Done, Generation: closedReholdProof.Generation, Status: record.DoneStatus})
}

// The message of the log line of a closed-child notice row the outbox finishes without publishing,
// and the reasons it names for a child moved since the proof and for a lapsed copy
// (dropClosedChildNotice's msg and reason fields).
const (
	closedChildNoticeDropped      = "outbox closed-child notice finished without publishing"
	closedChildNoticeChangedLocal = "changed local child"
	closedChildNoticeCopyLapsed   = "re-held copy lapsed"
)

// noticeRowID answers the id of the one notice row the outbox queues, and fails on any other count.
func (r closedReholdRig) noticeRowID(t *testing.T) int64 {
	t.Helper()
	var ids []int64
	rows, err := r.pool.Query(context.Background(), "select id from outbox where kind = 'notice' order by id")
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	}
	if err != nil || len(ids) != 1 {
		t.Fatalf("the outbox queues the notice rows %v (%v); want the one copy. The outbox log:\n%s", ids, err, r.logs.String())
	}
	return ids[0]
}

// closedChildDrops answers, by row, the reason of each closed-child notice row the outbox finished
// without publishing, from the fields of its JSON log lines.
func (r closedReholdRig) closedChildDrops(t *testing.T) map[int64]string {
	t.Helper()
	drops := map[int64]string{}
	for _, line := range strings.Split(r.logs.String(), "\n") {
		var entry map[string]json.RawMessage
		if strings.TrimSpace(line) == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("read the outbox log line %q: %v", line, err)
		}
		var msg, reason string
		var row int64
		if json.Unmarshal(entry["msg"], &msg) != nil || msg != closedChildNoticeDropped {
			continue
		}
		if err := errors.Join(json.Unmarshal(entry["row"], &row), json.Unmarshal(entry["reason"], &reason)); err != nil {
			t.Fatalf("read the row and reason of the drop %q: %v", line, err)
		}
		drops[row] = reason
	}
	return drops
}

// TestTheClosedChildPublishKeepsItsKeyWithTheOfferedNotice: before the closed-child check notice
// goes out, its published key is kept with the notice as the composition offered it, its proof and
// its issue included, since the plain notice the publish carries holds neither and the row is gone
// once published. The key's own row holds it, so it lives and is pruned as the key is.
func TestTheClosedChildPublishKeepsItsKeyWithTheOfferedNotice(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	notice := rig.offer(t)
	sent := rig.publishOnce(t, 1)
	original, _, _, _ := record.ParseOutboxKey(sent.key)
	payload := rig.keptNotice(t, sent.key)
	var kept struct {
		Issue  string          `json:"issue"`
		Notice json.RawMessage `json:"notice"`
	}
	if err := json.Unmarshal([]byte(payload), &kept); err != nil || kept.Issue != closedReholdChild {
		t.Fatalf("the key %s is kept with %q (%v); want the closed-child check notice of %s", sent.key, payload, err, closedReholdChild)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: original, Kind: record.OutboxKindNotice, Issue: kept.Issue, Payload: kept.Notice})
	offered, ok := decoded.(record.ClosedChildCheckNotice)
	if err != nil || !ok || offered.Proof != closedReholdProof || !reflect.DeepEqual(offered.Notice, notice) {
		t.Fatalf("the key %s is kept with %+v (%v); want the notice %+v with its proof %+v as offered", sent.key, decoded, err, notice, closedReholdProof)
	}
}

// TestAnOrdinaryNoticeOfTheClosedChildKeepsItsKeyBeforeItsPublish is the sibling of the test above:
// an ordinary notice's published key is kept before it goes out, which shows the read sees a kept key.
func TestAnOrdinaryNoticeOfTheClosedChildKeepsItsKeyBeforeItsPublish(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offerOrdinary(t)
	sent := rig.publishOnce(t, 1)
	if kept, err := store.PublishedNoticeKeyKept(context.Background(), rig.pool, sent.key); err != nil || !kept {
		t.Fatalf("the ordinary notice's key %s is kept %t (%v); want it kept before its publish", sent.key, kept, err)
	}
}

// TestTheCopyCarriesTheOfferedProofWhileDispatchIsDownAndTheChildMoved: the exception is handled from
// the daemon's own store alone. With Dispatch down and the child moved under another parent after
// the publish, the copy is queued with the proof as it was offered, its parent, parent task and tree
// included, under the original row's key: nothing is read again from Dispatch or from the child's
// ancestry as it stands now.
func TestTheCopyCarriesTheOfferedProofWhileDispatchIsDownAndTheChildMoved(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	notice := rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.moveChild(t)
	rig.runner.dispatch = closedReholdDownBoard{rig.runner.dispatch.(*closedReholdBoard)}
	rig.except(t, sent)
	original, _, _, _ := record.ParseOutboxKey(sent.key)
	copies := rig.closedCopies(t)
	if len(copies) != 1 || copies[0].Proof != closedReholdProof || copies[0].Reason != notice.Reason ||
		copies[0].Resends != 1 || copies[0].ResendOf != original {
		t.Fatalf("with Dispatch down and the child moved the exception queued %+v; want one copy of row %d with the offered proof %+v. The outbox log:\n%s",
			copies, original, closedReholdProof, rig.logs.String())
	}
}

// TestAnOrdinaryNoticeIsQueuedAgainWhileDispatchIsDownAndTheChildMoved is the sibling of the test
// above: the same exception of an ordinary notice, with Dispatch down and the child moved, is
// queued again, which shows neither stops the exception path.
func TestAnOrdinaryNoticeIsQueuedAgainWhileDispatchIsDownAndTheChildMoved(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	notice := rig.offerOrdinary(t)
	sent := rig.publishOnce(t, 1)
	rig.moveChild(t)
	rig.runner.dispatch = closedReholdDownBoard{rig.runner.dispatch.(*closedReholdBoard)}
	rig.except(t, sent)
	original, _, _, _ := record.ParseOutboxKey(sent.key)
	if copies := rig.ordinaryCopies(t); len(copies) != 1 || copies[0].Kind != notice.Kind || copies[0].Resends != 1 || copies[0].ResendOf != original {
		t.Fatalf("with Dispatch down and the child moved the exception queued %+v; want one copy of row %d", copies, original)
	}
}

// TestTheCopyOfAMovedChildIsDroppedAtItsDelivery: the copy of a child moved after the publish keeps
// the offered proof, so its delivery checks that proof as the original's would have been checked,
// and drops it: the copy reaches no architect of the child's new place. Its sibling is the
// reproduction, where the copy of a child that did not move is published again.
func TestTheCopyOfAMovedChildIsDroppedAtItsDelivery(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.moveChild(t)
	rig.except(t, sent)
	if copies := rig.closedCopies(t); len(copies) != 1 {
		t.Fatalf("the exception queued %+v; want the one copy whose delivery this tests. The outbox log:\n%s", copies, rig.logs.String())
	}
	copied := rig.noticeRowID(t)
	if err := rig.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if _, delivered := rig.publisher.snapshot(); len(delivered) != 1 || outboxRows(t, rig.pool) != 0 ||
		rig.closedChildDrops(t)[copied] != closedChildNoticeChangedLocal {
		t.Fatalf("the copy row %d of the moved child published %+v and left %d rows, dropped %v; want it dropped as a changed local child. The outbox log:\n%s",
			copied, delivered, outboxRows(t, rig.pool), rig.closedChildDrops(t), rig.logs.String())
	}
}

// TestTheClosedChildCopyWaitsOutADispatchOutageAndThenPublishes: the copy's delivery reads Dispatch
// as the original's did. While Dispatch is down the copy stays queued and nothing is published; once
// Dispatch answers, the copy is published to the architect under the original row's key.
func TestTheClosedChildCopyWaitsOutADispatchOutageAndThenPublishes(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.except(t, sent)
	if copies := rig.closedCopies(t); len(copies) != 1 {
		t.Fatalf("the exception queued %+v; want the one copy whose delivery this tests. The outbox log:\n%s", copies, rig.logs.String())
	}
	board := rig.runner.dispatch.(*closedReholdBoard)
	rig.runner.dispatch = closedReholdDownBoard{board}
	if err := rig.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if _, delivered := rig.publisher.snapshot(); len(delivered) != 1 || len(rig.closedCopies(t)) != 1 {
		t.Fatalf("with Dispatch down the copy published %+v and the outbox holds %+v; want the copy kept and nothing published", delivered, rig.queued(t))
	}
	rig.runner.dispatch = board
	if _, err := rig.pool.Exec(context.Background(), `update outbox set next_at = now() where kind = 'notice'`); err != nil {
		t.Fatalf("let the copy's backoff go: %v", err)
	}
	if resent := rig.publishOnce(t, 2); resent.key != sent.key {
		t.Fatalf("once Dispatch answers the copy went out under %q; want the original row's key %s", resent.key, sent.key)
	}
}

// exceptRepeatedly hands the outbox the exception of the publish sent twice in turn and then twice
// at once, as a listener that reports one failed forward more than once does.
func (r closedReholdRig) exceptRepeatedly(t *testing.T, sent outboxPublish) {
	t.Helper()
	r.except(t, sent)
	r.except(t, sent)
	envelope := laneReport{"evt-exception", "delivery_failed", sent.topic, sent.message, sent.payload, sent.key, "ses_live"}.envelope(t)
	var wg sync.WaitGroup
	failed := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			failed <- r.runner.rehold(context.Background(), envelope)
		}()
	}
	wg.Wait()
	close(failed)
	for err := range failed {
		if err != nil {
			t.Fatalf("handle a repeated exception of the publish under %s: %v", sent.key, err)
		}
	}
}

// TestASecondExceptionForOneClosedChildKeyQueuesNoSecondCopy: one failed forward reported four
// times, twice in turn and twice at once, queues one copy of the closed-child check notice: one
// effective notice for one attempt.
func TestASecondExceptionForOneClosedChildKeyQueuesNoSecondCopy(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.exceptRepeatedly(t, sent)
	if copies := rig.closedCopies(t); len(copies) != 1 || copies[0].Proof != closedReholdProof || copies[0].Resends != 1 {
		t.Fatalf("four reports of one failed forward under %s queued %+v; want one copy with the offered proof. The outbox log:\n%s",
			sent.key, copies, rig.logs.String())
	}
}

// TestASecondExceptionForOneOrdinaryKeyQueuesNoSecondCopy is the sibling of the test above: an
// ordinary notice's failed forward reported four times queues one copy, and the test counts it.
func TestASecondExceptionForOneOrdinaryKeyQueuesNoSecondCopy(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offerOrdinary(t)
	sent := rig.publishOnce(t, 1)
	rig.exceptRepeatedly(t, sent)
	if copies := rig.ordinaryCopies(t); len(copies) != 1 || copies[0].Resends != 1 {
		t.Fatalf("four reports of one failed forward under %s queued %+v; want one copy", sent.key, copies)
	}
}

// TestAnAlteredAttemptCountMintsNoClosedChildCopyBeyondTheMarkedOnes: the count of copies a copy
// names comes from the copies the outbox already queued for the row, not from the count the
// exception's payload claims. After the first copy, an exception that claims attempt 0 again, one
// that skips ahead, one past the cap and one below zero queue nothing; the next attempts queue the
// second and third copies, and the cap then holds at three.
func TestAnAlteredAttemptCountMintsNoClosedChildCopyBeyondTheMarkedOnes(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.attempt(t, sent, 0)
	if got := resendsOf(rig.closedCopies(t)); !slices.Equal(got, []int{1}) {
		t.Fatalf("the exception of the first publish queued copies counted %v; want the first copy. The outbox log:\n%s", got, rig.logs.String())
	}
	for _, altered := range []int{0, 2, 9, -1} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("the exception that claims attempt %d of the publish under %s panicked: %v", altered, sent.key, p)
				}
			}()
			rig.attempt(t, sent, altered)
		}()
		if got := resendsOf(rig.closedCopies(t)); !slices.Equal(got, []int{1}) {
			t.Fatalf("an exception that claims attempt %d after the first copy left copies counted %v; want the first copy alone", altered, got)
		}
	}
	for _, next := range []int{1, 2, 3, 3} {
		rig.attempt(t, sent, next)
	}
	if got := resendsOf(rig.closedCopies(t)); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("the next attempts after the first copy left copies counted %v; want the three copies of the cap and no more. The outbox log:\n%s",
			got, rig.logs.String())
	}
}

// TestARepeatedAttemptCountOfAnOrdinaryNoticeMintsNoSecondCopy is the sibling of the test above: an
// ordinary notice's attempt reported again queues no second copy of it, and its next attempt queues
// the next copy, which shows the test sees each copy the exception path queues.
func TestARepeatedAttemptCountOfAnOrdinaryNoticeMintsNoSecondCopy(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offerOrdinary(t)
	sent := rig.publishOnce(t, 1)
	for _, n := range []int{0, 0, 1} {
		rig.attempt(t, sent, n)
	}
	counts := []int{}
	for _, copied := range rig.ordinaryCopies(t) {
		counts = append(counts, copied.Resends)
	}
	if !slices.Equal(counts, []int{1, 2}) {
		t.Fatalf("attempts 0, 0 and 1 of the ordinary notice left copies counted %v; want the first and the second copy", counts)
	}
}

// TestANegativeAttemptCountOfAnOrdinaryNoticeQueuesNoCopy: an exception whose payload claims attempt
// -1 of an ordinary notice queues nothing, and the exception path does not panic on it: the count
// indexes the re-hold delays.
func TestANegativeAttemptCountOfAnOrdinaryNoticeQueuesNoCopy(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offerOrdinary(t)
	sent := rig.publishOnce(t, 1)
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("the exception that claims attempt -1 of the publish under %s panicked: %v", sent.key, p)
			}
		}()
		rig.attempt(t, sent, -1)
	}()
	if copies := rig.ordinaryCopies(t); len(copies) != 0 {
		t.Fatalf("the exception that claims attempt -1 queued %+v; want nothing", copies)
	}
}

// TestAClosedChildExceptionWithinTheKeysLifetimeIsHeldAgain: an exception 71 hours after the last
// publish, within the 72 hours a kept notice can be re-held, queues the copy with the offered proof.
func TestAClosedChildExceptionWithinTheKeysLifetimeIsHeldAgain(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.ageKey(t, sent.key, 71*time.Hour)
	rig.except(t, sent)
	if copies := rig.closedCopies(t); len(copies) != 1 || copies[0].Proof != closedReholdProof {
		t.Fatalf("an exception 71 hours after the publish under %s queued %+v; want the one copy with the offered proof", sent.key, copies)
	}
}

// TestAClosedChildExceptionPastTheKeysLifetimeQueuesNoCopy is the sibling of the test above: an
// exception 73 hours after the last publish, past the key's lifetime, queues nothing.
func TestAClosedChildExceptionPastTheKeysLifetimeQueuesNoCopy(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.ageKey(t, sent.key, 73*time.Hour)
	rig.except(t, sent)
	if copies := rig.closedCopies(t); len(copies) != 0 {
		t.Fatalf("an exception 73 hours after the publish under %s queued %+v; want nothing past the key's lifetime", sent.key, copies)
	}
}

// TestAnExceptionWhoseBodyDiffersFromTheKeptNoticeQueuesNoCopy: the exception is the daemon's own
// only where it carries the notice kept with its key for the issue kept with it. Under the kept key,
// an exception with another reason, one that carries a proof of its own, and one whose summary names
// another issue queue nothing; the exception as Envoy sent it then queues the copy with the kept
// proof, which shows the test sees a copy.
func TestAnExceptionWhoseBodyDiffersFromTheKeptNoticeQueuesNoCopy(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	notice := rig.offer(t)
	sent := rig.publishOnce(t, 1)
	if rig.keptNotice(t, sent.key) == "" {
		t.Fatalf("UNKNOWN: the key %s is kept with no notice, so no body can differ from it", sent.key)
	}
	altered := notice
	altered.Reason = "Dispatch recorded failure of another check."
	rig.exceptAs(t, sent, sent.message, altered)
	rig.exceptAs(t, sent, sent.message, map[string]any{"kind": notice.Kind, "role": notice.Role, "reason": notice.Reason,
		"closed_child": map[string]any{"parent": "LEGION-9", "parent_task": "other", "tree": "LEGION-9", "generation": 1,
			"close_event": 31, "close_seq": 2, "result_event": 32, "result_seq": 3, "result_id": closedReholdResult}})
	rig.exceptAs(t, sent, strings.Replace(sent.message, closedReholdChild, "LEGION-9", 1), sent.payload)
	if copies := rig.closedCopies(t); len(copies) != 0 {
		t.Fatalf("exceptions under %s whose body is not the kept notice queued %+v; want nothing. The outbox log:\n%s", sent.key, copies, rig.logs.String())
	}
	rig.except(t, sent)
	if copies := rig.closedCopies(t); len(copies) != 1 || copies[0].Proof != closedReholdProof {
		t.Fatalf("the exception as Envoy sent it under %s queued %+v; want the one copy with the kept proof", sent.key, copies)
	}
}

// ageCopy moves the mark of copy n of the sent publish's row back by age, as if the exception that
// queued the copy came that long ago: the exception path writes the mark (reholdMark of the count the
// copy copies from) in the transaction that queues the copy.
func (r closedReholdRig) ageCopy(t *testing.T, sent outboxPublish, n int, age time.Duration) {
	t.Helper()
	original, _, _, _ := record.ParseOutboxKey(sent.key)
	mark := reholdMark(record.OutboxKey(original), n-1)
	moved, err := r.pool.Exec(context.Background(), `update processed_events set processed_at = processed_at - make_interval(secs => $2)
		where source = $3 and event_id = $1`, mark, age.Seconds(), reholdMarks)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("UNKNOWN: moved %d marks %s back %s (%v); want the copy's one mark, so the age tests nothing", moved.RowsAffected(), mark, age, err)
	}
}

// strandedCopy queues the first copy of the closed-child check notice, takes Dispatch down for good,
// so no delivery of the copy can read its proof, and ages the copy by age. It answers the copy's row.
func (r closedReholdRig) strandedCopy(t *testing.T, age time.Duration) int64 {
	t.Helper()
	r.offer(t)
	sent := r.publishOnce(t, 1)
	r.except(t, sent)
	copied := r.noticeRowID(t)
	r.runner.dispatch = closedReholdDownBoard{r.runner.dispatch.(*closedReholdBoard)}
	r.ageCopy(t, sent, 1, age)
	if _, err := r.pool.Exec(context.Background(), `update outbox set next_at = now() where kind = 'notice'`); err != nil {
		t.Fatalf("let the copy's wait go: %v", err)
	}
	if err := r.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	return copied
}

// TestAClosedChildCopyThatNeverReachesItsArchitectLapsesAfterItsSeventyTwoHours: a copy whose
// delivery never succeeds, here because Dispatch never answers the reads of its proof (an ancestor
// architect that never runs, or a holder that never answers, hold it the same way), is dropped
// unpublished at its first attempt past 72 hours from the exception that queued it, before any read.
// So every copy ends within its 72 hours and one retry's wait, and none holds the way back of
// 20261228153522 for ever.
func TestAClosedChildCopyThatNeverReachesItsArchitectLapsesAfterItsSeventyTwoHours(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	copied := rig.strandedCopy(t, 73*time.Hour)
	if _, delivered := rig.publisher.snapshot(); len(delivered) != 1 || outboxRows(t, rig.pool) != 0 ||
		rig.closedChildDrops(t)[copied] != closedChildNoticeCopyLapsed {
		t.Fatalf("the copy row %d queued 73 hours ago published %+v and left %d rows, dropped %v; want it dropped as lapsed. The outbox log:\n%s",
			copied, delivered, outboxRows(t, rig.pool), rig.closedChildDrops(t), rig.logs.String())
	}
}

// TestAClosedChildCopyThatNeverReachesItsArchitectStaysQueuedWithinItsSeventyTwoHours is the sibling
// of the test above: the same copy 71 hours after the exception stays queued for its next attempt,
// and nothing is published or dropped, which shows the test sees a copy the lifetime keeps.
func TestAClosedChildCopyThatNeverReachesItsArchitectStaysQueuedWithinItsSeventyTwoHours(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	copied := rig.strandedCopy(t, 71*time.Hour)
	if _, delivered := rig.publisher.snapshot(); len(delivered) != 1 || len(rig.closedCopies(t)) != 1 || len(rig.closedChildDrops(t)) != 0 {
		t.Fatalf("the copy row %d queued 71 hours ago published %+v, left %+v queued and dropped %v; want it kept and nothing dropped. The outbox log:\n%s",
			copied, delivered, rig.queued(t), rig.closedChildDrops(t), rig.logs.String())
	}
}
