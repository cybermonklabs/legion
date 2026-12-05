package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The read runs before the fact lock. Move the record there, after the executor's own reads
// (including its delivery-time fence check), but before any handler can apply the answer.
type outboxReplyRace struct {
	*outboxFactHandler
	move func()
}

func (r outboxReplyRace) ReadFact(ctx context.Context, _ store.TxPool, _ intake.Fact) context.Context {
	r.move()
	return ctx
}

func TestOutboxStatusReplyRefusesAnEarlierReturnAtCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded bool
		replyKey string
		call     string
		apply    func(*outbox, context.Context, record.OutboxRow, record.StatusWrite, dispatch.Issue) error
	}{
		{name: "call-fenced plain write", recorded: true, call: string(intake.SetStatusCall), apply: (*outbox).applyOwnWrite},
		{name: "option entry of a recorded issue", recorded: true, replyKey: "LEGION-209", apply: applyOptionReply},
		{name: "option entry of an unrecorded issue", apply: applyOptionReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := checkRoot()
			written := dispatch.Issue{Key: root.Key, Status: "todo", LastSeq: 10}
			if tc.recorded {
				putOutboxIssue(t, pool, records, root)
			}
			if tc.replyKey != "" {
				child := checkRoot()
				child.Key = tc.replyKey
				putOutboxIssue(t, pool, records, child)
				written.Key = child.Key
			}
			row := record.OutboxRow{ID: 7, Issue: root.Key}
			write := record.StatusWrite{Kind: record.OrdinaryStatusRow, Generation: 1, Entry: 1, Call: tc.call}
			if tc.call != "" {
				write.ObservedSeq = 9
			}
			moved := false
			facts := outboxReplyRace{outboxFactHandler: &outboxFactHandler{}, move: func() {
				moved = true
				putOutboxIssue(t, pool, records, root)
				if _, err := pool.Exec(t.Context(), `update issues set returns = 1 where key = $1`, root.Key); err != nil {
					t.Fatal(err)
				}
			}}
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatchProject: "LEGION", handlers: []intake.Handler{facts}}
			if err := tc.apply(runner, t.Context(), row, write, written); err != nil {
				t.Fatal(err)
			}
			if !moved {
				t.Fatal("the status reply did not reach fact intake")
			}
			if got := facts.facts(); len(got) != 0 {
				t.Errorf("a reply from before the return applied %+v, want no fact", got)
			}
			// The actual event is not an outbox effect and is still eligible to apply.
			if _, err := intake.ApplyFact(t.Context(), pool, "dispatch", "own-status-event", intake.OwnStatusWrite(written, "", ""), facts.outboxFactHandler); err != nil {
				t.Fatal(err)
			}
			if got := facts.facts(); len(got) != 1 {
				t.Errorf("the Dispatch event after the stale reply: saw %d facts in total, want one", len(got))
			}
		})
	}
}

func applyOptionReply(runner *outbox, ctx context.Context, row record.OutboxRow, write record.StatusWrite, written dispatch.Issue) error {
	return runner.applyEntries(ctx, row, "option", write, []dispatch.StatusChangeEntry{{Key: written.Key, Issue: &written}})
}

func TestOutboxCloseRefusalCarriesItsRowsReturnCount(t *testing.T) {
	t.Parallel()
	write := record.CloseStatusWrite("done", "retro", "", 2)
	write.Generation, write.Entry = 2, 3
	row := mustOutboxRow(t, "LEGION-208", write, time.Now())
	row.Returns = 5
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	if got := (closeRule{}).parentRuleFact(row, payload.(record.StatusWrite), nil, nil).(intake.CloseRefused); got.Returns != row.Returns {
		t.Fatalf("refusal carries %d returns, want %d from the row", got.Returns, row.Returns)
	}
}

func TestOutboxStatusSettleDoesNotTellOfARefusalFromBeforeTheReturn(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-33", "LEGION-36"
	row, records := movedRow(t, root, child, "in_progress", []record.Issue{
		{Key: root, Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: child, Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	}, refusedForGood)
	row.runner.dispatch = &raisingDispatch{movedDispatch: row.runner.dispatch.(*movedDispatch), raise: func() {
		if _, err := row.pool.Exec(t.Context(), `update issues set returns = returns + 1 where key = $1`, root); err != nil {
			t.Fatal(err)
		}
	}}
	row.run()
	if got := recordOf(t, row.pool, records, root); got.Status != "backlog" || got.Returns != 1 {
		t.Errorf("root after refusal: status %s, returns %d; want backlog at one return", got.Status, got.Returns)
	}
	if got := recordOf(t, row.pool, records, child); got.Status != "in_progress" {
		t.Errorf("child after settle: status %s; want in_progress", got.Status)
	}
	if got := noticesOfKind(t, row.pool, root, "message-refused"); len(got) != 0 {
		t.Errorf("settle queued a notice from before the return: %+v", got)
	}
}

func TestOutboxRunFencedFactsRefuseAnEarlierRunAtCommit(t *testing.T) {
	t.Parallel()
	for _, kind := range []record.OutboxKind{record.OutboxKindGateSeed, record.OutboxKindCheckLook, record.OutboxKindCheckWake, record.OutboxKindCheckBound} {
		t.Run(string(kind), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := checkRoot()
			putOutboxIssue(t, pool, records, root)
			check := openCheck(root, "a1b2c3d4")
			putProductionCheck(t, pool, records, check)
			var payload record.OutboxPayload
			switch kind {
			case record.OutboxKindGateSeed:
				payload = record.GateSeed{Generation: 1, ArtifactID: "artifact-208", Version: 3}
			case record.OutboxKindCheckLook:
				payload = record.CheckLook{Generation: 1, Look: 1, OpenedAt: check.OpenedAt}
			case record.OutboxKindCheckWake:
				payload = record.CheckWakeDue{Generation: 1, Look: 1, OpenedAt: check.OpenedAt, Reason: "the tester's own wake"}
			case record.OutboxKindCheckBound:
				payload = record.CheckBound{Generation: 1}
			}
			moved := false
			facts := outboxReplyRace{outboxFactHandler: &outboxFactHandler{}, move: func() {
				moved = true
				root.Generation++
				putOutboxIssue(t, pool, records, root)
			}}
			client := &outboxDispatch{approval: dispatch.Approval{State: "approved", LatestVersion: 3, Version: new(3)}}
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, now: time.Now, handlers: []intake.Handler{facts}}
			row := mustOutboxRow(t, root.Key, payload, time.Now())
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			if !moved {
				t.Fatal("the row did not reach fact intake")
			}
			if got := facts.facts(); len(got) != 0 {
				t.Errorf("an answer from run 1 applied %+v after the issue started run 2", got)
			}
		})
	}
}
