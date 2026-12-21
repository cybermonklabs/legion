//go:build e2e && composed_v87_preplan_writer

package daemon

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

var obsoleteHoldsLoadedRevision string

// TestComposedWorkflowsCapturePrePlan uses the last planner flow before admission writes plans.
func TestComposedWorkflowsCapturePrePlan(t *testing.T) {
	// Not parallel: the owning driver reserved both databases and the broker for this sequence.
	const revision = "0031d91331fc7f175b75e08c1b4aee00248d3620"
	if obsoleteHoldsLoadedRevision != revision {
		t.Fatal("pre-plan writer is not the pinned v23.12.0 executable")
	}
	root, nats := os.Getenv("LEGION_E2E_REPO_ROOT"), os.Getenv(liveNATSURLEnv)
	dsn, dispatchDSN := os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DAEMON"), os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DISPATCH")
	dir := os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE")
	if root == "" || nats == "" || dsn == "" || dispatchDSN == "" || dir == "" {
		t.Fatal("pre-plan writer needs both blank transfer databases, the archive and the isolated broker")
	}
	js := workflowJetStream(t, nats)
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	board := startScratchDispatchOn(t, scratchDispatchOptions{root: root, natsURL: nats})
	board.stop()
	board.database = dispatchDSN
	board.start()
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = dsn
	cfg.LaunchFailureLimit = 1
	p := liveProof{t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), notices: newNoticeListener(), records: record.NewStore()}
	listener := httptest.NewServer(p.notices)
	t.Cleanup(listener.Close)
	p.cfg.EnvoyURL, p.js = listener.URL, js
	var err error
	if p.st, err = store.Open(t.Context(), dsn); err != nil {
		t.Fatalf("open the pre-plan writer's transfer store: %v", err)
	}
	t.Cleanup(p.st.Close)
	if _, err := p.st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the pre-plan writer's transfer store: %v", err)
	}
	var noPlans bool
	if err := p.st.Pool().QueryRow(t.Context(), `select to_regclass('plan_tasks') is null and to_regclass('issue_plans') is null`).Scan(&noPlans); err != nil || !noPlans {
		t.Fatalf("pre-plan writer's database already has plan tables: %v", err)
	}

	forms := []string{"legacy-implementing", "legacy-reviewing", "legacy-parent", "held-early"}
	r := newStepRecordsRigWith(t, p, board, len(forms))
	type saved struct {
		Form       string      `json:"form"`
		Issue      string      `json:"issue"`
		Phase      phase.Phase `json:"phase"`
		Role       claim.Role  `json:"role"`
		Claim      claim.Token `json:"claim"`
		Generation uint64      `json:"generation"`
		Entry      int64       `json:"entry"`
		Task       string      `json:"entry_task"`
		Session    string      `json:"session"`
		Pull       int         `json:"pull"`
		Head       string      `json:"head"`
		Branch     string      `json:"branch"`
	}
	var rows []saved
	for i, form := range forms {
		r.on(r.issues[i].key)
		r.plan()
		role, stands := claim.RoleImplementer, phase.Implementing
		if form == "legacy-reviewing" {
			r.implement()
			r.test()
			role, stands = claim.RoleReviewer, phase.Reviewing
		}
		worker := r.worker(role)
		worker.take()
		if form == "held-early" {
			worker.endTurn()
			worker.waitState(supervise.StateIdle)
			claimView := r.d.claim(worker.token)
			if claimView.Locator == nil {
				t.Fatal("the historical implementer's exact locator must exist before losing its process")
			}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			r.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the fixture runtime refused to resume the lost process")})
			if err := worker.sh.conn.Close(); err != nil {
				t.Fatal(err)
			}
			worker.waitState(supervise.StateFailed)
			r.waitPhaseOf(r.key, phase.Held)
			stands = phase.Held
		}
		row := saved{Form: form, Issue: r.key, Role: role, Claim: worker.token, Pull: r.number,
			Head: stepRecordsHead, Branch: claim.IssueBranch(r.key)}
		if err := p.st.Pool().QueryRow(t.Context(), `select i.phase, i.generation, p.entry, p.entry_task, c.session
			from issues i join phases p on p.issue = i.key and p.role = $2 join claims c on c.issue = i.key and c.token = $3
			where i.key = $1`, r.key, role, worker.token).Scan(&row.Phase, &row.Generation, &row.Entry, &row.Task, &row.Session); err != nil {
			t.Fatalf("read the pre-plan %s entry: %v", form, err)
		}
		if row.Phase != stands || row.Generation == 0 || row.Entry <= 0 || row.Task == "" || row.Session != worker.session || row.Session == "" {
			t.Fatalf("pre-plan %s did not reach its own accepted %s entry", form, stands)
		}
		rows = append(rows, row)
	}
	r.d.stop()
	board.stop()
	out, err := json.MarshalIndent(map[string]any{"writer": revision, "project": r.cfg.Project, "issues": rows, "complete": true}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "v87-preplan-writer.json"), append(out, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
