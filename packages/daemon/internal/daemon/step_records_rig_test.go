package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type stepRecordsRig struct {
	liveProof
	walkIssue
	githubRepository string
	rt               *fake.Runtime
	built            *built
	dispatch         *scratchDispatch
	github           *stepRecordsGitHub
	issues           []walkIssue
	claims           map[claim.Token]*stepClaimant
	sessions         atomic.Uint64
	reviews          int
	waits            chan claim.Token
	held             atomic.Pointer[heldAnswer]
	waited           bool
	logTo            io.Writer
	logs             *syncBuffer
	readClock        *switchClock
	readHook         atomic.Pointer[func(agents []claim.Token, reads workflow.FactReads)]
	spawnHold        atomic.Pointer[func(ctx context.Context) error]
	heldOutbox       outboxHold
	apply            func(context.Context, string, string, intake.Fact) (intake.Result, error)
	resumeHold       atomic.Pointer[func(ctx context.Context) error]
	confirmations    taskConfirmations
	clock            supervise.Clock
	environ          []string
	tune             func(*overrides)
}

type taskConfirmations struct {
	mu      sync.Mutex
	applied map[confirmedDelivery]int
	failed  map[confirmedDelivery]error
}

type confirmedDelivery struct {
	token    claim.Token
	delivery string
}

func (c *taskConfirmations) add(token claim.Token, delivery string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.applied == nil {
		c.applied, c.failed = map[confirmedDelivery]int{}, map[confirmedDelivery]error{}
	}
	key := confirmedDelivery{token: token, delivery: delivery}
	c.applied[key]++
	c.failed[key] = err
}

func (c *taskConfirmations) read(token claim.Token, delivery string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := confirmedDelivery{token: token, delivery: delivery}
	return c.applied[key], c.failed[key]
}

type heldAnswer struct {
	token   claim.Token
	model   string
	reached chan struct{}
	release chan struct{}
}

type walkIssue struct {
	key         string
	title       string
	number      int
	retroBefore bool
}

func newStepRecordsRig(t *testing.T, issues int, beforeBoot ...func(*stepRecordsRig)) *stepRecordsRig {
	t.Helper()
	return newStepRecordsRigWith(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), issues, beforeBoot...)
}

func newStepRecordsRigWith(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, beforeBoot ...func(*stepRecordsRig)) *stepRecordsRig {
	t.Helper()
	return newStepRecordsRigOn(t, proof, dispatch, issues, nil, beforeBoot...)
}

func newStepRecordsRigOn(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, environ []string, beforeBoot ...func(*stepRecordsRig)) *stepRecordsRig {
	t.Helper()
	return newStepRecordsRigOnSeeded(t, proof, dispatch, issues, environ, func(r *stepRecordsRig, created createdIssue, spec string) bool {
		r.seed(created.Rank, created.LastSeq, spec)
		return true
	}, beforeBoot...)
}

func newStepRecordsRigSeeded(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, seed func(*stepRecordsRig, createdIssue, string) bool, beforeBoot ...func(*stepRecordsRig)) *stepRecordsRig {
	t.Helper()
	return newStepRecordsRigOnSeeded(t, proof, dispatch, issues, nil, seed, beforeBoot...)
}

func newStepRecordsRigOnSeeded(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, environ []string,
	seed func(*stepRecordsRig, createdIssue, string) bool, beforeBoot ...func(*stepRecordsRig)) *stepRecordsRig {
	t.Helper()
	proof.cfg.Project = "SR" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 4
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &stepRecordsRig{liveProof: proof, dispatch: dispatch, github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{},
		waits: make(chan claim.Token, 16), environ: environ}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Step records"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	launched := map[string]bool{}
	for place := range issues {
		created, spec := r.approvedIssue(walkTitles[place])
		r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
		r.issues = append(r.issues, walkIssue{key: created.Key, title: walkTitles[place], number: int(number) + 1 + place})
		r.on(created.Key)
		r.github.open("legion/"+r.key, r.number)
		launched[created.Key] = seed(r, created, spec)
	}
	for _, seed := range beforeBoot {
		seed(r)
	}
	r.boot()
	for _, issue := range r.issues {
		if !launched[issue.key] {
			continue
		}
		r.on(issue.key)
		r.worker(claim.RoleArchitect)
	}
	r.on(r.issues[0].key)
	return r
}

var walkTitles = []string{"One issue walks to done", "A second change rates its plan", "Third piece merges after its retro", "Fourth job refused unrated",
	"Fifth ticket runs reordered", "Sixth request lints without models"}

func (r *stepRecordsRig) on(key string) {
	r.t.Helper()
	for _, issue := range r.issues {
		if issue.key == key {
			r.walkIssue = issue
			return
		}
	}
	r.t.Fatalf("%s is no issue of the run %v", key, r.issues)
}

type createdIssue struct {
	Key     string `json:"key"`
	Rank    string `json:"rank"`
	LastSeq int64  `json:"last_seq"`
}

func (r *stepRecordsRig) approvedIssue(title string) (createdIssue, string) {
	r.t.Helper()
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title,
		"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &created)
	if created.PrimaryArtifactID == "" {
		r.t.Fatalf("Dispatch created %s with no primary document", created.Key)
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+created.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	return created.createdIssue, created.PrimaryArtifactID
}

func stepRecordsPullRequest(issue string, number int) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: liveRepo, Number: number,
		Branch: "legion/" + issue, HeadSHA: stepRecordsHead, MergeState: record.MergeStateClean, Failing: []string{}}
}

func (r *stepRecordsRig) seed(rank string, seq int64, spec string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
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
	r.seedArchitect()
}

