package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type publishedCatchUp struct {
	*storedNoticeRig
	answer, review record.ParkedDecision
	approval       record.KeptApproval
	row            record.OutboxRow
	notice         record.Notice
	sent           outboxPublish
}

func newPublishedCatchUp(t *testing.T) *publishedCatchUp {
	t.Helper()
	return publishCatchUp(t, record.DecisionDesignChangesRequested)
}

func publishCatchUp(t *testing.T, review record.DecisionKind) *publishedCatchUp {
	t.Helper()
	c := queueCatchUp(t, review)
	c.run(c.connect(), c.handler())
	return c
}

func queuePublishedCatchUp(t *testing.T) *publishedCatchUp {
	t.Helper()
	return queueCatchUp(t, record.DecisionDesignChangesRequested)
}

func queueCatchUp(t *testing.T, review record.DecisionKind) *publishedCatchUp {
	t.Helper()
	kept := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t),
		answer: record.ParkedDecision{Issue: "INFRA-12", Ref: "dispatch://INFRA-12/ask/ask-1", Decision: record.DecisionAskAnswered, Actor: "user:alice", At: kept},
		review: record.ParkedDecision{Issue: "INFRA-12", Ref: "dispatch://INFRA-12/spec", Decision: review, Actor: "user:alice", At: kept,
			Seq: 8, Artifact: "artifact-spec", Version: 8}}
	approved := c.review.Version
	if review == record.DecisionDesignChangesRequested {
		approved = 7
		c.approval = record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: approved, Latest: 8}
	}
	c.root(phase.Implementing, "in_progress")
	c.gates(record.DesignStepSpec)
	c.approve(approved)
	c.write("keep the decisions and the approval, and queue the catch-up that names them", func(ctx context.Context, tx pgx.Tx) error {
		for _, decision := range []record.ParkedDecision{c.answer, c.review} {
			if err := c.runner.records.AddParkedDecision(ctx, tx, decision); err != nil {
				return err
			}
		}
		if c.approval.Approved > 0 {
			if err := c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-12", c.approval); err != nil {
				return err
			}
		}
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	c.queuedNamingAll()
	return c
}

func (c *publishedCatchUp) queuedOne() {
	c.t.Helper()
	rows := slices.DeleteFunc(catchUpRows(c.t, c.pool, "INFRA-12"), func(row record.OutboxRow) bool { return row.ID == c.row.ID })
	if len(rows) != 1 {
		c.t.Fatalf("the engine queued %d catch-ups, want one", len(rows))
	}
	c.row = rows[0]
	payload, err := record.DecodeOutboxPayload(c.row)
	if err != nil {
		c.t.Fatalf("decode the queued catch-up: %v", err)
	}
	c.notice = payload.(record.Notice)
	c.sent = outboxPublish{topic: storedArchitectTopic(c.t, "INFRA-12"), message: "catch-up on INFRA-12", key: record.OutboxKey(c.row.ID), payload: c.notice}
}

func (c *publishedCatchUp) queuedNamingAll() {
	c.t.Helper()
	c.queuedOne()
	if named := c.notice.CatchUp.Kept; named == nil || len(named.Decisions) != 2 || named.KeptApproval != c.approval {
		c.t.Fatalf("the queued catch-up names %+v, want the decisions %+v and %+v and the approval %+v", named, c.answer, c.review, c.approval)
	}
}

func (c *publishedCatchUp) next() *publishedCatchUp {
	c.t.Helper()
	c.write("queue the next catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	next := *c
	next.queuedNamingAll()
	return &next
}

func (c *publishedCatchUp) readmit() {
	c.t.Helper()
	c.write("admit the root again: raise its run, decide on its approval and clear the tree", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "update issues set generation = generation + 1, tree_generation = generation + 1 where key = 'INFRA-12'"); err != nil {
			return err
		}
		root, err := c.runner.records.Issue(ctx, tx, "INFRA-12")
		if err != nil || root == nil {
			return fmt.Errorf("read the root: %v, %w", root, err)
		}
		if err := admit.KeepStaleApproval(ctx, tx, c.runner.records, c.runner.engine.GatedSteps(), *root); err != nil {
			return err
		}
		return c.runner.engine.ClearTreeGeneration(ctx, tx, "INFRA-12", root.Generation-1, c.clock)
	})
}

