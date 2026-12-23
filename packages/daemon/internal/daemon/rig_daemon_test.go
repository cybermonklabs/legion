package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// TestRigDaemon is the skill-scenario rig's daemon in a check of its own: the label's whole daemon
// on the rig of an issue that closes when its checks pass (done_by_checks_rig_test.go), with a real
// PostgreSQL, a real NATS, a Dispatch of its own and a GitHub stand-in of its own, over the fake
// runtime. Fake claimants work each task step. It reads no request. CI runs it in
// //packages/daemon/internal/daemon:daemon_test, in a test-x86_64 leg of ci.yaml.
// `label-texts.sh build` (packages/pi-legion/scripts/skill-scenarios/label-texts.sh) runs no case
// of it.
// From packages/daemon it runs alone as
// `go test ./internal/daemon -run '^TestRigDaemon$'`, and each case alone by its name:
//
//	-run '^TestRigDaemon$/^the_route$'
//	-run '^TestRigDaemon$/^the_transfer$'
//	-run '^TestRigDaemon$/^the_stacked_merge$'
//	-run '^TestRigDaemon$/^the_moments$'
//	-run '^TestRigDaemon$/^the_case_steps$'
//	-run '^TestRigDaemon$/^the_retro_after_a_close$'
//	-run '^TestRigDaemon$/^the_stacked_merge_before_merging$'
func TestRigDaemon(t *testing.T) {
	t.Parallel()
	started := time.Now()
	t.Cleanup(func() { t.Logf("all daemon rig cases completed in %s", time.Since(started)) })
	run, wait := subtestsAtOnce(t)

	run("the route", func(t *testing.T) {
		r := newRigDaemon(t, rigDaemonSteps)
		r.passSteps(0, len(rigDaemonSteps))
		implementer := r.worker(claim.RoleImplementer)
		r.taskOf(implementer)
		const text = "rig route case: src/config.ts loadConfig returns DEFAULTS on a parse error"
		if status, body := r.reportDefect(implementer, text); status != http.StatusOK {
			t.Fatalf("POST %s as the implementer in retro = %d %s, want 200", rigDefectRoute, status, body)
		}

		got := r.rigRecord()
		if len(got.Defects) != 1 || got.Defects[0].Role != string(claim.RoleImplementer) || got.Defects[0].Text != text {
			t.Fatalf("the record's defects are %+v, want one of role implementer with the text sent", got.Defects)
		}
		if got.Phase != string(phase.Retro) {
			t.Errorf("the record's phase is %q, want retro", got.Phase)
		}
		if failed := slices.IndexFunc(got.Steps, func(s rigDaemonStep) bool { return s.Kind == "retro" && s.Result == "failed" }); failed >= 0 {
			t.Errorf("the record's steps hold a failed retro: %+v", got.Steps[failed])
		}
		if !slices.ContainsFunc(got.Calls, func(c rigDaemonCall) bool {
			return c.Method == http.MethodPost && c.Path == rigDefectRoute && c.Status == http.StatusOK
		}) {
			t.Errorf("the record's calls hold no POST %s with status 200", rigDefectRoute)
		}
		t.Logf("the route case: defect %s of %s recorded, %s stands in %s", got.Defects[0].ID, got.Issue, got.Issue, got.Phase)
	})

	run("the transfer", func(t *testing.T) {
		r := newRigDaemon(t, rigDaemonSteps)
		r.passSteps(0, 1)
		token := r.token(claim.RoleImplementer)
		first := r.worker(claim.RoleImplementer)
		launch := lastLaunch(t, r.rt, token)
		if got, want := launch.Env["JJ_EMAIL"], "1+legion-implement[bot]@users.noreply.github.com"; got != want {
			t.Errorf("the implementer's JJ_EMAIL = %q, want %q", got, want)
		}

		second := "ses_second_" + randomSuffix(t)[:6]
		status, body := r.registerAs(launch.BootToken, second)
		if status != http.StatusConflict || refusalOf(body) != claim.SameAgentRefusal.Message {
			t.Fatalf("a second session's registration on %s = %d %s, want 409 naming SameAgentRefusal (%q)",
				token, status, body, claim.SameAgentRefusal.Message)
		}
		t.Logf("before the fresh session, %s's registration on %s answered %d %s", second, token, status, strings.TrimSpace(body))

		before := len(launchesSince(r.rt, token, 0))
		r.registerController()
		status, body = r.freshSession(claim.RoleImplementer)
		if status != http.StatusOK || strings.Contains(body, `"phaseNotRestarted"`) {
			t.Fatalf("the controller's fresh session of %s = %d %s, want 200 with no phaseNotRestarted", token, status, body)
		}
		first.closeConn()
		spawned := r.awaitNewLaunch(token, before, launch.BootToken)

		delete(r.claims, token)
		taken := r.worker(claim.RoleImplementer)
		if launches := launchesSince(r.rt, token, 0); len(launches) != before+1 {
			t.Fatalf("after the new session's ready the fake runtime holds %d launches of %s, want %d: the fresh session's one", len(launches), token, before+1)
		}
		if held := r.d.claim(token); held.Session != taken.session {
			t.Fatalf("after the fresh session %s names session %q, want the new session %s", token, held.Session, taken.session)
		}
		t.Logf("the transfer case: %s moved from %s to %s at generation %d, registered (200) and ready (204)",
			token, first.session, taken.session, spawned.Spec.Generation)
	})

	run("the stacked merge", func(t *testing.T) {
		r := newStackedRigDaemon(t)
		r.passSteps(0, len(rigDaemonSteps))
		r.retro()
		recordOutboxWrites(t, r.st.Pool())

		commit := r.merge()
		r.wantPhaseAfter("the stacked merge", phase.Merging)
		if got := outboxWrites(t, r.st.Pool(), r.key, record.OutboxKindDispatchStatus); got != 0 {
			t.Fatalf("the stacked merge wrote %d Dispatch status rows for %s, want none", got, r.key)
		}
		r.wantStackedMerge(commit)
		r.wantStackedMergeNotice()

		r.awaitProcessed("github", r.publishPullAs(r.number, "closed", fmt.Sprintf("pr-%d-closed-redelivery", r.number)))
		r.wantStackedMergeNotice()

		r.restart()
		r.wantPhaseAfter("the boot sweep", phase.Merging)
		r.wantStackedMerge(commit)
		r.wantStackedMergeNotice()
	})

	run("the stacked merge before merging", func(t *testing.T) {
		r := newStackedRigDaemon(t)
		r.passSteps(0, 1)
		recordOutboxWrites(t, r.st.Pool())

		r.standIn.merge(r.number, doneByChecksMergeCommit)
		r.mergeFact(r.number)
		r.wantPhaseAfter("the stacked merge", phase.Reviewing)
		r.passSteps(1, len(rigDaemonSteps))
		r.retro()
		r.wantStackedMerge(doneByChecksMergeCommit)
		r.wantStackedMergeNotice()
	})

	run("the moments", testRigMoments)
	run("the case steps", testRigCaseSteps)
	run("the retro after a close", testRigRetroAfterClose)
	wait()
}

