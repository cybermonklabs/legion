package daemon

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A probe of Sol's KEY_COMMITTED finding on PR 17697: the first keyed attempt of an approved handover
// lost Dispatch's answer, Dispatch committed the write, and the retry is answered KEY_COMMITTED. The
// retry should land the own write at the daemon's own todo event past the reading.
func TestProbeKeyCommittedLandsAtTheDaemonsOwnEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, client, row, runner := probeKeyRunner(t)
	lost := errors.New("the reply to the status write was lost")
	client.lose = lost
	if err := runner.execute(ctx, row); !errors.Is(err, lost) {
		t.Fatalf("premise: the first attempt returned %v, want the lost reply", err)
	}
	client.committed = true
	client.events = append(client.events, issueEvent(probeKeyIssue, 4, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(probeKeyIssue)},
		map[string]any{"key": probeKeyIssue, "title": probeKeyIssue, "status": "todo", "rank": "A", "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}}))
	err := runner.execute(ctx, row)
	landed := probeKeyLandings(t, pool)
	if err != nil || !slices.Equal(client.statuses, []string{"todo"}) || !maps.Equal(landed, map[int64]int64{3: 4}) {
		t.Fatalf("KEY_COMMITTED retry: execute = %v, status writes = %v, keys sent = %v, own writes read and landed at %v; want nil, [todo] and map[3:4]",
			err, client.statuses, client.keys, landed)
	}
}

// A probe of the same finding before Dispatch shows any event past the reading: the retry cannot
// know where the committed write landed, so it should keep the row.
func TestProbeKeyCommittedKeepsTheRowBeforeItsEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, client, row, runner := probeKeyRunner(t)
	lost := errors.New("the reply to the status write was lost")
	client.lose = lost
	if err := runner.execute(ctx, row); !errors.Is(err, lost) {
		t.Fatalf("premise: the first attempt returned %v, want the lost reply", err)
	}
	client.committed = true
	err := runner.execute(ctx, row)
	landed := probeKeyLandings(t, pool)
	if err == nil || permanentRefusal(row, err) || !maps.Equal(landed, map[int64]int64{3: 0}) {
		t.Fatalf("KEY_COMMITTED retry with no event past the reading: execute = %v, keys sent = %v, own writes read and landed at %v; want an error that keeps the row and map[3:0]",
			err, client.keys, landed)
	}
}

// A probe of Sol's KEY_REUSED finding on PR 17697: an edit moves the root past the reading before the
// keyed write reaches Dispatch, which refuses it as changed and keeps that refusal under the key. The
// retry at the new reading should send a key of its own and write the approved todo.
func TestProbeKeyReusedWritesUnderANewKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, client, row, runner := probeKeyRunner(t)
	client.editFirst = true
	err := runner.execute(ctx, row)
	landed := probeKeyLandings(t, pool)
	if err != nil || !slices.Equal(client.statuses, []string{"todo"}) || len(client.keys) != 2 || client.keys[0] == client.keys[1] || !maps.Equal(landed, map[int64]int64{4: 5}) {
		t.Fatalf("KEY_REUSED: execute = %v, status writes = %v, keys sent = %v, own writes read and landed at %v; want nil, [todo], two different keys and map[4:5]",
			err, client.statuses, client.keys, landed)
	}
}

const probeKeyIssue = "LEGION-208"

func probeKeyRunner(t *testing.T) (*store.Pool, *probeKeyDispatch, record.OutboxRow, *outbox) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	client := &probeKeyDispatch{approvalStatusDispatch: approvalBoard(probeKeyIssue, "the-spec", "the-spec", "smoke", false), answers: map[string]dispatch.Issue{}, refused: map[string]int64{}}
	write := record.PersonHandoverStatusWrite("todo", "backlog")
	write.ApprovalSeq = 3
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, probeKeyIssue, write, time.Now()))
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	return pool, client, row, runner
}

func probeKeyLandings(t *testing.T, pool *store.Pool) map[int64]int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select reading_seq, landed_seq from own_write_askers where issue = $1`, probeKeyIssue)
	if err != nil {
		t.Fatalf("read the own writes: %v", err)
	}
	landed := map[int64]int64{}
	var reading, at int64
	if _, err := pgx.ForEachRow(rows, []any{&reading, &at}, func() error { landed[reading] = at; return nil }); err != nil {
		t.Fatalf("read the own writes: %v", err)
	}
	return landed
}

type probeKeyDispatch struct {
	*approvalStatusDispatch
	answers   map[string]dispatch.Issue
	refused   map[string]int64
	keys      []string
	lose      error
	committed bool
	editFirst bool
}

func (d *probeKeyDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, key string) (dispatch.Issue, error) {
	d.keys = append(d.keys, key)
	if answer, took := d.answers[key]; took {
		if d.committed {
			return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Message: "the key's write landed, and its answer is lost", Echoed: true}
		}
		return answer, nil
	}
	if expected, refused := d.refused[key]; refused {
		if expected != issue.LastSeq {
			return dispatch.Issue{}, &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: dispatch.IdempotencyKeyReused, Message: "the key was used for another request", Echoed: true}
		}
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed", Echoed: true, Replayed: true}
	}
	if d.editFirst {
		d.editFirst = false
		d.issue.LastSeq++
		d.events = append(d.events, issueEvent(d.issue.Key, d.issue.LastSeq, "issue.updated", dispatch.Actor{Kind: "user", ID: "an-editor"},
			map[string]any{"key": d.issue.Key, "title": "an edited title", "status": d.issue.Status, "changed": []string{"title"}}))
	}
	if issue.LastSeq != d.issue.LastSeq {
		d.refused[key] = issue.LastSeq
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed", Echoed: true}
	}
	answer, err := d.approvalStatusDispatch.SetStatusAtKeyed(ctx, issue, status, key)
	if err != nil {
		return answer, err
	}
	d.answers[key] = answer
	if err := d.lose; err != nil {
		d.lose = nil
		return dispatch.Issue{}, err
	}
	return answer, nil
}
