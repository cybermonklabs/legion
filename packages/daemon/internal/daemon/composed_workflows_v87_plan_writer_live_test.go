//go:build e2e && composed_v87_plan_writer

package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var obsoleteHoldsLoadedRevision string

// This overlay compiles in the archived plan and planner releases, where step_starts and phases
// still store the place separately from the entry. The fixture writes plans through those releases.
func TestComposedWorkflowsCaptureV87Plan(t *testing.T) {
	// Not parallel: the driver owns both transfer databases and the dedicated broker.
	form := os.Getenv("LEGION_E2E_COMPOSED_FORMS")
	switch form {
	case "grandfathered-plan", "later-unattested":
		if obsoleteHoldsLoadedRevision != "7a5969af083f634b7d189a758c6760cabd0dbead" {
			t.Fatal("v87 unattested plan fixture requires the pinned pre-attestation writer")
		}
	case "planner-blocks":
		if obsoleteHoldsLoadedRevision != "a1d9a8204b6e00dbafd5e29ffbadbadb6c6b7de9" {
			t.Fatal("v87 planner-block fixture requires the pinned old document writer")
		}
	default:
		t.Fatalf("v87 plan writer has no observed fixture %q", form)
	}
	p, board, dir := openV87Writer(t)
	var r *ownerStepsRig
	if project := os.Getenv("LEGION_E2E_COMPOSED_V87_COPY_PROJECT"); project != "" {
		// A copy of a real project: the plan's issue is new to the copy's own project, and the walk
		// needs nothing of the copy's other issues.
		r = newV87SharedOwner(t, p, board, v87PrePlan{Writer: v87CopyReceiptWriter, Project: project, Complete: true}, form)
	} else if os.Getenv("LEGION_E2E_COMPOSED_EARLY_CHAIN") == "1" {
		prior := readV87PrePlan(t, dir)
		r = newV87SharedOwner(t, p, board, prior, form)
	} else {
		r = newOwnerStepsRig(t, p, board, 1, config.Project{})
	}
	var document, task string
	if form == "planner-blocks" {
		document, task = r.plannerAtTheTop(), "default"
	} else {
		document, task = r.givePlan("implementer"), "a"
		r.openGate(phase.Implementing)
		r.worker(claim.RoleImplementer).take()
	}
	owner, worker := r.worker(claim.RoleArchitect), r.worker(claim.RoleImplementer)
	r.d.stop()
	board.stop()

	var tree, parent, status, kind, entryTask, session, claimState string
	var generation, launch uint64
	var place int
	var entry, starts int64
	pool := r.st.Pool()
	if err := pool.QueryRow(t.Context(), `select i.tree, coalesce(i.parent, ''), i.status, i.generation,
		p.running_kind, p.position, x.entry, x.entry_task, s.starts, c.session, c.generation, c.state
		from issues i join plan_tasks p on p.issue = i.key and p.generation = i.generation
		join step_starts s on s.issue = i.key and s.task = p.task and s.kind = p.running_kind and s.place = p.position
		join phases x on x.issue = i.key and x.role = 'implementer'
		join claims c on c.issue = i.key and c.token = $3
		where i.key = $1 and p.task = $2 and i.phase = 'implementing' and s.run = 'open'`, r.key, task, worker.token).
		Scan(&tree, &parent, &status, &generation, &kind, &place, &entry, &entryTask, &starts, &session, &launch, &claimState); err != nil {
		t.Fatalf("read the older writer's entered implementing run: %v", err)
	}
	if entry <= 0 || starts <= 0 || generation == 0 || tree == "" || status == "" || document == "" || session != worker.session || owner.session == "" || entryTask == "" {
		t.Fatal("v87 plan writer did not persist the entered run and the real owner and worker sessions")
	}
	body, err := json.MarshalIndent(map[string]any{
		"writer": obsoleteHoldsLoadedRevision, "form": form, "project": r.cfg.Project, "issue": r.key, "tree": tree, "parent": parent,
		"status": status, "generation": generation, "phase": "implementing", "task": task, "kind": kind, "place": place,
		"document": document, "pull": r.number, "head": stepRecordsHead, "complete": true,
		"entry": map[string]any{"task": task, "kind": kind, "place": place, "role": claim.RoleImplementer, "claim": worker.token,
			"entry": entry, "starts": starts, "branch": claim.IssueBranch(r.key), "entry_task_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(entryTask))),
			"session": session, "launch": launch, "claim_state": claimState},
		"architect": map[string]any{"role": claim.RoleArchitect, "claim": owner.token, "session": owner.session},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, form+"-operations.json"), append(body, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

type v87PrePlanIssue struct {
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

type v87PrePlan struct {
	Writer   string            `json:"writer"`
	Project  string            `json:"project"`
	Issues   []v87PrePlanIssue `json:"issues"`
	Complete bool              `json:"complete"`
}

// v87CopyReceiptWriter is the writer a pre-plan receipt names where its four issues are the real
// copy's own or were added to it by their own writers, each named in the candidate's census.
const v87CopyReceiptWriter = "real-copy"

func readV87PrePlan(t *testing.T, dir string) v87PrePlan {
	t.Helper()
	var prior v87PrePlan
	raw, err := os.ReadFile(filepath.Join(dir, "v87-preplan-writer.json"))
	writer := "0031d91331fc7f175b75e08c1b4aee00248d3620"
	if project := os.Getenv("LEGION_E2E_COMPOSED_V87_COPY_PROJECT"); project != "" {
		writer = v87CopyReceiptWriter
	}
	if err != nil || json.Unmarshal(raw, &prior) != nil || !prior.Complete || prior.Project == "" ||
		prior.Writer != writer || len(prior.Issues) != 4 {
		t.Fatal("earlier writer chain requires the four observed issues from the pinned pre-plan writer or the real copy")
	}
	for _, f := range prior.Issues {
		project, number, ok := strings.Cut(f.Issue, "-")
		if !ok || project != prior.Project || number == "" || strings.Trim(number, "0123456789") != "" ||
			f.Claim == "" || f.Generation == 0 || f.Entry <= 0 || f.Task == "" || f.Session == "" || f.Pull == 0 || f.Branch == "" {
			t.Fatalf("pre-plan fixture %s has no exact issue, claim or entered run", f.Form)
		}
	}
	return prior
}

func openV87Writer(t *testing.T) (liveProof, *scratchDispatch, string) {
	t.Helper()
	nats, root := os.Getenv(liveNATSURLEnv), os.Getenv("LEGION_E2E_REPO_ROOT")
	dsn, dispatchDSN := os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DAEMON"), os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DISPATCH")
	dir := os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE")
	if nats == "" || root == "" || dsn == "" || dispatchDSN == "" || dir == "" {
		t.Fatal("v87 plan writer needs the isolated broker, archive, both transfer databases and evidence directory")
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{root: root, natsURL: nats})
	board.stop()
	board.database = dispatchDSN
	board.start()
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = dsn
	p := liveProof{t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), notices: newNoticeListener(), records: record.NewStore()}
	listener := httptest.NewServer(p.notices)
	t.Cleanup(listener.Close)
	p.cfg.EnvoyURL, p.js = listener.URL, workflowJetStream(t, nats)
	var err error
	if p.st, err = store.Open(t.Context(), dsn); err != nil {
		t.Fatalf("open the v87 plan writer's transfer store: %v", err)
	}
	t.Cleanup(p.st.Close)
	if _, err := p.st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the v87 plan writer's transfer store: %v", err)
	}
	return p, board, dir
}

func v87SharedSteps(t *testing.T, proof liveProof, board *scratchDispatch, prior v87PrePlan) *stepRecordsRig {
	t.Helper()
	proof.cfg.Project, proof.cfg.DispatchURL, proof.cfg.AdmissionCap = prior.Project, board.base, 16
	proof.cfg.Projects = map[string]config.Project{prior.Project: {}}
	var err error
	proof.project, err = claim.ProjectToken(prior.Project)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(proof.cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &stepRecordsRig{liveProof: proof, dispatch: board, github: newStepRecordsGitHub(t),
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}
	for _, old := range prior.Issues {
		r.github.open(old.Branch, old.Pull)
	}
	return r
}

func newV87SharedOwner(t *testing.T, proof liveProof, board *scratchDispatch, prior v87PrePlan, form string) *ownerStepsRig {
	t.Helper()
	r := &ownerStepsRig{stepRecordsRig: v87SharedSteps(t, proof, board, prior), specs: map[string]string{}}
	title, number := "Planner archive components", 11801
	if form == "grandfathered-plan" {
		title, number = "Unattested retained changes", 11802
	}
	if form == "later-unattested" {
		title, number = "Unattested version comparison", 11803
	}
	var spec struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": prior.Project, "title": title,
		"spec": "Check the change using the project workflow."}, http.StatusCreated, &spec)
	if spec.Key == "" || spec.PrimaryArtifactID == "" {
		t.Fatal("the earlier Dispatch did not create the plan writer's issue and spec")
	}
	created := spec.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
	r.specs[created.Key] = spec.PrimaryArtifactID
	r.issues = []walkIssue{{key: created.Key, title: title, number: number}}
	r.on(created.Key)
	r.seedAdmitted(created.Rank, created.LastSeq)
	r.boot()
	r.worker(claim.RoleArchitect)
	return r
}