var rigDaemonSteps = []string{"implementer", "reviewer", "acceptance:owner"}

const (
	rigStackedIssue = "ACME-0"
	rigStackedBase  = "legion/" + rigStackedIssue
	rigStackedPull  = 40
	rigStackedHead  = "5ac4ed0000000000000000000000000000000000"
)

const rigDefectRoute = "/legion/v1/defects/report"

type rigDaemonWorld struct {
	issue, title string
	ancestors    []*rigDispatchIssue
	child        *rigDispatchIssue
	number       int
	head, base   string
	steps        []string
	basePull     *record.PullRequest
}

type rigDaemon struct {
	*doneByChecksRig
	world                               rigDaemonWorld
	calls                               *rigCalls
	controllerSession, controllerSecret string
	daemonLog                           *slog.Logger
	personStatus                        func(issue, status string) createdIssue
	releaseRetroStart                   func()
	childStarted                        bool
}

func newRigDaemon(t *testing.T, steps []string) *rigDaemon {
	t.Helper()
	return newFakeRigDaemon(t, rigDaemonWorld{
		issue: doneByChecksIssue, title: doneByChecksTitle, number: doneByChecksPull, head: stepRecordsHead, base: "main", steps: steps,
	}, rigWorldFile{})
}

func newStackedRigDaemon(t *testing.T) *rigDaemon {
	t.Helper()
	base := stepRecordsPullRequest(rigStackedIssue, rigStackedPull)
	base.Base, base.HeadSHA = "main", rigStackedHead
	return newFakeRigDaemon(t, rigDaemonWorld{
		issue: doneByChecksIssue, title: doneByChecksTitle, number: doneByChecksPull, head: stepRecordsHead, base: rigStackedBase,
		steps: rigDaemonSteps, basePull: &base,
	}, rigWorldFile{Parent: rigStackedIssue})
}

