//go:build e2e && composed_v87_preplan_writer

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

var obsoleteHoldsLoadedRevision string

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
	project := os.Getenv("LEGION_E2E_COMPOSED_V87_COPY_PROJECT")
	if project != "" {
		absent := strings.Split(os.Getenv("LEGION_E2E_COMPOSED_FORMS"), ",")
		for i, form := range absent {
			if !slices.Contains(forms, form) || slices.Contains(absent[:i], form) {
				t.Fatalf("the pre-plan writer cannot add form %q to the copy", form)
			}
		}
		forms = absent
	}
	r := newV87PrePlanRig(t, p, board, project, len(forms))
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

func newV87PrePlanRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, copyProject string, issues int) *stepRecordsRig {
	t.Helper()
	project, admission := copyProject, 16
	if project == "" {
		project, admission = "SR"+randomSuffix(t)[:6], 4
	}
	proof.cfg.Project = project
	proof.cfg.Projects = map[string]config.Project{project: {}}
	proof.cfg.AdmissionCap = admission
	var err error
	if proof.project, err = claim.ProjectToken(project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &stepRecordsRig{liveProof: proof, dispatch: dispatch, github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{},
		waits: make(chan claim.Token, 16)}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	if copyProject == "" {
		r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Step records"}, http.StatusCreated, nil)
	}
	r.person(http.MethodPut, "/api/v1/projects/"+project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	for place := range issues {
		created, spec := v87ApprovedIssue(r, walkTitles[place])
		r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
		r.issues = append(r.issues, walkIssue{key: created.Key, title: walkTitles[place], number: int(number) + 1 + place})
		r.on(created.Key)
		r.github.open("legion/"+r.key, r.number)
		seedV87PrePlanRoot(r, created.Rank, created.LastSeq, spec)
	}
	r.boot()
	for _, issue := range r.issues {
		r.on(issue.key)
		r.worker(claim.RoleArchitect)
	}
	r.on(r.issues[0].key)
	return r
}

func v87ApprovedIssue(r *stepRecordsRig, title string) (createdIssue, string) {
	r.t.Helper()
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title,
		"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &created)
	if created.Key == "" || created.PrimaryArtifactID == "" {
		r.t.Fatalf("Dispatch created %q with no key or no primary document", title)
	}
	var review struct {
		Version int    `json:"version"`
		State   string `json:"state"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+created.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, &review)
	if review.Version != 1 || review.State != "approved" {
		r.t.Fatalf("the person's review of the spec of %s = %s at version %d, want approved at version 1", created.Key, review.State, review.Version)
	}
	return created.createdIssue, created.PrimaryArtifactID
}

func seedV87PrePlanRoot(r *stepRecordsRig, rank string, seq int64, spec string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: "One issue walks to done", Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: rank, LastDispatchSeq: seq, HandedOver: true,
		}); err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: r.key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, stepRecordsPullRequest(r.key, r.number))
	}); err != nil {
		t.Fatalf("seed %s: %v", r.key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.key, err)
	}
	architect := r.token(claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch on %s: %v", r.key, err)
	}
	writePrompt(t, r.cfg, architect)
}
