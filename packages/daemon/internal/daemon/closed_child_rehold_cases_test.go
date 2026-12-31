package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The cases of the closed-child check notice, in the rig of closed_child_rehold_repro_test.go: the
// notice kept with the published key, the stored notice of its publish, and a copy that an earlier
// release queued, whose child moved, whose Dispatch reads fail, or whose 72 hours ended.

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

// queueCopy queues copy n of the closed-child check notice sent, as the earlier release that made such
// copies wrote it: with the original row's proof, created_at and refusals, and in one transaction
// with the mark of the copy it was made from, whose stored form is spelled out here. It answers the
// copy's row.
func (r closedReholdRig) queueCopy(t *testing.T, sent outboxPublish, n int) int64 {
	t.Helper()
	original, createdAt, refusals, ok := record.ParseOutboxKey(sent.key)
	if !ok {
		t.Fatalf("UNKNOWN: the key %q names no outbox row to copy", sent.key)
	}
	row := mustOutboxRow(t, closedReholdChild, record.ClosedChildCheckNotice{Notice: record.Notice{Kind: record.ClosedCheckFailedNotice,
		Role: claim.RoleArchitect, Reason: closedReholdReason, Resends: n, ResendOf: original}, Proof: closedReholdProof}, time.Now())
	row.CreatedAt, row.Refusals = createdAt, refusals
	var id int64
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('envoy-exception', $1)`,
			fmt.Sprintf("legion-outbox:%d#%d", original, n-1)); err != nil {
			return err
		}
		var err error
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue copy %d of row %d: %v", n, original, err)
	}
	return id
}

// counted answers the publish sent as its copy n was published: the same notice, counted as n copies.
func counted(t *testing.T, sent outboxPublish, n int) outboxPublish {
	t.Helper()
	notice, ok := sent.payload.(record.Notice)
	if !ok {
		t.Fatalf("UNKNOWN: the publish under %s carried %+v, not a notice, so no copy of it can be named", sent.key, sent.payload)
	}
	notice.Resends = n
	sent.payload = notice
	return sent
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

// TestAStoredNoticeEndsAClosedChildCheckNoticeOnlyAsItsKeyKeepsIt: a stored notice is about the
// daemon's own closed-child check notice only where it carries the notice kept with its key, for the
// issue kept with it. It is read from the daemon's own store alone: Dispatch is down and the child has
// moved under another parent since the publish. The notice as it was published is the control.
func TestAStoredNoticeEndsAClosedChildCheckNoticeOnlyAsItsKeyKeepsIt(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	notice := rig.offer(t)
	sent := rig.publishOnce(t, 1)
	original, _, _, _ := record.ParseOutboxKey(sent.key)
	if rig.keptNotice(t, sent.key) == "" {
		t.Fatalf("UNKNOWN: the key %s is kept with no notice, so no body can differ from it", sent.key)
	}
	rig.moveChild(t)
	rig.runner.dispatch = closedReholdDownBoard{rig.runner.dispatch.(*closedReholdBoard)}
	otherReason := notice
	otherReason.Reason = "Dispatch recorded failure of another check."
	ownProof := map[string]any{"kind": notice.Kind, "role": notice.Role, "reason": notice.Reason,
		"closed_child": map[string]any{"parent": "LEGION-9", "parent_task": "other", "tree": "LEGION-9", "generation": 1,
			"close_event": 31, "close_seq": 2, "result_event": 32, "result_seq": 3, "result_id": closedReholdResult}}
	for i, tc := range []struct {
		name string
		edit func(*outboxPublish)
		ends bool
	}{
		{"another reason", func(sent *outboxPublish) { sent.payload = otherReason }, false},
		{"a proof of its own", func(sent *outboxPublish) { sent.payload = ownProof }, false},
		{"a summary of another issue", func(sent *outboxPublish) {
			sent.message = strings.Replace(sent.message, closedReholdChild, "LEGION-9", 1)
		}, false},
		{"a key that names no time", func(sent *outboxPublish) { sent.key = fmt.Sprintf("legion-outbox:%d", original) }, false},
		{"the notice as it was published", func(*outboxPublish) {}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			altered := sent
			tc.edit(&altered)
			if ended := endsForItsStoredNotice(t, rig.runner, fmt.Sprintf("a-stored-notice-%d", i), expiryOf(t, altered)); ended != tc.ends {
				t.Fatalf("the stored notice ended the closed-child check notice = %t, want %t", ended, tc.ends)
			}
		})
	}
}

// TestAStoredNoticeEndsOnlyACopyOfAClosedChildCheckNoticeThatWasQueued: the count of copies that a
// stored notice names is one the daemon queued only where the mark of that copy is there. With one
// copy queued, the original and that copy end, and a count that skips ahead, one past the most copies
// a notice had and one below zero end nothing. Before the copy, its count ends nothing either.
func TestAStoredNoticeEndsOnlyACopyOfAClosedChildCheckNoticeThatWasQueued(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	if endsForItsStoredNotice(t, rig.runner, "before-the-copy", expiryOf(t, counted(t, sent, 1))) {
		t.Fatal("a stored notice counted as the first copy ended a notice before that copy was queued, want none")
	}
	rig.queueCopy(t, sent, 1)
	for _, tc := range []struct {
		count int
		ends  bool
	}{{0, true}, {1, true}, {2, false}, {9, false}, {-1, false}} {
		if ended := endsForItsStoredNotice(t, rig.runner, fmt.Sprintf("counted-%d", tc.count), expiryOf(t, counted(t, sent, tc.count))); ended != tc.ends {
			t.Errorf("a stored notice counted as %d copies ended a notice = %t after the first copy, want %t", tc.count, ended, tc.ends)
		}
	}
}

// TestAStoredNoticeEndsAClosedChildCheckNoticeWithinItsKeysLifetime: the key is kept with its notice
// for 7 days from the last publish, so a stored notice 167 hours after it ends the notice, and one 169
// hours after it ends nothing.
func TestAStoredNoticeEndsAClosedChildCheckNoticeWithinItsKeysLifetime(t *testing.T) {
	t.Parallel()
	for age, ends := range map[time.Duration]bool{167 * time.Hour: true, 169 * time.Hour: false} {
		t.Run(age.String(), func(t *testing.T) {
			t.Parallel()
			rig := newClosedReholdRig(t)
			rig.offer(t)
			sent := rig.publishOnce(t, 1)
			rig.ageKey(t, sent.key, age)
			if ended := endsForItsStoredNotice(t, rig.runner, "a-stored-notice", expiryOf(t, sent)); ended != ends {
				t.Fatalf("a stored notice %s after the publish under %s ended the notice = %t, want %t", age, sent.key, ended, ends)
			}
		})
	}
}

// TestTheCopyOfAMovedChildIsDroppedAtItsDelivery: the copy of a child moved after the publish keeps
// the offered proof, so its delivery checks that proof as the original's would have been checked,
// and drops it: the copy reaches no architect of the child's new place. Its sibling is
// TestACopyOfAClosedChildCheckNoticeGoesOutUnderItsRowsKey, where the child did not move.
func TestTheCopyOfAMovedChildIsDroppedAtItsDelivery(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.offer(t)
	sent := rig.publishOnce(t, 1)
	rig.moveChild(t)
	copied := rig.queueCopy(t, sent, 1)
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
	rig.queueCopy(t, sent, 1)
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

// ageCopy moves the mark of copy n of the sent publish's row back by age, as if the copy, which was
// queued with it, was queued that long ago.
func (r closedReholdRig) ageCopy(t *testing.T, sent outboxPublish, n int, age time.Duration) {
	t.Helper()
	original, _, _, _ := record.ParseOutboxKey(sent.key)
	mark := fmt.Sprintf("legion-outbox:%d#%d", original, n-1)
	moved, err := r.pool.Exec(context.Background(), `update processed_events set processed_at = processed_at - make_interval(secs => $2)
		where source = 'envoy-exception' and event_id = $1`, mark, age.Seconds())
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
	copied := r.queueCopy(t, sent, 1)
	r.runner.dispatch = closedReholdDownBoard{r.runner.dispatch.(*closedReholdBoard)}
	r.ageCopy(t, sent, 1, age)
	if err := r.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	return copied
}

// TestAClosedChildCopyThatNeverReachesItsArchitectLapsesAfterItsSeventyTwoHours: a copy whose
// delivery never succeeds, here because Dispatch never answers the reads of its proof (an ancestor
// architect that never runs, or a holder that never answers, hold it the same way), is dropped
// unpublished at its first attempt past 72 hours from the time it was queued, before any read.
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
// of the test above: the same copy 71 hours after it was queued stays there for its next attempt,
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
