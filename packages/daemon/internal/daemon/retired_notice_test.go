package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

// An obsolete notice cannot hold a later action, but a live notice still orders it.
func TestARetiredFutureNoticeDoesNotDelayTheNextNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		older   record.NoticeKind
		retired bool
	}{
		{"retired", "phase-finished", true},
		{"live", "held", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
			publisher := &outboxPublisher{}
			publisher.holds(string(c.architect), "ses-owner")
			runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
			older := record.Notice{Kind: tc.older, Role: claim.RoleTester, Phase: phase.Testing, Reason: "earlier notice"}
			data, err := json.Marshal(older)
			if err != nil {
				t.Fatal(err)
			}
			enqueueOutbox(t, c.pool, c.records, record.OutboxRow{Kind: record.OutboxKindNotice, Issue: c.key, Payload: data, NextAt: c.at.Add(time.Hour)})
			enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key,
				record.Notice{Kind: "held", Role: claim.RoleTester, Phase: phase.Testing, Reason: "later notice"}, c.at.Add(-time.Minute)))
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the due notice: %v", err)
			}
			published := publisher.publishes()
			if tc.retired {
				if len(published) != 1 {
					t.Fatalf("UNKNOWN: published %+v, want the later held notice despite the retired row", published)
				}
				notice, ok := published[0].payload.(record.Notice)
				if !ok || notice.Kind != "held" || notice.Reason != "later notice" {
					t.Fatalf("published %+v, want the later held notice", published[0])
				}
				if rows := outboxRows(t, c.pool); rows != 1 {
					t.Fatalf("%d rows remain, want the not-yet-due retired row", rows)
				}
				return
			}
			if len(published) != 0 {
				t.Fatalf("published %+v before the earlier live notice is due", published)
			}
			c.clock.advance(time.Hour + time.Second)
			for range 2 {
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run the now-due notices: %v", err)
				}
			}
			published = publisher.publishes()
			if len(published) != 2 {
				t.Fatalf("UNKNOWN: published %+v, want both live notices in order", published)
			}
			for i, want := range []string{"earlier notice", "later notice"} {
				notice, ok := published[i].payload.(record.Notice)
				if !ok || notice.Kind != "held" || notice.Reason != want {
					t.Fatalf("publish %d = %+v, want held with reason %q", i, published[i], want)
				}
			}
		})
	}
}

// A pre-upgrade owner-step is completed at delivery without rewriting its stored reason.
func TestOwnerStepDeliveryNamesTheCurrentPullRequestSet(t *testing.T) {
	t.Parallel()
	const current = " Pull request: acme/widgets#42 at head-42; acme/deploy#99 at head-99 (linked on the issue)."
	for _, tc := range []struct {
		name     string
		reason   string
		want     string
		hasPulls bool
	}{
		{"historical", "Accept the widget.", "Accept the widget. Current" + current, true},
		{"new unchanged", "Accept the widget." + current, "Accept the widget." + current, true},
		{"stale heads", "Accept the widget. Pull request: acme/widgets#42 at old-head.", "Accept the widget. Pull request: acme/widgets#42 at old-head. Current" + current, true},
		{"user text", "The plan says Pull request: this is user text.", "The plan says Pull request: this is user text. Current" + current, true},
		{"no open pulls", "Accept the widget. Pull request: acme/widgets#42 at old-head.", "Accept the widget. Pull request: acme/widgets#42 at old-head. Current Pull request: none.", false},
		{"no pulls were named", "Accept the widget.", "Accept the widget.", false},
		{"empty already current", "Accept the widget. Current Pull request: none.", "Accept the widget. Current Pull request: none.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
			if tc.hasPulls {
				if err := store.Transact(context.Background(), c.pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := c.records.ReplacePullRequestLinks(ctx, tx, c.key, []record.PullRequestLink{{Repo: "acme/deploy", Number: 99}}); err != nil {
						return err
					}
					for _, pr := range []record.PullRequest{
						{Issue: c.key, Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(c.key), HeadSHA: "head-42", State: record.PullRequestOpen},
						{Issue: c.key, Repo: "acme/deploy", Number: 99, Branch: "feature", HeadSHA: "head-99", State: record.PullRequestOpen},
					} {
						if err := c.records.PutPullRequest(ctx, tx, pr); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatalf("seed the issue's PR set: %v", err)
				}
			}
			publisher := &outboxPublisher{}
			publisher.holds(string(c.architect), "ses-owner")
			if tc.name == "historical" {
				old, err := json.Marshal(record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing})
				if err != nil {
					t.Fatal(err)
				}
				enqueueOutbox(t, c.pool, c.records, record.OutboxRow{Kind: record.OutboxKindNotice, Issue: c.key, Payload: old, NextAt: c.at.Add(-time.Minute)})
			}
			notice := ownerStepOf("default", 1, 0)
			notice.Reason = tc.reason
			data, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			enqueueOutbox(t, c.pool, c.records, record.OutboxRow{Kind: record.OutboxKindNotice, Issue: c.key, Payload: data, NextAt: c.at.Add(-time.Minute)})
			runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
			for range 2 {
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("deliver the owner-step: %v", err)
				}
			}
			if rows := outboxRows(t, c.pool); rows != 0 {
				t.Fatalf("%d notice rows remain after delivery, want none", rows)
			}
			published := publisher.publishes()
			if len(published) != 1 {
				t.Fatalf("UNKNOWN: published %+v, want one owner-step", published)
			}
			got, ok := published[0].payload.(record.Notice)
			if !ok || got.Kind != record.OwnerStepNotice || got.Reason != tc.want || !strings.HasPrefix(got.Reason, tc.reason) {
				t.Fatalf("published %+v, want owner-step reason %q preserving %q", published[0], tc.want, tc.reason)
			}
		})
	}
}
