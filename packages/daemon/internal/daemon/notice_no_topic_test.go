package daemon

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnIssueFallbackWithoutAnAlertTopicSettlesWithoutAlertLogs(t *testing.T) {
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
	r.run()
	r.after(time.Minute)

	if posts := r.dispatch.postsOn(issue); len(posts) != 1 || !strings.Contains(posts[0], string(phaseFinished.Kind)+": ") ||
		!strings.Contains(posts[0], "approved the head") || !strings.HasSuffix(posts[0], record.MessageMarker(id)) {
		t.Errorf("without an alert topic, Dispatch accepted %q; want one phase-finished issue message under row %d", posts, id)
	}
	if lines := loggedMessages(t, r.logged.String(), "legion alert"); len(lines) != 0 {
		t.Errorf("issue fallback logged %+v; want neither an alert line nor a missing-topic diagnostic", lines)
	}
	var open bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from core_obligation_tables
		where project = 'LEGION' and core = 'outage-carriers' and state->>'item' <> '0')`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if rows := outboxRows(t, r.pool); rows != 0 || open {
		t.Errorf("without an alert topic, %d outbox rows and open outage=%t; want the issue post settled with no outage", rows, open)
	}
}

func TestAnExplicitAlertWithoutARouteOrLoggerReportsNoTopic(t *testing.T) {
	t.Parallel()
	runner := &outbox{dispatchProject: "LEGION"}
	row := record.OutboxRow{ID: 1, Issue: "LEGION-1"}
	alert := record.ControllerNotice{Kind: record.ClaimWriteRefusedNotice, Reason: "The store refused a claim write."}
	if err := runner.controllerNotice(t.Context(), row, alert); !errors.Is(err, alertline.ErrNoTopic) {
		t.Fatalf("deliver an explicit alert with the default logger: got %v, want no alert topic", err)
	}
}
