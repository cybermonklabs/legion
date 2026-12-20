// The rig of the whole-daemon tests of an issue that closes when the checks of its goal pass
// (doneByChecksRig): the walk of step_records_rig_test.go, over a real Dispatch whose events are on
// and whose App reads a GitHub stand-in of the rig's own (doneByChecksGitHub), which the daemon reads
// too. A run makes the issues its options name (doneByChecksOptions), each on a pull request of its
// own. The rig's steps take each pull request's number and head, so an issue's next change walks
// on a second pull request. The GitHub stand-in also supplies independently attributed repairs
// and directed ancestry, so a later containing merge can be read without replacing the primary
// merge/head. Every wait is on a row the daemon or Dispatch wrote, and its log line names that row.
// TestTheDoneByChecksRigDrivesAnIssueToItsMerge is the rig's own acceptance: one issue of the
// default steps driven to its merge, then a pass and a fail of its after-merge check recorded,
// each read back from Dispatch. It asserts nothing of when the issue closes.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// doneByChecksProject is the rig's project, in Dispatch and in the daemon, so its first issue
	// is ACME-1 (doneByChecksIssue).
	doneByChecksProject = "ACME"
	doneByChecksIssue   = "ACME-1"
	// doneByChecksTitle is the title of the issue and of its pull request, which names no issue
	// key: Dispatch attributes the pull request by its head branch alone.
	doneByChecksTitle = "The widgets report their merge"
	// doneByChecksPull is the number of the issue's pull request.
	doneByChecksPull = 41
	// doneByChecksCheck is the one check of the issue's Verification document, which runs after
	// the merge (doneByChecksVerification).
	doneByChecksCheck = "c-after-merge"
	// doneByChecksBaseCommit is main's head when the rig starts, which the issue's branch starts
	// at; doneByChecksMergeCommit is the merge of the issue's pull request (M), and
	// doneByChecksLaterCommit a later commit of main whose history holds it (C1). The pull
	// request's head is stepRecordsHead, the head every walk of stepRecordsRig works at.
	doneByChecksBaseCommit  = "ba5e000000000000000000000000000000000000"
	doneByChecksMergeCommit = "3e46e00000000000000000000000000000000000"
	doneByChecksLaterCommit = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	// doneByChecksBranchLaterCommit is a commit pushed to the issue's branch after the head its
	// pull request merged, which main does not hold (commitOnBranch).
	doneByChecksBranchLaterCommit = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	// doneByChecksAppToken is the installation token the stand-in mints for Dispatch's App.
	doneByChecksAppToken = "ghs_done_by_checks_rig"
	// doneByChecksRepoNodeID is the repository's node id, which the stand-in answers beside its
	// name and which a branch's move names the repository by (ghbranch's moveFrom).
	doneByChecksRepoNodeID = "R_kgDOdoneByChecks"
	// doneByChecksReadWait bounds a wait for a read of an issue's checks. A read the daemon makes
	// before Dispatch has learned the merge names no merge commit of it, and the daemon reads again
	// a minute later at the soonest (workflow's closeReadAgain), so the wait is the walk's own
	// bound and that minute.
	doneByChecksReadWait = stepRecordsWait + time.Minute
	// doneByChecksOutboxSweep is how often the daemon of a run that brings a row due by SQL
	// sweeps its outbox lanes (overrides.outboxSweep, outboxLease in production): the lane's own
	// timer still waits for the time the row was queued for, so the row runs at the next sweep
	// (wakeComesDue).
	doneByChecksOutboxSweep = time.Second
)

// doneByChecksVerification is the issue's Verification document: one check, doneByChecksCheck,
// that runs after the merge.
const doneByChecksVerification = "# Verification\n\n:::check{#" + doneByChecksCheck +
	` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` + "\nThe widgets report their merge once it reaches main.\n:::\n"

// doneByChecksOptions is what a run of the rig varies: the project's production check, the
// period of the controller's tick, and each issue the run makes, in order.
// A run may also change the overrides the daemon boots with and the address it calls Dispatch at.
type doneByChecksOptions struct {
	// production is the project's production_check, the role its looks start: claim.RoleTester,
	// or "" for off.
	production claim.Role
	// controllerWake is the controller tick's period (controller_wake_interval_seconds); zero is
	// the configuration's default hour.
	controllerWake time.Duration
	// issues is each issue the run makes, in order, so Dispatch numbers the first ACME-1.
	issues []doneByChecksIssueSpec
	// tune, when set, changes the overrides the daemon boots with, after the rig's own
	// (stepRecordsRig.tune).
	tune func(*overrides)
	// dispatchURL, when set, answers the address the daemon calls Dispatch at from the scratch
	// Dispatch's (scratchDispatch.base), such as a proxy's in front of it; nil is the scratch
	// Dispatch's own address.
	dispatchURL func(scratch string) string
	// githubURL optionally routes the existing GitHub stand-in beside another repository's.
	// Both Dispatch and the daemon use this address.
	githubURL func(primary string) string
	// seedStagedDocuments seeds initial documents with DISPATCH_TEST_CREATE_STAGED=1, then
	// restarts the scratch Dispatch without it so all daemon reads and writes run on the
	// real staged schema.
	seedStagedDocuments bool
	// beforeBoot, when set, seeds a state left by an earlier daemon after the rig's usual
	// issue and GitHub setup. It runs before any daemon can process the operation under test.
	beforeBoot func(*doneByChecksRig, []madeIssue)
}

// doneByChecksIssueSpec is one issue a run makes, in Dispatch and in the daemon's store: its title,
// its Verification document ("" for none), each other document it holds from its creation, by
// name, its pull request's number and head, open on legion/<KEY> from the boot on, and whether it
// stands at its review when the daemon boots, as the release before left it there. A root that
// does not stands at admitted with its gate approved, so its planning starts at the boot.
// mergedAs, where it names a commit, is the merge GitHub made of the pull request before the boot,
// and mergedBase the base the store's merged row of it names ("" for none) (mergedBeforeTheBoot).
type doneByChecksIssueSpec struct {
	title        string
	verification string
	documents    map[string]string
	number       int
	head         string
	reviewing    bool
	mergedAs     string
	mergedBase   string
}

// doneByChecksRig is stepRecordsRig's walk of the run's issues, over a Dispatch with its events on
// and the rig's own GitHub (standIn), which Dispatch's App and the daemon both read.
type doneByChecksRig struct {
	*stepRecordsRig
	standIn *doneByChecksGitHub
	// controllerSession and controllerSecret are the project's registered controller's
	// (registerController): its session holds the controller's role at the listener, and its
	// registration secret mints the grant its requests take.
	controllerSession, controllerSecret string
}

// newDoneByChecksRig is the rig of one issue, ACME-1, with doneByChecksVerification as its
// Verification document, in a project that runs no production check: the rig of its own
// acceptance.
func newDoneByChecksRig(t *testing.T) *doneByChecksRig {
	t.Helper()
	return newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
	}})
}

// newDoneByChecksRigWith starts the GitHub stand-in and a scratch Dispatch whose App reads it, with
// its events on the NATS server the daemon consumes. It makes the project ACME on acme/widgets,
// which runs as options say, saves the delivery settings that turn Dispatch's intake of GitHub's
// events on, and makes each issue of options with its documents (makeIssue). It seeds the daemon's
// store with each as its options say (seedIssue), opens each one's pull request on GitHub and
// publishes GitHub's opened of it, merges the one its spec names merged (mergedBeforeTheBoot),
// runs options.beforeBoot when set, boots the daemon, registers each tree's architect and
// registers the project's controller (registerController).
func newDoneByChecksRigWith(t *testing.T, options doneByChecksOptions) *doneByChecksRig {
	t.Helper()
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	proof.cfg.Project = doneByChecksProject
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {ProductionCheck: options.production}}
	proof.cfg.AdmissionCap = 8
	if options.controllerWake > 0 {
		proof.cfg.ControllerWakeInterval = options.controllerWake
	}
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	standIn := newDoneByChecksGitHub(t)
	githubURL := standIn.url
	if options.githubURL != nil {
		githubURL = options.githubURL(githubURL)
	}
	var dispatchEnv []string
	if options.seedStagedDocuments {
		dispatchEnv = []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1"}
	}
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: githubURL, env: dispatchEnv})
	// stepRecordsRig's boot points the daemon at its github's url, which is the rig's own stand-in
	// here. That stand-in holds the pull requests, and the rig merges each itself (mergeOf), so the
	// stepRecordsGitHub holds none.
	r := &doneByChecksRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: scratch,
		github: &stepRecordsGitHub{t: t, url: githubURL}, claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)},
		standIn: standIn}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	if options.dispatchURL != nil {
		r.cfg.DispatchURL = options.dispatchURL(r.dispatch.base)
		// The daemon signs its broker token's proof for the proxy's URL, which Dispatch takes once
		// told; without it the boot waits on its whoami (BROKER_TOKEN_PROOF_INVALID).
		if r.cfg.DispatchURL != r.dispatch.base {
			r.dispatch.acceptProofsAt(r.cfg.DispatchURL)
		}
	}
	r.tune = options.tune
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Done by checks"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	// Dispatch's intake reads GitHub's events only while delivery settings name a deploy
	// repository, and Dispatch saves them only once its App reads that repository. A Dispatch
	// given no GitHub has neither, so it learns of no pull request.
	if r.dispatch.github != "" {
		r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
			"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
			"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
		}, http.StatusOK, nil)
		t.Logf("Dispatch reads GitHub at %s: delivery settings saved for %s", standIn.url, liveRepo)
	}
	made := make([]madeIssue, len(options.issues))
	for place, issue := range options.issues {
		made[place] = r.makeIssue(issue)
	}
	if options.seedStagedDocuments {
		r.dispatch.stop()
		r.dispatch.env = slices.DeleteFunc(r.dispatch.env, func(entry string) bool {
			return entry == "DISPATCH_TEST_HOOKS=1" || entry == "DISPATCH_TEST_CREATE_STAGED=1"
		})
		r.dispatch.start()
	}
	if made[0].Key != doneByChecksIssue {
		t.Fatalf("Dispatch made the project's first issue %q, want %s", made[0].Key, doneByChecksIssue)
	}
	for place, issue := range options.issues {
		r.on(made[place].Key)
		r.standIn.open(issue.number, claim.IssueBranch(r.key), issue.head)
		r.seedIssue(issue, made[place])
		opened := r.publishPull(issue.number, "opened")
		t.Logf("GitHub opened pull request #%d of %s from %s at %s: envelope %s", issue.number, liveRepo, claim.IssueBranch(r.key), issue.head, opened)
		if issue.mergedAs != "" {
			r.mergedBeforeTheBoot(issue)
		}
	}
	if options.beforeBoot != nil {
		options.beforeBoot(r, made)
	}
	r.boot()
	for _, issue := range made {
		r.on(issue.Key)
		r.worker(claim.RoleArchitect)
	}
	r.registerController()
	r.on(made[0].Key)
	return r
}

