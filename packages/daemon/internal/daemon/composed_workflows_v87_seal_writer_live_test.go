//go:build e2e && composed_v87_seal_writer

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const v87SealWait = 20 * time.Second

// TestComposedWorkflowsSealV87 uses the same databases as the older writers, then applies the
// final predecessor's typed record writers to rows its older release still serves.
func TestComposedWorkflowsSealV87(t *testing.T) {
	// Not parallel: the writer and the candidate take turns on the same project.
	if obsoleteHoldsLoadedRevision != "7a5969af083f634b7d189a758c6760cabd0dbead" {
		t.Fatal("early project must be sealed by the pinned v28.13.1 executable")
	}
	p, board, dir := openV87Writer(t)
	mode := os.Getenv("LEGION_E2E_COMPOSED_EARLY_SEAL")
	if mode == "migrate" {
		// openV87Writer has brought the restored copy of a real project to this release's schema
		// with this release's own Store.Migrate, and its Dispatch has made its own database.
		var newest int64
		if err := p.st.Pool().QueryRow(t.Context(), `select max(version) from schema_version`).Scan(&newest); err != nil {
			t.Fatalf("read the migrated copy's schema version: %v", err)
		}
		board.stop()
		writeV87Receipt(t, filepath.Join(dir, "v87-early-migrate.json"), map[string]any{
			"writer": obsoleteHoldsLoadedRevision, "newest": newest, "complete": true,
		})
		return
	}
	prior := readV87PrePlan(t, dir)
	r := &ownerStepsRig{stepRecordsRig: v87SharedSteps(t, p, board, prior)}
	// The daemon launches the project's controller here, which reads the controller's role file and
	// skills from its repository's tree; the stand-in GitHub of this release answers no tree.
	tree := v87ControllerTreeGitHub(t, r.github.url)
	r.tune = func(o *overrides) { o.githubAPI = tree }
	var settled map[string]string
	var pause int64
	var pauseSession string
	switch mode {
	case "paused":
		pause, pauseSession = pauseV87OldProject(t, r)
	case "unpaused":
		settled = sealV87EarlyProject(t, r, prior)
	case "schema":
		// openV87Writer has applied only the pinned release's migrations to the blank store.
		var records int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from issues`).Scan(&records); err != nil || records != 0 {
			t.Fatalf("fresh v28.13.1 schema contains %d issues: %v", records, err)
		}
	case "overlap":
		r.boot()
		if r.d.state().Issues[prior.Issues[0].Issue].Phase == "" {
			t.Fatal("the earlier daemon did not serve the original live issue")
		}
		writeV87Receipt(t, filepath.Join(dir, "v87-overlap-ready.json"), map[string]any{
			"writer": obsoleteHoldsLoadedRevision, "project": prior.Project, "dispatch": board.base, "daemon": r.d.base,
		})
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		r.d.stop()
	default:
		t.Fatalf("the early writer cannot seal unknown mode %q", mode)
	}
	board.stop()
	writeV87Receipt(t, filepath.Join(dir, "v87-early-"+mode+".json"), map[string]any{
		"writer": obsoleteHoldsLoadedRevision, "project": prior.Project, "settled": settled,
		"pause": pause, "pause_session": pauseSession, "complete": true,
	})
}

// v87ControllerTreeGitHub answers the controller launch's read of liveRepo's tree at the commit its
// main stands at (base-main in the stand-in) with an empty tree, a repository with no role file or
// skills, as GitHub answers such a repository; every other request goes to upstream unchanged.
func v87ControllerTreeGitHub(t *testing.T, upstream string) string {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/"+liveRepo+"/git/trees/base-main" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"sha":"base-main","tree":[],"truncated":false}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func sealV87EarlyProject(t *testing.T, r *ownerStepsRig, prior v87PrePlan) map[string]string {
	t.Helper()
	ctx := t.Context()
	pool, records := r.st.Pool(), record.NewStore()
	var currentPlans int
	keys := make([]string, 0, len(prior.Issues))
	var parent v87PrePlanIssue
	for _, old := range prior.Issues {
		keys = append(keys, old.Issue)
		if old.Form == "legacy-parent" {
			parent = old
		}
	}
	if parent.Issue == "" {
		t.Fatal("the versioned release never got its no-plan parent from the oldest writer")
	}
	if err := pool.QueryRow(ctx, `select count(*) from issue_plans where issue = any($1)`, keys).Scan(&currentPlans); err != nil || currentPlans != 0 {
		t.Fatalf("the earlier default-plan boundary left %d plans, want none: %v", currentPlans, err)
	}

	create := func(title, status string, fields map[string]string) createdIssue {
		t.Helper()
		body := map[string]string{"project": prior.Project, "title": title, "spec": "Choose a fixture input and record the decision."}
		for key, value := range fields {
			body[key] = value
		}
		var made createdIssue
		r.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &made)
		r.person(http.MethodPatch, "/api/v1/issues/"+made.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &made)
		if made.Key == "" || made.LastSeq <= 0 {
			t.Fatalf("earlier Dispatch did not record %s", title)
		}
		return made
	}

	// On a copy of a real project, the candidate's census names each case the copy already holds
	// (LEGION_E2E_COMPOSED_V87_PRESENT, case to key) and each claim state it holds
	// (LEGION_E2E_COMPOSED_V87_PRESENT_STATES); this release writes only the others.
	present := map[string]string{}
	if raw := os.Getenv("LEGION_E2E_COMPOSED_V87_PRESENT"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &present); err != nil {
			t.Fatalf("read the copy's present cases: %v", err)
		}
	}
	presentStates := strings.Split(os.Getenv("LEGION_E2E_COMPOSED_V87_PRESENT_STATES"), ",")
	held := func(name, title, status string, fields map[string]string) (createdIssue, bool) {
		if key := present[name]; key != "" {
			return createdIssue{Key: key}, false
		}
		return create(title, status, fields), true
	}
	child, _ := held("open-child", "Shared input still needs review", "in_progress", map[string]string{"parent": parent.Issue})
	done, wroteDone := held("already-done", "Completed project cleanup", "done", nil)
	admitted, wroteAdmitted := held("admitted", "Admitted boundary sample", "in_progress", nil)
	waiting, wroteWaiting := held("waiting-person", "Human decision about fallback", "in_progress", nil)
	if wroteWaiting {
		r.walkIssue = walkIssue{key: waiting.Key, number: 11900}
		r.seedAdmitted(waiting.Rank, waiting.LastSeq)
		// A root waits on a person only while it holds its slot (record.CanWaitOnPerson): this
		// release's own slot writer gives the started root the next free one, as admission does.
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			slots, err := records.Slots(ctx, tx)
			if err != nil {
				return err
			}
			index := 0
			for _, slot := range slots {
				index = max(index, slot.Index+1)
			}
			return records.PutSlot(ctx, tx, record.Slot{Issue: waiting.Key, Index: index, AdmittedAt: time.Now().UTC()})
		}); err != nil {
			t.Fatalf("earlier slot writer for the waiting root: %v", err)
		}
	}
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	controller, architect := claim.ControllerToken(r.project), r.token(claim.RoleArchitect)
	t.Logf("seal unpaused: boot project=%s project_token=%s mode=%s controller=%s waiting_issue=%s architect=%s rank=%s last_dispatch_seq=%d status=in_progress label=legion",
		r.cfg.Project, r.project, r.cfg.ControllerLaunch, controller, waiting.Key, architect, waiting.Rank, waiting.LastSeq)
	r.boot()
	waitV87SealLaunch(t, r, waiting.Key, controller, false)
	// A running project's controller has registered; one left launching is a state the next boot
	// of this release never launches again (controllerKeeper.keep).
	registration := readyV87Controller(t, r, lastLaunch(t, r.rt, controller))
	if err := os.WriteFile(v87ControllerSecret(t), []byte(registration.Secret), 0o600); err != nil {
		t.Fatalf("keep the earlier controller's secret for its paused copy: %v", err)
	}
	t.Logf("seal unpaused: controller=%s registered as %s and ready", controller, v87ControllerSession)
	var ownerSession string
	if wroteWaiting {
		waitV87SealLaunch(t, r, waiting.Key, architect, true)
		t.Logf("seal unpaused: register waiting issue architect=%s", architect)
		owner := r.worker(claim.RoleArchitect)
		ownerSession = owner.session
		t.Logf("seal unpaused: registered waiting issue architect=%s session=%s", architect, owner.session)
		askV87SealQuestion(t, r.dispatch, owner.session, waiting.Key)
		t.Logf("seal unpaused: wait for issue=%s to enter %s", waiting.Key, phase.AwaitingPerson)
		r.waitPhaseOf(waiting.Key, phase.AwaitingPerson)
		t.Logf("seal unpaused: issue=%s entered %s; stop old daemon", waiting.Key, phase.AwaitingPerson)
	}
	r.d.stop()
	t.Logf("seal unpaused: old daemon stopped; read the stopped project")
	if _, ok, err := r.st.ReadClaim(ctx, controller); err != nil || !ok {
		t.Fatalf("the earlier project did not persist its real controller claim: %v", err)
	}
	var openAsk string
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		wait, err := records.Issue(ctx, tx, waiting.Key)
		if err != nil {
			return err
		}
		if wait == nil || wait.Phase != phase.AwaitingPerson || wait.Awaiting == nil || wait.Awaiting.Ask == "" {
			return fmt.Errorf("the earlier architect's question left no durable human wait")
		}
		openAsk = wait.Awaiting.Ask
		issue, err := records.Issue(ctx, tx, parent.Issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Generation != parent.Generation || issue.Phase != phase.Implementing && issue.Phase != phase.AwaitingChildren {
			return fmt.Errorf("no earlier no-plan parent in its original generation and implementing boundary")
		}
		if issue.Phase != phase.AwaitingChildren {
			now := time.Now().UTC()
			issue.Phase, issue.Hold, issue.ChildrenWaitedAt = phase.AwaitingChildren, nil, &now
			issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: parent.Task,
				Reason: "The admission pass stopped the implementing phase while its Dispatch child was open.",
				Since:  now, Children: []string{child.Key}}
			if err := records.PutIssue(ctx, tx, *issue); err != nil {
				return err
			}
		}
		if issue.ChildrenWait == nil || issue.ChildrenWait.Start != phase.Implementing ||
			!slices.Contains(issue.ChildrenWait.Children, child.Key) || issue.ChildrenWaitedAt == nil {
			return fmt.Errorf("the earlier parent did not retain the implementing wait, child and prior-entry fence")
		}
		for _, v := range []struct {
			issue  createdIssue
			wrote  bool
			phase  phase.Phase
			status string
			title  string
		}{
			{done, wroteDone, phase.Done, "done", "Completed project cleanup"},
			{admitted, wroteAdmitted, phase.Admitted, "in_progress", "Admitted boundary sample"},
		} {
			if !v.wrote {
				continue
			}
			if err := records.PutIssue(ctx, tx, record.Issue{Key: v.issue.Key, Tree: v.issue.Key, Project: prior.Project,
				Title: v.title, Phase: v.phase, Generation: 1, Status: v.status, DispatchStatus: v.status,
				Rank: v.issue.Rank, LastDispatchSeq: v.issue.LastSeq, HandedOver: v.phase == phase.Admitted,
				Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("earlier typed issue writers: %v", err)
	}
	// An admitted root at in_progress runs in a tree its admission opened under the workflow
	// (seedAdmitted). Without that lifecycle, admission releases the root at its next pass.
	if wroteAdmitted {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, admitted.Key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of the admitted root %s: %v", admitted.Key, err)
		}
	}
	writeV87Receipt(t, filepath.Join(os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE"), "v87-human-question.json"),
		map[string]string{"issue": waiting.Key, "ask": openAsk, "session": ownerSession})
	for _, state := range supervise.States() {
		if slices.Contains(presentStates, string(state)) {
			continue
		}
		name := claim.Agent("fixture-" + strings.ReplaceAll(string(state), "_", "-"))
		token, err := claim.AgentToken(r.project, done.Key, name)
		if err != nil {
			t.Fatal(err)
		}
		c := supervise.Claim{Token: token, Project: r.project, Issue: done.Key, Tree: done.Key,
			Role: claim.RoleImplementer, State: state, Generation: 1}
		switch state {
		case supervise.StateRegistered, supervise.StateReady, supervise.StateWorking, supervise.StateIdle,
			supervise.StateSuspended, supervise.StateFailed, supervise.StateRetired:
			c.Session = "ses_fixture_" + string(state)
			c.SessionFile = handoffSessionFile(c.Session)
		}
		switch state {
		case supervise.StateShimConnected, supervise.StateRegistered, supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
			c.Locator = &runtime.Locator{Runtime: "tmux", Claim: token, Incarnation: "fixture-" + string(state),
				Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
		case supervise.StateSuspended:
			c.SuspendedBy = supervise.SuspendedByOperator
		}
		if err := r.st.PutClaim(ctx, c); err != nil {
			t.Fatalf("earlier claim store refused state %s: %v", state, err)
		}
	}
	written := map[string]string{"open-child": child.Key, "already-done": done.Key, "admitted": admitted.Key, "waiting-person": waiting.Key}
	writeV87Receipt(t, filepath.Join(os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE"), "v87-early-unpaused-writers.json"), map[string]any{
		"writer": obsoleteHoldsLoadedRevision, "wrote": map[string]bool{"already-done": wroteDone, "admitted": wroteAdmitted,
			"waiting-person": wroteWaiting, "open-child": present["open-child"] == ""},
	})
	return written
}

func waitV87SealLaunch(t *testing.T, r *ownerStepsRig, issue string, token claim.Token, allowResume bool) {
	t.Helper()
	t.Logf("seal unpaused: await launch claim=%s allow_resume=%t", token, allowResume)
	if !testwait.Holds(v87SealWait, 50*time.Millisecond, func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return call.Spec.Claim == token && (call.Method == "Spawn" || allowResume && call.Method == "Resume")
		})
	}) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		var state, phase, status, rank string
		var hasSlot, handover bool
		claimErr := r.st.Pool().QueryRow(ctx, `select state from claims where token = $1`, token).Scan(&state)
		issueErr := r.st.Pool().QueryRow(ctx, `select i.phase,i.dispatch_status,i.rank,i.handed_over,
			exists (select from slots s where s.issue=i.key) from issues i where i.key=$1`,
			issue).Scan(&phase, &status, &rank, &handover, &hasSlot)
		var launches []string
		for _, call := range r.rt.Calls() {
			if call.Method == "Spawn" || call.Method == "Resume" {
				launches = append(launches, call.Method+":"+string(call.Spec.Claim))
			}
		}
		t.Fatalf("seal unpaused: no launch for %s within %s (project=%s project_token=%s claim_state=%q claim_read=%v; waiting_issue=%s phase=%q status=%q rank=%q handed_over=%t slot=%t issue_read=%v; observed launches=%v)",
			token, v87SealWait, r.cfg.Project, r.project, state, claimErr, issue, phase, status, rank, handover, hasSlot, issueErr, launches)
	}
	t.Logf("seal unpaused: observed launch claim=%s", token)
}

func askV87SealQuestion(t *testing.T, board *scratchDispatch, session, issue string) {
	t.Helper()
	t.Logf("seal unpaused: send real Dispatch question issue=%s session=%s", issue, session)
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), v87SealWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bun", dispatchCLI(liveCLICheckout(t)), "ask", "--issue", issue,
		"--question", "Which fixture input should this issue read?", "--option", "Local input", "--option", "Remote input")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + dir,
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"), "XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"), "ENVOY_CONFIG_FILE=" + filepath.Join(dir, "envoy.json"),
		"DISPATCH_STATE_DIR=" + filepath.Join(dir, "dispatch-state"), "DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + session, "DISPATCH_URL=" + board.base, "DISPATCH_TOKEN=" + board.token}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("seal unpaused: Dispatch question for %s from %s did not return successfully (deadline: %v): %v: %s",
			issue, session, ctx.Err(), err, strings.ReplaceAll(string(out), board.token, "<fixture bearer>"))
	}
	t.Logf("seal unpaused: Dispatch accepted question issue=%s session=%s", issue, session)
}

// v87ControllerSession is the earlier project's controller session, which the unpaused seal
// registers and the paused copy's controller resumes.
const v87ControllerSession = "ses_earlier_project_controller"

// readyV87Controller registers launch's agent as the project's controller session and brings it to
// ready, as the controller's pod does, and answers its registration.
func readyV87Controller(t *testing.T, r *ownerStepsRig, launch runtime.SpawnSpec) api.ControllerRegisterResponse {
	t.Helper()
	_, registration := registeredLaunch(t, r.d, r.built, launch, v87ControllerSession)
	status, _ := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: v87ControllerSession, Secret: registration.Secret, Generation: launch.Generation,
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("the earlier controller's ready got %d", status)
	}
	return registration
}

// v87ControllerSecret is the file under the chain's private directory (never the evidence, which
// a hosted run uploads) that keeps the registered controller's secret across the stopped daemon.
func v87ControllerSecret(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("LEGION_E2E_COMPOSED_EARLY_PRIVATE")
	if !filepath.IsAbs(dir) {
		t.Fatal("the early chain names no private directory for the controller's secret")
	}
	return filepath.Join(dir, "controller-secret")
}

func pauseV87OldProject(t *testing.T, r *ownerStepsRig) (int64, string) {
	t.Helper()
	const session = v87ControllerSession
	token := claim.ControllerToken(r.project)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	// The copy holds the controller the unpaused seal registered and readied. A controller's
	// process outlives a restart of its daemon, so it acts with the secret it was registered with.
	secret, err := os.ReadFile(v87ControllerSecret(t))
	if err != nil || len(secret) == 0 {
		t.Fatalf("seal paused: the unpaused seal left no controller secret: %v", err)
	}
	r.boot()
	if state := r.d.claim(token).State; state != string(supervise.StateReady) && state != string(supervise.StateIdle) {
		t.Fatalf("seal paused: the copy's controller %s stands %q, want the registered controller", token, state)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: session, Secret: string(secret)}, false)
	var grant api.GrantResponse
	if status != http.StatusOK || json.Unmarshal(body, &grant) != nil || grant.GrantID == "" {
		t.Fatalf("the earlier controller's grant got %d: %s", status, body)
	}
	// v28.13.1's pause service refuses a pause under the tmux runtime this rig runs
	// (pause.Unavailable), so once the registered controller has shown its grant, the stopped
	// project takes the controller's pause through the same store writer and stop rows that
	// service commits under the Kubernetes runtime.
	r.d.stop()
	by := store.PauseActor{Kind: store.PauseByController, Session: session}
	paused, _, err := r.st.Pause(t.Context(), store.PauseRequest{Project: r.cfg.Project, By: by, At: time.Now().UTC(),
		Reason: "Keep the isolated v87 project paused across the upgrade", StopRow: pause.StopRow})
	if err != nil || paused.ID <= 0 {
		t.Fatalf("the earlier controller's pause writer: %v", err)
	}
	if os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") == "v87-ended-pause" {
		if _, err := r.st.Resume(t.Context(), store.ResumeRequest{Project: r.cfg.Project, By: by, At: time.Now().UTC()}); err != nil {
			t.Fatalf("the earlier controller's resume control: %v", err)
		}
	}
	return paused.ID, session
}

func writeV87Receipt(t *testing.T, path string, value any) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