func (c *publishedCatchUp) gates(steps ...record.DesignStep) {
	c.runner.engine = workflow.New(c.runner.records, workflow.Config{Project: "infra", Repositories: testRepositories,
		Steps: steps, Clock: func() time.Time { return c.clock }}, quietLogger(), workflowtest.Core)
}

func (c *publishedCatchUp) generation() {
	c.t.Helper()
	c.write("raise the root's generation", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update issues set generation = generation + 1 where key = 'INFRA-12'")
		return err
	})
}

func (c *publishedCatchUp) approve(version int) {
	c.t.Helper()
	c.write("record the spec's approval", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.records.PutGate(ctx, tx, record.DesignGate{Issue: "INFRA-12", Step: record.DesignStepSpec, ArtifactID: c.review.Artifact,
			LatestVersion: version + 1, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(version)}})
	})
}

func (c *publishedCatchUp) requestsChanges(version int) {
	c.t.Helper()
	seq := int64(100 + version)
	if _, err := intake.ApplyFact(c.t.Context(), c.pool, "dispatch", fmt.Sprintf("review-%d", seq), intake.DispatchArtifact{Key: "INFRA-12",
		ArtifactID: c.review.Artifact, Kind: intake.DispatchArtifactChangesRequested, Version: version, Reason: "name the way back",
		Mark: record.EventMark{Seq: seq}}, c.runner.engine); err != nil {
		c.t.Fatalf("apply the request for changes of version %d: %v", version, err)
	}
	told, err := c.pool.Exec(c.t.Context(), "delete from outbox where kind = 'notice' and payload->>'kind' <> 'catch-up'")
	if err != nil || told.RowsAffected() != 1 {
		c.t.Fatalf("UNKNOWN: the architect was told %d notices of the request for changes of version %d (%v), want one", told.RowsAffected(), version, err)
	}
}

func (c *publishedCatchUp) restarts() {
	c.t.Helper()
	c.stop()
	c.runner = restarted(c.runner)
	c.gates(record.DesignStepSpec)
	c.run(c.connect(), c.handler())
}

func (c *publishedCatchUp) told() {
	c.t.Helper()
	if err := c.runner.toldKept(c.t.Context(), "INFRA-12", record.OutboxKey(c.row.ID)); err != nil {
		c.t.Fatalf("mark the published catch-up told: %v", err)
	}
}

func (c *publishedCatchUp) settled() {
	c.t.Helper()
	if err := c.runner.settleTold(c.t.Context(), c.row, c.notice); err != nil {
		c.t.Fatalf("settle the published catch-up: %v", err)
	}
	c.finished()
}

type answeredSend struct {
	fakeRoleListener
	answer func(outboxPublish) (notify.Published, error)
}

func (p *answeredSend) Publish(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.answer(outboxPublish{topic: topic, message: message, key: key, payload: payload})
}

func (p *answeredSend) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.Publish(ctx, topic, message, payload, key)
}

func (c *publishedCatchUp) sends(taken notify.Published, refused error, beforeTheAnswer ...func()) {
	c.t.Helper()
	c.sendsUnfinished(taken, refused, beforeTheAnswer...)
	c.finished()
}

func (c *publishedCatchUp) sendsUnfinished(taken notify.Published, refused error, beforeTheAnswer ...func()) {
	c.t.Helper()
	if err := c.sendsOnce(taken, refused, beforeTheAnswer...); err != nil {
		c.t.Fatalf("send the catch-up: %v", err)
	}
}

func (c *publishedCatchUp) sendsOnce(taken notify.Published, refused error, beforeTheAnswer ...func()) error {
	c.t.Helper()
	sends := 0
	c.runner.notices = &answeredSend{answer: func(sent outboxPublish) (notify.Published, error) {
		sends++
		c.sent = sent
		for _, step := range beforeTheAnswer {
			step()
		}
		return taken, refused
	}}
	c.runner.owedDelivered, c.runner.corePoint, c.runner.coreNow = tellCoreNothing, refuseCorePoint, c.runner.now
	row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
	err := c.runner.notice(c.t.Context(), row, notice)
	if sends != 1 {
		c.t.Fatalf("send the catch-up: %v, after %d publishes; want one", err, sends)
	}
	return err
}

