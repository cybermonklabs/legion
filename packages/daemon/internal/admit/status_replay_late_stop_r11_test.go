package admit

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestR11ALateStopThatLandsAfterTheLaterTodoIsWrittenOver is the tester's red test of INFRA-4730
// at 7a780915. Dispatch shows the child todo. The controller's backlog is sent, and before
// Dispatch answers, its todo arrives: a return, which drops no row (prepareCallDrops drops rows
// only for a stop) and raises the child's entry. The daemon restarts. The backlog row's next run
// finds its entry passed and sends nothing (errLateStatusWrite, MovedSettled.Unsent), and the todo
// row ends with no write, since Dispatch still shows todo. Then the backlog request lands
// (Dispatch finishes a write whose client has gone, outlivingTheClient). No status_replay keeps
// the todo, so the backlog stands, the child leaves Legion's work, and the todo call's caller is
// told nothing. Ruling dispatch://INFRA-4730/comment/aff4c8bd-789e-4a73-bc3f-07a43eb3c9ae:
// "keep the later caller's decision on the issue's own record while any row it dropped has a
// request that may still land. That request is one whose attempt was sent and has no answer
// recorded. ... This is event-driven, so it also covers a daemon restart between the send and the
// landing." Ruling dispatch://INFRA-4730/comment/ff4ca7f1-3c9a-4bf3-a839-4d36eab28353, invariant
// 5: "No caller's decision ends unwritten without a refusal and a notice to that caller."
func TestR11ALateStopThatLandsAfterTheLaterTodoIsWrittenOver(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	r.person(ownerChild, "backlog")
	r.person(ownerChild, "todo")
	stop := r.call("stop", intake.StatusCallIssue{Key: ownerChild, Status: "backlog"})
	r.send(&stop)
	if stop.row.id == 0 || len(stop.steps) != 1 {
		t.Fatalf("premise: the backlog call must queue and send its write: %+v", stop)
	}
	back := r.call("back", intake.StatusCallIssue{Key: ownerChild, Status: "todo"})
	if back.rejected || back.row.id == 0 {
		t.Fatalf("premise: the todo call must queue a row: %+v", back)
	}
	// The restart: a new engine and admission over the same database, and the backlog row's lease
	// gone with the run that sent it.
	r.engine = workflow.New(record.NewStore(), workflow.Config{
		Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester,
		ProductionCheckBound: 48 * time.Hour, Clock: func() time.Time { return fixedNow },
	}, nil)
	r.admission = newAdmission(t, 10, slog.New(slog.NewTextHandler(io.Discard, nil)))
	again := orderRequest{key: ownerChild, row: stop.row}
	r.send(&again)
	if again.refusal != "late-unsent" {
		t.Fatalf("premise: the backlog row's run after the restart must find its entry passed, got %q", again.refusal)
	}
	r.answer(&again)
	r.send(&back)
	r.answer(&back)
	if !back.written || r.queued(&back) {
		t.Fatalf("premise: the todo call must end with Dispatch already at todo: %+v", back)
	}
	r.step(&stop, stop.steps[0])
	landed := r.dispatch[ownerChild]
	if landed.status != "backlog" {
		t.Fatalf("premise: the backlog request sent before the restart must land, got %s", landed.status)
	}
	r.drain()
	got := r.dispatch[ownerChild]
	if record.InWorkStatus(got.status) && got.seq > landed.seq {
		return
	}
	var told int
	for _, row := range irrRowsAfter(t, r.ownerRig, back.row.id) {
		notice, ok := row.payload.(record.ControllerNotice)
		if ok && row.issue == ownerChild && notice.Kind == "message-refused" && strings.Contains(notice.Reason, "todo on "+ownerChild) {
			told++
		}
	}
	if told == 0 {
		t.Errorf("invariant 5: the backlog request sent before the restart landed at %d after the todo call's row ended, and the todo ended unwritten with no refusal and no notice: Dispatch=%s (seq=%d) record=%s",
			landed.seq, got.status, got.seq, issue(t, r.pool, ownerChild).Status)
	}
}