// mergedBeforeTheBoot is GitHub's merge of the walk's issue's pull request, as issue.mergedAs onto
// main, before the daemon boots and while the issue's run has not started, as a release before
// recorded a merge that came while the issue was not in merging: the daemon's store holds the
// pull request's row merged, with its head, its merge commit, issue.mergedBase as its base, its
// repository and GitHub's merged_at, and holds no merge snapshot of the issue (record.Issue.Merge).
// GitHub's closed of the merge is the caller's to publish, after the boot: the consumer the
// daemon's first boot makes starts at the next message (intake's createConsumer), so a closed
// published here would reach Dispatch alone, never the daemon's merged handler.
func (r *doneByChecksRig) mergedBeforeTheBoot(issue doneByChecksIssueSpec) {
	t := r.t
	t.Helper()
	r.standIn.merge(issue.number, issue.mergedAs)
	pull, _ := r.standIn.pullRequest(issue.number)
	row := stepRecordsPullRequest(r.key, issue.number)
	row.HeadSHA, row.State, row.MergeSHA, row.Base, row.MergedAt = issue.head, record.PullRequestMerged, issue.mergedAs, issue.mergedBase, pull.mergedAt.UTC()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, row)
	}); err != nil {
		t.Fatalf("record the merged pull request #%d of %s: %v", issue.number, r.key, err)
	}
	t.Logf("GitHub merged pull request #%d of %s as %s before the boot; the store holds its row merged at head %s, base %q, merged_at %s, and no merge snapshot",
		issue.number, r.key, issue.mergedAs, issue.head, issue.mergedBase, row.MergedAt.Format(time.RFC3339Nano))
}

// registerController registers a controller session for the project as `legion controller start`
// registers the operator's own: the operator's bearer buys a capability, and a session registers
// with it. The listener then names that session the controller role's live holder, as it does once
// the controller claims the role, so a notice for the controller is published there (the outbox's
// controllerNotice) rather than kept waiting. No controller process runs: what the daemon publishes
// for it is read from the listener (controllerNotices), and its requests are the rig's own, with the
// grant its registration secret mints (controllerRequest).
func (r *doneByChecksRig) registerController() {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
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
	r.notices.holds(string(claim.ControllerToken(r.project)), r.controllerSession)
	t.Logf("the project's controller is registered as %s (claim %s) and holds its role at the listener", r.controllerSession, registered.ClaimToken)
}

// madeIssue is an issue of the run as Dispatch made it (makeIssue), with the id of its spec, which
// the person approved and which the seed opens its gate on (stepRecordsRig.seed).
type madeIssue struct {
	createdIssue
	spec string
}

// makeIssue makes issue in Dispatch with its spec, which the person approves (approvedIssue), its
// documents, its Verification document, and its status and the legion label. The documents are
// written before the status, so the sequence the daemon is seeded with (createdIssue.LastSeq) is
// past their events. It adds the issue to the run's issues and answers it as Dispatch made it.
func (r *doneByChecksRig) makeIssue(issue doneByChecksIssueSpec) madeIssue {
	r.t.Helper()
	created, spec := r.approvedIssue(issue.title)
	r.documents(created.Key, issue)
	status := "in_progress"
	if issue.reviewing {
		status = "needs_review"
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
	// An issue whose record is written before the boot at its review (reviewing) ran under the
	// release before the retro beside the merge, so its run walks that release's line: its sign-off
	// moves it into retro, before its merge (walkIssue.retroBefore).
	r.issues = append(r.issues, walkIssue{key: created.Key, title: issue.title, number: issue.number, retroBefore: issue.reviewing})
	return madeIssue{createdIssue: created, spec: spec}
}

// documents writes the documents issue names on key in Dispatch as the run's person, in the order
// of their names, and then its Verification document.
func (r *doneByChecksRig) documents(key string, issue doneByChecksIssueSpec) {
	r.t.Helper()
	names := make([]string, 0, len(issue.documents))
	for name := range issue.documents {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		r.person(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{"name": name, "content": issue.documents[name]}, http.StatusCreated, nil)
	}
	if issue.verification != "" {
		r.person(http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
			map[string]string{"name": "verification.md", "content": issue.verification}, http.StatusCreated, nil)
	}
}

// seedIssue seeds the walk's issue, a root Dispatch made as created, in the daemon's store as
// issue says, as newStepRecordsRigWith seeds a walk (seed): its gate approved and its architect's
// launch unfinished, on its pull request open at its head. A root at its review stands in reviewing
// at generation 1 with every column of this release at its default, as the migration leaves a row
// of the release before, and its reviewer's launch is one that release began and never recorded,
// which the boot relaunches as it relaunches the architect's: the boot starts no role of a phase
// the record already stands in. Every other root stands at admitted.
func (r *doneByChecksRig) seedIssue(issue doneByChecksIssueSpec, created madeIssue) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	pull := stepRecordsPullRequest(r.key, issue.number)
	pull.HeadSHA = issue.head
	r.seed(created.Rank, created.LastSeq, created.spec)
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if issue.reviewing {
			seeded, err := r.records.Issue(ctx, tx, r.key)
			if err != nil || seeded == nil {
				return fmt.Errorf("read the seeded %s: %v", r.key, err)
			}
			seeded.Title, seeded.Status, seeded.DispatchStatus = issue.title, "needs_review", "needs_review"
			if _, err := seedIssueAt(ctx, tx, r.records, *seeded, phase.Reviewing); err != nil {
				return err
			}
		}
		return r.records.PutPullRequest(ctx, tx, pull)
	}); err != nil {
		t.Fatalf("seed %s: %v", r.key, err)
	}
	if !issue.reviewing {
		return
	}
	reviewer := r.token(claim.RoleReviewer)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: reviewer, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleReviewer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the reviewer's unfinished launch on %s: %v", r.key, err)
	}
	writePrompt(t, r.cfg, reviewer)
}

// childFiled files child in Dispatch under the walk's issue, as a person files one: a todo issue
// of the project with the legion label and its documents. The daemon takes it in, admits it under
// the root — a root in verifying is not accepted, so no child of it is held (D10) — and starts its
// first phase, which the gate of root issues does not hold (config.DesignGateRootIssues). Once it
// stands in planning, GitHub opens its pull request on its own branch at its head and the rig
// publishes the opened event. It adds the child to the run's issues and answers its key.
func (r *doneByChecksRig) childFiled(child doneByChecksIssueSpec) string {
	t := r.t
	t.Helper()
	root := r.key
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": child.title, "parent": root}, http.StatusCreated, &created)
	r.documents(created.Key, child)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: child.title, number: child.number})
	r.waitPhaseOf(created.Key, phase.Planning)
	r.standIn.open(child.number, claim.IssueBranch(created.Key), child.head)
	opened := r.publishPull(child.number, "opened")
	t.Logf("%s filed under %s as a person files a child; the daemon admitted it and it stands in planning. GitHub opened pull request #%d from %s at %s: envelope %s",
		created.Key, root, child.number, claim.IssueBranch(created.Key), child.head, opened)
	return created.Key
}

// stepOf is one role's turn on issue, a member of the walk's tree: it takes the role's next task
// (taskOf) and finishes it (finishOf), and issue reaches next.
func (r *doneByChecksRig) stepOf(issue string, role claim.Role, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	t := r.t
	t.Helper()
	c := r.workerOf(issue, role)
	r.taskOf(c)
	r.finishOf(issue, c, word, req, next)
	t.Logf("the walk of %s: %s done; the daemon's state route shows it in %s", issue, role, r.d.state().Issues[issue].Phase)
}

// walk runs one step of the walk, which returns once the issue reached its next phase, and logs
// the phase the daemon's state route then shows, the barrier the step waited on.
func (r *doneByChecksRig) walk(step string, run func()) {
	r.t.Helper()
	run()
	r.t.Logf("the walk: %s done; the daemon's state route shows %s in %s", step, r.key, r.d.state().Issues[r.key].Phase)
}

// walkToMerging walks the walk's issue, a root, from its first step to merging on its pull request
// number at head (walkToReview, then walkReviewToMerging), each step's barrier the phase the issue
// reaches.
func (r *doneByChecksRig) walkToMerging(number int, head string) {
	r.t.Helper()
	r.walkToReview(head)
	r.walkReviewToMerging(number, head)
}

// walkToMergingPassingBefore walks the walk's issue, a root, to merging on its pull request number
// at head as walkToMerging does, with a pass of its check before the merge
// (doneByChecksBeforeCheck) at head recorded once its tester passed, before its review.
// It answers that pass's real result ID, which a caller can retract through Dispatch.
func (r *doneByChecksRig) walkToMergingPassingBefore(number int, head string) string {
	r.t.Helper()
	r.walkToReview(head)
	result := r.recordCheck(doneByChecksBeforeCheck, "pass", head)
	r.walkReviewToMerging(number, head)
	return result
}

// walkToReview walks the walk's issue, a root, from its first step to its review at head: its
// planning, its implementing and its testing. On explicitly stored steps that join the tester and
// reviewer, the issue then stands in testing, its reviewer started beside its tester at the
// implementer's pass. On serial steps, including this release's default, it stands in reviewing
// (walkTesting).
func (r *doneByChecksRig) walkToReview(head string) {
	r.t.Helper()
	r.walkPlanning()
	r.walkImplementing(head)
	r.walkTesting(head)
}

// walkReviewToMerging walks the walk's issue from its review to merging on its pull request number
// at head, its tester having passed at head: its review, which moves it to accepting, its sign-off
// and its retro.
func (r *doneByChecksRig) walkReviewToMerging(number int, head string) {
	r.t.Helper()
	r.walkReview(number, head)
	r.walkSignOff()
	r.walkRetro(head)
}

// walkPlanning is the planner taking its task and completing with a plan written to Dispatch.
func (r *doneByChecksRig) walkPlanning() {
	r.t.Helper()
	r.walk("planning", func() {
		r.stepOn(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	})
}

// walkImplementing is one round of the implementer at head, the head of the pull request the
// issue's work stands on, which must be open on GitHub (HANDOFF_NO_PULL_REQUEST).
func (r *doneByChecksRig) walkImplementing(head string) {
	r.t.Helper()
	r.walk("implementing at "+head, func() {
		r.stepOn(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: head}, phase.Testing)
	})
}

// walkTesting is one round of the tester, which passes at the implementation head it read. On
// stored steps whose tester and reviewer run together, the pass moves nothing until the review is
// in, so the issue stays in testing. On serial steps, including this release's default, the pass
// moves it to reviewing (testedInto).
func (r *doneByChecksRig) walkTesting(head string) {
	r.t.Helper()
	r.walk("testing", func() { r.stepOn(claim.RoleTester, "test", testCompletion(head), r.testedInto(r.key)) })
}

func (r *doneByChecksRig) testedInto(issue string) phase.Phase {
	r.t.Helper()
	if r.runsTogetherOf(issue) {
		return phase.Testing
	}
	return phase.Reviewing
}

// walkReview is the reviewer's round on pull request number at head, which it ends with its own
// approval (reviewOf), and which moves the issue to accepting: its tester passed at head, so on
// stored joined steps the approval is the last report of the join. On serial steps, including
// this release's default, the issue stood in reviewing.
func (r *doneByChecksRig) walkReview(number int, head string) {
	r.t.Helper()
	r.walk(fmt.Sprintf("an approving review of #%d at %s", number, head), func() { r.reviewOf(r.key, number, head, phase.Accepting) })
}