func (c *publishedCatchUp) tellsAndStops() {
	c.t.Helper()
	c.sendsUnfinished(notify.Published{}, nil)
	if owed := keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12"); len(owed) != 0 {
		c.t.Fatalf("the decisions owed once the catch-up told them are %+v, want none", owed)
	}
	if _, err := c.pool.Exec(c.t.Context(), "update outbox set lease_until = $2 where id = $1", c.row.ID, c.clock); err != nil {
		c.t.Fatalf("end the lease of the row that the daemon did not finish: %v", err)
	}
}

func (c *publishedCatchUp) losesTheAnswer() {
	c.t.Helper()
	lost := errors.New("the connection closed before the answer came")
	if err := c.sendsOnce(notify.Published{}, lost); !errors.Is(err, lost) {
		c.t.Fatalf("the catch-up whose answer was lost ended with %v, want it to wait with that error", err)
	}
	if _, err := c.pool.Exec(c.t.Context(), "update outbox set lease_token = '', lease_until = null where id = $1", c.row.ID); err != nil {
		c.t.Fatalf("release the row that waits for its next send: %v", err)
	}
}

func (c *publishedCatchUp) startHolds() record.DeliveryHold {
	c.t.Helper()
	return c.startOf("INFRA-12", 1, "parked_decisions", "readmitted_approvals")
}

func (c *publishedCatchUp) startOf(root string, generation int, tables ...string) record.DeliveryHold {
	c.t.Helper()
	holds := record.DeliveryHold{Claim: string(storedArchitect(c.t, root)), Delivery: "start-delivery"}
	c.write("give the architect of "+root+" the task of a start that names what is kept for its tree", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
			values ($1, 'infra', $2, $2, 'architect', $3, 'ses_infra_architect', '', 'ready', 0, 0, 0, 0, '{}')`, holds.Claim, root, generation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
			values ($1, $2, 'the start names the decisions', $3, $4, 'implementing')`, holds.Claim, holds.Delivery, c.clock, generation); err != nil {
			return err
		}
		for _, table := range tables {
			if _, err := tx.Exec(ctx, "update "+table+` set claimed_by = null, held_by_claim = $1, held_by_delivery = $2
				where issue in (select key from issues where tree = $3)`, holds.Claim, holds.Delivery, root); err != nil {
				return err
			}
		}
		return nil
	})
	return holds
}

func (c *publishedCatchUp) awaitBlocked(ctx context.Context, what string, want int, ended ...<-chan error) {
	c.t.Helper()
	testwait.Eventually(c.t, what, func() bool {
		for _, one := range ended {
			select {
			case err := <-one:
				c.t.Fatalf("UNKNOWN: before %s, one of them ended with %v", what, err)
			default:
			}
		}
		var waiting int
		if err := c.pool.QueryRow(ctx, lockwaittest.CountWaiting).Scan(&waiting); err != nil {
			c.t.Fatalf("count the transactions that wait for a lock: %v", err)
		}
		return waiting+c.pool.FactGateWaiting() == want
	})
}

func (c *publishedCatchUp) unsent(id int64) {
	c.t.Helper()
	c.runner.notices = &answeredSend{answer: func(sent outboxPublish) (notify.Published, error) {
		c.t.Errorf("the catch-up of row %d was sent as %s, want no publish", id, sent.key)
		return notify.Published{}, nil
	}}
	var row record.OutboxRow
	c.write("lease the catch-up that waits for its next send", func(ctx context.Context, tx pgx.Tx) error {
		leased, claimed, err := c.runner.records.ClaimRow(ctx, tx, id, c.clock.Add(time.Hour), time.Minute)
		if err == nil && !claimed {
			return fmt.Errorf("outbox row %d was not claimed", id)
		}
		row = leased
		return err
	})
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		c.t.Fatalf("decode the catch-up of row %d: %v", id, err)
	}
	if err := c.runner.notice(c.t.Context(), row, payload.(record.Notice)); err != nil {
		c.t.Fatalf("run the catch-up of row %d: %v", id, err)
	}
	c.write("finish the catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

func (c *publishedCatchUp) superseded() *publishedCatchUp {
	c.t.Helper()
	c.generation()
	c.unsent(c.row.ID)
	next := *c
	next.queuedNamingAll()
	return &next
}

func (c *publishedCatchUp) startNames(decision record.ParkedDecision) (named bool) {
	c.t.Helper()
	c.write("compose the task of the architect's next start", func(ctx context.Context, tx pgx.Tx) error {
		root, err := c.runner.records.Issue(ctx, tx, "INFRA-12")
		if err != nil || root == nil {
			return fmt.Errorf("read the root: %v, %w", root, err)
		}
		task, _, err := c.runner.engine.ParkedDecisionTask(ctx, tx, *root)
		named = strings.Contains(task, decision.Ref)
		return err
	})
	return named
}

func (c *publishedCatchUp) finished() {
	c.t.Helper()
	if _, err := c.pool.Exec(c.t.Context(), "delete from outbox where id = $1", c.row.ID); err != nil {
		c.t.Fatalf("remove the finished row: %v", err)
	}
}

func (c *publishedCatchUp) owesNothing() {
	c.t.Helper()
	if queued := catchUpRows(c.t, c.pool, "INFRA-12"); len(queued) != 0 {
		c.t.Errorf("the outbox holds %d catch-ups, want none", len(queued))
	}
	if owed := keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12"); len(owed) != 0 {
		c.t.Errorf("the decisions owed are %+v, want none: a later catch-up told them", owed)
	}
	if row, kept := readKeptApproval(c.t, c.pool, "INFRA-12"); kept {
		c.t.Errorf("the approval owed is %+v, want none: a later catch-up told it", row)
	}
	if c.startNames(c.answer) {
		c.t.Errorf("the architect's next start names %s, which a later catch-up told", c.answer.Ref)
	}
}