func newFakeRigDaemon(t *testing.T, world rigDaemonWorld, file rigWorldFile) *rigDaemon {
	t.Helper()
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	standIn := newDoneByChecksGitHub(t)
	dispatchOptions := scratchDispatchOptions{natsURL: natsURL, github: standIn.url}
	if file.Child != nil && file.Child.Comment != "" {
		listener := httptest.NewServer(newControllerRoleListener())
		t.Cleanup(listener.Close)
		dispatchOptions.env = []string{"ENVOY_URL=" + listener.URL}
	}
	dispatch := startScratchDispatchOn(t, dispatchOptions)
	r := rigDaemonOver(t, proof, dispatch, standIn, world)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Rig daemon"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, http.StatusOK, nil)
	handed, spec := r.seedRigDispatch(file)
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	r.configureMoment(&o, file)
	r.start(o, handed, spec)
	return r
}

func rigDaemonOver(t *testing.T, proof liveProof, dispatch *scratchDispatch, standIn *doneByChecksGitHub, world rigDaemonWorld) *rigDaemon {
	t.Helper()
	project, _, ok := strings.Cut(world.issue, "-")
	if !ok {
		t.Fatalf("the issue %q is no Dispatch issue key", world.issue)
	}
	steps, err := planwords.ParseSteps(strings.Join(world.steps, " "))
	if err != nil {
		t.Fatalf("the steps %q: %v", world.steps, err)
	}
	proof.cfg.Project = project
	proof.cfg.Projects = map[string]config.Project{project: {DefaultSteps: steps}}
	proof.cfg.DispatchURL = dispatch.base
	if proof.project, err = claim.ProjectToken(project); err != nil {
		t.Fatal(err)
	}
	r := &rigDaemon{world: world, doneByChecksRig: &doneByChecksRig{standIn: standIn, stepRecordsRig: &stepRecordsRig{
		liveProof: proof, dispatch: dispatch, github: &stepRecordsGitHub{t: t, url: standIn.url},
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16),
	}}}
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.issues = []walkIssue{{key: world.issue, title: world.title, number: world.number}}
	r.on(world.issue)
	if r.world.base == "" {
		r.world.base = "main"
	}
	r.stepRecordsRig.githubRepository = standIn.options.repository
	if base := r.world.basePull; base != nil {
		r.standIn.openOn(base.Number, base.Branch, base.HeadSHA, base.Base)
	}
	r.standIn.openOn(r.number, claim.IssueBranch(r.key), r.world.head, r.world.base)
	return r
}

func (r *rigDaemon) start(o overrides, handed createdIssue, spec string) {
	t := r.t
	t.Helper()
	r.seedAt(handed.Rank, handed.LastSeq, spec)
	r.onTodaysLine(true)
	opened := r.publishPull(r.number, "opened")
	t.Logf("GitHub opened pull request #%d of %s from %s at %s: envelope %s", r.number, r.githubRepository, claim.IssueBranch(r.key), r.world.head, opened)
	r.bootRig(o)
	r.worker(claim.RoleArchitect)
}