// walkReviewMerged is the reviewer's round when the issue's pull request merged before the run
// (reviewMerged), which moves the issue to accepting.
func (r *doneByChecksRig) walkReviewMerged(head string) {
	r.t.Helper()
	r.walk("the reviewer's round on the merged pull request", func() { r.reviewMerged(head, phase.Accepting) })
}

// reviewMerged is the reviewer's round on the walk's pull request once GitHub merged it:
// submit_review is refused REVIEW_NO_PULL_REQUEST on the merged pull request. A person's APPROVED
// review relayed from GitHub sets the round's decision, and the reviewer's handoff at head then
// runs settleRound (step.go Reviewing case), where reviewRound reads the merged pull request as
// roundApproved (review.go:223) and moveOn advances the issue to next.
func (r *doneByChecksRig) reviewMerged(head string, next phase.Phase) {
	r.t.Helper()
	c := r.worker(claim.RoleReviewer)
	r.taskOf(c)
	c.endTurn()
	r.publishReview(r.number, "APPROVED")
	r.finish(c, "review", api.HandoffCompleteRequest{Summary: "reviewed", Commit: head}, next)
}

// walkSignOff is the tree architect's sign-off of the walk's issue.
func (r *doneByChecksRig) walkSignOff() {
	r.t.Helper()
	r.walk("the architect's sign-off", r.accept)
}

// walkRetro is the implementer's retro at head, which rates the plan.
func (r *doneByChecksRig) walkRetro(head string) {
	r.t.Helper()
	r.walk("the retro at "+head, func() { r.stepOn(claim.RoleImplementer, "", r.retroAt(head), phase.Merging) })
}

// stepOn is one role's turn of the walk on its issue: it takes the role's next task (taskOf) and
// finishes it (finish).
func (r *doneByChecksRig) stepOn(role claim.Role, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	r.t.Helper()
	c := r.worker(role)
	r.taskOf(c)
	r.finish(c, word, req, next)
}

// retroAt is the implementer's completion of its retro at head, which rates the plan 4.
func (r *doneByChecksRig) retroAt(head string) api.HandoffCompleteRequest {
	req := r.retroCompletion(&record.PlanRating{Rating: 4, Reason: "The plan fit the work."})
	req.Commit = head
	return req
}

// reviewOf is the reviewer of issue, a member of the walk's tree, taking its task and ending its
// turn, and then approving pull request number at head with a review of its own (approveAt), since
// a person's approval ends the round only once the reviewer has completed it (workflow's
// reviewRound); issue then reaches next.
func (r *doneByChecksRig) reviewOf(issue string, number int, head string, next phase.Phase) {
	r.t.Helper()
	c := r.workerOf(issue, claim.RoleReviewer)
	r.taskOf(c)
	c.endTurn()
	r.approveAt(c, number, head)
	r.waitPhaseOf(issue, next)
}

// taskOf waits for the daemon's next task of c's claim and starts the turn that works it, as take
// does, and answers the prompt that carried it. A claim the daemon launched again since c's pane
// came up is met in its new pane first (relaunched), so the task that launch carries reaches the
// walk. The barrier is the prompt the pane acknowledged.
func (r *doneByChecksRig) taskOf(c *stepClaimant) shimwire.Prompt {
	r.t.Helper()
	return r.taskWithin(c, stepRecordsWait)
}

// taskWithin is taskOf bounded by bound: a look the daemon starts at the wake a pending named waits
// at least workflow.CheckWakeFloor for it.
func (r *doneByChecksRig) taskWithin(c *stepClaimant, bound time.Duration) shimwire.Prompt {
	t := r.t
	t.Helper()
	prompt, told := c.receiveWithin(bound, r.relaunched)
	if !told {
		held := r.d.claim(c.token)
		t.Fatalf("%s was told no task within %s: the daemon holds its claim %s at generation %d", c.token, bound, held.State, held.Generation)
	}
	c.answer()
	c.startTurn(prompt)
	return prompt
}

// relaunched is c's pane coming up in its claim's latest launch, whichever it is: a resume of c's
// own session, or a spawn of a session of its own (attach).
func (r *doneByChecksRig) relaunched(c *stepClaimant) {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, c.token)
	c.attach(launch)
	t.Logf("the daemon launched %s again (%q resumed); its pane comes up in session %s", c.token, launch.ResumeSessionFile, c.session)
}

// merge is mergeOf the walk's issue's pull request as doneByChecksMergeCommit, M, which it answers.
func (r *doneByChecksRig) merge() string {
	r.t.Helper()
	r.mergeOf(r.key, r.number, doneByChecksMergeCommit)
	return doneByChecksMergeCommit
}

// mergeOf waits for the launch of the merger of issue, merges pull request number on GitHub as
// commit, publishes GitHub's closed and merged of it and waits for the daemon's processed_events
// row of that envelope (mergeFact), whose time it answers. The merger never registers, so no
// completion of it lands.
func (r *doneByChecksRig) mergeOf(issue string, number int, commit string) time.Time {
	t := r.t
	t.Helper()
	merger := r.tokenOf(issue, claim.RoleMerger)
	r.awaitLaunch(merger)
	t.Logf("the merger launched: the fake runtime's launch of %s", merger)
	r.standIn.merge(number, commit)
	return r.mergeFact(number)
}

// mergeAndComplete is the merger of the walk's issue at work: it takes its task (taskOf), GitHub
// merges pull request number as commit, the daemon applies the merge (mergeFact), and the merger
// completes at the head its workspace stands on, the pull request's (a merger's completion names
// its commit), and ends its turn. It answers the merge fact's time, and the daemon's status and
// body for the completion, which lands in verifying once the merge has moved the issue there.
func (r *doneByChecksRig) mergeAndComplete(number int, commit string) (time.Time, int, string) {
	r.t.Helper()
	return r.mergeAndCompleteAfter(number, commit, func() {})
}

// mergeAndCompleteAfter is mergeAndComplete with beforeFact run after GitHub merged and before
// the daemon learns that merge: an independent repair can merge in that window.
func (r *doneByChecksRig) mergeAndCompleteAfter(number int, commit string, beforeFact func()) (time.Time, int, string) {
	t := r.t
	t.Helper()
	merger := r.worker(claim.RoleMerger)
	r.taskOf(merger)
	t.Logf("the merger took its task: %s in session %s", merger.token, merger.session)
	r.standIn.merge(number, commit)
	beforeFact()
	at := r.mergeFact(number)
	pull, _ := r.standIn.pullRequest(number)
	status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "merged #" + strconv.Itoa(number), Commit: pull.head})
	merger.endTurn()
	t.Logf("the merger's completion of #%d at %s after the merge = %d %s", number, pull.head, status, body)
	return at, status, body
}

// mergeFact publishes GitHub's closed and merged of pull request number, as the stand-in holds it
// now, and waits for the daemon's processed_events row of that envelope, which the intake writes
// only in the transaction that applies the merge's fact. It answers the row's time.
func (r *doneByChecksRig) mergeFact(number int) time.Time {
	t := r.t
	t.Helper()
	pull, _ := r.standIn.pullRequest(number)
	event := r.publishPull(number, "closed")
	processedAt := r.awaitProcessed("github", event)
	t.Logf("the merge fact applied: processed_events row (source github, event_id %s, processed_at %s) of GitHub's merge of #%d at %s, head %s, onto %s",
		event, processedAt.UTC().Format(time.RFC3339Nano), number, pull.merge, pull.head, pull.base)
	return processedAt
}

// awaitProcessed waits for the daemon's processed_events row of event from source and answers its
// time.
func (r *doneByChecksRig) awaitProcessed(source, event string) time.Time {
	t := r.t
	t.Helper()
	var processedAt time.Time
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool {
		err := r.st.Pool().QueryRow(context.Background(),
			"select processed_at from processed_events where source = $1 and event_id = $2", source, event).Scan(&processedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the processed event %s of %s: %v", event, source, err)
		}
		return err == nil
	}) {
		t.Fatalf("the daemon wrote no processed_events row of %s event %s within %s", source, event, stepRecordsWait)
	}
	return processedAt
}

// publishPull publishes GitHub's pull_request event of action on pull request number, as the
// stand-in holds it now, on its repository's notifications.github subject: the one Dispatch's
// intake and the daemon both read. It carries the fields Envoy's listener relays
// (contracts.githubPayload), the head repository Dispatch holds the attribution to among them, and
// a merge's commit, time and author. It answers the envelope's event id.
func (r *doneByChecksRig) publishPull(number int, action string) string {
	r.t.Helper()
	return r.publishPullAs(number, action, fmt.Sprintf("pr-%d-%s", number, action))
}

// publishPullAs publishes the observation under envelope ID event, with the prose the stand-in
// holds for the pull request, or the rig's title and no body where it holds none.
func (r *doneByChecksRig) publishPullAs(number int, action, event string) string {
	r.t.Helper()
	pull, held := r.standIn.pullRequest(number)
	if !held {
		r.t.Fatalf("GitHub holds no pull request #%d to publish %s of", number, action)
	}
	title, body := doneByChecksTitle, ""
	if pull.prose != nil {
		title, body = pull.prose.title, pull.prose.body
	}
	return publishRigPull(&r.liveProof, pull.rigGitHubPull, title, body, action, event)
}

// record records verdict of doneByChecksCheck at commit (recordCheck).
func (r *doneByChecksRig) record(verdict, commit string) string {
	r.t.Helper()
	return r.recordCheck(doneByChecksCheck, verdict, commit)
}

// recordCheck records verdict of check, a check of the walk's issue, at commit through Dispatch's
// results route, as the tester's session with the agent bearer, and answers the result's id. Each
// result states its negative control, since Dispatch refuses a pass of a before_merge check that
// states none (NEGATIVE_CONTROL_REQUIRED) and takes one on every other result.
func (r *doneByChecksRig) recordCheck(check, verdict, commit string) string {
	t := r.t
	t.Helper()
	tester, ok := r.claims[r.token(claim.RoleTester)]
	if !ok {
		t.Fatalf("no tester of %s registered before its result", r.key)
	}
	status, answer := r.agent(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": tester.session}, "check": check, "role": "tester",
		"verdict": verdict, "commit": commit, "surface": "cli", "run": "go test ./internal/widgets/", "observed": "the widgets reported " + verdict,
		"negative_control": "a widget built broken fails go test ./internal/widgets/",
	})
	if status != http.StatusCreated {
		t.Fatalf("record a %s of %s at %s = %d %s, want 201", verdict, check, commit, status, answer)
	}
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(answer, &recorded); err != nil || recorded.Result.ID == "" {
		t.Fatalf("decode the recorded result %s: %v", answer, err)
	}
	t.Logf("recorded a %s of %s of %s at %s as the tester (%s): result %s", verdict, check, r.key, commit, tester.session, recorded.Result.ID)
	return recorded.Result.ID
}

