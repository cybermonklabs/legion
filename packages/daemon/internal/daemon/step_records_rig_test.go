package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	waited           bool
	logTo            io.Writer
	logs             *syncBuffer
	readClock        *switchClock
	readHook         atomic.Pointer[func(agents []claim.Token, reads workflow.FactReads)]
	spawnHold        atomic.Pointer[func(ctx context.Context) error]
	heldOutbox       outboxHold
	apply            func(context.Context, string, string, intake.Fact) (intake.Result, error)
	resumeHold       atomic.Pointer[func(ctx context.Context) error]
	clock            supervise.Clock
	environ          []string
	tune             func(*overrides)
	waitBound        time.Duration
}

func (r *stepRecordsRig) stepWait() time.Duration {
	if r.waitBound == 0 {
		return stepRecordsWait
	}
	return testwait.Bounded(r.t, r.waitBound, testwait.Margin())
}

type walkIssue struct {
	key         string
	title       string
	number      int
	retroBefore bool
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
	return r.approvedIssueIn(title, "")
}

func (r *stepRecordsRig) approvedIssueIn(title, parent string) (createdIssue, string) {
	r.t.Helper()
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	body := map[string]string{"project": r.cfg.Project, "title": title, "spec": "The issue's change, as its owner states it.\n"}
	if parent != "" {
		body["parent"] = parent
	}
	r.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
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
	o.totalsRead = func(agents []claim.Token, reads workflow.FactReads) {
		if hook := r.readHook.Load(); hook != nil {
			(*hook)(agents, reads)
		}
	}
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
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the %s's completion of %s = %d %s, want 200", c.role, issue, status, body)
	}
	c.endTurn()
	r.waitPhaseOf(issue, next)
}

func (r *stepRecordsRig) complete(c *stepClaimant, req api.HandoffCompleteRequest) (int, string) {
	r.t.Helper()
	req.GrantID = c.grant()
	status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
	return status, string(body)
}

func (r *stepRecordsRig) accept() {
	r.t.Helper()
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
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, issue+" to leave accepting at its sign-off", r.d.stateMeets(func(s api.State) bool {
		into = s.Issues[issue].Phase
		return into != "" && into != phase.Accepting
	}))
	return into
}

func (r *stepRecordsRig) waitPhase(want phase.Phase) {
	r.t.Helper()
	r.waitPhaseOf(r.key, want)
}

func (r *stepRecordsRig) waitPhaseOf(issue string, want ...phase.Phase) {
	r.t.Helper()
	var last string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, r.d.stateMeets(func(s api.State) bool {
		got, ok := s.Issues[issue]
		last = string(got.Phase)
		return ok && slices.Contains(want, got.Phase)
	})) {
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
	r          *stepRecordsRig
	token      claim.Token
	issue      string
	tree       string
	role       claim.Role
	session    string
	model      string
	bootToken  string
	generation uint64
	exited     atomic.Bool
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
	r.awaitLaunch(token)
	launch := lastLaunch(r.t, r.rt, token)
	model := launch.Model
	if model == "" {
		model = stepRecordsModel
	}
	c := &stepClaimant{r: r, token: token, issue: issue, tree: launch.Tree, role: role, session: r.newSession(string(role)), model: model,
		bootToken: launch.BootToken, generation: launch.Generation}
	r.claims[token] = c
	c.reconnect()
	return c
}

func (c *stepClaimant) reconnect() {
	c.r.t.Helper()
	c.r.d.answers(c.token, c.generation, c.session)
}

func (c *stepClaimant) attach(launch runtime.SpawnSpec) {
	c.r.t.Helper()
	if launch.ResumeSession != c.session {
		c.session = c.r.newSession(string(c.role))
	}
	c.bootToken, c.generation = launch.BootToken, launch.Generation
	c.exited.Store(false)
	c.reconnect()
}

func (c *stepClaimant) relaunched() {
	c.r.t.Helper()
	c.attach(lastLaunch(c.r.t, c.r.rt, c.token))
}

func (c *stepClaimant) startTurn() {
	c.r.t.Helper()
	c.r.d.tells(c.token, supervise.StreamTurnStart{Claim: c.token, Generation: c.generation})
	c.waitState(supervise.StateWorking)
}

func (c *stepClaimant) endTurn() {
	c.r.t.Helper()
	c.r.d.tells(c.token, supervise.StreamTurnEnd{Claim: c.token, Generation: c.generation})
}

func (c *stepClaimant) ownTurn() {
	c.r.t.Helper()
	c.startTurn()
	c.endTurn()
}

func (c *stepClaimant) waitState(state supervise.ClaimState) {
	c.r.t.Helper()
	var served api.OperatorClaim
	var stored supervise.ClaimState
	bound := c.r.stepWait()
	if !testwait.Holds(bound, 20*time.Millisecond, func() bool {
		served, stored = c.r.d.claim(c.token), storedClaimState(c.r.t, c.r.st.Pool(), c.token)
		return claimHeldIn(served, state, func() supervise.ClaimState { return stored })
	}) {
		c.r.t.Fatalf("%s is served %s (inTurn %t), and %s in the store, want %s in both within %s", c.token, served.State, served.InTurn, stored, state, bound)
	}
}

func (r *stepRecordsRig) newSession(name string) string {
	return fmt.Sprintf("ses_%s_%d_%s", name, r.sessions.Add(1), randomSuffix(r.t)[:6])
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
	return &stepRecordsGitHub{t: t, url: newDoneByChecksGitHub(t).url}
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

const closeRefusedLine = "outbox close request refused by Dispatch; its architect is told"

// closeAsAPerson waits for the daemon's request of Dispatch's verified close of the issue, then,
// where Dispatch did not close it, closes it as a person and relays the close to the daemon.
func (r *stepRecordsRig) closeAsAPerson(issue string) {
	t := r.t
	t.Helper()
	var shown struct {
		Status string `json:"status"`
	}
	asked := false
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon's request of Dispatch's verified close of "+issue, func() bool {
		for _, msg := range []string{closeRefusedLine, closeAnsweredLine} {
			for _, line := range loggedMessages(t, r.logs.String(), msg) {
				if line["issue"] == issue {
					asked = true
				}
			}
		}
		return asked || r.personRead("/api/v1/issues/"+issue, &shown) == nil && shown.Status == record.DoneStatus
	})
	if err := r.personRead("/api/v1/issues/"+issue, &shown); err != nil {
		t.Fatalf("read %s from Dispatch: %v", issue, err)
	}
	if shown.Status != record.DoneStatus {
		var moved createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": record.DoneStatus}, http.StatusOK, &moved)
		r.relayIssueEvent(issue, record.DoneStatus, "issue.closed", moved)
	}
}
