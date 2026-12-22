package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// critPayload is payload with a key this build does not know, which its crit names.
func critPayload(t *testing.T, payload record.OutboxPayload) string {
	t.Helper()
	return payloadWith(t, payload, map[string]any{"probeKey": 1, "crit": []string{"probeKey"}})
}

// A daemon boots on an outbox that holds rows it cannot read: a start of a suspended tester whose
// tree runs, which the state route's report of stranded claims reads (record.Postgres.RoleRuns); a
// paced catch-up waiting for its moment, which the state route's list of waiting wakes reads
// (pacedCatchUps); a start of an open production check's look, which the boot's repair of the open
// checks reads (record.Postgres.QueuedLookStarts); and a row of each verdict, a stored lane this
// build does not run and no stored lane with a kind this build does not know among them. It answers
// /readyz and GET /legion/v1/state 200. Over the boot sweep and two more, it logs one line for each
// row due, with the row, its kind, its issue, its lane, why and the detail, and no second line, and
// UnreadableRows answers the due rows by kind. The catch-up is not due, so no lane lists it.
func TestABootWithAnUnreadableRowStartsAndServes(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	key := func(n int) string { return fmt.Sprintf("%s-%d", cfg.Project, n) }
	tested, checked := key(1), key(2)
	now := time.Now().UTC().Truncate(time.Microsecond)
	done := checkRoot()
	done.Key, done.Tree, done.Project = checked, checked, cfg.Project
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(tested, phase.Testing), done},
		slots:  []string{tested},
		claims: []supervise.Claim{operatorHeld(previousClaim(t, cfg, tested, tested, claim.RoleTester, supervise.StateSuspended))},
	})
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	check := openCheck(done, "a1b2c3d4")
	putProductionCheck(t, st.Pool(), record.NewStore(), check)

	type plantedRow struct {
		id    int64
		issue string
		kind  record.OutboxKind
		lane  record.OutboxLane
		why   record.UnreadableWhy
	}
	var due []plantedRow
	plant := func(issue string, kind record.OutboxKind, lane record.OutboxLane, why record.UnreadableWhy, payload string) {
		t.Helper()
		id := plantOutboxRow(t, st.Pool(), issue, kind, lane, payload, now)
		due = append(due, plantedRow{id: id, issue: issue, kind: kind, lane: record.EffectiveLane(record.OutboxRow{Kind: kind, Lane: lane}), why: why})
	}
	plant(tested, record.OutboxKindSupervise, record.LaneLifecycle, record.UnreadableCrit, critPayload(t, record.SuperviseRequest{
		Op: "start", Tree: tested, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test it."}))
	plant(checked, record.OutboxKindSupervise, record.LaneLifecycle, record.UnreadableCrit, critPayload(t, record.SuperviseRequest{
		Op: "start", Tree: checked, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Done, Task: "Look at the check.",
		CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: checkLookID}))
	for i, c := range unreadableCases(t, key(3), now) {
		plant(key(3+i), c.kind, c.lane, c.why, c.payload)
	}
	gateway := key(3 + len(due))
	plant(gateway, record.OutboxKindGatewayClass, record.LaneGatewayClass, record.UnreadableCrit,
		critPayload(t, record.GatewayClass{Issue: gateway}))
	paced := now.Add(time.Hour)
	plantOutboxRow(t, st.Pool(), tested, record.OutboxKindNotice, record.LaneBoard, critPayload(t, record.Notice{
		Kind: "catch-up", Role: claim.RoleArchitect, PacedAt: paced, PacedFrom: now, CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}), paced)
	wantCounts := map[string]int{}
	for _, row := range due {
		wantCounts[string(row.kind)]++
	}

	lists := &laneLists{}
	var logs syncBuffer
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.outboxSweep = 200 * time.Millisecond
	o.storeTracer = lists
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))

	testwait.Eventually(t, "GET /readyz answers 200", func() bool {
		status, _ := d.request(http.MethodGet, "/readyz", nil, false)
		return status == http.StatusOK
	})
	bootState(t, d)
	logged := func() map[int64]map[string]any {
		lines := map[int64]map[string]any{}
		for _, line := range loggedLines(t, logs.String(), outboxUnreadableLine) {
			if id, ok := line["row"].(float64); ok {
				if _, seen := lines[int64(id)]; seen {
					t.Fatalf("row %d logged twice: %v", int64(id), line)
				}
				lines[int64(id)] = line
			}
		}
		return lines
	}
	testwait.Eventually(t, "every due row this build cannot read was logged", func() bool {
		lines := logged()
		for _, row := range due {
			if _, ok := lines[row.id]; !ok {
				return false
			}
		}
		return true
	})
	listed := lists.counts()
	testwait.Eventually(t, "two more sweeps listed each held lane", func() bool {
		now := lists.counts()
		for _, row := range due {
			if now[row.issue]-listed[row.issue] < 2 {
				return false
			}
		}
		return true
	})
	bootState(t, d)

	lines := logged()
	if len(lines) != len(due) {
		t.Errorf("logged %d rows, want the %d due: %v", len(lines), len(due), lines)
	}
	for _, row := range due {
		line := lines[row.id]
		if line["level"] != "WARN" || line["issue"] != row.issue || line["kind"] != string(row.kind) || line["lane"] != string(row.lane) ||
			line["why"] != string(row.why) || line["detail"] == "" || line["detail"] == nil {
			t.Errorf("the line of row %d = %v, want WARN with issue %s, kind %s, lane %s, why %s and a detail", row.id, line, row.issue, row.kind, row.lane, row.why)
		}
	}
	if got := d.UnreadableRows(); !maps.Equal(got, wantCounts) {
		t.Errorf("UnreadableRows = %v, want %v", got, wantCounts)
	}
	status, body := d.request(http.MethodGet, "/metrics", nil, false)
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d: %s", status, body)
	}
	for kind, count := range wantCounts {
		if kind == string(probeUnknownKind) {
			kind = "unknown"
		}
		sample := fmt.Sprintf("\nlegion_outbox_unreadable_rows{kind=%q,project=%q} %d\n", kind, cfg.Project, count)
		if !strings.Contains(string(body), sample) {
			t.Errorf("GET /metrics lacks %q", strings.TrimSpace(sample))
		}
	}
}