// doneByChecksAnswer is the issue's check as GET /api/v1/issues/{key}/results answers it: what
// the tests read of it, and the parts the log shows as Dispatch wrote them (raw).
type doneByChecksAnswer struct {
	PassStands struct {
		Answer   string                       `json:"answer"`
		Reason   string                       `json:"reason"`
		Results  []string                     `json:"results"`
		Commit   string                       `json:"commit"`
		Subjects []dispatch.PassStandsSubject `json:"subjects"`
	} `json:"pass_stands"`
	ComparedWith []struct {
		Kind        string `json:"kind"`
		Repo        string `json:"repo"`
		Branch      string `json:"branch"`
		MergeCommit string `json:"merge_commit"`
	} `json:"compared_with"`
	raw struct {
		PassStands      json.RawMessage `json:"pass_stands"`
		ComparedWith    json.RawMessage `json:"compared_with"`
		ComparedNothing string          `json:"compared_nothing"`
	}
}

// String is the answer as the log shows it: pass_stands and compared_with as Dispatch wrote them.
func (a doneByChecksAnswer) String() string {
	shown := fmt.Sprintf("pass_stands %s compared_with %s", a.raw.PassStands, a.raw.ComparedWith)
	if a.raw.ComparedNothing != "" {
		shown += " compared_nothing " + a.raw.ComparedNothing
	}
	return shown
}

// answerOf reads the walk's issue's results from Dispatch and answers check.
func (r *doneByChecksRig) answerOf(check string) (doneByChecksAnswer, error) {
	var read struct {
		Checks []json.RawMessage `json:"checks"`
	}
	if err := r.personRead("/api/v1/issues/"+r.key+"/results", &read); err != nil {
		return doneByChecksAnswer{}, err
	}
	for _, raw := range read.Checks {
		var block struct {
			BlockID string `json:"block_id"`
		}
		if err := json.Unmarshal(raw, &block); err != nil {
			return doneByChecksAnswer{}, err
		}
		if block.BlockID != check {
			continue
		}
		var answer doneByChecksAnswer
		if err := json.Unmarshal(raw, &answer); err != nil {
			return doneByChecksAnswer{}, err
		}
		if err := json.Unmarshal(raw, &answer.raw); err != nil {
			return doneByChecksAnswer{}, err
		}
		return answer, nil
	}
	return doneByChecksAnswer{}, fmt.Errorf("the results of %s hold no check %s", r.key, check)
}

// awaitAnswer is awaitAnswerOf doneByChecksCheck.
func (r *doneByChecksRig) awaitAnswer(what string, hold func(doneByChecksAnswer) error) {
	r.t.Helper()
	r.awaitAnswerOf(doneByChecksCheck, what, hold)
}

// awaitAnswerOf reads the walk's issue's results until Dispatch's answer for check holds hold, and
// logs the last answer read: Dispatch's answer after what. An answer that never holds within
// stepRecordsWait is an error of the test, naming why, and the walk goes on, so the log shows each
// later answer as well.
func (r *doneByChecksRig) awaitAnswerOf(check, what string, hold func(doneByChecksAnswer) error) {
	r.t.Helper()
	var last doneByChecksAnswer
	var why error
	held := testwait.Holds(stepRecordsWait, time.Second, func() bool {
		answer, err := r.answerOf(check)
		if err != nil {
			why = err
			return false
		}
		last, why = answer, hold(answer)
		return why == nil
	})
	r.t.Logf("Dispatch's answer for %s after %s: %s", check, what, last)
	if !held {
		r.t.Errorf("Dispatch's answer for %s after %s does not hold within %s: %v", check, what, stepRecordsWait, why)
	}
}

// passStandsAt is the rig's own acceptance of the answer after the pass at merge: the check
// answers yes, and the compared_with entry of main names merge as its merge_commit.
func passStandsAt(merge string) func(doneByChecksAnswer) error {
	return func(answer doneByChecksAnswer) error {
		if answer.PassStands.Answer != "yes" {
			return fmt.Errorf("pass_stands.answer is %q, want yes", answer.PassStands.Answer)
		}
		for _, basis := range answer.ComparedWith {
			if basis.Kind != "branch" || basis.Branch != "main" || (basis.Repo != "" && basis.Repo != liveRepo) {
				continue
			}
			if basis.MergeCommit != merge {
				return fmt.Errorf("the compared_with entry of main names merge_commit %q, want %s", basis.MergeCommit, merge)
			}
			return nil
		}
		return errors.New("compared_with names no entry of branch main")
	}
}

// failDecides is the rig's own acceptance of the answer after the fail recorded as result fail
// at commit: the check answers no for reason fail, its results name the fail, and its commit is
// commit.
func failDecides(fail, commit string) func(doneByChecksAnswer) error {
	return func(answer doneByChecksAnswer) error {
		stands := answer.PassStands
		switch {
		case stands.Answer != "no" || stands.Reason != "fail":
			return fmt.Errorf("pass_stands answers %q for reason %q, want no for reason fail", stands.Answer, stands.Reason)
		case !slices.Contains(stands.Results, fail):
			return fmt.Errorf("pass_stands.results are %v, want them to name the fail %s", stands.Results, fail)
		case stands.Commit != commit:
			return fmt.Errorf("pass_stands.commit is %q, want %s", stands.Commit, commit)
		}
		return nil
	}
}

// awaitAttribution reads the issue's events from Dispatch until one says Dispatch attributed the
// issue's pull request to the issue, and logs it. An attribution that never comes within
// stepRecordsWait is an error of the test, and the walk goes on.
func (r *doneByChecksRig) awaitAttribution() {
	t := r.t
	t.Helper()
	type attribution struct {
		Seq     int    `json:"seq"`
		Type    string `json:"type"`
		Payload struct {
			Repo   string  `json:"repo"`
			Number int     `json:"number"`
			From   *string `json:"from"`
			To     *string `json:"to"`
			Source string  `json:"source"`
		} `json:"payload"`
	}
	var found attribution
	var why error
	held := testwait.Holds(stepRecordsWait, time.Second, func() bool {
		const page = 200
		for after := 0; ; {
			var events []attribution
			if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=%d", r.key, after, page), &events); err != nil {
				why = err
				return false
			}
			for _, event := range events {
				after = event.Seq
				if event.Type == "issue.pull_request_attribution_changed" && event.Payload.Repo == liveRepo &&
					event.Payload.Number == r.number && event.Payload.To != nil && *event.Payload.To == r.key {
					found = event
					return true
				}
			}
			if len(events) < page {
				why = fmt.Errorf("the events of %s up to seq %d hold no attribution of #%d to it", r.key, after, r.number)
				return false
			}
		}
	})
	if !held {
		t.Errorf("Dispatch attributed pull request #%d to %s nowhere in its events within %s: %v", r.number, r.key, stepRecordsWait, why)
		return
	}
	from := "nobody"
	if found.Payload.From != nil {
		from = *found.Payload.From
	}
	t.Logf("the pull request attributed: %s event %d of %s moves %s#%d from %s to %s, source %s",
		found.Type, found.Seq, r.key, found.Payload.Repo, found.Payload.Number, from, *found.Payload.To, found.Payload.Source)
}

// doneByChecksEvent is one event of an issue's log as GET /api/v1/issues/{key}/events answers it:
// its id, which names the envelope Dispatch publishes it in (dispatch-<id>), its sequence on the
// issue, its type and its payload.
type doneByChecksEvent struct {
	ID      int64           `json:"id"`
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// factID is the event_id of the processed_events row (source dispatch) that the daemon writes in
// the transaction that applies the event's fact: the dedupe key of the envelope Dispatch publishes
// the event in.
func (e doneByChecksEvent) factID() string { return fmt.Sprintf("dispatch-%d", e.ID) }

// resultRecorded holds for Dispatch's result.recorded of result.
func resultRecorded(result string) func(doneByChecksEvent) bool {
	return func(event doneByChecksEvent) bool {
		var payload struct {
			ResultID string `json:"result_id"`
		}
		return event.Type == "result.recorded" && json.Unmarshal(event.Payload, &payload) == nil && payload.ResultID == result
	}
}

// eventOf is the first event of issue's log that match holds for, and whether one does.
func (r *doneByChecksRig) eventOf(issue string, match func(doneByChecksEvent) bool) (doneByChecksEvent, bool, error) {
	const page = 200
	var after int64
	for {
		var events []doneByChecksEvent
		if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=%d", issue, after, page), &events); err != nil {
			return doneByChecksEvent{}, false, err
		}
		for _, event := range events {
			after = event.Seq
			if match(event) {
				return event, true, nil
			}
		}
		if len(events) < page {
			return doneByChecksEvent{}, false, nil
		}
	}
}

// awaitApplied waits for the daemon to apply Dispatch's event of issue that match holds for, what:
// its processed_events row (source dispatch, the envelope's dedupe key dispatch-<id>), which the
// intake writes only in the transaction that applies the event's fact. It logs the row and answers
// its time.
func (r *doneByChecksRig) awaitApplied(what, issue string, match func(doneByChecksEvent) bool) time.Time {
	t := r.t
	t.Helper()
	var event doneByChecksEvent
	var processedAt time.Time
	var why error
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		if event.ID == 0 {
			found, held, err := r.eventOf(issue, match)
			if err != nil || !held {
				why = fmt.Errorf("Dispatch's log of %s holds no such event yet: %v", issue, err)
				return false
			}
			event = found
		}
		err := r.st.Pool().QueryRow(context.Background(),
			"select processed_at from processed_events where source = 'dispatch' and event_id = $1", event.factID()).Scan(&processedAt)
		if err != nil {
			why = fmt.Errorf("no processed_events row of %s (%s, seq %d): %v", event.factID(), event.Type, event.Seq, err)
			return false
		}
		return true
	}) {
		t.Fatalf("the daemon applied no event of %s for %s within %s: %v", issue, what, stepRecordsWait, why)
	}
	t.Logf("%s applied: processed_events row (source dispatch, event_id %s, processed_at %s) of %s event %d of %s, payload %s",
		what, event.factID(), processedAt.UTC().Format(time.RFC3339Nano), event.Type, event.Seq, issue, event.Payload)
	return processedAt
}

// awaitResultFact waits for the daemon to apply Dispatch's result.recorded of result on the walk's
// issue (awaitApplied): the DispatchResultChanged fact. It answers the row's time.
func (r *doneByChecksRig) awaitResultFact(result string) time.Time {
	r.t.Helper()
	return r.awaitApplied("the DispatchResultChanged fact of result "+result, r.key, resultRecorded(result))
}

// doneByChecksRead is one read of an issue's checks as the daemon's store keeps it (close_reads,
// the CloseChecksRead fact the outbox's read carried back): the generation it was read for, when
// its row began its first Dispatch call, when the workflow stored it, and what Dispatch answered.
type doneByChecksRead struct {
	issue      string
	generation uint64
	readAt     time.Time
	recordedAt time.Time
	answer     record.CheckReadAnswer
}

// check is the read's check id, and whether the read holds it.
func (read doneByChecksRead) check(id string) (dispatch.CheckBlock, bool) {
	for _, block := range read.answer.Results.Checks {
		if block.BlockID == id {
			return block, true
		}
	}
	return dispatch.CheckBlock{}, false
}

// child is the read's Dispatch child key, and whether the read lists it.
func (read doneByChecksRead) child(key string) (dispatch.IssueChild, bool) {
	for _, child := range read.answer.Children {
		if child.Key == key {
			return child, true
		}
	}
	return dispatch.IssueChild{}, false
}

