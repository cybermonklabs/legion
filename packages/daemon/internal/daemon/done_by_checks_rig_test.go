package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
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
	doneByChecksProject           = "ACME"
	doneByChecksIssue             = "ACME-1"
	doneByChecksTitle             = "The widgets report their merge"
	doneByChecksPull              = 41
	doneByChecksCheck             = "c-after-merge"
	doneByChecksBaseCommit        = "ba5e000000000000000000000000000000000000"
	doneByChecksMergeCommit       = "3e46e00000000000000000000000000000000000"
	doneByChecksLaterCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	doneByChecksBranchLaterCommit = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	doneByChecksAppToken          = "ghs_done_by_checks_rig"
	doneByChecksRepoNodeID        = "R_kgDOdoneByChecks"
	doneByChecksReadWait          = stepRecordsWait + time.Minute
	doneByChecksOutboxSweep       = time.Second
)

const doneByChecksVerification = "# Verification\n\n:::check{#" + doneByChecksCheck +
	` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` + "\nThe widgets report their merge once it reaches main.\n:::\n"

type doneByChecksOptions struct {
	production          claim.Role
	controllerWake      time.Duration
	natsURL             string
	issues              []doneByChecksIssueSpec
	tune                func(*overrides)
	dispatchURL         func(scratch string) string
	githubURL           func(primary string) string
	seedStagedDocuments bool
	beforeBoot          func(*doneByChecksRig, []madeIssue)
}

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

type doneByChecksRig struct {
	*stepRecordsRig
	standIn                             *doneByChecksGitHub
	controllerSession, controllerSecret string
	readAfterDispatchMerge              bool
}

func newDoneByChecksRigWith(t *testing.T, options doneByChecksOptions) *doneByChecksRig {
	t.Helper()
	natsURL := options.natsURL
	if natsURL == "" {
		natsURL = workflowNATS(t)
	}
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
	r := &doneByChecksRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: scratch,
		github: &stepRecordsGitHub{t: t, url: githubURL}, claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)},
		standIn: standIn}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	if options.dispatchURL != nil {
		r.cfg.DispatchURL = options.dispatchURL(r.dispatch.base)
		if r.cfg.DispatchURL != r.dispatch.base {
			r.dispatch.acceptProofsAt(r.cfg.DispatchURL)
		}
	}
	r.tune = options.tune
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Done by checks"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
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

type madeIssue struct {
	createdIssue
	spec string
}

func (r *doneByChecksRig) makeIssue(issue doneByChecksIssueSpec) madeIssue {
	r.t.Helper()
	created, spec := r.approvedIssue(issue.title)
	r.documents(created.Key, issue)
	status := "in_progress"
	if issue.reviewing {
		status = "needs_review"
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: issue.title, number: issue.number, retroBefore: issue.reviewing})
	return madeIssue{createdIssue: created, spec: spec}
}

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

func (r *doneByChecksRig) stepOf(issue string, role claim.Role, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	t := r.t
	t.Helper()
	c := r.workerOf(issue, role)
	r.taskOf(c)
	r.finishOf(issue, c, word, req, next)
	t.Logf("the walk of %s: %s done; the daemon's state route shows it in %s", issue, role, r.d.state().Issues[issue].Phase)
}

func (r *doneByChecksRig) walk(step string, run func()) {
	r.t.Helper()
	run()
	r.t.Logf("the walk: %s done; the daemon's state route shows %s in %s", step, r.key, r.d.state().Issues[r.key].Phase)
}

func (r *doneByChecksRig) walkToMerging(number int, head string) {
	r.t.Helper()
	r.walkToReview(head)
	r.walkReviewToMerging(number, head)
}

func (r *doneByChecksRig) walkToMergingPassingBefore(number int, head string) string {
	r.t.Helper()
	r.walkToReview(head)
	result := r.recordCheck(doneByChecksBeforeCheck, "pass", head)
	r.walkReviewToMerging(number, head)
	return result
}

func (r *doneByChecksRig) walkToReview(head string) {
	r.t.Helper()
	r.walkPlanning()
	r.walkImplementing(head)
	r.walkTesting(head)
}

func (r *doneByChecksRig) walkReviewToMerging(number int, head string) {
	r.t.Helper()
	r.walkReview(number, head)
	r.walkSignOff()
	r.walkRetro(head)
}

func (r *doneByChecksRig) walkPlanning() {
	r.t.Helper()
	r.walk("planning", func() {
		r.stepOn(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	})
}

func (r *doneByChecksRig) walkImplementing(head string) {
	r.t.Helper()
	r.walk("implementing at "+head, func() {
		r.stepOn(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: head}, phase.Testing)
	})
}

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