func (c *publishedCatchUp) ends(reason string) {
	c.t.Helper()
	ended := c.storedEnd(reason, c.sent.key)
	c.acknowledged(c.publish(ended))
	c.endedOnce(ended)
	if n := c.givenUp(); n != 0 {
		c.t.Errorf("the intake kept %d failure records of the stored notice, want none", n)
	}
}

func (c *publishedCatchUp) storedEnd(reason, key string) storedNoticeCase {
	c.t.Helper()
	payload, err := json.Marshal(c.sent.payload)
	if err != nil {
		c.t.Fatalf("encode the catch-up: %v", err)
	}
	return expiredNotice().with(c.t, "a catch-up that ended as "+reason, "a-stored-notice-of-a-catch-up", func(body *listenerwire.RoleLaneException) {
		body.Reason, body.OriginalTopic, body.PayloadSummary, body.Payload, body.DedupeKey = reason, c.sent.topic, c.sent.message, string(payload), key
	})
}

func (c *publishedCatchUp) markedUnread(key string) bool {
	c.t.Helper()
	marked, err := store.ReadOnly(c.t.Context(), c.pool, "read the catch-up unread mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return c.runner.records.Processed(ctx, tx, record.KeptUnreadSource, key)
	})
	if err != nil {
		c.t.Fatalf("read the catch-up unread mark for %s: %v", key, err)
	}
	return marked
}

func (c *publishedCatchUp) owes(reason string, approval record.KeptApproval, decisions ...record.ParkedDecision) {
	c.t.Helper()
	var claimed int64
	naming := catchUpsNaming(c.t, c.pool, "INFRA-12", c.row.ID, c.answer.Ref)
	switch reason {
	case listenerwire.ReasonExpired:
		if len(naming) != 1 || namingRef(naming) != 1 {
			c.t.Fatalf("the catch-ups queued once it expired are %v, want one new catch-up that names %s", naming, c.answer.Ref)
		}
		for id := range naming {
			claimed = id
		}
	default:
		if queued := catchUpRows(c.t, c.pool, "INFRA-12"); len(queued) != 0 {
			c.t.Errorf("the outbox holds %d catch-ups once it was refused, want none", len(queued))
		}
		for _, decision := range decisions {
			if !c.startNames(decision) {
				c.t.Errorf("the architect's next start does not name %s, which nobody read", decision.Ref)
			}
		}
	}
	for i := range decisions {
		decisions[i].ClaimedBy = claimed
	}
	owed := keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12")
	if !slices.EqualFunc(owed, decisions, func(got, want record.ParkedDecision) bool {
		same := got.At.Equal(want.At)
		got.At = want.At
		return same && got == want
	}) {
		c.t.Errorf("the decisions owed are %+v, want %+v", owed, decisions)
	}
	want := keptApprovalRow{approved: approval.Approved, latest: approval.Latest, claimedBy: claimed}
	if row, kept := readKeptApproval(c.t, c.pool, "INFRA-12"); kept != (approval.Approved > 0) || kept && row != want {
		c.t.Errorf("the approval owed is %+v (kept %t), want %+v", row, kept, approval)
	}
}