// String is the read as the log shows it: its times and generation, each check with Dispatch's
// answer and reason, the merge commit its branch basis of main names and each subject's head with
// its answer, and each child with its status.
func (read doneByChecksRead) String() string {
	var text strings.Builder
	fmt.Fprintf(&text, "read of %s at generation %d, read_at %s, recorded_at %s:", read.issue, read.generation,
		read.readAt.UTC().Format(time.RFC3339Nano), read.recordedAt.UTC().Format(time.RFC3339Nano))
	for _, block := range read.answer.Results.Checks {
		fmt.Fprintf(&text, " %s (%s) %s", block.BlockID, block.When, strings.Trim(block.PassStands.Answer+"/"+block.PassStands.Reason, "/"))
		if merge := mainMergeCommit(block); merge != "" {
			fmt.Fprintf(&text, " main merge_commit %s", merge)
		}
		for _, subject := range block.PassStands.Subjects {
			fmt.Fprintf(&text, " subject %s %s", subject.Basis.Commit, strings.Trim(subject.Answer+"/"+subject.Reason, "/"))
		}
		text.WriteString(";")
	}
	for _, child := range read.answer.Children {
		fmt.Fprintf(&text, " child %s %s;", child.Key, child.Status)
	}
	return text.String()
}

// mainMergeCommit is the merge_commit block's branch basis of main names, "" for none.
func mainMergeCommit(block dispatch.CheckBlock) string {
	for _, basis := range block.ComparedWith {
		if basis.Kind == dispatch.CheckBasisBranch && basis.Branch == "main" && (basis.Repo == "" || basis.Repo == liveRepo) {
			return basis.MergeCommit
		}
	}
	return ""
}

// subjectAt is the subject of subjects whose basis names commit, and whether there is one.
func subjectAt(subjects []dispatch.PassStandsSubject, commit string) (dispatch.PassStandsSubject, bool) {
	for _, subject := range subjects {
		if subject.Basis.Commit == commit {
			return subject, true
		}
	}
	return dispatch.PassStandsSubject{}, false
}

// awaitCloseRead waits for the daemon's read of issue's checks (close_reads: the CloseChecksRead
// fact's row) that began after after and answered, whose answer holds hold, and logs it: the read
// after what. A read that never comes within doneByChecksReadWait fails the test with the last
// read and why it did not hold.
func (r *doneByChecksRig) awaitCloseRead(issue, what string, after time.Time, hold func(doneByChecksRead) error) doneByChecksRead {
	r.t.Helper()
	return r.awaitCloseReadSince(issue, what, "read_at", "began", after, hold)
}

// awaitCloseReadApplied is awaitCloseRead of a read whose fact applied after after, whenever the
// read began: a read in flight when an event lands is judged with that event, and the read the
// event asked for is dropped when the close it judged takes the issue out of the workflow, since
// nothing would use it.
func (r *doneByChecksRig) awaitCloseReadApplied(issue, what string, after time.Time, hold func(doneByChecksRead) error) doneByChecksRead {
	r.t.Helper()
	return r.awaitCloseReadSince(issue, what, "recorded_at", "applied", after, hold)
}

// awaitCloseReadSince is the wait of awaitCloseRead over the read whose column, read_at or
// recorded_at, is after after.
func (r *doneByChecksRig) awaitCloseReadSince(issue, what, column, since string, after time.Time, hold func(doneByChecksRead) error) doneByChecksRead {
	t := r.t
	t.Helper()
	var read doneByChecksRead
	var why error
	if !testwait.Holds(doneByChecksReadWait, 20*time.Millisecond, func() bool {
		var answer []byte
		var generation int64
		got := doneByChecksRead{issue: issue}
		err := r.st.Pool().QueryRow(context.Background(),
			"select generation, read_at, recorded_at, answer from close_reads where issue = $1 and failure = '' and "+column+" > $2",
			issue, after).Scan(&generation, &got.readAt, &got.recordedAt, &answer)
		if err != nil {
			why = fmt.Errorf("no read of %s that answered %s after %s: %v", issue, since, after.UTC().Format(time.RFC3339Nano), err)
			return false
		}
		got.generation = uint64(generation)
		if err := json.Unmarshal(answer, &got.answer); err != nil {
			why = fmt.Errorf("decode the read of %s: %v", issue, err)
			return false
		}
		read, why = got, hold(got)
		return why == nil
	}) {
		t.Fatalf("the daemon made no read of %s's checks after %s that holds within %s: %v; the last read: %s", issue, what, doneByChecksReadWait, why, read)
	}
	t.Logf("the CloseChecksRead row after %s: %s", what, read)
	return read
}

// awaitIssue waits for issue, as the daemon's state route shows it, to hold hold, and logs it: the
// issue at what. It fails the test with the last answer and why it did not hold.
func (r *doneByChecksRig) awaitIssue(issue, what string, hold func(api.Issue) error) api.Issue {
	t := r.t
	t.Helper()
	var got api.Issue
	var why error
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		shown, ok := r.d.state().Issues[issue]
		if !ok {
			why = fmt.Errorf("the state shows no %s", issue)
			return false
		}
		got, why = shown, hold(shown)
		return why == nil
	}) {
		t.Fatalf("%s at %s does not hold within %s: %v; the state shows %s", issue, what, stepRecordsWait, why, stateOf(got))
	}
	t.Logf("the state route at %s: %s", what, stateOf(got))
	return got
}

// stateOf is issue as the log shows it: its phase, status, generation, slot and what its close
// waits for, as the state route wrote it.
func stateOf(issue api.Issue) string {
	wait, _ := json.Marshal(issue.CloseWait)
	slot := "none"
	if issue.Slot != nil {
		slot = "held"
	}
	return fmt.Sprintf("%s in %s, status %s, generation %d, slot %s, closeWait %s", issue.Key, issue.Phase, issue.Status, issue.Generation, slot, wait)
}

// issueRow is issue as the daemon's store holds it.
func (r *doneByChecksRig) issueRow(issue string) record.Issue {
	r.t.Helper()
	return recordOf(r.t, r.st.Pool(), r.records, issue)
}

// storedWait is the wait issue's row stores (issues.close_wait).
func (r *doneByChecksRig) storedWait(issue string) record.StoredWait {
	r.t.Helper()
	var wait record.StoredWait
	if row := r.issueRow(issue); len(row.CloseWait) > 0 {
		if err := json.Unmarshal(row.CloseWait, &wait); err != nil {
			r.t.Fatalf("decode the stored wait of %s: %v", issue, err)
		}
	}
	return wait
}

// lookOf waits for c, the claimant of the checking role of the walk's issue, to be told look of its
// production check (taskWithin bound), with that look open and its start row done, and starts the
// turn that works it. It answers the check's opening the task names (check_opened_at) and the look
// id the task gives (lookIDOf), which the look's report names, both read from the task and never
// from the store. It also answers the task's text for assertions about its production target.
func (r *doneByChecksRig) lookOf(c *stepClaimant, look int, bound time.Duration) (time.Time, string, string) {
	t := r.t
	t.Helper()
	prompt := r.taskWithin(c, bound)
	opened, err := checkOpenedAt(prompt.Message)
	if err != nil {
		t.Fatalf("the task of look %d of %s's production check %v", look, r.key, err)
	}
	lookID, err := lookIDOf(prompt.Message)
	if err != nil {
		t.Fatalf("the task of look %d of %s's production check %v: %s", look, r.key, err, prompt.Message)
	}
	check := readProductionCheck(t, r.st.Pool(), r.records, r.key)
	if check.Looks != look || !check.LookOpen || !check.Open() || !check.OpenedAt.Equal(opened) {
		t.Fatalf("%s's production check at its task is %+v, want look %d open of the check opened at %s", r.key, check, look, opened)
	}
	var starts int
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
			and (payload->>'checkLook')::int = $2`, r.key, look).Scan(&starts); err != nil {
			t.Fatalf("count the start rows of look %d of %s: %v", look, r.key, err)
		}
		return starts == 0
	}) {
		t.Fatalf("%d start rows of look %d of %s stand in the outbox %s after its task reached %s, want none", starts, look, r.key, stepRecordsWait, c.token)
	}
	t.Logf("look %d of %s's production check (generation %d, merge %s, opened %s) started: its start row done, its task delivered to %s",
		look, r.key, check.Generation, check.MergeSHA, opened.UTC().Format(time.RFC3339Nano), c.token)
	return opened, lookID, prompt.Message
}

// reportLook is c's report of verdict on look of the walk's issue's production check, which opened
// at opened, with lookID, the look id that look's task gave (lookOf), and the daemon's
// processed_events row of it (source api, the report's event id), whose time it answers. A pending
// names wake as its next look. The caller holds c in a turn.
func (r *doneByChecksRig) reportLook(c *stepClaimant, opened time.Time, look int, lookID, verdict string, wake *time.Time) time.Time {
	t := r.t
	t.Helper()
	if status, body := r.complete(c, api.HandoffCompleteRequest{Summary: "production reads " + verdict, Verdict: verdict, CheckOpenedAt: &opened, LookID: lookID, WakeAt: wake}); status != http.StatusOK {
		t.Fatalf("the report of %s on look %d of %s's production check = %d %s, want 200", verdict, look, r.key, status, body)
	}
	event := fmt.Sprintf("check:%s:%d:%d:%s", r.key, opened.UnixMicro(), look, verdict)
	at := r.awaitProcessed("api", event)
	t.Logf("the report applied: processed_events row (source api, event_id %s, processed_at %s)", event, at.UTC().Format(time.RFC3339Nano))
	return at
}

// wakeComesDue brings the wake of the walk's issue's production check due now, once a pending
// report on look named the wake named. The workflow moves a wake nearer than workflow.CheckWakeFloor
// out to that floor, so the check's wake (record.ProductionCheck.WakeAt) stands at least the floor,
// less the second the report may have taken to apply, after named, and no later than the floor and
// stepRecordsWait after it, the bound the wait on the wall clock held, and the issue's one
// check_wake row is queued for it. The row is then made due by SQL, as the look-id fixture makes
// its wakes due (lookIDFixture.wakeComesDue), and runs at the run's next outbox sweep
// (doneByChecksOutboxSweep) rather than a minute of the wall clock later. The look it starts is the
// caller's to wait for (lookOf).
func (r *doneByChecksRig) wakeComesDue(look int, named time.Time) {
	t := r.t
	t.Helper()
	var check record.ProductionCheck
	var queued []time.Time
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		check = readProductionCheck(t, r.st.Pool(), r.records, r.key)
		rows, err := r.st.Pool().Query(t.Context(), `select next_at from outbox where issue = $1 and kind = $2`, r.key, string(record.OutboxKindCheckWake))
		if err != nil {
			t.Fatalf("read the check_wake rows of %s: %v", r.key, err)
		}
		if queued, err = pgx.CollectRows(rows, pgx.RowTo[time.Time]); err != nil {
			t.Fatalf("read the check_wake rows of %s: %v", r.key, err)
		}
		return check.WakeAt != nil && len(queued) == 1 && queued[0].Equal(*check.WakeAt)
	}) {
		t.Fatalf("%s's production check after the pending of look %d is %+v with the check_wake rows due at %v, want one row due at the check's wake", r.key, look, check, queued)
	}
	floor := named.Add(workflow.CheckWakeFloor - time.Second).Truncate(time.Microsecond)
	ceiling := named.Add(workflow.CheckWakeFloor + stepRecordsWait)
	if check.Looks != look || check.LookOpen || check.WakeAt.Before(floor) || check.WakeAt.After(ceiling) {
		t.Fatalf("%s's production check after the pending of look %d is %+v, want look %d ended and its wake between %s and %s, the floor after the wake %s the report named",
			r.key, look, check, look, floor.UTC().Format(time.RFC3339Nano), ceiling.UTC().Format(time.RFC3339Nano), named.UTC().Format(time.RFC3339Nano))
	}
	tag, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now() where issue = $1 and kind = $2 and next_at = $3`,
		r.key, string(record.OutboxKindCheckWake), *check.WakeAt)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("bring the check_wake row of %s due now: %d rows, %v", r.key, tag.RowsAffected(), err)
	}
	t.Logf("the wake of %s's production check after the pending of look %d stood at %s, %s after the wake the report named; its check_wake row is due now",
		r.key, look, check.WakeAt.UTC().Format(time.RFC3339Nano), check.WakeAt.Sub(named).Round(time.Millisecond))
}