func (r *doneByChecksRig) walkReview(number int, head string) {
	r.t.Helper()
	r.walk(fmt.Sprintf("an approving review of #%d at %s", number, head), func() { r.reviewOf(r.key, number, head, phase.Accepting) })
}

func (r *doneByChecksRig) walkReviewMerged(head string) {
	r.t.Helper()
	r.walk("the reviewer's round on the merged pull request", func() { r.reviewMerged(head, phase.Accepting) })
}

func (r *doneByChecksRig) reviewMerged(head string, next phase.Phase) {
	r.t.Helper()
	c := r.worker(claim.RoleReviewer)
	r.taskOf(c)
	c.endTurn()
	r.publishReview(r.number, "APPROVED")
	r.finish(c, "review", api.HandoffCompleteRequest{Summary: "reviewed", Commit: head}, next)
}

func (r *doneByChecksRig) walkSignOff() {
	r.t.Helper()
	r.walk("the architect's sign-off", r.accept)
}

func (r *doneByChecksRig) walkRetro(head string) {
	r.t.Helper()
	r.walk("the retro at "+head, func() { r.stepOn(claim.RoleImplementer, "", r.retroAt(head), phase.Merging) })
}

func (r *doneByChecksRig) stepOn(role claim.Role, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	r.t.Helper()
	c := r.worker(role)
	r.taskOf(c)
	r.finish(c, word, req, next)
}

func (r *doneByChecksRig) retroAt(head string) api.HandoffCompleteRequest {
	req := r.retroCompletion(&record.PlanRating{Rating: 4, Reason: "The plan fit the work."})
	req.Commit = head
	return req
}

func (r *doneByChecksRig) reviewOf(issue string, number int, head string, next phase.Phase) {
	r.t.Helper()
	c := r.workerOf(issue, claim.RoleReviewer)
	r.taskOf(c)
	c.endTurn()
	r.approveAt(c, number, head)
	r.waitPhaseOf(issue, next)
}

func (r *doneByChecksRig) taskOf(c *stepClaimant) shimwire.Prompt {
	r.t.Helper()
	return r.taskWithin(c, stepRecordsWait)
}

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

func (r *doneByChecksRig) relaunched(c *stepClaimant) {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, c.token)
	c.attach(launch)
	t.Logf("the daemon launched %s again (%q resumed); its pane comes up in session %s", c.token, launch.ResumeSessionFile, c.session)
}

func (r *doneByChecksRig) merge() string {
	r.t.Helper()
	r.mergeOf(r.key, r.number, doneByChecksMergeCommit)
	return doneByChecksMergeCommit
}

func (r *doneByChecksRig) mergeOf(issue string, number int, commit string) time.Time {
	t := r.t
	t.Helper()
	merger := r.tokenOf(issue, claim.RoleMerger)
	r.awaitLaunch(merger)
	t.Logf("the merger launched: the fake runtime's launch of %s", merger)
	r.standIn.merge(number, commit)
	return r.mergeFact(number)
}

func (r *doneByChecksRig) mergeAndComplete(number int, commit string) (time.Time, int, string) {
	r.t.Helper()
	return r.mergeAndCompleteAfter(number, commit, func() {})
}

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

func (r *doneByChecksRig) mergeFact(number int) time.Time {
	t := r.t
	t.Helper()
	pull, _ := r.standIn.pullRequest(number)
	if r.readAfterDispatchMerge {
		issue := r.key
		r.heldOutbox.hold(issue, record.OutboxKindCloseRead)
		defer r.heldOutbox.releaseKind(issue, record.OutboxKindCloseRead)
	}
	event := r.publishPull(number, "closed")
	processedAt := r.awaitProcessed("github", event)
	if r.readAfterDispatchMerge {
		r.awaitDispatchMerge(number, pull.merge)
	}
	t.Logf("the merge fact applied: processed_events row (source github, event_id %s, processed_at %s) of GitHub's merge of #%d at %s, head %s, onto %s",
		event, processedAt.UTC().Format(time.RFC3339Nano), number, pull.merge, pull.head, pull.base)
	return processedAt
}

func (r *doneByChecksRig) awaitDispatchMerge(number int, commit string) {
	t := r.t
	t.Helper()
	conn, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to record the merge of #%d as %s", number, commit), func() bool {
		var recorded bool
		if err := conn.QueryRow(t.Context(), `select exists (
			select 1 from pull_request_heads where repo = $1 and number = $2 and state = 'merged' and merge_commit_sha = $3
		)`, liveRepo, number, commit).Scan(&recorded); err != nil {
			t.Fatalf("read Dispatch's merge of #%d: %v", number, err)
		}
		return recorded
	})
}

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