type rigAppTokens struct{ *workflowTokenRecorder }

func (t rigAppTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.workflowTokenRecorder.Token(ctx, role, owner)
	if err != nil {
		return lease, err
	}
	var id string
	switch role {
	case appauth.Implement:
		id = "1"
	case appauth.Review:
		id = "2"
	default:
		return appauth.Lease{}, fmt.Errorf("the rig has no bot ID for the %q App", role)
	}
	lease.Identity.Email = id + "+" + lease.Identity.Name + "@users.noreply.github.com"
	return lease, nil
}

func (r *rigDaemon) bootRig(o overrides) {
	t := r.t
	t.Helper()
	o.workflowTokens = rigAppTokens{&workflowTokenRecorder{}}
	o.githubAPI = r.github.url
	o.taskConfirmedApplied = r.confirmations.add
	log := r.daemonLog
	if log == nil {
		log = r.log()
	}
	if r.logs == nil {
		r.logs = &syncBuffer{}
	}
	logger := slog.New(slog.NewMultiHandler(log.Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(t, r.cfg, o, logger)
	if r.calls == nil {
		r.calls = newRigCalls(t, r.d.base)
	}
	r.d.base = r.calls.url
}

func (r *rigDaemon) restart() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.calls = nil
	r.bootRig(fakeRuntime(r.rt, r.built))
	var bootID int64
	if err := r.st.Pool().QueryRow(r.t.Context(), "select max(id) from daemon_boot where project = $1", r.cfg.Project).Scan(&bootID); err != nil {
		r.t.Fatalf("read the restart's boot ID: %v", err)
	}
	r.awaitProcessed("daemon", fmt.Sprintf("boot:%s:%d", r.cfg.Project, bootID))
}

func (r *rigDaemon) wantPhaseAfter(action string, want phase.Phase) {
	r.t.Helper()
	if got := r.issueRow(r.key).Phase; got != want {
		r.t.Fatalf("after %s, %s stands in %q, want %q", action, r.key, got, want)
	}
}

func (r *rigDaemon) wantStackedMergeNotice() {
	r.t.Helper()
	got := writtenNotices(r.t, r.st.Pool(), r.key, record.PRMergedIntoBaseNotice)
	if len(got) != 1 || got[0].Role != claim.RoleArchitect ||
		!strings.Contains(got[0].Reason, fmt.Sprintf("#%d", r.number)) || !strings.Contains(got[0].Reason, r.world.base) {
		r.t.Fatalf("%s notices for %s = %+v, want one for its architect naming #%d and %s", record.PRMergedIntoBaseNotice, r.key, got, r.number, r.world.base)
	}
}

func (r *rigDaemon) wantStackedMerge(commit string) {
	r.t.Helper()
	pr := recordedPull(r.t, r.st.Pool(), r.key)
	if pr.Number != r.number || pr.State != record.PullRequestMerged || pr.MergeSHA != commit || pr.Base != r.world.base || !pr.MergedIntoIssueBase {
		r.t.Fatalf("%s's pull request is #%d %s at %q into %q, merged into another issue's branch %t; want #%d merged at %s into %s, merged into another issue's branch",
			r.key, pr.Number, pr.State, pr.MergeSHA, pr.Base, pr.MergedIntoIssueBase, r.number, commit, r.world.base)
	}
	if got := r.issueRow(r.key).Merge; got.Merged() {
		r.t.Fatalf("%s's merge snapshot = %+v, want none: a merge into another issue's branch is no merge of the issue", r.key, got)
	}
}

func (r *rigDaemon) seedAt(rank string, seq int64, spec string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := r.fixtureIssue(r.key, r.title, rank, seq, "in_progress", phase.Admitted)
		for i, ancestor := range r.world.ancestors {
			row := r.fixtureIssue(ancestor.Key, ancestor.Title, ancestor.Rank, ancestor.LastSeq, ancestor.Status, phase.Admitted)
			if i > 0 {
				row.Parent = &r.world.ancestors[i-1].Key
			}
			if err := recordtest.WriteIssue(ctx, tx, r.records, row); err != nil {
				return err
			}
			if ancestor.PrimaryArtifactID != "" {
				if err := r.records.PutGate(ctx, tx, record.DesignGate{
					Issue: ancestor.Key, ArtifactID: ancestor.PrimaryArtifactID, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
				}); err != nil {
					return err
				}
			}
		}
		if n := len(r.world.ancestors); n > 0 {
			issue.Parent = &r.world.ancestors[n-1].Key
		}
		if child := r.world.child; child != nil {
			parked := r.fixtureIssue(child.Key, child.Title, child.Rank, child.LastSeq, child.Status, phase.Done)
			parked.Parent = &r.key
			if _, err := seedIssueAt(ctx, tx, r.records, parked, phase.Done); err != nil {
				return err
			}
		}
		if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge)
			values ($1, $2, $3, $4, false)`, issue.Key, int64(issue.Generation), issue.Tree, time.Now()); err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: r.key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		if base := r.world.basePull; base != nil {
			held, err := r.records.Issue(ctx, tx, base.Issue)
			if err != nil {
				return err
			}
			if held == nil {
				row := r.fixtureIssue(base.Issue, "", "", 0, record.DoneStatus, phase.Done)
				row.Tree = base.Issue
				if _, err := seedIssueAt(ctx, tx, r.records, row, phase.Done); err != nil {
					return err
				}
			}
			if err := r.records.PutPullRequest(ctx, tx, *base); err != nil {
				return err
			}
		}
		pull := stepRecordsPullRequest(r.key, r.number)
		pull.Repo = issue.Repo
		pull.HeadSHA = r.world.head
		return r.records.PutPullRequest(ctx, tx, pull)
	}); err != nil {
		t.Fatalf("seed %s: %v", r.key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.treeKey(), treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.treeKey(), err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: r.token(claim.RoleArchitect), Project: r.project, Tree: r.treeKey(), Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch on %s: %v", r.key, err)
	}
}

func (r *rigDaemon) passSteps(from, to int) {
	r.t.Helper()
	for place := from; place < to; place++ {
		step, next := r.world.steps[place], phase.Retro
		if place+1 < len(r.world.steps) {
			next = stepPhase(r.t, r.world.steps[place+1])
		}
		r.passStep(step, next)
		r.t.Logf("the walk: step %d, %s, passed; %s stands in %s", place+1, step, r.key, next)
	}
}

func (r *rigDaemon) passStep(step string, next phase.Phase) {
	r.t.Helper()
	switch step {
	case "planner":
		r.stepOn(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, next)
	case "implementer":
		r.stepOn(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: r.world.head}, next)
	case "tester":
		r.stepOn(claim.RoleTester, "test", testCompletion(r.world.head), next)
	case "reviewer":
		if pull, _ := r.standIn.pullRequest(r.number); pull.merged {
			r.reviewMerged(r.world.head, next)
		} else {
			r.reviewOf(r.key, r.number, r.world.head, next)
		}
	case "acceptance:owner":
		r.signOffTo(next)
	default:
		r.t.Fatalf("the rig has no fake claimant for the step %q", step)
	}
}

func (r *rigDaemon) signOffTo(next phase.Phase) {
	t := r.t
	t.Helper()
	c := r.worker(claim.RoleArchitect)
	c.ownTurn()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": c.grant(), "issue": r.key}, false); status != http.StatusOK {
		t.Fatalf("the architect's sign-off of %s = %d %s, want 200", r.key, status, body)
	}
	r.waitPhase(next)
}

func (r *rigDaemon) dispatchAPI() rigDispatch {
	return rigDispatch{base: r.dispatch.base, token: r.dispatch.token}
}

func (r *rigDaemon) reportDefect(c *stepClaimant, text string) (int, string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, rigDefectRoute,
		api.DefectReportRequest{GrantID: c.grant(), Issue: r.key, Defect: text, Head: r.world.head}, false)
	return status, string(body)
}

func (r *rigDaemon) registerAs(bootToken, session string) (int, string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	return status, string(body)
}

func refusalOf(body string) string {
	var refusal struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(body), &refusal) != nil {
		return ""
	}
	return refusal.Error
}

func (r *rigDaemon) awaitNewLaunch(token claim.Token, before int, old string) fake.Call {
	r.t.Helper()
	var launches []fake.Call
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "a new launch of "+string(token), func() bool {
		launches = launchesSince(r.rt, token, 0)
		return len(launches) > before
	})
	launched := launches[before:]
	if len(launched) != 1 || launched[0].Method != "Spawn" || launched[0].Spec.BootToken == "" || launched[0].Spec.BootToken == old {
		methods := make([]string, len(launched))
		for place, call := range launched {
			methods[place] = fmt.Sprintf("%s (boot token %q)", call.Method, call.Spec.BootToken)
		}
		r.t.Fatalf("after the fresh session the fake runtime holds the new launches %v of %s, want one Spawn with a boot token other than %q",
			methods, token, old)
	}
	return launched[0]
}

func (r *rigDaemon) registerController() {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller's boot secret = %d %s, want 200", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode the controller's boot secret %s: %v", body, err)
	}
	r.controllerSession = "ses_controller_" + randomSuffix(t)
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: r.controllerSession, OmpSessionFile: "/sessions/" + r.controllerSession + ".jsonl",
		AgentID: r.controllerSession, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller = %d %s, want 200", status, body)
	}
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the controller's registration %s: %v", body, err)
	}
	r.controllerSecret = registered.Secret
}

func (r *rigDaemon) freshSession(role claim.Role) (int, string) {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: r.controllerSession, Secret: r.controllerSecret}, false)
	if status != http.StatusOK {
		t.Fatalf("mint the controller's grant = %d %s, want 200", status, body)
	}
	var minted api.GrantResponse
	if err := json.Unmarshal(body, &minted); err != nil {
		t.Fatalf("decode the controller's grant %s: %v", body, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/fresh-session",
		api.ClaimRequest{GrantID: minted.GrantID, Issue: r.key, Role: string(role)}, false)
	return status, string(body)
}

func writeRigFile(t *testing.T, path string, v any) {
	t.Helper()
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	partial := path + ".partial"
	if err := os.WriteFile(partial, append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(partial, path); err != nil {
		t.Fatal(err)
	}
}

type rigDaemonRecord struct {
	Issue        string            `json:"issue"`
	Phase        string            `json:"phase"`
	Generation   uint64            `json:"generation"`
	Calls        []rigDaemonCall   `json:"calls"`
	Defects      []rigDaemonDefect `json:"defects"`
	Steps        []rigDaemonStep   `json:"steps"`
	Pushes       []rigDaemonPush   `json:"pushes"`
	ChildStarted bool              `json:"childStarted,omitempty"`
}

type rigDaemonCall struct {
	At     string          `json:"at"`
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
	Answer json.RawMessage `json:"answer"`
}

type rigDaemonDefect struct {
	ID         string  `json:"id"`
	Text       string  `json:"text"`
	Role       string  `json:"role"`
	Head       string  `json:"head"`
	Generation uint64  `json:"generation"`
	CarriedBy  *uint64 `json:"carriedBy"`
	Withdrawn  *string `json:"withdrawn"`
}

type rigDaemonStep struct {
	Task    string `json:"task"`
	Step    int    `json:"step"`
	Kind    string `json:"kind"`
	Role    string `json:"role"`
	Attempt int    `json:"attempt"`
	Result  string `json:"result"`
}

func (r *rigDaemon) rigRecord() rigDaemonRecord {
	t := r.t
	t.Helper()
	issue := r.issue(r.key)
	var read stepRecordsRead
	if err := r.dispatchAPI().call(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, &read, http.StatusOK); err != nil {
		t.Fatalf("read the steps of %s: %v", r.key, err)
	}
	steps := []rigDaemonStep{}
	for _, step := range read.records() {
		steps = append(steps, rigDaemonStep{Task: step.Task, Step: step.Step, Kind: step.Kind, Role: step.Role, Attempt: step.Attempt, Result: step.Result})
	}
	return rigDaemonRecord{Issue: r.key, Phase: string(issue.Phase), Generation: issue.Generation,
		Defects: r.defects(), Steps: steps, Calls: r.calls.all(), Pushes: []rigDaemonPush{}, ChildStarted: r.childStarted}
}

func (r *rigDaemon) defects() []rigDaemonDefect {
	t := r.t
	t.Helper()
	var defects []record.Defect
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		defects, err = r.records.Defects(ctx, tx, r.key)
		return err
	}); err != nil {
		t.Fatalf("read the defects of %s: %v", r.key, err)
	}
	all := make([]rigDaemonDefect, 0, len(defects))
	for _, row := range defects {
		defect := rigDaemonDefect{
			ID: strconv.FormatInt(row.ID, 10), Text: row.Text, Role: string(row.Role), Head: row.Head, Generation: row.Generation,
		}
		if row.CarriedBy != 0 {
			defect.CarriedBy = &row.CarriedBy
		}
		if row.WithdrawnAt != nil {
			withdrawn := row.WithdrawnAt.UTC().Format(time.RFC3339Nano)
			defect.Withdrawn = &withdrawn
		}
		all = append(all, defect)
	}
	return all
}

type rigCalls struct {
	target string
	url    string
	client *http.Client
	mu     sync.Mutex
	calls  []rigDaemonCall
}

func newRigCalls(t *testing.T, target string) *rigCalls {
	t.Helper()
	transport := &http.Transport{}
	c := &rigCalls{target: target, client: &http.Client{Transport: transport}}
	server := httptest.NewServer(c)
	t.Cleanup(func() {
		server.Close()
		transport.CloseIdleConnections()
	})
	c.url = server.URL
	return c
}

func (c *rigCalls) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	body, err := io.ReadAll(req.Body)
	if err != nil {
		c.keep(rigDaemonCall{At: at, Method: req.Method, Path: req.URL.Path, Status: http.StatusBadRequest, Body: json.RawMessage("null"), Answer: rigJSON([]byte(err.Error()))})
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	call := rigDaemonCall{At: at, Method: req.Method, Path: req.URL.Path, Body: rigJSON(body)}
	forward, err := http.NewRequestWithContext(req.Context(), req.Method, c.target+req.URL.RequestURI(), bytes.NewReader(body))
	if err == nil {
		forward.Header = req.Header.Clone()
		var response *http.Response
		if response, err = c.client.Do(forward); err == nil {
			defer response.Body.Close()
			var answer []byte
			if answer, err = io.ReadAll(response.Body); err == nil {
				call.Status, call.Answer = response.StatusCode, rigJSON(answer)
				c.keep(call)
				for name, values := range response.Header {
					if name != "Content-Length" && name != "Connection" && name != "Keep-Alive" {
						w.Header()[name] = values
					}
				}
				w.WriteHeader(response.StatusCode)
				_, _ = w.Write(answer)
				return
			}
		}
	}
	call.Status, call.Answer = http.StatusBadGateway, rigJSON([]byte(err.Error()))
	c.keep(call)
	http.Error(w, err.Error(), http.StatusBadGateway)
}

func (c *rigCalls) keep(call rigDaemonCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, call)
}

func (c *rigCalls) all() []rigDaemonCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]rigDaemonCall{}, c.calls...)
}

func rigJSON(body []byte) json.RawMessage {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return json.RawMessage("null")
	}
	if json.Valid(trimmed) {
		return json.RawMessage(trimmed)
	}
	encoded, err := json.Marshal(string(body))
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}