// reportRefused is c's report of verdict on look of the check that opened at opened, which the
// daemon refuses 409 CHECK_NOT_OPEN: the check closed since, as a next change's start closes an
// open check (D6). It answers the refusal's body, and fails the test for any other answer. The
// route refuses before it reads the claim's look, so c need hold no turn.
func (r *doneByChecksRig) reportRefused(c *stepClaimant, opened time.Time, look int, verdict string) string {
	t := r.t
	t.Helper()
	status, body := r.complete(c, api.HandoffCompleteRequest{Summary: "production reads " + verdict, Verdict: verdict, CheckOpenedAt: &opened})
	if status != http.StatusConflict || !strings.Contains(body, `"CHECK_NOT_OPEN"`) {
		t.Fatalf("the report of %s on look %d of %s's production check = %d %s, want 409 CHECK_NOT_OPEN", verdict, look, r.key, status, body)
	}
	return fmt.Sprintf("%d %s", status, body)
}

// documentListing is issue's document of slug in Dispatch: its id and the numbers of its
// versions, sorted, or no id and no number where the issue holds no such document.
func (r *doneByChecksRig) documentListing(issue, slug string) (string, []int, error) {
	var artifacts []struct {
		ID       string `json:"id"`
		Slug     string `json:"slug"`
		Versions []struct {
			Number int `json:"number"`
		} `json:"versions"`
	}
	if err := r.personRead("/api/v1/issues/"+issue+"/artifacts", &artifacts); err != nil {
		return "", nil, err
	}
	for _, artifact := range artifacts {
		if artifact.Slug != slug {
			continue
		}
		numbers := make([]int, 0, len(artifact.Versions))
		for _, version := range artifact.Versions {
			numbers = append(numbers, version.Number)
		}
		slices.Sort(numbers)
		return artifact.ID, numbers, nil
	}
	return "", nil, nil
}

// versionMarkdown is version number of the document whose id is id, as its markdown.
func (r *doneByChecksRig) versionMarkdown(id string, number int) (string, error) {
	var version struct {
		Markdown string `json:"markdown"`
	}
	if err := r.personRead(fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", id, number), &version); err != nil {
		return "", err
	}
	return version.Markdown, nil
}

// awaitCloseWaitDocument waits for issue's close-wait.md in Dispatch to name, in its newest
// version, each of values, and logs it: the document at what. It answers every version, oldest
// first. It reads the values the daemon wrote and not the document's bytes, since Dispatch keeps
// a document's markdown in its own form.
//
// A caller names values that a change of the wait committed before the call and that no later
// change takes out: each change of the wait commits with a close_wait_publish row that renders
// the record after that commit (workflow's publishWait: a waiting row is held until the change
// commits, and a running row makes the change queue one of its own), so the newest version
// comes to name them.
//
// Only the poll whose newest version names every value reads the older ones, so each poll of a
// long wait reads one version.
func (r *doneByChecksRig) awaitCloseWaitDocument(issue, what string, values ...string) []string {
	t := r.t
	t.Helper()
	var versions []string
	var why error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		id, numbers, err := r.documentListing(issue, record.CloseWaitDocumentSlug)
		if err != nil {
			why = err
			return false
		}
		if len(numbers) == 0 {
			why = fmt.Errorf("Dispatch holds no close-wait.md of %s", issue)
			return false
		}
		newest, err := r.versionMarkdown(id, numbers[len(numbers)-1])
		if err != nil {
			why = err
			return false
		}
		for _, value := range values {
			if !strings.Contains(newest, value) {
				why = fmt.Errorf("version %d of %s's close-wait.md names no %q:\n%s", len(numbers), issue, value, newest)
				return false
			}
		}
		texts := make([]string, 0, len(numbers))
		for _, number := range numbers[:len(numbers)-1] {
			text, err := r.versionMarkdown(id, number)
			if err != nil {
				why = err
				return false
			}
			texts = append(texts, text)
		}
		versions = append(texts, newest)
		return true
	}) {
		t.Fatalf("close-wait.md of %s at %s: %v", issue, what, why)
	}
	t.Logf("close-wait.md of %s at %s, version %d:\n%s", issue, what, len(versions), versions[len(versions)-1])
	return versions
}

// closeWaitTime is at as close-wait.md writes a moment: UTC, to the second.
func closeWaitTime(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04:05 UTC")
}

// daemonMessages is how many messages issue holds in Dispatch. The test posts none and its role
// stand-ins post none, so each is the daemon's.
func (r *doneByChecksRig) daemonMessages(issue string) int {
	r.t.Helper()
	var messages []json.RawMessage
	if err := r.personRead("/api/v1/issues/"+issue+"/messages", &messages); err != nil {
		r.t.Fatalf("read the messages of %s: %v", issue, err)
	}
	return len(messages)
}

// dispatchStatus is issue's status as Dispatch shows it to the run's person.
func (r *doneByChecksRig) dispatchStatus(issue string) (string, error) {
	var shown struct {
		Status string `json:"status"`
	}
	err := r.personRead("/api/v1/issues/"+issue, &shown)
	return shown.Status, err
}

// controllerNotices is every notice of kind the daemon published to the project's controller's
// role topic, each payload replaced by the notice's reason.
func (r *doneByChecksRig) controllerNotices(kind string) []listenerPublish {
	r.t.Helper()
	var got []listenerPublish
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))) {
		var payload record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &payload); err != nil {
			r.t.Fatalf("decode the controller notice %q: %v", published.Payload, err)
		}
		if string(payload.Kind) == kind {
			published.Payload = payload.Reason
			got = append(got, published)
		}
	}
	return got
}

// sessionStatus is c's session writing status on issue in Dispatch with the agent bearer, as a
// role's `dispatch` call writes it, and answers the sequence of that write on the issue. It first
// waits for Dispatch to name c's session in its role (awaitHolds), since Dispatch judges an
// architect's status write on a Legion issue below its own by the holders the daemon published.
func (r *doneByChecksRig) sessionStatus(issue string, c *stepClaimant, status string) int64 {
	t := r.t
	t.Helper()
	r.awaitHolds(c)
	code, body := r.agent(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"status": status, "actor": map[string]string{"kind": "session", "id": c.session},
	})
	if code != http.StatusOK {
		t.Fatalf("%s's write of %s on %s = %d %s, want 200", c.token, status, issue, code, body)
	}
	var written createdIssue
	if err := json.Unmarshal(body, &written); err != nil {
		t.Fatalf("decode %s's write of %s on %s: %v", c.token, status, issue, err)
	}
	t.Logf("%s (session %s) wrote %s on %s in Dispatch: seq %d", c.token, c.session, status, issue, written.LastSeq)
	return written.LastSeq
}

// awaitHolds waits for Dispatch to name c's session as the holder of c's role on c's issue (GET
// /api/v1/issues/{key}/role-holders) and logs how long that took. Dispatch judges a write a session
// makes in its role, such as an architect's create of a child or its status write on one, by the
// holders the daemon publishes (record.RoleHoldersPublish), and that publication can land long
// after the claim's ready. The daemon's boot queues a publication of each issue with a recent
// claim. When its run is in flight as the claim readies, the ready rotates the row's lease token
// (store.EnqueueRoleHolders): the run's finish then deletes nothing, and the row, which now names
// the session, runs only once that lease lapses, outboxLease after the run took it, at the next
// wake or sweep of the issue's board lane. A write made in that window is refused.
func (r *doneByChecksRig) awaitHolds(c *stepClaimant) {
	t := r.t
	t.Helper()
	want := dispatch.RoleHolder{Role: string(c.role), Session: c.session}
	began := time.Now()
	var held struct {
		Holders []dispatch.RoleHolder `json:"holders"`
	}
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, fmt.Sprintf("Dispatch to name %s the %s of %s", c.session, c.role, c.issue), func() bool {
		held.Holders = nil
		if err := r.personRead("/api/v1/issues/"+c.issue+"/role-holders", &held); err != nil {
			return false
		}
		return slices.Contains(held.Holders, want)
	})
	t.Logf("Dispatch names %s the %s of %s %s after the wait began", c.session, c.role, c.issue, time.Since(began).Round(time.Millisecond))
}

// editDocument is c's session writing content as a new version of issue's document name, over the
// version Dispatch holds now (its whole-document token), as a role's `dispatch` call writes one,
// and answers Dispatch's status and body.
func (r *doneByChecksRig) editDocument(issue string, c *stepClaimant, name, content string) (int, []byte) {
	t := r.t
	t.Helper()
	slug := strings.ReplaceAll(name, ".", "-")
	var current struct {
		Token string `json:"token"`
	}
	if err := r.personRead("/api/v1/issues/"+issue+"/artifacts/"+slug+"/text", &current); err != nil || current.Token == "" {
		t.Fatalf("read the token of %s of %s: %v", name, issue, err)
	}
	return r.agent(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": content, "actor": map[string]string{"kind": "session", "id": c.session},
		"precondition": map[string]string{"document": current.Token},
	})
}

// The rig's own acceptance drives one issue of the default steps to its merge, M, and the daemon
// applies GitHub's merge. Then the test records a pass of the issue's after-merge check at M, and
// reads Dispatch's answer: yes, with main's merge_commit M. Then a fail at C1, a later commit of
// main that holds M, and the answer: no, for reason fail, naming the fail, at C1. Dispatch reads
// GitHub at the rig's stand-in, and the log names each request the stand-in was sent. When the
// issue closes is no part of it: this test stops at Dispatch's own check answer and attribution.
func TestTheDoneByChecksRigDrivesAnIssueToItsMerge(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRig(t)
	r.walk("planning", r.plan)
	r.walk("implementing", r.implement)
	r.walk("testing", r.test)
	r.walk("an approving review", func() { r.review("APPROVED", phase.Accepting) })
	r.walk("the architect's sign-off", r.accept)
	r.walk("the retro", r.retro)
	merge := r.merge()

	r.record("pass", merge)
	r.awaitAnswer("the pass at "+merge, passStandsAt(merge))
	r.awaitAttribution()

	later := r.standIn.commitOnMain(doneByChecksLaterCommit)
	t.Logf("main moved to %s, whose history holds %s: the stand-in's compare %s...%s answers behind", later, merge, later, merge)
	fail := r.record("fail", later)
	r.awaitAnswer("the fail at "+later, failDecides(fail, later))
	r.standIn.logRequests()
}