func (r *doneByChecksRig) publishPull(number int, action string) string {
	r.t.Helper()
	return r.publishPullAs(number, action, fmt.Sprintf("pr-%d-%s", number, action))
}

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

func (r *doneByChecksRig) record(verdict, commit string) string {
	r.t.Helper()
	return r.recordCheck(doneByChecksCheck, verdict, commit)
}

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

func (a doneByChecksAnswer) String() string {
	shown := fmt.Sprintf("pass_stands %s compared_with %s", a.raw.PassStands, a.raw.ComparedWith)
	if a.raw.ComparedNothing != "" {
		shown += " compared_nothing " + a.raw.ComparedNothing
	}
	return shown
}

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

func (r *doneByChecksRig) awaitAnswer(what string, hold func(doneByChecksAnswer) error) {
	r.t.Helper()
	r.awaitAnswerOf(doneByChecksCheck, what, hold)
}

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

type doneByChecksEvent struct {
	ID      int64           `json:"id"`
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func (e doneByChecksEvent) factID() string { return fmt.Sprintf("dispatch-%d", e.ID) }

func resultRecorded(result string) func(doneByChecksEvent) bool {
	return func(event doneByChecksEvent) bool {
		var payload struct {
			ResultID string `json:"result_id"`
		}
		return event.Type == "result.recorded" && json.Unmarshal(event.Payload, &payload) == nil && payload.ResultID == result
	}
}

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

func (r *doneByChecksRig) awaitResultFact(result string) time.Time {
	r.t.Helper()
	return r.awaitApplied("the DispatchResultChanged fact of result "+result, r.key, resultRecorded(result))
}

type doneByChecksRead struct {
	issue      string
	generation uint64
	readAt     time.Time
	recordedAt time.Time
	answer     record.CheckReadAnswer
}

func (read doneByChecksRead) check(id string) (dispatch.CheckBlock, bool) {
	for _, block := range read.answer.Results.Checks {
		if block.BlockID == id {
			return block, true
		}
	}
	return dispatch.CheckBlock{}, false
}

func (read doneByChecksRead) child(key string) (dispatch.IssueChild, bool) {
	for _, child := range read.answer.Children {
		if child.Key == key {
			return child, true
		}
	}
	return dispatch.IssueChild{}, false
}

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

func mainMergeCommit(block dispatch.CheckBlock) string {
	for _, basis := range block.ComparedWith {
		if basis.Kind == dispatch.CheckBasisBranch && basis.Branch == "main" && (basis.Repo == "" || basis.Repo == liveRepo) {
			return basis.MergeCommit
		}
	}
	return ""
}

func subjectAt(subjects []dispatch.PassStandsSubject, commit string) (dispatch.PassStandsSubject, bool) {
	for _, subject := range subjects {
		if subject.Basis.Commit == commit {
			return subject, true
		}
	}
	return dispatch.PassStandsSubject{}, false
}

func (r *doneByChecksRig) awaitCloseRead(issue, what string, after time.Time, hold func(doneByChecksRead) error) doneByChecksRead {
	r.t.Helper()
	return r.awaitCloseReadSince(issue, what, "read_at", "began", after, hold)
}

func (r *doneByChecksRig) awaitCloseReadApplied(issue, what string, after time.Time, hold func(doneByChecksRead) error) doneByChecksRead {
	r.t.Helper()
	return r.awaitCloseReadSince(issue, what, "recorded_at", "applied", after, hold)
}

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

func stateOf(issue api.Issue) string {
	wait, _ := json.Marshal(issue.CloseWait)
	slot := "none"
	if issue.Slot != nil {
		slot = "held"
	}
	return fmt.Sprintf("%s in %s, status %s, generation %d, slot %s, closeWait %s", issue.Key, issue.Phase, issue.Status, issue.Generation, slot, wait)
}

func (r *doneByChecksRig) issueRow(issue string) record.Issue {
	r.t.Helper()
	return recordOf(r.t, r.st.Pool(), r.records, issue)
}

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

func (r *doneByChecksRig) reportRefused(c *stepClaimant, opened time.Time, look int, verdict string) string {
	t := r.t
	t.Helper()
	status, body := r.complete(c, api.HandoffCompleteRequest{Summary: "production reads " + verdict, Verdict: verdict, CheckOpenedAt: &opened})
	if status != http.StatusConflict || !strings.Contains(body, `"CHECK_NOT_OPEN"`) {
		t.Fatalf("the report of %s on look %d of %s's production check = %d %s, want 409 CHECK_NOT_OPEN", verdict, look, r.key, status, body)
	}
	return fmt.Sprintf("%d %s", status, body)
}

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

func (r *doneByChecksRig) versionMarkdown(id string, number int) (string, error) {
	var version struct {
		Markdown string `json:"markdown"`
	}
	if err := r.personRead(fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", id, number), &version); err != nil {
		return "", err
	}
	return version.Markdown, nil
}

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

func closeWaitTime(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04:05 UTC")
}

func (r *doneByChecksRig) daemonNotices(issue string) ([]string, error) {
	var comments []struct {
		Author struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"author"`
		Body string `json:"body"`
	}
	if err := r.personRead("/api/v1/issues/"+issue+"/comments", &comments); err != nil {
		return nil, fmt.Errorf("read the comments of %s: %w", issue, err)
	}
	var bodies []string
	for _, comment := range comments {
		if comment.Author.Kind == "session" && strings.HasPrefix(comment.Author.ID, dispatch.DaemonSessionPrefix) {
			bodies = append(bodies, comment.Body)
		}
	}
	return bodies, nil
}

func (r *doneByChecksRig) dispatchStatus(issue string) (string, error) {
	var shown struct {
		Status string `json:"status"`
	}
	err := r.personRead("/api/v1/issues/"+issue, &shown)
	return shown.Status, err
}

func (r *doneByChecksRig) roleNotices(role claim.Token, kind string) []listenerPublish {
	r.t.Helper()
	var got []listenerPublish
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(role)) {
		var payload record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &payload); err != nil {
			r.t.Fatalf("decode the notice %q: %v", published.Payload, err)
		}
		if string(payload.Kind) == kind {
			published.Payload = payload.Reason
			got = append(got, published)
		}
	}
	return got
}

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

type doneByChecksGitHub struct {
	*rigGitHubCore
	options      doneByChecksGitHubOptions
	pulls        map[int]*doneByChecksPullRequest
	opened       []int
	seenRequests []string
	pullReviews  githubReviews
}

type doneByChecksGitHubOptions struct {
	base, pullTitle, repositoryID string
	repository                    string
	pullLabels                    []any
	pullAge                       time.Duration
	timeline                      bool
}

type doneByChecksPullRequest struct {
	rigGitHubPull
	removals []doneByChecksRemoval
	prose    *doneByChecksPullProse
}

type doneByChecksPullProse struct {
	title, body string
}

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

type doneByChecksRemoval struct {
	at   time.Time
	head string
}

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
	if options.timeline {
		routes.HandleFunc("GET "+repo+"/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("github stand-in: %s %s %s: Dispatch takes CI only from its own CI record, and asks GitHub for no check runs",
				standInCaller(r), r.Method, r.URL.RequestURI())
			g.write(w, http.StatusGone, map[string]string{"message": "the stand-in serves no check runs"})
		})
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
	g.url = githubtest.Server(t, githubtest.Spec{Handle: guardWorkflowMetadata(repo, handle, func(r *http.Request) {
		t.Errorf("the daemon read workflow metadata: %s", r.URL.RequestURI())
	})})
	return g
}

func guardWorkflowMetadata(repo string, next http.HandlerFunc, report func(*http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repo+"/actions/workflows/") &&
			r.Header.Get("Authorization") != "Bearer "+doneByChecksAppToken {
			report(r)
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

func TestTheWorkflowMetadataGuardRejectsTheMergedChildDaemonsCredentials(t *testing.T) {
	t.Parallel()
	const repo = "/repos/acme/widgets"
	const workflow = repo + "/actions/workflows/.github%2Fworkflows%2Fdeploy.yaml"
	mux := http.NewServeMux()
	newRigGitHubCore(t, doneByChecksBaseCommit).registerRoutes(mux, repo)
	minted := httptest.NewRecorder()
	mux.ServeHTTP(minted, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/app/installations/77/access_tokens", nil))
	var dispatch struct{ Token string }
	if err := json.Unmarshal(minted.Body.Bytes(), &dispatch); minted.Code != http.StatusCreated || err != nil || dispatch.Token == "" {
		t.Fatalf("mint the Dispatch fixture credential: HTTP %d, %v", minted.Code, err)
	}
	implement, err := (outboxTokens{}).Token(t.Context(), appauth.Implement, "acme")
	if err != nil {
		t.Fatal(err)
	}
	read, err := (outboxTokens{}).ReadToken(t.Context(), appauth.Implement, "acme")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, token string
		status, reports   int
	}{
		{"Dispatch workflow read", workflow, dispatch.Token, http.StatusOK, 0},
		{"merged-child daemon token", workflow, implement.Token, http.StatusNotFound, 1},
		{"merged-child daemon read token", workflow, read.Token, http.StatusNotFound, 1},
		{"workflow rig daemon token", workflow, workflowAppToken, http.StatusNotFound, 1},
		{"daemon installation read", repo + "/installation", implement.Token, http.StatusOK, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reports int
			handler := guardWorkflowMetadata(repo, mux.ServeHTTP, func(*http.Request) { reports++ })
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil)
			request.Header.Set("Authorization", "Bearer "+tc.token)
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, request)
			if reply.Code != tc.status || reports != tc.reports {
				t.Fatalf("GET %s returned HTTP %d with %d guard reports, want HTTP %d with %d reports",
					tc.path, reply.Code, reports, tc.status, tc.reports)
			}
			if tc.status == http.StatusOK && tc.path == workflow {
				var meta struct {
					ID    int    `json:"id"`
					Path  string `json:"path"`
					State string `json:"state"`
				}
				if err := json.Unmarshal(reply.Body.Bytes(), &meta); err != nil ||
					meta.ID <= 0 || meta.Path != ".github/workflows/deploy.yaml" || meta.State != "active" {
					t.Fatalf("Dispatch did not get the shared workflow response: %v, %s", err, reply.Body)
				}
			}
		})
	}
}

type doneByChecksStatus struct {
	http.ResponseWriter
	status int
}

func (a *doneByChecksStatus) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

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

func (g *doneByChecksGitHub) requestsSince(from int) ([]string, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seenRequests[from:]), len(g.seenRequests)
}

func (g *doneByChecksGitHub) repository(w http.ResponseWriter, _ *http.Request) {
	answer := map[string]any{"full_name": g.options.repository, "default_branch": "main", "private": false}
	if g.options.repositoryID != "" {
		answer["node_id"] = g.options.repositoryID
	}
	g.write(w, http.StatusOK, answer)
}

func (g *doneByChecksGitHub) open(number int, branch, head string) {
	g.openOn(number, branch, head, "main")
}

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

func (g *doneByChecksGitHub) commitOnMain(commit string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.parents[commit] = []string{g.refs["main"]}
	g.refs["main"] = commit
	return commit
}

func (g *doneByChecksGitHub) commitOnBranch(branch, commit string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.parents[commit] = []string{g.refs[branch]}
	g.refs[branch] = commit
	return commit
}

func (g *doneByChecksGitHub) pullRequest(number int) (doneByChecksPullRequest, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held {
		return doneByChecksPullRequest{}, false
	}
	return *pull, true
}

func (g *doneByChecksGitHub) head(branch string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refs[branch]
}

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

func (g *doneByChecksGitHub) thePullRequest(r *http.Request) (doneByChecksPullRequest, bool) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		return doneByChecksPullRequest{}, false
	}
	return g.pullRequest(number)
}

func (g *doneByChecksGitHub) pullAnswer(pull *doneByChecksPullRequest) map[string]any {
	answer := pull.answer(g.options.pullTitle, g.options.pullLabels)
	if pull.prose != nil {
		answer["title"], answer["body"] = pull.prose.title, pull.prose.body
	}
	answer["base"].(map[string]any)["sha"] = g.refs[pull.base]
	return answer
}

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

func (g *doneByChecksGitHub) reviews(w http.ResponseWriter, r *http.Request) {
	if _, held := g.thePullRequest(r); !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.pullReviews.serve(w, r)
}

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

func (g *doneByChecksGitHub) addRemoval(number int, head string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held {
		g.t.Fatalf("GitHub holds no pull request #%d for the merge queue removal", number)
	}
	pull.removals = append(pull.removals, doneByChecksRemoval{at: at, head: head})
}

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
	issue.CloseWait, _ = json.Marshal(record.StoredWait{Entered: now, EnteredGeneration: issue.Generation})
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
	tester := r.token(claim.RoleTester)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: tester, Project: r.project, Tree: r.key, Issue: r.key,
		Role: claim.RoleTester, Generation: 1, State: supervise.StateLaunching,
		BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t))}); err != nil {
		t.Fatalf("record the preceding tester of %s: %v", r.key, err)
	}
	writePrompt(t, r.cfg, tester)
	return failure
}
