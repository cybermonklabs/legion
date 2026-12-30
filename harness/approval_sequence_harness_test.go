package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	criteriaRow = "criteria artifact-criteria 7/8"
	specRow     = "spec artifact-spec 7/8"
	specTask    = `{"step":"spec","artifact":"artifact-spec","approved":7,"latest":8}`
)

func newApprovalRig(t *testing.T) *publishedCatchUp {
	t.Helper()
	c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}
	c.gates(bothDesignSteps...)
	c.runner.gatedSteps = bothDesignSteps
	c.run(c.connect(), c.handler())
	return c
}

func (c *publishedCatchUp) sentAs() sentCatchUp {
	c.t.Helper()
	payload, err := json.Marshal(c.sent.payload)
	if err != nil {
		c.t.Fatal(err)
	}
	return sentCatchUp{Row: c.row.ID, Key: c.sent.key, Topic: c.sent.topic, Payload: payload}
}

func startsTask(kept string, at time.Time) supervise.Delivery {
	return supervise.Delivery{ID: "outbox:901", Task: "a person approved version 7", Generation: 2, QueuedAt: at, Kept: json.RawMessage(kept)}
}

func (c *publishedCatchUp) architect() supervise.Claim {
	return supervise.Claim{Token: storedArchitect(c.t, "INFRA-12"), Project: "infra", Tree: "INFRA-12", Issue: "INFRA-12", Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateReady, Session: "ses_infra_architect"}
}

func (c *publishedCatchUp) puts(task supervise.Delivery) {
	c.t.Helper()
	if _, err := c.sup.store.PutClaimAndDelivery(c.t.Context(), c.architect(), task); err != nil {
		c.t.Fatalf("write the architect's task: %v", err)
	}
}

func (c *publishedCatchUp) retires(task supervise.Delivery) {
	c.t.Helper()
	if _, err := c.sup.store.RetireDelivery(c.t.Context(), c.architect(), task.ID); err != nil {
		c.t.Fatalf("end the architect's task: %v", err)
	}
}

func (c *publishedCatchUp) staleGate(step record.DesignStep) {
	c.t.Helper()
	c.write("register the gate of the "+string(step), func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.records.PutGate(ctx, tx, record.DesignGate{Issue: "INFRA-12", Step: step, ArtifactID: "artifact-" + string(step), LatestVersion: 8,
			ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}})
	})
}

func (c *publishedCatchUp) queuesWhatIsOwed() {
	c.t.Helper()
	c.write("queue what the root is owed", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	c.row = record.OutboxRow{}
	c.queuedOne()
}

func (c *publishedCatchUp) sendsWhatIsOwed() sentCatchUp {
	c.t.Helper()
	c.queuesWhatIsOwed()
	c.sends(notify.Published{}, nil)
	return c.sentAs()
}

// admitsAgain takes the root to backlog and back to todo through the daemon's admission. The architect runs, so the
// daemon settles the start that the admission queued without a task and hands what it named over to a catch-up.
func (c *publishedCatchUp) admitsAgain(want string) {
	c.t.Helper()
	before := readIssue(c.t, c.pool, "INFRA-12")
	admission := admit.New(c.runner.records, c.runner.engine, 2, storedNoticeProject, quietLogger())
	for _, status := range []string{"backlog", "todo"} {
		root := readIssue(c.t, c.pool, "INFRA-12")
		fact := intake.DispatchIssue{Key: root.Key, ResolvedRepo: root.Repo, Seq: root.LastDispatchSeq + 1, Type: "issue.updated", Status: status,
			StatusChanged: true, Title: root.Title, Rank: "A", HandedOver: true,
			TaskRootHistory: &intake.TaskRootHistoryRead{After: root.LastDispatchSeq, Through: root.LastDispatchSeq + 1}}
		applyFact(c.t, c.pool, "dispatch", fmt.Sprintf("INFRA-12-%s-%d", status, fact.Seq), fact, c.runner.engine, admission)
	}
	root := readIssue(c.t, c.pool, "INFRA-12")
	if root.TreeRun() != before.TreeRun()+1 {
		c.t.Fatalf("the root after its todo = %+v, want run %d", root, before.TreeRun()+1)
	}
	var start record.OutboxRow
	if err := c.pool.QueryRow(c.t.Context(), `select id, kind, issue, payload from outbox where kind = 'supervise' and issue = 'INFRA-12'
		and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id desc limit 1`).Scan(&start.ID, &start.Kind, &start.Issue, &start.Payload); err != nil {
		c.t.Fatalf("read the start that the admission queued: %v\n%s", err, c.queuedRows())
	}
	payload, err := record.DecodeOutboxPayload(start)
	if err != nil {
		c.t.Fatal(err)
	}
	c.approvalsAre("once the admission queued the architect's start", want+" claimed")
	if err := c.runner.settleKept(c.t.Context(), start, payload.(record.SuperviseRequest), false); err != nil {
		c.t.Fatalf("settle the start that gave no task: %v", err)
	}
	if _, err := c.pool.Exec(c.t.Context(), "delete from outbox where id = $1", start.ID); err != nil {
		c.t.Fatal(err)
	}
	c.row = record.OutboxRow{}
	c.queuedOne()
	if named := c.notice.CatchUp.Kept; named == nil || !strings.HasPrefix(want, string(named.Step)) || c.notice.CatchUp.Generation != root.TreeRun() {
		c.t.Fatalf("the catch-up after the start = %+v, want one of run %d that names %q", c.notice.CatchUp, root.TreeRun(), want)
	}
}

func (c *publishedCatchUp) queuedRows() string {
	c.t.Helper()
	rows, err := c.pool.Query(c.t.Context(), "select concat_ws(' ', id, kind, issue, payload) from outbox order by id")
	if err != nil {
		c.t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.Join(queued, "\n")
}

// theRecordedLossSequence runs dispatch://INFRA-8537/comment/aa7215d2-26e4-4204-987a-6d2adeed6a94 through the real admission and send paths.
func (c *publishedCatchUp) theRecordedLossSequence() map[string]sentCatchUp {
	c.t.Helper()
	c.root(phase.Implementing, "in_progress")
	c.staleGate(record.DesignStepCriteria)
	c.admitsAgain(criteriaRow)
	c.sends(notify.Published{}, nil)
	first := c.sentAs()
	c.staleGate(record.DesignStepSpec)
	c.admitsAgain(specRow)
	c.sends(notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonRecipientRefused})
	second := c.sentAs()
	c.approvalsAre("once the spec's catch-up ended untold", specRow)
	task := startsTask(specTask, c.clock)
	c.puts(task)
	task.ConfirmedAt = c.clock.Add(time.Minute)
	c.puts(task)
	c.retires(task)
	c.approvalsAre("once a start told the spec's")
	c.refusedByTheRecipient(first, "first-of-the-earlier-criteria")
	c.approvalsAre("once the earlier run's catch-up ended unread", criteriaRow)
	third := c.sendsWhatIsOwed()
	c.approvalsAre("once the criteria's was told again")
	return map[string]sentCatchUp{"earlier": first, "spec": second, "criteria": third}
}