// doneByChecksGitHub serves the rigs' GitHub App, commit graph, and pull requests for liveRepo.
// It can also serve the live count's check runs and pull request timeline. Requests it does
// not serve are logged and answered 404.
type doneByChecksGitHub struct {
	*rigGitHubCore
	options doneByChecksGitHubOptions
	// pulls is each pull request GitHub holds, by its number, and opened their numbers in the
	// order they opened.
	pulls  map[int]*doneByChecksPullRequest
	opened []int
	runs   map[string][]map[string]any // check runs by head SHA
	// seenRequests is each request the stand-in was sent, in order, as its caller, method and path.
	seenRequests []string
	// pullReviews is the reviews of the pull requests, which the daemon's review submission lists
	// and creates.
	pullReviews githubReviews
}

type doneByChecksGitHubOptions struct {
	base, pullTitle, repositoryID string
	repository                    string
	pullLabels                    []any
	pullAge                       time.Duration
	// checkRunsAndTimeline serves check runs and the timeline, and turns off request history
	// and the per-request log.
	checkRunsAndTimeline bool
}

// doneByChecksPullRequest is one pull request as GitHub holds it.
type doneByChecksPullRequest struct {
	rigGitHubPull
	removals []doneByChecksRemoval
	prose    *doneByChecksPullProse
}

type doneByChecksPullProse struct {
	title, body string
}

// PR prose can change attribution without rewriting the commits that its first read saw.
func (g *doneByChecksGitHub) setPullProse(number int, title, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held {
		g.t.Fatalf("set the prose of missing pull request #%d", number)
	}
	pull.prose = &doneByChecksPullProse{title: title, body: body}
	pull.updatedAt = time.Now().UTC()
}

// doneByChecksRemoval is one removal from the merge queue, as GitHub's timeline answers it.
type doneByChecksRemoval struct {
	at   time.Time
	head string
}

// newDoneByChecksGitHub starts the stand-in with main at doneByChecksBaseCommit and no pull request.
func newDoneByChecksGitHub(t *testing.T) *doneByChecksGitHub {
	t.Helper()
	return newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: doneByChecksBaseCommit, pullTitle: doneByChecksTitle, repositoryID: doneByChecksRepoNodeID,
		pullLabels: []any{map[string]any{"name": "non-task"}},
	})
}

func newDoneByChecksGitHubWith(t *testing.T, options doneByChecksGitHubOptions) *doneByChecksGitHub {
	t.Helper()
	if options.repository == "" {
		options.repository = liveRepo
	}
	g := &doneByChecksGitHub{
		rigGitHubCore: newRigGitHubCore(t, options.base),
		options:       options,
		pulls:         map[int]*doneByChecksPullRequest{},
		runs:          map[string][]map[string]any{},
	}
	repo := "/repos/" + options.repository
	routes := http.NewServeMux()
	g.registerRoutes(routes, repo)
	routes.HandleFunc("GET "+repo, g.repository)
	routes.HandleFunc("GET "+repo+"/pulls", g.pullsRoute)
	routes.HandleFunc("GET "+repo+"/pulls/{number}", g.pullRequestRoute)
	routes.HandleFunc("GET "+repo+"/pulls/{number}/commits", g.pullCommits)
	routes.HandleFunc("GET "+repo+"/pulls/{number}/reviews", g.reviews)
	routes.HandleFunc("POST "+repo+"/pulls/{number}/reviews", g.reviews)
	routes.HandleFunc("GET "+repo+"/commits/{sha}/pulls", g.commitPulls)
	routes.HandleFunc("GET "+repo+"/git/trees/{sha}", g.tree)
	handle := routes.ServeHTTP
	if options.checkRunsAndTimeline {
		routes.HandleFunc("GET "+repo+"/commits/{sha}/check-runs", g.checkRuns)
		routes.HandleFunc("POST /graphql", g.timeline)
	} else {
		routes.HandleFunc("POST /graphql", g.graphql)
		g.requests = &rigGitHubRequests{}
		handle = func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			g.seenRequests = append(g.seenRequests, standInCaller(r)+" "+r.Method+" "+r.URL.Path)
			g.mu.Unlock()
			answered := &doneByChecksStatus{ResponseWriter: w, status: http.StatusOK}
			routes.ServeHTTP(answered, r)
			t.Logf("github stand-in: %s %s %s answered %d", standInCaller(r), r.Method, r.URL.RequestURI(), answered.status)
		}
	}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: handle})
	return g
}

// doneByChecksStatus is a response writer that keeps the status its handler wrote.
type doneByChecksStatus struct {
	http.ResponseWriter
	status int
}

func (a *doneByChecksStatus) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

// logRequests logs how many requests the stand-in was sent, how many a route answered, and each
// that no route answered.
func (g *doneByChecksGitHub) logRequests() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.requests == nil {
		return
	}
	if len(g.requests.unserved) == 0 {
		g.t.Logf("github stand-in: %d requests, each answered by a route", g.requests.served)
		return
	}
	g.t.Logf("github stand-in: %d requests, %d answered by a route, %d with no route, each answered 404: %s",
		g.requests.served+len(g.requests.unserved), g.requests.served, len(g.requests.unserved), strings.Join(g.requests.unserved, "; "))
}

// requestsSince is each request the stand-in was sent after the first from, as its caller, method
// and path, and the count it holds now, which a later call names as its from.
func (g *doneByChecksGitHub) requestsSince(from int) ([]string, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seenRequests[from:]), len(g.seenRequests)
}

// repository is GET /repos/{repo}: its name, its default branch, and its node id, which the move
// of a branch names the repository by (ghbranch's moveFrom).
func (g *doneByChecksGitHub) repository(w http.ResponseWriter, _ *http.Request) {
	answer := map[string]any{"full_name": g.options.repository, "default_branch": "main", "private": false}
	if g.options.repositoryID != "" {
		answer["node_id"] = g.options.repositoryID
	}
	g.write(w, http.StatusOK, answer)
}

// open is openOn with the repository's default branch as the base.
func (g *doneByChecksGitHub) open(number int, branch, head string) {
	g.openOn(number, branch, head, "main")
}

// openOn opens a pull request into base. A base the stand-in has not seen starts at main's head.
// The head is a commit after the head branch's tip, or after the base's tip on a new head branch
// or on one that already stands at head, which would otherwise be its own parent.
func (g *doneByChecksGitHub) openOn(number int, branch, head, base string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now().Add(-g.options.pullAge)
	if _, held := g.refs[base]; !held {
		g.refs[base] = g.refs["main"]
	}
	parent, held := g.refs[branch]
	if !held || parent == head {
		parent = g.refs[base]
	}
	g.parents[head] = []string{parent}
	g.refs[branch] = head
	g.pulls[number] = &doneByChecksPullRequest{rigGitHubPull: rigGitHubPull{number: number, branch: branch, head: head, base: base, openedAt: now, updatedAt: now, repository: g.options.repository}}
	g.opened = append(g.opened, number)
}

// merge is GitHub's merge of pull request number as commit, whose parents are its base's tip and
// its head. The base stands at the merge commit from now on.
func (g *doneByChecksGitHub) merge(number int, commit string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held || pull.merged {
		g.t.Fatalf("GitHub merged pull request #%d, which is not open", number)
	}
	now := time.Now()
	g.parents[commit] = []string{g.refs[pull.base], pull.head}
	g.refs[pull.base] = commit
	pull.merged, pull.merge, pull.mergedAt, pull.updatedAt = true, commit, now, now
	return commit
}

// commitOnMain is a commit pushed to main after its head, which main stands at from now on. It
// answers the commit.
func (g *doneByChecksGitHub) commitOnMain(commit string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.parents[commit] = []string{g.refs["main"]}
	g.refs["main"] = commit
	return commit
}

// commitOnBranch is a commit pushed to branch after its head, which branch stands at from now on.
// It answers the commit.
func (g *doneByChecksGitHub) commitOnBranch(branch, commit string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.parents[commit] = []string{g.refs[branch]}
	g.refs[branch] = commit
	return commit
}

// pullRequest is pull request number as GitHub holds it now, and whether GitHub holds it.
func (g *doneByChecksGitHub) pullRequest(number int) (doneByChecksPullRequest, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held {
		return doneByChecksPullRequest{}, false
	}
	return *pull, true
}

// head is branch's head commit as GitHub holds it now, "" for a branch it does not have.
func (g *doneByChecksGitHub) head(branch string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refs[branch]
}

// refWritesOf is each write of branch's ref GitHub took, in order.
func (g *doneByChecksGitHub) refWritesOf(branch string) []doneByChecksRefWrite {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.requests == nil {
		return nil
	}
	var writes []doneByChecksRefWrite
	for _, write := range g.requests.refWrites {
		if write.branch == branch {
			writes = append(writes, write)
		}
	}
	return writes
}

// thePullRequest is the pull request numbered by r's {number}, and whether it is GitHub's.
func (g *doneByChecksGitHub) thePullRequest(r *http.Request) (doneByChecksPullRequest, bool) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		return doneByChecksPullRequest{}, false
	}
	return g.pullRequest(number)
}

// pullAnswer includes the current base commit for recorded-head review (readReviewBase).
// The caller holds g.mu while reading the refs.
func (g *doneByChecksGitHub) pullAnswer(pull *doneByChecksPullRequest) map[string]any {
	answer := pull.answer(g.options.pullTitle, g.options.pullLabels)
	if pull.prose != nil {
		answer["title"], answer["body"] = pull.prose.title, pull.prose.body
	}
	answer["base"].(map[string]any)["sha"] = g.refs[pull.base]
	return answer
}

// pullsRoute is GET /repos/{repo}/pulls: the pull requests of the state the query names (open
// where it names none, as GitHub's default is), of the head branch it names where it names one
// (`owner:branch`), in the order they opened. Every page after the first is empty.
func (g *doneByChecksGitHub) pullsRoute(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if page := query.Get("page"); page != "" && page != "1" {
		g.write(w, http.StatusOK, []any{})
		return
	}
	state := query.Get("state")
	if state == "" {
		state = "open"
	}
	_, branch, named := strings.Cut(query.Get("head"), ":")
	g.mu.Lock()
	listed := []any{}
	for _, number := range g.opened {
		pull := g.pulls[number]
		if state == "open" && pull.merged || state == "closed" && !pull.merged || named && pull.branch != branch {
			continue
		}
		listed = append(listed, g.pullAnswer(pull))
	}
	g.mu.Unlock()
	g.write(w, http.StatusOK, listed)
}