func (r *stepRecordsRig) seedArchitect() {
	t := r.t
	t.Helper()
	ctx := context.Background()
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

func (r *stepRecordsRig) boot() {
	r.t.Helper()
	if r.logs == nil {
		r.logs, r.readClock = &syncBuffer{}, newSwitchClock(supervise.RealClock{})
	}
	r.rt, r.built = fake.NewRuntime(), &built{}
	r.rt.InPod = true
	r.rt.OnSpawn = func(ctx context.Context) error {
		if hold := r.spawnHold.Load(); hold != nil {
			return (*hold)(ctx)
		}
		return nil
	}
	r.rt.OnResume = func(ctx context.Context) error {
		if hold := r.resumeHold.Load(); hold != nil {
			return (*hold)(ctx)
		}
		return nil
	}
	o := fakeRuntime(r.rt, r.built)
	o.holdOutbox = r.heldOutbox.holds
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = apply
	}
	o.environ = r.environ
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	o.streamWaitBegan = func(token claim.Token) {
		select {
		case r.waits <- token:
		default:
		}
	}
	o.beforeDecision = func(token claim.Token, ev supervise.Event) {
		held := r.held.Load()
		if answered, ok := ev.(supervise.StreamAnswered); ok && held != nil && token == held.token && answered.Model == held.model {
			close(held.reached)
			<-held.release
		}
	}
	o.totalsRead = func(agents []claim.Token, reads workflow.FactReads) {
		if hook := r.readHook.Load(); hook != nil {
			(*hook)(agents, reads)
		}
	}
	o.taskConfirmedApplied = r.confirmations.add
	o.totalsClock = r.readClock
	if r.clock != nil {
		o.clock = r.clock
	}
	if r.tune != nil {
		r.tune(&o)
	}
	own := r.log()
	if r.logTo != nil {
		own = slog.New(slog.NewTextHandler(r.logTo, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	logger := slog.New(slog.NewMultiHandler(own.Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, o, logger)
}

func (r *stepRecordsRig) onRead(f func(agents []claim.Token, reads workflow.FactReads)) {
	if f == nil {
		r.readHook.Store(nil)
		return
	}
	r.readHook.Store(&f)
}

func (r *stepRecordsRig) holdSpawns() (release func()) {
	let := make(chan struct{})
	release = sync.OnceFunc(func() {
		r.spawnHold.Store(nil)
		close(let)
	})
	hold := func(ctx context.Context) error {
		select {
		case <-let:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.spawnHold.Store(&hold)
	r.t.Cleanup(release)
	return release
}

func (r *stepRecordsRig) holdResumes(refused int) (release func()) {
	let := make(chan struct{})
	release = sync.OnceFunc(func() {
		r.resumeHold.Store(nil)
		close(let)
	})
	var calls atomic.Int32
	hold := func(ctx context.Context) error {
		if int(calls.Add(1)) <= refused {
			return errors.New("the runtime refused the start of the relaunch")
		}
		select {
		case <-let:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.resumeHold.Store(&hold)
	r.t.Cleanup(release)
	return release
}

type switchClock struct {
	held atomic.Pointer[supervise.Clock]
}

func newSwitchClock(clock supervise.Clock) *switchClock {
	c := &switchClock{}
	c.use(clock)
	return c
}

func (c *switchClock) use(clock supervise.Clock) { c.held.Store(&clock) }

func (c *switchClock) now() supervise.Clock { return *c.held.Load() }

func (c *switchClock) Now() time.Time { return c.now().Now() }

func (c *switchClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.now().AfterFunc(d, f)
}

func (c *switchClock) At(at time.Time, f func()) supervise.Cancel { return c.now().At(at, f) }

func (c *switchClock) Sleep(ctx context.Context, d time.Duration) error { return c.now().Sleep(ctx, d) }

func (r *stepRecordsRig) restart() {
	r.t.Helper()
	r.restartWith(func() {})
}

func (r *stepRecordsRig) restartWith(between func()) {
	r.t.Helper()
	r.d.stop()
	between()
	r.reboot()
}

func (r *stepRecordsRig) reboot() {
	r.t.Helper()
	for _, c := range r.claims {
		if !c.exited.Load() && r.letGo(c.token) {
			c.closeConn()
			c.exited.Store(true)
		}
	}
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		if !c.exited.Load() {
			c.reconnect()
		}
	}
}

func (r *stepRecordsRig) letGo(token claim.Token) bool {
	r.t.Helper()
	calls := r.rt.Calls()
	for i := len(calls) - 1; i >= 0; i-- {
		switch call := calls[i]; {
		case (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token:
			return false
		case call.Method == "Stop" && call.Locator.Claim == token, call.Method == "Release" && call.Released.Claim == token:
			stored, found, err := r.st.ReadClaim(context.Background(), token)
			if err != nil {
				r.t.Fatalf("read the claim %s: %v", token, err)
			}
			return found && stored.Locator == nil
		}
	}
	return false
}

func (r *stepRecordsRig) plan() {
	r.t.Helper()
	r.work(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
}

func (r *stepRecordsRig) implement() {
	r.t.Helper()
	r.work(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
}

func testCompletion(head string) api.HandoffCompleteRequest {
	return api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: head}
}

func (r *stepRecordsRig) test() {
	r.t.Helper()
	next := phase.Reviewing
	if r.runsTogether() {
		next = phase.Testing
	}
	r.work(claim.RoleTester, "test", testCompletion(stepRecordsHead), next)
}

func (r *stepRecordsRig) runsTogether() bool {
	r.t.Helper()
	return r.runsTogetherOf(r.key)
}

func (r *stepRecordsRig) runsTogetherOf(issue string) bool {
	r.t.Helper()
	ctx := context.Background()
	var stored, retained, joined bool
	if err := r.st.Pool().QueryRow(ctx, `select to_regclass('plan_steps') is not null, to_regclass('retained_roles') is not null`).Scan(&stored, &retained); err != nil {
		r.t.Fatalf("read whether the store holds the steps of a plan: %v", err)
	}
	roles := "plan_steps"
	if retained {
		roles = "retained_roles"
	} else if !stored {
		return false
	}
	if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from `+roles+` s where s.issue = $1 and to_jsonb(s)->>'together' = 'true')`,
		issue).Scan(&joined); err != nil {
		r.t.Fatalf("read whether the steps of %s run together: %v", issue, err)
	}
	return joined
}

func (r *stepRecordsRig) retro() {
	r.t.Helper()
	rating := stepRecordsRating
	r.rate(&rating)
}

func (r *stepRecordsRig) rate(rating *record.PlanRating) {
	r.t.Helper()
	r.work(claim.RoleImplementer, "", r.retroCompletion(rating), phase.Merging)
}

func (r *stepRecordsRig) retroCompletion(rating *record.PlanRating) api.HandoffCompleteRequest {
	return retroCompletionIn(r.lastStepInto(), rating)
}

func retroCompletionIn(at phase.Phase, rating *record.PlanRating) api.HandoffCompleteRequest {
	req := api.HandoffCompleteRequest{Summary: "retro written"}
	if at == phase.Retro {
		req.Commit = stepRecordsHead
	}
	if rating != nil {
		score, reason := rating.Rating, rating.Reason
		req.PlanRating, req.PlanReason = &score, &reason
	}
	return req
}

func (r *stepRecordsRig) lastStepInto() phase.Phase {
	if r.retroBefore {
		return phase.Retro
	}
	return phase.Merging
}

func (r *stepRecordsRig) walkTodaysLine() {
	r.t.Helper()
	keepTodaysLine(r.t, r.st, r.key)
	r.onTodaysLine(true)
}

func keepTodaysLine(t *testing.T, st *store.Store, issue string) {
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the row of run_retros the start of "+issue+"'s run writes", func() bool {
		tag, err := st.Pool().Exec(context.Background(), `update run_retros set retro_beside_merge = false
			where issue = $1 and generation = (select generation from issues where key = $1)`, issue)
		if err != nil {
			t.Fatalf("mark the run of %s as one of the release before: %v", issue, err)
		}
		return tag.RowsAffected() == 1
	})
}

func (r *stepRecordsRig) onTodaysLine(before bool) {
	r.retroBefore = before
	for place := range r.issues {
		if r.issues[place].key == r.key {
			r.issues[place].retroBefore = before
		}
	}
}

func (r *stepRecordsRig) work(role claim.Role, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	r.t.Helper()
	c := r.worker(role)
	c.take()
	r.finish(c, word, req, next)
}

func (r *stepRecordsRig) finish(c *stepClaimant, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	r.t.Helper()
	r.finishOf(r.key, c, word, req, next)
}

func (r *stepRecordsRig) finishOf(issue string, c *stepClaimant, word string, req api.HandoffCompleteRequest, next phase.Phase) {
	t := r.t
	t.Helper()
	if word != "" {
		req.Report = handoffReport(issue, c.session, word)
	}
	c.mu.Lock()
	reported := c.reportAs
	c.mu.Unlock()
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the %s's completion of %s = %d %s, want 200", c.role, issue, status, body)
	}
	c.endTurn()
	if reported.Run == "" {
		r.waitPhaseOf(issue, next)
		return
	}
	r.waitTaskAfter(reported, next)
}

func (r *stepRecordsRig) complete(c *stepClaimant, req api.HandoffCompleteRequest) (int, string) {
	r.t.Helper()
	c.mu.Lock()
	identity := c.reportAs
	c.mu.Unlock()
	if identity.Run != "" {
		return r.reportTask(c, identity, req)
	}
	req.GrantID = c.grant()
	status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
	return status, string(body)
}

func (r *stepRecordsRig) review(state string, next phase.Phase) {
	r.t.Helper()
	c := r.worker(claim.RoleReviewer)
	c.take()
	if c.reportsTask() {
		r.finish(c, "review", reviewCompletion(state, stepRecordsHead), next)
		return
	}
	c.endTurn()
	if state == "APPROVED" {
		r.approve(c, r.number)
	} else {
		r.publishReview(r.number, state)
	}
	r.waitPhase(next)
}

func reviewCompletion(state, head string) api.HandoffCompleteRequest {
	verdict := "pass"
	if state != "APPROVED" {
		verdict = "fail"
	}
	return api.HandoffCompleteRequest{Summary: "reviewed: " + state, Verdict: verdict, Commit: head}
}

func (c *stepClaimant) reportsTask() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reportAs.Run != ""
}

func (r *stepRecordsRig) approve(reviewer *stepClaimant, number int) {
	r.t.Helper()
	r.approveAt(reviewer, number, stepRecordsHead)
}

func (r *stepRecordsRig) approveAt(reviewer *stepClaimant, number int, head string) {
	r.t.Helper()
	repository := r.githubRepository
	if repository == "" {
		repository = liveRepo
	}
	submitted := r.d.submitReview(api.ReviewSubmitRequest{GrantID: reviewer.grant(), Event: record.ReviewApprove, Body: "Approved.",
		PullRequest: &api.ReviewPullRequest{Repo: repository, Number: number}})
	if submitted.Head != head {
		r.t.Fatalf("the daemon posted the reviewer's approval of %s#%d at %s, want %s", repository, number, submitted.Head, head)
	}
}

func (r *stepRecordsRig) publishReview(number int, state string) {
	t := r.t
	t.Helper()
	r.reviews++
	repository := r.githubRepository
	if repository == "" {
		repository = liveRepo
	}
	payload, err := json.Marshal(map[string]string{
		"action": "submitted", "kind": "review", "repo": repository, "number": strconv.Itoa(number), "state": state,
		"commit_id": stepRecordsHead, "head_sha": stepRecordsHead, "author": stepRecordsPerson, "body": "round " + strconv.Itoa(r.reviews),
		"review_id": strconv.Itoa(number*10 + r.reviews), "submitted_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d.review", intake.GitHubRepositoryPrefix(ghrepo.MustParse(repository)), number)
	r.publish(subject, "github", fmt.Sprintf("review-%d-%d", number, r.reviews), string(payload))
}

func (r *stepRecordsRig) accept() {
	r.t.Helper()
	if r.acceptsAsTask(r.key, r.lastStepInto()) {
		return
	}
	if into, want := r.signOff(r.key), r.lastStepInto(); into != want {
		r.t.Fatalf("the architect's sign-off of %s moved it into %s, want %s", r.key, into, want)
	}
}

func (r *stepRecordsRig) signOff(issue string) phase.Phase {
	t := r.t
	t.Helper()
	c := r.worker(claim.RoleArchitect)
	c.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": c.grant(), "issue": issue}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect's sign-off of %s = %d %s, want 200", issue, status, body)
	}
	var into phase.Phase
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, issue+" to leave accepting at its sign-off", func() bool {
		into = r.d.state().Issues[issue].Phase
		return into != "" && into != phase.Accepting
	})
	return into
}

func (r *stepRecordsRig) merge() {
	r.t.Helper()
	r.awaitLaunch(r.token(claim.RoleMerger))
	number, head := r.number, stepRecordsHead
	if r.github.servedRepository() != nil {
		number, head = r.github.mergedServed(claim.IssueBranch(r.key))
	} else {
		r.github.merged(r.number)
	}
	r.publishMergeOf(number, r.key, head, "main")
	r.waitPhaseOf(r.key, phase.Verifying, phase.Done)
}

func (r *stepRecordsRig) waitPhase(want phase.Phase) {
	r.t.Helper()
	r.waitPhaseOf(r.key, want)
}

func (r *stepRecordsRig) waitPhaseOf(issue string, want ...phase.Phase) {
	r.t.Helper()
	var last string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		got, ok := r.d.state().Issues[issue]
		last = string(got.Phase)
		return ok && slices.Contains(want, got.Phase)
	}) {
		r.t.Fatalf("%s stands in %q, want %v", issue, last, want)
	}
}

func (r *stepRecordsRig) token(role claim.Role) claim.Token {
	r.t.Helper()
	return r.tokenOf(r.key, role)
}

func (r *stepRecordsRig) tokenOf(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if role != claim.RoleArchitect {
		for _, step := range r.cfg.Projects[r.cfg.Project].RunsByDefault() {
			if step.Role == string(role) {
				task := dispatch.WorkflowTask{ID: step.Role, Role: step.Role, Agent: step.Key}
				agent := taskAgentKey(dispatch.WorkflowSnapshot{}, dispatch.WorkflowAttempt{TaskKey: importedTaskKey(task), Definition: task})
				token, err = claim.AgentToken(r.project, issue, claim.Agent(agent))
				break
			}
		}
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *stepRecordsRig) awaitLaunch(token claim.Token) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the daemon's launch of "+string(token), func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
				return true
			}
		}
		return false
	})
}

func (r *stepRecordsRig) person(method, path string, body any, want int, into any) {
	t := r.t
	t.Helper()
	status, answer := r.dispatchRequest(method, path, body, "X-Dispatch-User", "step-records")
	if status != want {
		t.Fatalf("%s %s = %d %s, want %d", method, path, status, answer, want)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			t.Fatalf("decode %s %s: %v", method, path, err)
		}
	}
}

func (r *stepRecordsRig) agent(method, path string, body any) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(method, path, body, "Authorization", "Bearer "+r.dispatch.token)
}

func (r *stepRecordsRig) dispatchRequest(method, path string, body any, header, value string) (int, []byte) {
	t := r.t
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(method, r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(header, value)
	return r.send(request)
}

func (r *stepRecordsRig) personMoves(status, kind string) {
	r.t.Helper()
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"status": status}, http.StatusOK, &moved)
	r.relayIssueEvent(r.key, status, kind, moved)
}

func (r *stepRecordsRig) relayIssueEvent(key, status, kind string, moved createdIssue) {
	t := r.t
	t.Helper()
	var feed []json.RawMessage
	if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d", key, moved.LastSeq-1), &feed); err != nil {
		t.Fatalf("read the event of %s's move to %s: %v", key, status, err)
	}
	var event json.RawMessage
	var id int64
	for _, stored := range feed {
		var head struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(stored, &head); err != nil {
			t.Fatalf("decode an event of %s's feed: %v", key, err)
		}
		if head.Seq == moved.LastSeq && head.Type == kind {
			event, id = stored, head.ID
		}
	}
	if event == nil {
		t.Fatalf("the feed of %s after sequence %d holds %s, want the %s event of the move to %s at sequence %d",
			key, moved.LastSeq-1, feed, kind, status, moved.LastSeq)
	}
	r.publishEnvelope("notifications.dispatch.issue."+key+"."+kind, "dispatch", fmt.Sprintf("dispatch-%d", id), string(event))
}

func (r *stepRecordsRig) report(session, word string) string {
	return handoffReport(r.key, session, word)
}

func handoffReport(issue, session, word string) string {
	return fmt.Sprintf(`{"schemaVersion": 1, "phase": %q, "issue": %q, "summary": "written by %s"}`, word, issue, session)
}

func (r *stepRecordsRig) writeHandoffBodyOf(issue, session, word, body string) (string, int) {
	t := r.t
	t.Helper()
	status, answer := r.agent(http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/"+word, map[string]any{
		"actor": map[string]string{"kind": "session", "id": session}, "body": body,
	})
	if status != http.StatusCreated {
		t.Fatalf("write the %s handoff of %s as %s = %d %s, want 201", word, issue, session, status, answer)
	}
	var written struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(answer, &written); err != nil || written.ID == "" {
		t.Fatalf("decode the written handoff %s: %v", answer, err)
	}
	return written.ID, written.Version
}

func (r *stepRecordsRig) send(request *http.Request) (int, []byte) {
	r.t.Helper()
	response, err := (&http.Client{Timeout: testwait.Remaining(r.t)}).Do(request)
	if err != nil {
		r.t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatalf("read %s %s: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, answer
}

func (r *stepRecordsRig) readSteps() (stepRecordsRead, error) { return r.readStepsOf(r.key) }

func (r *stepRecordsRig) readStepsOf(issue string) (stepRecordsRead, error) {
	var read stepRecordsRead
	if err := r.personRead("/api/v1/issues/"+issue+"/steps", &read); err != nil {
		return stepRecordsRead{}, err
	}
	return read, nil
}

func (r *stepRecordsRig) personRead(path string, into any) error {
	answer, err := personGet(&http.Client{Timeout: testwait.Remaining(r.t)}, r.dispatch.base, "step-records", path)
	if err != nil {
		return err
	}
	return json.Unmarshal(answer, into)
}

func personGet(client *http.Client, base, user, path string) ([]byte, error) {
	request, err := http.NewRequest(http.MethodGet, base+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-Dispatch-User", user)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s = %d %s", path, response.StatusCode, bytes.TrimSpace(answer))
	}
	return answer, nil
}

func (r *stepRecordsRig) waitSteps(what string, hold func(stepRecordsRead) error) {
	r.t.Helper()
	r.waitStepsOf(r.key, what, hold)
}

func (r *stepRecordsRig) waitStepsOf(issue, what string, hold func(stepRecordsRead) error) {
	r.t.Helper()
	waitRead(r, what, "Dispatch", time.Second, func() (stepRecordsRead, error) { return r.readStepsOf(issue) }, hold)
}

func waitRead[T any](r *stepRecordsRig, what, where string, interval time.Duration, read func() (T, error), hold func(T) error) {
	r.t.Helper()
	var last error
	if !testwait.Holds(stepRecordsWait, interval, func() bool {
		got, err := read()
		if err != nil {
			last = err
			return false
		}
		last = hold(got)
		return last == nil
	}) {
		r.t.Fatalf("%s never reached %s: %v", what, where, last)
	}
}

func (r *stepRecordsRig) deleteNode(id string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, "delete from workflow_tuples where from_id = $1 or to_id = $1", id)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("delete the tuples of %s: %d rows, %v", id, tag.RowsAffected(), err)
	}
	if tag, err = conn.Exec(ctx, "delete from workflow_nodes where id = $1", id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the node %s: %d rows, %v", id, tag.RowsAffected(), err)
	}
}

func (r *stepRecordsRig) unfinishedRows(kind record.OutboxKind) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(),
		"select count(*) from outbox where issue = $1 and kind = $2", r.key, string(kind)).Scan(&count); err != nil {
		r.t.Fatalf("count the issue's %s rows in the outbox: %v", kind, err)
	}
	return count
}

const (
	usedReadMessage  = "workflow: a step used a read of its agent's calls"
	emptyReadMessage = "workflow: a read of an agent's calls gave no totals"
)

type usedRead struct {
	Step        string                `json:"step"`
	Issue       string                `json:"issue"`
	Task        string                `json:"task"`
	Kind        string                `json:"kind"`
	Place       int                   `json:"place"`
	StartedAt   string                `json:"startedAt"`
	Side        string                `json:"side"`
	Claim       string                `json:"claim"`
	Generation  uint64                `json:"generation"`
	Read        uint64                `json:"read"`
	Final       bool                  `json:"final"`
	SetModel    string                `json:"setModel"`
	Counts      []shimwire.ModelCount `json:"counts"`
	OutsideForm uint64                `json:"outsideForm"`
	Overflowed  bool                  `json:"overflowed"`
	ReadAt      time.Time             `json:"readAt"`
	EndedBy     string                `json:"endedBy"`
}

type emptyRead struct {
	Claim      string        `json:"claim"`
	Generation uint64        `json:"generation"`
	Reason     string        `json:"reason"`
	Waited     time.Duration `json:"waited"`
}

func (r *stepRecordsRig) usedReads() []usedRead {
	r.t.Helper()
	return logLines[usedRead](r, usedReadMessage)
}

func (r *stepRecordsRig) emptyReads() []emptyRead {
	r.t.Helper()
	return logLines[emptyRead](r, emptyReadMessage)
}

func logLines[T any](r *stepRecordsRig, msg string) []T {
	r.t.Helper()
	var lines []T
	for line := range strings.Lines(r.logs.String()) {
		var entry struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Msg != msg {
			continue
		}
		var decoded T
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			r.t.Fatalf("decode the log line %q: %v", line, err)
		}
		lines = append(lines, decoded)
	}
	return lines
}

type stepRecordsRead struct {
	Issue string `json:"issue"`
	Tasks []struct {
		Task  string           `json:"task"`
		Steps []stepRecordRead `json:"steps"`
	} `json:"tasks"`
}

type stepRecordRead struct {
	ID           string            `json:"id"`
	Task         string            `json:"task"`
	Step         int               `json:"step"`
	Kind         string            `json:"kind"`
	Role         string            `json:"role"`
	Type         string            `json:"type"`
	Agent        string            `json:"agent"`
	Session      string            `json:"session"`
	Model        string            `json:"model"`
	Generation   uint64            `json:"generation"`
	Attempt      int               `json:"attempt"`
	StartedAt    *time.Time        `json:"started_at"`
	EndedAt      *time.Time        `json:"ended_at"`
	Result       string            `json:"result"`
	ReturnedTo   *int              `json:"returned_to"`
	SetModel     string            `json:"set_model"`
	Answers      *[]stepAnswerRead `json:"answers"`
	Profile      string            `json:"profile"`
	Rating       *int              `json:"rating"`
	RatingReason *string           `json:"rating_reason"`
	StartCommit  *string           `json:"start_commit"`
	EndCommit    *string           `json:"end_commit"`
	Repo         *string           `json:"repo"`
	PullRequest  *int              `json:"pull_request"`
}

type stepAnswerRead struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

func (read stepRecordsRead) records() []stepRecordRead {
	var all []stepRecordRead
	for _, task := range read.Tasks {
		all = append(all, task.Steps...)
	}
	return all
}

func (read stepRecordsRead) find(kind string, step, attempt int) stepRecordRead {
	for _, record := range read.records() {
		if record.Kind == kind && record.Step == step && record.Attempt == attempt {
			return record
		}
	}
	return stepRecordRead{}
}

type stepWant struct {
	kind              string
	step, attempt     int
	role, typ, result string
	returnedTo        *int
	owner             *stepOwner
}

type stepOwner struct {
	agent, session, model string
}

func withOwners(t *testing.T, want []stepWant, owners ...*stepOwner) []stepWant {
	t.Helper()
	if len(owners) != len(want) {
		t.Fatalf("%d owners for %d records, want one for each, owners[i] want[i]'s", len(owners), len(want))
	}
	owned := slices.Clone(want)
	for i := range owned {
		owned[i].owner = owners[i]
	}
	return owned
}

func stepsHold(read stepRecordsRead, want []stepWant) error {
	return taskStepsHold(read, "default", want)
}

func taskStepsHold(read stepRecordsRead, task string, want []stepWant) error {
	for _, w := range want {
		got := read.find(w.kind, w.step, w.attempt)
		name := fmt.Sprintf("%s %d attempt %d", w.kind, w.step, w.attempt)
		switch {
		case got.ID == "":
			return fmt.Errorf("the read holds no record of %s", name)
		case got.Task != task || got.Role != w.role || got.Type != w.typ || got.Agent == "":
			return fmt.Errorf("%s is task %q, role %q, type %q, agent %q; want task %s, role %q, type %q and an agent", name, got.Task, got.Role, got.Type, got.Agent, task, w.role, w.typ)
		case got.StartedAt == nil || got.EndedAt == nil || got.Result != w.result:
			return fmt.Errorf("%s started %v, ended %v with result %q; want a start, an end and %q", name, got.StartedAt, got.EndedAt, got.Result, w.result)
		case (got.ReturnedTo == nil) != (w.returnedTo == nil) || got.ReturnedTo != nil && *got.ReturnedTo != *w.returnedTo:
			return fmt.Errorf("%s returned to %v, want %v", name, got.ReturnedTo, w.returnedTo)
		case w.owner != nil && (got.Agent != w.owner.agent || got.Session != w.owner.session || got.Model != w.owner.model):
			return fmt.Errorf("%s names agent %q, session %q and model %q; want %q, %q and %q", name, got.Agent, got.Session, got.Model, w.owner.agent, w.owner.session, w.owner.model)
		case w.kind == "step" && w.owner == nil && (got.Session == "" || got.Model != stepRecordsModel):
			return fmt.Errorf("%s names session %q and model %q, want its agent's session and %s", name, got.Session, got.Model, stepRecordsModel)
		}
	}
	if got := len(read.records()); got != len(want) {
		return fmt.Errorf("the read holds %d records, want %d", got, len(want))
	}
	return nil
}

type stepClaimant struct {
	r              *stepRecordsRig
	token          claim.Token
	issue          string
	tree           string
	role           claim.Role
	session        string
	secret         string
	bootToken      string
	prompts        chan shimwire.Prompt
	mu             sync.Mutex
	model          string
	sh             *shim
	open           []string
	inTurn         bool
	busyTurn       bool
	busied         int
	startMark      int
	alone          []string
	aloneTurns     aloneTurnQueue
	setModel       string
	counts         map[string]uint64
	outsideForm    uint64
	overflowed     bool
	read           uint64
	holdReads      atomic.Bool
	harnessExits   atomic.Bool
	finalSent      bool
	hold           atomic.Bool
	held           chan struct{}
	cut            atomic.Pointer[shim]
	walksSteps     atomic.Bool
	turnsAtArrival atomic.Bool
	begun          map[string]int
	exited         atomic.Bool
	reportAs       taskReportIdentity
}

func (r *stepRecordsRig) worker(role claim.Role) *stepClaimant {
	r.t.Helper()
	return r.workerOf(r.key, role)
}

func (r *stepRecordsRig) workerOf(issue string, role claim.Role) *stepClaimant {
	r.t.Helper()
	token := r.tokenOf(issue, role)
	if c, ok := r.claims[token]; ok {
		return c
	}
	return r.launched(token, issue, role, false)
}

func (r *stepRecordsRig) workerInATurn(role claim.Role) *stepClaimant {
	r.t.Helper()
	token := r.tokenOf(r.key, role)
	if _, ok := r.claims[token]; ok {
		r.t.Fatalf("%s is registered already, so its agent cannot be in a turn of its own as it says ready", token)
	}
	return r.launched(token, r.key, role, true)
}

func (r *stepRecordsRig) launched(token claim.Token, issue string, role claim.Role, busyTurn bool) *stepClaimant {
	t := r.t
	t.Helper()
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	model := launch.Model
	if model == "" {
		model = stepRecordsModel
	}
	c := &stepClaimant{r: r, token: token, issue: issue, tree: launch.Tree, role: role, session: r.newSession(string(role)), model: model,
		setModel: model, bootToken: launch.BootToken, sh: dialCountingShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8), busyTurn: busyTurn}
	c.secret = c.register(launch.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[token] = c
	return c
}

func (c *stepClaimant) reconnect() {
	c.r.built.mu.Lock()
	address := c.r.built.address
	c.r.built.mu.Unlock()
	sh, err := ackedHello(c.r.t, address, countingHello(c.bootToken))
	if err != nil {
		c.r.t.Fatal(c.refusedHello(err))
	}
	c.mu.Lock()
	c.sh = sh
	c.mu.Unlock()
	d := c.r.d
	sh.serve(func() { c.serve(sh, d) })
}

func (c *stepClaimant) attach(launch runtime.SpawnSpec) {
	t := c.r.t
	t.Helper()
	if launch.ResumeSessionFile != sessionFile(c.session) {
		c.session = c.r.newSession(string(c.role))
	}
	c.r.built.mu.Lock()
	address := c.r.built.address
	c.r.built.mu.Unlock()
	c.closeConn()
	sh := dialCountingShim(t, address, launch.BootToken)
	secret := c.register(launch.BootToken)
	c.mu.Lock()
	c.sh, c.bootToken, c.secret, c.open, c.inTurn = sh, launch.BootToken, secret, nil, false
	c.counts, c.outsideForm, c.overflowed, c.read = nil, 0, false, 0
	c.mu.Unlock()
	c.exited.Store(false)
	d := c.r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
}

func (c *stepClaimant) refusedHello(last error) string {
	c.r.t.Helper()
	held := c.r.d.claim(c.token)
	launch := "this boot made no launch of it under another boot token, so the daemon's log says why it refused the pane's (worker-stream: rejected hello)"
	for _, call := range slices.Backward(c.r.rt.Calls()) {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == c.token {
			if call.Spec.BootToken != c.bootToken {
				launch = fmt.Sprintf("this boot launched it again (%s at generation %d) under a boot token of its own, so the pane's is one the daemon no longer knows",
					call.Method, call.Spec.Generation)
			}
			break
		}
	}
	return fmt.Sprintf("the daemon at contract %d acknowledged no hello of %s's pane, whose claim records plugin contract %d: the daemon holds the claim %s at generation %d, and %s; the pane holds boot token %s, and the shim's last refusal was %v",
		api.DaemonAPIVersion(), c.token, held.PluginContract, held.State, held.Generation, launch, c.bootToken, last)
}

func (c *stepClaimant) serve(sh *shim, d *daemon) {
	reply := func(frame shimwire.Frame) {
		if err := sh.writer.WriteFrame(frame); err != nil && !d.stopped.Load() && c.cut.Load() != sh {
			c.r.t.Errorf("send %s for %s: %v", frame.FrameType(), c.token, err)
		}
	}
	reader := sh.lines
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			c.mu.Lock()
			streaming := len(c.open) > 0 || c.aloneTurns.streaming() || c.busyTurn
			c.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			if c.hold.CompareAndSwap(true, false) {
				c.holdSocket(sh)
				return
			}
		case shimwire.ModelTotals:
			if c.harnessExits.Load() {
				reply(shimwire.ModelTotalsResult{ID: f.ID, Error: shimwire.ModelTotalsExited})
				c.mu.Lock()
				send := !c.finalSent
				c.finalSent = true
				var final shimwire.ModelTotalsFinal
				if send {
					c.read++
					final.Totals = c.totalsLocked()
				}
				c.mu.Unlock()
				if send {
					reply(final)
				}
				continue
			}
			if !c.holdReads.Load() {
				reply(c.readTotals(f.ID))
			}
		case shimwire.Prompt:
			c.mu.Lock()
			busy := c.busyTurn
			if busy {
				c.busied++
			}
			c.mu.Unlock()
			if busy {
				reply(busyAnswer(f))
				continue
			}
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			if identity, ok := taskReportIdentityOf(f, c.issue); ok {
				c.mu.Lock()
				c.reportAs = identity
				c.mu.Unlock()
			}
			if c.workAlone(sh, d, reply, f) {
				continue
			}
			c.mu.Lock()
			c.open = append(c.open, f.ID)
			begin := c.turnsAtArrival.Load() && !c.inTurn && f.DeliveryID != ""
			if begin {
				if c.begun == nil {
					c.begun = map[string]int{}
				}
				c.begun[f.ID], _ = c.r.confirmations.read(c.token, f.DeliveryID)
				c.inTurn = true
			}
			c.mu.Unlock()
			if begin {
				go c.beginAtArrival(f)
			}
			select {
			case c.prompts <- f:
			case <-sh.stopping:
				return
			}
		}
	}
}

func (c *stepClaimant) workAlone(sh *shim, d *daemon, reply func(shimwire.Frame), prompt shimwire.Prompt) bool {
	if c.role != claim.RoleArchitect {
		return false
	}
	if _, step := taskStepOf(prompt); step && c.walksSteps.Load() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inTurn {
		return false
	}
	c.alone = append(c.alone, prompt.DeliveryID)
	c.aloneTurns.queue(sh, &c.mu, func(beforeEnd func()) {
		c.turnAlone(sh, d, reply, prompt, beforeEnd)
	})
	return true
}

func (c *stepClaimant) turnAlone(sh *shim, d *daemon, reply func(shimwire.Frame), prompt shimwire.Prompt, beforeEnd func()) {
	mark := c.r.logs.Len()
	reply(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return c.startLoggedSince(mark) || c.cutShort(sh, d) }) {
		c.r.t.Errorf("the daemon logged no start of %s's turn on delivery %s within %s of its agent_start", c.token, prompt.DeliveryID, stepRecordsWait)
	}
	c.reportActivity(d, sh, claim.BackgroundWork{})
	beforeEnd()
	reply(shimwire.AgentEnd{})
	reply(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
}

func (c *stepClaimant) startLoggedSince(mark int) bool {
	for line := range strings.Lines(c.r.logs.String()[mark:]) {
		var entry struct{ Msg, Claim string }
		if strings.Contains(line, turnStartedLine()) && json.Unmarshal([]byte(line), &entry) == nil &&
			entry.Msg == turnStartedLine() && entry.Claim == string(c.token) {
			return true
		}
	}
	return false
}

func (c *stepClaimant) reportActivity(d *daemon, sh *shim, background claim.BackgroundWork) {
	c.mu.Lock()
	secret := c.secret
	c.mu.Unlock()
	if err := d.reportActivity(c.token, c.session, secret, background); err != nil && !c.cutShort(sh, d) {
		c.r.t.Errorf("%v", err)
	}
}

func (c *stepClaimant) cutShort(sh *shim, d *daemon) bool {
	return sh.ending() || d.stopped.Load() || c.cut.Load() == sh
}

func (c *stepClaimant) workedAlone() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.alone)
}

func (c *stepClaimant) awaitAlone(n int) {
	c.r.t.Helper()
	var worked []string
	var unapplied string
	var open bool
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool {
		c.mu.Lock()
		worked, open = slices.Clone(c.alone), c.aloneTurns.open() != nil
		c.mu.Unlock()
		unapplied = ""
		for _, delivery := range worked {
			if applied, _ := c.r.confirmations.read(c.token, delivery); applied == 0 {
				unapplied = delivery
				return false
			}
		}
		return len(worked) >= n && !open
	}) {
		c.r.t.Fatalf("%s took %d tasks to work alone within %s, want %d, the daemon applied the fact of each but %q, and a turn of its own is still open: %t",
			c.token, len(worked), stepRecordsWait, n, unapplied, open)
	}
	for _, delivery := range worked {
		if _, err := c.r.confirmations.read(c.token, delivery); err != nil {
			c.r.t.Fatalf("the fact that %s took delivery %s failed: %v", c.token, delivery, err)
		}
	}
}

func (c *stepClaimant) send(frame shimwire.Frame) {
	_, starts := frame.(shimwire.AgentStart)
	_, ends := frame.(shimwire.AgentEnd)
	c.mu.Lock()
	for last := c.aloneTurns.open(); starts && last != nil; last = c.aloneTurns.open() {
		c.mu.Unlock()
		select {
		case <-last:
		case <-testwait.Context(c.r.t).Done():
			return
		}
		c.mu.Lock()
	}
	if starts {
		c.startMark = c.r.logs.Len()
		if c.inTurn {
			c.startMark = -1
		}
	}
	c.inTurn = c.inTurn || starts
	sh := c.sh
	c.mu.Unlock()
	if err := sh.writer.WriteFrame(frame); err != nil {
		c.r.t.Errorf("send %s for %s: %v", frame.FrameType(), c.token, err)
	}
	if ends {
		c.mu.Lock()
		c.inTurn = false
		c.mu.Unlock()
	}
}

func (c *stepClaimant) take() shimwire.Prompt {
	c.r.t.Helper()
	prompt := c.receive()
	c.answer()
	c.startTurn(prompt)
	return prompt
}

func (c *stepClaimant) takeQuietly() shimwire.Prompt {
	c.r.t.Helper()
	prompt := c.receive()
	c.startTurn(prompt)
	return prompt
}

func (c *stepClaimant) startTurn(prompt shimwire.Prompt) {
	c.r.t.Helper()
	before, _ := c.r.confirmations.read(c.token, prompt.DeliveryID)
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	c.awaitTurn(prompt, before)
}

func (c *stepClaimant) awaitTurn(prompt shimwire.Prompt, before int) {
	c.r.t.Helper()
	c.waitState(supervise.StateWorking)
	var applied int
	var err error
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool {
		applied, err = c.r.confirmations.read(c.token, prompt.DeliveryID)
		return applied > before || c.tookTaskLaunch(prompt.DeliveryID)
	}) {
		c.r.t.Fatalf("the daemon applied no fact and stored no task launch confirmation that %s took delivery %s within %s of the turn's start",
			c.token, prompt.DeliveryID, stepRecordsWait)
	}
	if err != nil {
		c.r.t.Fatalf("the fact that %s took delivery %s failed: %v", c.token, prompt.DeliveryID, err)
	}
}

func (c *stepClaimant) tookTaskLaunch(delivery string) bool {
	stored, found, err := c.r.st.ReadClaim(context.Background(), c.token)
	if err != nil || !found {
		return false
	}
	p := stored.Pending
	return p != nil && p.ID == delivery && p.TaskLaunch != nil && !p.ConfirmedAt.IsZero()
}

func (c *stepClaimant) beginAtArrival(prompt shimwire.Prompt) {
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
}

func (c *stepClaimant) begunAt(prompt shimwire.Prompt) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	before, begun := c.begun[prompt.ID]
	return before, begun
}

func (c *stepClaimant) receive() shimwire.Prompt {
	c.r.t.Helper()
	select {
	case prompt := <-c.prompts:
		return prompt
	case <-time.After(stepRecordsWait):
		c.r.t.Fatalf("%s was prompted with no task within %s", c.token, stepRecordsWait)
		return shimwire.Prompt{}
	}
}

func (c *stepClaimant) receiveWithin(bound time.Duration, relaunched func(*stepClaimant)) (shimwire.Prompt, bool) {
	t := c.r.t
	t.Helper()
	var prompt shimwire.Prompt
	told := testwait.Holds(bound, 50*time.Millisecond, func() bool {
		select {
		case prompt = <-c.prompts:
			return true
		default:
		}
		if lastLaunch(t, c.r.rt, c.token).BootToken != c.bootToken {
			relaunched(c)
		}
		return false
	})
	return prompt, told
}

func (c *stepClaimant) endTurnUnseen() {
	c.mu.Lock()
	c.open, c.inTurn = nil, false
	c.mu.Unlock()
}

func (c *stepClaimant) ownTurn() {
	c.r.t.Helper()
	c.send(shimwire.AgentStart{})
	c.ownTurnStarted()
	c.waitState(supervise.StateWorking)
	c.answer()
	c.mu.Lock()
	sh := c.sh
	c.mu.Unlock()
	c.reportActivity(c.r.d, sh, claim.BackgroundWork{})
	c.send(shimwire.AgentEnd{})
	c.waitState(supervise.StateIdle)
}

func (c *stepClaimant) ownTurnStarted() {
	c.r.t.Helper()
	c.mu.Lock()
	mark := c.startMark
	c.mu.Unlock()
	if mark < 0 {
		return
	}
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return c.startLoggedSince(mark) }) {
		c.r.t.Fatalf("the daemon logged no start of %s's own turn within %s of its agent_start", c.token, stepRecordsWait)
	}
}

func (c *stepClaimant) waitState(state supervise.ClaimState) {
	c.r.t.Helper()
	var served api.OperatorClaim
	var stored supervise.ClaimState
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool {
		served, stored = c.r.d.claim(c.token), storedClaimState(c.r.t, c.r.st.Pool(), c.token)
		return claimHeldIn(served, state, func() supervise.ClaimState { return stored })
	}) {
		c.r.t.Fatalf("%s is served %s (inTurn %t), and %s in the store, want %s in both", c.token, served.State, served.InTurn, stored, state)
	}
}

func (c *stepClaimant) answer() {
	t := c.r.t
	t.Helper()
	provider, model, named := strings.Cut(c.model, "/")
	if !named {
		provider, model = "", c.model
	}
	frame, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "provider": provider, "model": model}})
	if err != nil {
		t.Fatal(err)
	}
	c.count(provider, model)
	c.send(shimwire.Raw{Type: "message_end", JSON: frame})
}

func (c *stepClaimant) endTurn() {
	c.mu.Lock()
	open, sh := len(c.open) > 0, c.sh
	c.mu.Unlock()
	if !open {
		return
	}
	c.reportActivity(c.r.d, sh, claim.BackgroundWork{})
	c.mu.Lock()
	ended := c.open
	c.open = nil
	c.mu.Unlock()
	c.send(shimwire.AgentEnd{})
	for _, id := range ended {
		c.send(shimwire.PromptResult{ID: id, AgentInvoked: true, Status: "completed"})
	}
}

func (c *stepClaimant) endBusyTurn() {
	c.mu.Lock()
	busy, sh := c.busyTurn, c.sh
	c.mu.Unlock()
	if !busy {
		c.r.t.Fatalf("%s's agent is in no turn of its own to end", c.token)
	}
	c.reportActivity(c.r.d, sh, claim.BackgroundWork{})
	c.mu.Lock()
	c.busyTurn = false
	c.mu.Unlock()
	c.send(shimwire.AgentEnd{})
}

func (c *stepClaimant) busyRefusals() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busied
}

func (c *stepClaimant) grant() string {
	t := c.r.t
	t.Helper()
	status, body := c.r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: c.session, Secret: c.secret, Tree: c.tree, Issue: c.issue}, false)
	if status != http.StatusOK {
		t.Fatalf("the grant of %s = %d %s, want 200", c.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the grant of %s: %v", c.token, err)
	}
	return granted.GrantID
}

func (c *stepClaimant) register(bootToken string) string {
	t := c.r.t
	t.Helper()
	status, body := c.r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: c.session, OmpSessionFile: sessionFile(c.session),
		AgentID: c.session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", c.token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", c.token, err)
	}
	return registered.Secret
}

func sessionFile(session string) string { return "/sessions/" + session + ".jsonl" }

func (r *stepRecordsRig) newSession(name string) string {
	return fmt.Sprintf("ses_%s_%d_%s", name, r.sessions.Add(1), randomSuffix(r.t)[:6])
}

func (c *stepClaimant) ready(generation uint64) {
	t := c.r.t
	t.Helper()
	if status, body := c.r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", c.token, status, body)
	}
}

func (c *stepClaimant) count(provider, model string) {
	if model == "" || model == shimwire.SyntheticModel {
		return
	}
	name := shimwire.ModelName(provider, model)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !steprecord.AgentTextHolds(name) {
		c.outsideForm++
		return
	}
	if _, counted := c.counts[name]; !counted && len(c.counts) >= shimwire.MaxTotalsModels {
		c.overflowed = true
		return
	}
	if c.counts == nil {
		c.counts = map[string]uint64{}
	}
	c.counts[name]++
}

func (c *stepClaimant) readTotals(id string) shimwire.ModelTotalsResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.read++
	totals := c.totalsLocked()
	return shimwire.ModelTotalsResult{ID: id, OK: true, Totals: &totals}
}

func (c *stepClaimant) totalsLocked() shimwire.Totals {
	counts := make([]shimwire.ModelCount, 0, len(c.counts))
	for model, calls := range c.counts {
		counts = append(counts, shimwire.ModelCount{Model: model, Calls: calls})
	}
	slices.SortFunc(counts, func(a, b shimwire.ModelCount) int { return strings.Compare(a.Model, b.Model) })
	return shimwire.Totals{Read: c.read, SetModel: c.setModel, Counts: counts, OutsideForm: c.outsideForm, Overflowed: c.overflowed}
}

func (c *stepClaimant) exit(final bool) {
	t := c.r.t
	t.Helper()
	before := c.r.d.claim(c.token).Generation
	if final {
		c.mu.Lock()
		c.read++
		totals := c.totalsLocked()
		c.mu.Unlock()
		c.send(shimwire.ModelTotalsFinal{Totals: totals})
	}
	rt := c.r.rt
	rt.ScriptProbeOf(c.token, fake.ProbeResult{Kind: runtime.Gone})
	c.closeConn()
	c.exited.Store(true)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("the launch of %s past generation %d", c.token, before), func() bool {
		return slices.ContainsFunc(rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == c.token && call.Spec.Generation > before
		})
	})
}

func (c *stepClaimant) relaunched() {
	c.r.t.Helper()
	c.attach(lastLaunch(c.r.t, c.r.rt, c.token))
}

func (c *stepClaimant) disconnect() {
	t := c.r.t
	t.Helper()
	c.closeConn()
	testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the daemon's drop of the connection of "+string(c.token), func() bool {
		return !c.r.built.connected(c.token)
	})
}

func (c *stepClaimant) closeConn() {
	c.mu.Lock()
	sh := c.sh
	c.mu.Unlock()
	c.cut.Store(sh)
	_ = sh.conn.Close()
}

func (c *stepClaimant) holdTheSocket() {
	c.mu.Lock()
	c.held = make(chan struct{})
	c.mu.Unlock()
	c.hold.Store(true)
}

func (c *stepClaimant) holdSocket(sh *shim) {
	c.mu.Lock()
	held := c.held
	c.mu.Unlock()
	if _, err := io.ReadFull(sh.lines, make([]byte, 4096)); err != nil {
		return
	}
	close(held)
	<-sh.stopping
}

func dialCountingShim(t *testing.T, address, bootToken string) *shim {
	t.Helper()
	return dialHelloUntilAcked(t, address, countingHello(bootToken))
}

func countingHello(bootToken string) shimwire.Hello2 {
	return shimwire.Hello2{BootToken: bootToken, ModelTotals: true}
}

type stepRecordsGitHub struct {
	t             *testing.T
	url           string
	reviews       githubReviews
	mu            sync.Mutex
	pulls         []stepRecordsPull
	repository    *githubtest.GitRepo
	servedMerges  map[int]string
	protectedMain string
}

type stepRecordsPull struct {
	number   int
	branch   string
	merged   bool
	closed   bool
	repo     string
	base     string
	updated  time.Time
	head     string
	mergeSHA string
}

var stepRecordsPullUpdated = time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)

func newStepRecordsGitHub(t *testing.T) *stepRecordsGitHub {
	t.Helper()
	g := &stepRecordsGitHub{t: t}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if g.reviews.serve(w, r) {
			return
		}
		if repository := g.servedRepository(); repository != nil && (g.servedPullRead(w, r, repository) || repository.Handler(w, r)) {
			return
		}
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/"+liveRepo)
		answer, known := "", false
		if number, err := strconv.Atoi(strings.TrimPrefix(rest, "/pulls/")); err == nil && strings.HasPrefix(rest, "/pulls/") {
			answer, known = g.pullRequest(number)
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"+linkedDeploy+"/pulls/"):
			n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/repos/"+linkedDeploy+"/pulls/"))
			linked, known := g.pullRequest(n)
			if err != nil || !known || !g.inRepository(n, linkedDeploy) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			_, _ = io.WriteString(w, linked)
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.Count(r.URL.Path, "/") == 3:
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && isRepository && rest == "/git/ref/heads/main":
			g.mu.Lock()
			head := cmp.Or(g.protectedMain, "base-main")
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": head}})
		case r.Method == http.MethodGet && isRepository && strings.HasPrefix(rest, "/git/ref/heads/"):
			branch := strings.TrimPrefix(rest, "/git/ref/heads/")
			g.mu.Lock()
			var head string
			if i := slices.IndexFunc(g.pulls, func(pull stepRecordsPull) bool { return pull.branch == branch }); i >= 0 {
				head = cmp.Or(g.pulls[i].head, stepRecordsHead)
			}
			g.mu.Unlock()
			if head == "" {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": head, "type": "commit"}})
		case r.Method == http.MethodPost && isRepository && rest == "/git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && isRepository && rest == "/pulls":
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(g.pullRequests(r.URL.Query().Get("state") == "open"), ","))
		case r.Method == http.MethodGet && isRepository && known:
			_, _ = io.WriteString(w, answer)
		case r.Method == http.MethodGet && isRepository && rest == "/compare/"+stepRecordsHead+"..."+stepCommitsTested:
			_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
		case r.Method == http.MethodGet && isRepository && rest == "/collaborators/"+stepRecordsPerson+"/permission":
			_, _ = io.WriteString(w, `{"permission":"write","user":{"login":"`+stepRecordsPerson+`"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
	return g
}

func (g *stepRecordsGitHub) serveRepository(repository *githubtest.GitRepo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repository = repository
}

func (g *stepRecordsGitHub) servedRepository() *githubtest.GitRepo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.repository
}

func (g *stepRecordsGitHub) servedPullRead(w http.ResponseWriter, r *http.Request, repository *githubtest.GitRepo) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/"+liveRepo+"/pulls")
	if !ok || r.Method != http.MethodGet || rest != "" && !strings.HasPrefix(rest, "/") {
		return false
	}
	if _, err := strconv.Atoi(strings.TrimPrefix(rest, "/")); rest != "" && err != nil {
		return false
	}
	recorded := httptest.NewRecorder()
	repository.Handler(recorded, r)
	if recorded.Code != http.StatusOK {
		w.WriteHeader(recorded.Code)
		_, _ = w.Write(recorded.Body.Bytes())
		return true
	}
	var answer any
	if err := json.Unmarshal(recorded.Body.Bytes(), &answer); err != nil {
		g.t.Errorf("decode the served repository's pull requests %s: %v", recorded.Body, err)
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	pulls, listed := answer.([]any)
	if !listed {
		pulls = []any{answer}
	}
	g.mu.Lock()
	merges := maps.Clone(g.servedMerges)
	g.mu.Unlock()
	mergeOf := func(each any) (string, bool) {
		pull, _ := each.(map[string]any)
		number, _ := pull["number"].(float64)
		sha, merged := merges[int(number)]
		return sha, merged
	}
	if listed && cmp.Or(r.URL.Query().Get("state"), "open") == "open" {
		pulls = slices.DeleteFunc(pulls, func(each any) bool {
			_, merged := mergeOf(each)
			return merged
		})
		answer = pulls
	}
	for _, each := range pulls {
		pull, ok := each.(map[string]any)
		if !ok {
			continue
		}
		if sha, merged := mergeOf(pull); merged {
			pull["state"], pull["merge_commit_sha"] = "closed", sha
			if _, read := pull["merged"]; read {
				pull["merged"] = true
			}
		}
		pull["mergeable"], pull["mergeable_state"] = true, "unknown"
		if pull["state"] == "open" {
			pull["mergeable_state"] = "clean"
		}
		if _, ok := pull["updated_at"]; !ok {
			pull["updated_at"] = stepRecordsPullUpdated.Format(time.RFC3339)
		}
	}
	body, err := json.Marshal(answer)
	if err != nil {
		g.t.Errorf("encode the served repository's pull requests: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	_, _ = w.Write(body)
	return true
}

func (g *stepRecordsGitHub) mergedServed(branch string) (int, string) {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	pulls := g.repository.PullRequests()
	at := slices.IndexFunc(pulls, func(pull githubtest.PullRequest) bool {
		_, merged := g.servedMerges[pull.Number]
		return pull.Head == branch && pull.State == "open" && !merged
	})
	if at < 0 {
		g.t.Fatalf("GitHub merged the pull request of %s, but the served repository holds no open pull request from it", branch)
	}
	head := g.repository.Head(g.t, branch)
	if g.servedMerges == nil {
		g.servedMerges = map[int]string{}
	}
	g.servedMerges[pulls[at].Number] = "merge-" + head
	return pulls[at].Number, head
}

func (g *stepRecordsGitHub) open(branch string, number int) {
	g.openAt(branch, number, stepRecordsPullUpdated)
}

func (g *stepRecordsGitHub) openAt(branch string, number int, updated time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = append(g.pulls, stepRecordsPull{number: number, branch: branch, updated: updated})
}

func (g *stepRecordsGitHub) openIn(repo, branch string, number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = append(g.pulls, stepRecordsPull{number: number, branch: branch, repo: repo, updated: stepRecordsPullUpdated})
}

func (g *stepRecordsGitHub) openOnto(branch string, number int, base string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = append(g.pulls, stepRecordsPull{number: number, branch: branch, base: base, updated: stepRecordsPullUpdated})
}

func (g *stepRecordsGitHub) mergedBefore(branch string, number int, base, head, mergeSHA string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = append(g.pulls, stepRecordsPull{number: number, branch: branch, merged: true, base: base, updated: stepRecordsPullUpdated,
		head: head, mergeSHA: mergeSHA})
}

func (g *stepRecordsGitHub) closedUnmerged(number int) {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.find(number)
	if pull == nil {
		g.t.Fatalf("GitHub closed pull request #%d, which the walk never opened", number)
	}
	pull.closed = true
}

func (g *stepRecordsGitHub) inRepository(number int, repo string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.find(number)
	return pull != nil && (pull.repo == repo || pull.repo == "" && repo == liveRepo)
}

func (g *stepRecordsGitHub) opened(number int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.find(number) != nil
}

func (g *stepRecordsGitHub) merged(number int) {
	g.mergedOnMain(number, "")
}

func (g *stepRecordsGitHub) mergedOnMain(number int, commit string) {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.find(number)
	if pull == nil {
		opened := make([]int, len(g.pulls))
		for place, open := range g.pulls {
			opened[place] = open.number
		}
		g.t.Fatalf("GitHub merged pull request #%d, which the walk never opened; it opened %v", number, opened)
	}
	pull.merged = true
	if commit != "" {
		pull.mergeSHA = commit
		if pull.repo == "" {
			g.protectedMain = commit
		}
	}
}

func (g *stepRecordsGitHub) find(number int) *stepRecordsPull {
	for place := range g.pulls {
		if g.pulls[place].number == number {
			return &g.pulls[place]
		}
	}
	return nil
}

func (g *stepRecordsGitHub) pullRequests(openOnly bool) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	answers := []string{}
	for _, pull := range g.pulls {
		if pull.repo == "" && !pull.closed && (!openOnly || !pull.merged) {
			answers = append(answers, pull.answer())
		}
	}
	return answers
}

func (g *stepRecordsGitHub) pullRequest(number int) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.find(number)
	if pull == nil {
		return "", false
	}
	return pull.answer(), true
}

func (p stepRecordsPull) answer() string {
	state, merged, mergeable := "open", false, "clean"
	switch {
	case p.merged:
		state, merged, mergeable = "closed", true, "unknown"
	case p.closed:
		state, mergeable = "closed", "unknown"
	}
	repo, base := liveRepo, "main"
	if p.repo != "" {
		repo = p.repo
	}
	if p.base != "" {
		base = p.base
	}
	head := cmp.Or(p.head, stepRecordsHead)
	mergeSHA := cmp.Or(p.mergeSHA, "merge-"+head)
	return fmt.Sprintf(`{"number":%d,"state":%q,"merged":%t,"merge_commit_sha":%q,"mergeable":true,"mergeable_state":%q,"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"updated_at":%q}`,
		p.number, state, merged, mergeSHA, mergeable, p.branch, head, repo, base, stepRecordsBase, repo, p.updated.UTC().Format(time.RFC3339))
}

type taskReportIdentity struct {
	Issue   string `json:"issue,omitempty"`
	Run     string `json:"run"`
	Launch  uint64 `json:"launch"`
	Binding string `json:"binding_id"`
}

func taskReportIdentityOf(prompt shimwire.Prompt, issue string) (taskReportIdentity, bool) {
	_, object, found := strings.Cut(prompt.Message, "Task report identity: ")
	var identity taskReportIdentity
	if !found || json.NewDecoder(strings.NewReader(object)).Decode(&identity) != nil || identity.Run == "" || identity.Launch == 0 || identity.Binding == "" {
		return taskReportIdentity{}, false
	}
	switch {
	case identity.Issue != "":
	case prompt.TaskLaunch != nil && prompt.TaskLaunch.Issue != "":
		identity.Issue = prompt.TaskLaunch.Issue
	default:
		identity.Issue = issue
	}
	return identity, true
}

func (r *stepRecordsRig) reportTask(c *stepClaimant, identity taskReportIdentity, req api.HandoffCompleteRequest) (int, string) {
	t := r.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(c.session, r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: testwait.Remaining(t), Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	submission := report.Submission{Launch: identity.Launch, BindingID: identity.Binding, Facts: report.Facts{
		Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, Body: req.Report, ReturnTo: req.ReturnTo,
		FailedTasks: req.FailedTasks, Rating: req.PlanRating, RatingReason: req.PlanReason,
	}}
	path := "/api/v2/issues/" + identity.Issue + "/runs/" + identity.Run + "/report"
	encoded, err := json.Marshal(submission)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPut, r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "DPoP "+token)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("the %s's report of run %s of %s: %v", c.role, identity.Run, identity.Issue, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to the %s's report of run %s of %s: %v", c.role, identity.Run, identity.Issue, err)
	}
	status := response.StatusCode
	t.Logf("the %s's report of run %s launch %d of %s = %d %s", c.role, identity.Run, identity.Launch, identity.Issue, status, body)
	if status == http.StatusOK {
		var written struct {
			Recipients struct {
				Events []int64 `json:"event_ids"`
			} `json:"write_recipients"`
		}
		if err := json.Unmarshal(body, &written); err != nil {
			t.Fatalf("decode the receipt of the %s's report of run %s: %v", c.role, identity.Run, err)
		}
		r.relayEvents(identity.Issue, written.Recipients.Events)
	}
	return status, string(body)
}

func (r *stepRecordsRig) relayEvents(key string, ids []int64) {
	t := r.t
	t.Helper()
	var feed []json.RawMessage
	if err := r.personRead("/api/v1/issues/"+key+"/events?after=0", &feed); err != nil {
		t.Fatalf("read the events of %s: %v", key, err)
	}
	relayed := 0
	for _, stored := range feed {
		var head struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(stored, &head); err != nil {
			t.Fatalf("decode an event of %s's feed: %v", key, err)
		}
		if slices.Contains(ids, head.ID) {
			r.publishEnvelope("notifications.dispatch.issue."+key+"."+head.Type, "dispatch", fmt.Sprintf("dispatch-%d", head.ID), string(stored))
			relayed++
		}
	}
	if relayed != len(ids) {
		t.Fatalf("the feed of %s holds %d of the events %v the report wrote", key, relayed, ids)
	}
}

func (r *stepRecordsRig) workflowOf(issue string) (dispatch.WorkflowSnapshot, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	token := sharedScratchBroker().mint(dispatch.DaemonSession(r.cfg.Project), r.cfg.Project, true, keyThumbprint(r.t, key))
	proved := cipherclient.NewDPoPTransport(key, http.DefaultTransport)
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), roundTripFunc(func(request *http.Request) (*http.Response, error) {
		request = request.Clone(request.Context())
		request.Header.Set("Authorization", "DPoP "+token)
		return proved.RoundTrip(request)
	}))
	return client.WorkflowSnapshot(context.Background(), issue)
}

func phaseTaskRole(at phase.Phase) string {
	switch at {
	case phase.Planning:
		return string(claim.RolePlanner)
	case phase.Implementing:
		return string(claim.RoleImplementer)
	case phase.Testing:
		return string(claim.RoleTester)
	case phase.Reviewing:
		return string(claim.RoleReviewer)
	case phase.Accepting:
		return "acceptance"
	case phase.Merging:
		return string(claim.RoleMerger)
	case phase.Retro:
		return "retro"
	}
	return ""
}

func describeWorkflow(snapshot dispatch.WorkflowSnapshot) string {
	var text strings.Builder
	fmt.Fprintf(&text, "revision %d", snapshot.Revision)
	for _, attempt := range snapshot.Attempts {
		decision := attempt.Decision
		if attempt.Report != nil {
			decision += "/" + string(attempt.Report.Status)
		}
		fmt.Fprintf(&text, "; %s/%s %s role=%s current=%t launches=%d decision=%s", attempt.Task, attempt.TaskKey, attempt.ID, attempt.Definition.Role, attempt.Current, len(attempt.Launches), decision)
	}
	for _, set := range snapshot.Checks {
		fmt.Fprintf(&text, "; checks %s@%s serial=%d current=%t", set.Repository, set.Head, set.Serial, set.Current)
		for _, check := range set.Checks {
			fmt.Fprintf(&text, " [%s %s %s ci=%q cursor=%d]", check.ID, check.State, check.Reason, check.CI, check.Cursor)
		}
	}
	return text.String()
}

func (r *stepRecordsRig) waitTaskAfter(reported taskReportIdentity, next phase.Phase) {
	t := r.t
	t.Helper()
	role := phaseTaskRole(next)
	var last string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		snapshot, err := r.workflowOf(reported.Issue)
		if err != nil {
			last = err.Error()
			return false
		}
		last = describeWorkflow(snapshot)
		for _, attempt := range snapshot.Attempts {
			if attempt.ID != reported.Run && attempt.Current && attempt.Definition.Role == role && len(attempt.Launches) > 0 && attempt.Report == nil {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("after run %s of %s reported, no current launched %q task for %s within %s; the daemon holds the issue in %q; the workflow reads: %s",
			reported.Run, reported.Issue, role, next, stepRecordsWait, r.d.state().Issues[reported.Issue].Phase, last)
	}
	t.Logf("after run %s of %s: %s", reported.Run, reported.Issue, last)
}

func (r *stepRecordsRig) runningTask(issue string) string {
	t := r.t
	t.Helper()
	var task, last string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		snapshot, err := r.workflowOf(issue)
		if err != nil {
			last = err.Error()
			return false
		}
		last = describeWorkflow(snapshot)
		for _, attempt := range snapshot.Attempts {
			if attempt.Current && len(attempt.Launches) > 0 && attempt.Report == nil {
				task = attempt.Task
				return true
			}
		}
		return false
	}) {
		t.Fatalf("%s runs no launched task within %s; the workflow reads: %s", issue, stepRecordsWait, last)
	}
	return task
}

func (r *stepRecordsRig) acceptsAsTask(issue string, next phase.Phase) bool {
	t := r.t
	t.Helper()
	snapshot, err := r.workflowOf(issue)
	if err != nil {
		t.Fatalf("read the workflow of %s before its acceptance: %v", issue, err)
	}
	var acceptance dispatch.WorkflowAttempt
	for _, attempt := range snapshot.Attempts {
		if attempt.Definition.Role == "acceptance" {
			acceptance = attempt
		}
	}
	if acceptance.ID == "" {
		return false
	}
	c := r.worker(claim.RoleArchitect)
	var identity taskReportIdentity
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		c.mu.Lock()
		identity = c.reportAs
		c.mu.Unlock()
		return identity.Run == acceptance.ID
	}) {
		t.Fatalf("the architect %s was given no brief of the acceptance run %s of %s within %s; its last brief names run %q; the workflow reads: %s",
			c.token, acceptance.ID, issue, stepRecordsWait, identity.Run, describeWorkflow(snapshot))
	}
	if status, body := r.reportTask(c, identity, api.HandoffCompleteRequest{Summary: "accepted", Verdict: "pass"}); status != http.StatusOK {
		t.Fatalf("the architect's acceptance of %s = %d %s, want 200", issue, status, body)
	}
	r.waitTaskAfter(identity, next)
	return true
}

type r17Attempt struct {
	role            string
	model           string
	modelWithoutNul bool
	reported        bool
	verdict         string
	commit          string
}

func (r *stepRecordsRig) taskAttemptsOf(issue string) ([]report.TaskAttempt, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	token := sharedScratchBroker().mint(dispatch.DaemonSession(r.cfg.Project), r.cfg.Project, true, keyThumbprint(r.t, key))
	proved := cipherclient.NewDPoPTransport(key, http.DefaultTransport)
	var raw []byte
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), roundTripFunc(func(request *http.Request) (*http.Response, error) {
		request = request.Clone(request.Context())
		request.Header.Set("Authorization", "DPoP "+token)
		response, err := proved.RoundTrip(request)
		if err != nil || !strings.HasSuffix(request.URL.Path, "/workflow") {
			return response, err
		}
		raw, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(raw))
		return response, err
	}))
	if _, err := client.WorkflowSnapshot(context.Background(), issue); err != nil {
		return nil, err
	}
	var snapshot struct {
		Attempts []report.TaskAttempt `json:"attempts"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return nil, fmt.Errorf("decode the attempts of the workflow read of %s: %w", issue, err)
	}
	return snapshot.Attempts, nil
}

func r17Gaps(attempt report.TaskAttempt, want r17Attempt) []string {
	var gaps []string
	if attempt.Definition.Role != want.role {
		gaps = append(gaps, fmt.Sprintf("role: definition.role = %q, want %q", attempt.Definition.Role, want.role))
	}
	if attempt.RoleType == "" {
		gaps = append(gaps, fmt.Sprintf("type: role_type is empty (definition.type = %q)", attempt.Definition.Type))
	}
	if attempt.PlanVersion < 1 {
		gaps = append(gaps, fmt.Sprintf("plan version: plan_version = %d, want at least 1", attempt.PlanVersion))
	}
	if attempt.StartedAt == nil {
		gaps = append(gaps, "start: started_at is empty")
	}
	launch := attempt.LatestLaunch()
	if launch == nil {
		return append(gaps, "agent, model, end: launches is empty")
	}
	if launch.Agent == "" {
		gaps = append(gaps, "agent: launches[].agent_key is empty")
	}
	switch {
	case want.modelWithoutNul:
		if launch.ExecutionModel != nil && strings.ContainsRune(*launch.ExecutionModel, 0) {
			gaps = append(gaps, fmt.Sprintf("model: launches[].execution_model = %q holds a NUL", *launch.ExecutionModel))
		}
	case want.model == "" && launch.ExecutionModel != nil:
		gaps = append(gaps, fmt.Sprintf("model: launches[].execution_model = %q, want none observed", *launch.ExecutionModel))
	case want.model != "" && launch.ExecutionModel == nil:
		gaps = append(gaps, fmt.Sprintf("model: launches[].execution_model is null, want %q", want.model))
	case want.model != "" && *launch.ExecutionModel != want.model:
		gaps = append(gaps, fmt.Sprintf("model: launches[].execution_model = %q, want %q", *launch.ExecutionModel, want.model))
	}
	if launch.EndedAt == nil {
		gaps = append(gaps, "end: launches[].ended_at is null")
	}
	switch {
	case want.reported && attempt.Report == nil:
		gaps = append(gaps, fmt.Sprintf("verdict: report is empty (decision = %q)", attempt.Decision))
	case want.reported && attempt.Report.Verdict == "" && attempt.Decision == "":
		gaps = append(gaps, fmt.Sprintf("verdict: report %s has no verdict and decision is empty", attempt.Report.ID))
	case want.reported && attempt.Report.Verdict != want.verdict:
		gaps = append(gaps, fmt.Sprintf("verdict: report.verdict = %q, want %q", attempt.Report.Verdict, want.verdict))
	case want.reported && attempt.Report.Commit != want.commit:
		gaps = append(gaps, fmt.Sprintf("revisions: report.commit = %q, want %q", attempt.Report.Commit, want.commit))
	case !want.reported && attempt.Report != nil:
		gaps = append(gaps, fmt.Sprintf("verdict: report %s is %s, want none for a stopped attempt", attempt.Report.ID, attempt.Report.Status))
	}
	return gaps
}

func (r *stepRecordsRig) waitR17Attempt(issue string, want r17Attempt) report.TaskAttempt {
	t := r.t
	t.Helper()
	var found report.TaskAttempt
	last := []string{"no workflow read"}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		attempts, err := r.taskAttemptsOf(issue)
		if err != nil {
			last = []string{err.Error()}
			return false
		}
		last = []string{fmt.Sprintf("no attempt of role %q among %d", want.role, len(attempts))}
		for _, attempt := range attempts {
			if attempt.Definition.Role != want.role {
				continue
			}
			found, last = attempt, r17Gaps(attempt, want)
			if len(last) == 0 {
				return true
			}
		}
		return false
	}) {
		shown, _ := json.Marshal(found)
		t.Fatalf("the workflow read of %s shows no %s attempt with each fact of R17 within %s: %s; the attempt reads %s",
			issue, want.role, stepRecordsWait, strings.Join(last, "; "), shown)
	}
	shown, _ := json.Marshal(found)
	t.Logf("R17 facts of the %s attempt of %s: %s", want.role, issue, shown)
	return found
}
