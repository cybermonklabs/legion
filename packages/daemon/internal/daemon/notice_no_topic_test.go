package daemon

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestANoticeWithoutAnAlertTopicSettlesAfterOneLogLine(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, false)
	logger := slog.New(slog.NewJSONHandler(r.logged, nil))
	route, err := alertline.NewRoute(t.Context(), logger, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	r.runner.alerts = route
	const issue = "LEGION-1"
	id := r.queue(issue, phaseFinished)
	wantKey := fmt.Sprintf("outbox/%d/%d", id, rowCreatedAt(t, r.pool, id).UnixMicro())
	r.run()
	r.after(time.Minute)

	if posts := r.dispatch.postsOn(issue); len(posts) != 1 {
		t.Errorf("without an alert topic, Dispatch accepted %q; want one issue message and no retry", posts)
	}
	lines := loggedMessages(t, r.logged.String(), "legion alert")
	lines = slices.DeleteFunc(lines, func(line map[string]any) bool { return line["msg"] != "legion alert" })
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["kind"] != string(phaseFinished.Kind) || lines[0]["key"] != wantKey {
		t.Errorf("without an alert topic, got alert lines %+v; want one WARN naming phase-finished and key %q", lines, wantKey)
	}
	if diagnostic := loggedMessages(t, r.logged.String(), alertline.NoRecipientMessage); len(diagnostic) != 1 || diagnostic[0]["level"] != "ERROR" {
		t.Errorf("the no-topic route wrote %+v; want its single distinct missing-recipient diagnostic", diagnostic)
	}
	var open bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from core_obligation_tables
		where project = 'LEGION' and core = 'outage-carriers' and state->>'item' <> '0')`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if rows := outboxRows(t, r.pool); rows != 0 || open {
		t.Errorf("without an alert topic, %d outbox rows and open outage=%t; want settled log carrier with no outage", rows, open)
	}
}

func TestANoticeAlertWithoutARouteOrLoggerUsesTheDefaultLog(t *testing.T) {
	t.Parallel()
	runner := &outbox{dispatchProject: "LEGION"}
	row := record.OutboxRow{ID: 1, Issue: "LEGION-1"}
	if err := runner.noticeAlert(t.Context(), row, noticeJob{escalation: phaseFinished}); err != nil {
		t.Fatalf("log the fallback notice without a configured topic: %v", err)
	}
}