func (g *doneByChecksGitHub) pullRequestRoute(w http.ResponseWriter, r *http.Request) {
	pull, held := g.thePullRequest(r)
	if !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.mu.Lock()
	answer := g.pullAnswer(&pull)
	g.mu.Unlock()
	g.write(w, http.StatusOK, answer)
}

// pullCommits is the pull request's one commit, its head, written when it opened.
func (g *doneByChecksGitHub) pullCommits(w http.ResponseWriter, r *http.Request) {
	pull, held := g.thePullRequest(r)
	if !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	at := pull.openedAt.UTC().Format(time.RFC3339)
	g.write(w, http.StatusOK, []any{map[string]any{"sha": pull.head, "commit": map[string]any{
		"message": g.options.pullTitle, "author": map[string]any{"date": at}, "committer": map[string]any{"date": at},
	}}})
}

// reviews lists and creates the reviews of a pull request GitHub holds (githubReviews).
func (g *doneByChecksGitHub) reviews(w http.ResponseWriter, r *http.Request) {
	if _, held := g.thePullRequest(r); !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.pullReviews.serve(w, r)
}

// commitPulls is the pull requests GitHub associates with a commit: each pull request whose head
// it is and, once merged, whose merge it is.
func (g *doneByChecksGitHub) commitPulls(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	g.mu.Lock()
	listed := []any{}
	for _, number := range g.opened {
		if pull := g.pulls[number]; sha == pull.head || pull.merged && sha == pull.merge {
			listed = append(listed, g.pullAnswer(pull))
		}
	}
	g.mu.Unlock()
	g.write(w, http.StatusOK, listed)
}

// setCheckRun gives the head one completed check run of name, passed or failed.
func (g *doneByChecksGitHub) setCheckRun(head, name string, passed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	conclusion := "failure"
	if passed {
		conclusion = "success"
	}
	g.runs[head] = []map[string]any{{
		"id": 9001, "name": name, "status": "completed", "conclusion": conclusion,
		"completed_at": time.Now().UTC().Format(time.RFC3339),
		"html_url":     "https://github.com/" + liveRepo + "/runs/9001",
		"output":       map[string]any{"title": nil, "summary": nil},
		"app":          map[string]any{"slug": "github-actions"},
	}}
}

// tree is GET /repos/{repo}/git/trees/{sha}: an empty tree for a commit the stand-in holds, so a
// read of the controller's repository skills there finds none, or GitHub's 404 for any other sha.
func (g *doneByChecksGitHub) tree(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	g.mu.Lock()
	_, held := g.parents[sha]
	g.mu.Unlock()
	if !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.write(w, http.StatusOK, map[string]any{"sha": sha, "tree": []any{}, "truncated": false})
}

func (g *doneByChecksGitHub) checkRuns(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	runs := g.runs[r.PathValue("sha")]
	g.mu.Unlock()
	g.write(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
}

// addRemoval puts a removal from the merge queue on a pull request's timeline.
func (g *doneByChecksGitHub) addRemoval(number int, head string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held {
		g.t.Fatalf("GitHub holds no pull request #%d for the merge queue removal", number)
	}
	pull.removals = append(pull.removals, doneByChecksRemoval{at: at, head: head})
}

// timeline answers the count's timelineItems query with one page of removals.
// Other queries get a null pull request so the daemon falls back to REST.
func (g *doneByChecksGitHub) timeline(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		g.write(w, http.StatusBadRequest, map[string]string{"message": "cannot read the query"})
		return
	}
	var asked struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal(body, &asked); err != nil || !strings.Contains(asked.Query, "timelineItems") {
		g.writeGraphQLPull(w, nil)
		return
	}
	number := 0
	switch asked := asked.Variables["number"].(type) {
	case float64:
		number = int(asked)
	case string:
		number, _ = strconv.Atoi(asked)
	}
	pull, held := g.pullRequest(number)
	if !held {
		g.writeGraphQLPull(w, nil)
		return
	}
	nodes := make([]any, 0, len(pull.removals))
	for _, removal := range pull.removals {
		nodes = append(nodes, map[string]any{
			"__typename": "RemovedFromMergeQueueEvent", "createdAt": removal.at.UTC().Format(time.RFC3339),
			"beforeCommit": map[string]any{"oid": removal.head},
		})
	}
	g.writeGraphQLPull(w, map[string]any{"timelineItems": map[string]any{
		"nodes": nodes, "pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": nil},
	}})
}

func (g *doneByChecksGitHub) writeGraphQLPull(w http.ResponseWriter, pull any) {
	g.write(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pull}}})
}

// graphql is the daemon's GraphQL root: the move of a branch for a next change (updateRefs,
// updateRefsMove), and, for every other query, a repository that knows no pull request, as
// stepRecordsGitHub's does. Dispatch's GraphQL reads are no route of the stand-in.
func (g *doneByChecksGitHub) graphql(w http.ResponseWriter, r *http.Request) {
	if standInCaller(r) != "daemon" {
		g.noRoute(w, r)
		return
	}
	var sent struct {
		Query     string `json:"query"`
		Variables struct {
			RepositoryID string `json:"repositoryId"`
			Name         string `json:"name"`
			BeforeOID    string `json:"beforeOid"`
			AfterOID     string `json:"afterOid"`
			Force        bool   `json:"force"`
		} `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
		g.write(w, http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	if !strings.Contains(sent.Query, "updateRefs") {
		g.writeGraphQLPull(w, nil)
		return
	}
	if sent.Variables.RepositoryID != g.options.repositoryID {
		g.write(w, http.StatusOK, map[string]any{"errors": []any{map[string]any{"message": "Could not resolve to a Repository with the id " + sent.Variables.RepositoryID}}})
		return
	}
	if why := g.updateRefsMove(sent.Variables.Name, sent.Variables.BeforeOID, sent.Variables.AfterOID, sent.Variables.Force); why != "" {
		g.write(w, http.StatusOK, map[string]any{"errors": []any{map[string]any{"message": why}}})
		return
	}
	g.write(w, http.StatusOK, map[string]any{"data": map[string]any{"updateRefs": map[string]any{"clientMutationId": nil}}})
}

// updateRefsMove is GitHub's updateRefs over one ref of a branch: the branch moves to after only
// while it stands at before, and force allows a move that is no fast-forward. It answers "" for
// a move GitHub made, and GitHub's message for one it refuses: a ref it does not have, a commit
// it does not hold, a stale beforeOid, and a move that is no fast-forward without force.
func (g *doneByChecksGitHub) updateRefsMove(ref, before, after string, force bool) string {
	branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
	if !isBranch {
		return "Could not resolve to a Ref with the name " + ref
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	tip, held := g.refs[branch]
	if !held {
		return "Could not resolve to a Ref with the name " + ref
	}
	if _, known := g.parents[after]; !known {
		return "Could not resolve to a GitObjectID with the oid " + after
	}
	if tip != before {
		return "The ref " + ref + " is at " + tip + " and not at " + before
	}
	if !force && !g.holds(after, tip) {
		return "Updating the ref " + ref + " is not a fast forward"
	}
	g.setRef(branch, after, "updateRefs", "daemon")
	return ""
}

// seedProductionRepair records an admitted repair left by an earlier daemon, before this rig
// boots: a production failure of the predecessor, carried by change 2, and a waiting default task.
// The gate awaits registration, so admission starts no step until the test registers it.
// The predecessor's merged row is cleared as StartNextChange clears it, but its merge stays.
// Dispatch learns that merge before boot, while the daemon has no consumer.
func (r *doneByChecksRig) seedProductionRepair() record.Defect {
	t := r.t
	t.Helper()
	r.publishPull(doneByChecksPull, "closed")
	r.awaitAnswer("the predecessor merge before boot", func(answer doneByChecksAnswer) error {
		for _, basis := range answer.ComparedWith {
			if basis.Kind == dispatch.CheckBasisBranch && basis.Branch == "main" && (basis.Repo == "" || basis.Repo == liveRepo) &&
				basis.MergeCommit == doneByChecksMergeCommit {
				return nil
			}
		}
		return fmt.Errorf("compared_with names no entry of branch main at merge_commit %s", doneByChecksMergeCommit)
	})
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	pull, _ := r.standIn.pullRequest(doneByChecksPull)
	merge := record.Merge{Repo: liveRepo, Number: doneByChecksPull, Head: stepRecordsHead,
		SHA: doneByChecksMergeCommit, Base: "main", MergedAt: pull.mergedAt.UTC()}
	issue := r.issueRow(r.key)
	issue.Generation, issue.NextChange, issue.NextChanges = 2, 2, 1
	issue.NextChangeFollows, issue.NextChangeFollowsRepo = merge.Number, merge.Repo
	issue.CloseWaitSince = &merge.MergedAt
	issue.CloseWait, _ = json.Marshal(record.StoredWait{Entered: merge.MergedAt})
	failure := record.Defect{Issue: r.key, Generation: 1, Kind: record.DefectKindProduction,
		Text: "The widget cache still serves stale pages in production.", Head: merge.SHA, ReportedAt: now, CarriedBy: 2}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if err = recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
			return err
		}
		if _, err = r.records.PutMergeSnapshot(ctx, tx, r.key, merge); err != nil {
			return err
		}
		if err = r.records.PutNextChangeStart(ctx, tx, r.key, merge); err != nil {
			return err
		}
		if err = r.records.DeletePullRequest(ctx, tx, liveRepo, doneByChecksPull); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "delete from design_gates where issue = $1", r.key); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: r.key, Generation: 2, Source: record.PlanSourceDefault, GivenAt: now}
		task := record.PlanTask{Issue: r.key, Generation: 2, Task: "default", BlockText: "Repair the widget cache in the repository.",
			State: record.TaskWaiting, StepsByDefault: true}
		defaults := (config.Project{}).RunsByDefault()
		steps := make([]record.PlanStep, len(defaults))
		for at, step := range defaults {
			steps[at] = record.PlanStep{Issue: r.key, Generation: 2, Task: "default", Position: at + 1,
				Role: step.Role, AgentKey: step.Key, Type: record.BuiltinDeployment.Roles[step.Role].Type}
		}
		if err = r.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		failure.ID, err = r.records.PutDefect(ctx, tx, failure)
		if err != nil {
			return err
		}
		return r.records.PutProductionCheck(ctx, tx, record.ProductionCheck{Issue: r.key, Project: r.cfg.Project, Tree: r.key,
			Repo: liveRepo, Number: merge.Number, MergeSHA: merge.SHA, Role: claim.RoleTester, Generation: 1, OpenedGeneration: 1,
			OpenedAt: now.Add(-time.Minute), BoundAt: now.Add(time.Hour), ClosedAt: &now, Outcome: record.CheckDefect, Looks: 1})
	}); err != nil {
		t.Fatalf("seed the production repair of %s: %v", r.key, err)
	}
	// The preceding run's tester can record independent Verification results, but has no open
	// production look and cannot answer the production failure by recording such a result.
	tester := r.token(claim.RoleTester)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: tester, Project: r.project, Tree: r.key, Issue: r.key,
		Role: claim.RoleTester, Generation: 1, State: supervise.StateLaunching,
		BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t))}); err != nil {
		t.Fatalf("record the preceding tester of %s: %v", r.key, err)
	}
	writePrompt(t, r.cfg, tester)
	return failure
}
