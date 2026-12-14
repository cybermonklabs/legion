package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestAnOldRowOfARetiredKindFinishesUnpublished(t *testing.T) {
	t.Parallel()
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	publisher := &outboxPublisher{}
	publisher.holds(string(c.architect), "ses-owner")
	runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
	var logs testlog.Buffer
	runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
	old := record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, c.pool, c.records, record.OutboxRow{Kind: record.OutboxKindNotice, Issue: c.key, Payload: data, NextAt: c.at.Add(-time.Minute)})
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1, 0), c.at.Add(-time.Minute)))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows := outboxRows(t, c.pool); rows != 0 {
		t.Fatalf("%d rows remain", rows)
	}
	published := publisher.publishes()
	if len(published) != 1 {
		t.Fatalf("UNKNOWN: got %d publishes, want the owner-step alone: %+v", len(published), published)
	}
	if notice, ok := published[0].payload.(record.Notice); !ok || notice.Kind != record.OwnerStepNotice {
		t.Fatalf("published %+v, want the owner-step", published[0])
	}
	const message = "outbox notice finished without publishing: its kind is retired"
	if lines := loggedLines(t, logs.String(), message); len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] == nil || lines[0]["kind"] != "phase-finished" || lines[0]["issue"] != c.key {
		t.Fatalf("retirement logs = %+v, want one Info line naming the kind and issue", lines)
	}
	if err := runner.reholdNotice(context.Background(), reportedNotice{issue: c.key, notice: old, row: 42, architect: c.architect}, notify.ReasonReceiptTimeout, "ses-owner"); err != nil {
		t.Fatal(err)
	}
	if lines := loggedLines(t, logs.String(), message); len(lines) != 2 {
		t.Fatalf("retirement logs = %d after rehold, want two", len(lines))
	}
}

// Removing the controller delivery's retirement guard publishes the historical row here.
func TestAnOldRetiredControllerNoticeFinishesUnpublished(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses_controller")
	now := time.Now()
	var logs testlog.Buffer
	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: "LEGION",
		notices: publisher, log: slog.New(slog.NewJSONHandler(&logs, nil)),
		now: func() time.Time { return now },
	}

	old := record.ControllerNotice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, pool, records, record.OutboxRow{
		Kind: record.OutboxKindControllerNotice, Issue: "LEGION-208", Payload: data, NextAt: now.Add(-time.Minute),
	})
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208",
		record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, now.Add(-time.Minute)))

	for range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run controller notice delivery: %v", err)
		}
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d rows remain, want both controller notices finished", rows)
	}
	published := publisher.publishes()
	if len(published) == 0 {
		t.Fatal("UNKNOWN: no controller notice was published")
	}
	if len(published) != 1 || published[0].topic != controllerRoleTopic {
		t.Fatalf("controller publishes = %+v, want only the kept notice on %s", published, controllerRoleTopic)
	}
	notice, ok := published[0].payload.(record.Notice)
	if !ok || notice.Kind != "held" || notice.Role != claim.RolePlanner {
		t.Fatalf("controller publish = %+v, want the kept held notice", published[0])
	}
	const message = "outbox notice finished without publishing: its kind is retired"
	lines := loggedLines(t, logs.String(), message)
	if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] == nil ||
		lines[0]["kind"] != "phase-finished" || lines[0]["issue"] != "LEGION-208" {
		t.Fatalf("retirement logs = %+v, want one Info line naming the historical controller row", lines)
	}
}
