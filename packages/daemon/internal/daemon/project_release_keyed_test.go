package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The release's workspace read gathers session names from every stored claim of the issue, not
// only Legion's six built-in roles: a deployment-defined role's claim (checker) and two keyed
// agents of one role (implementer-1, implementer-2) each have their sessions carried in
// UnpushedRead.Sessions, while another issue's claim is left out.
func TestTheReleaseReadCountsTheSessionsOfEveryClaimOfTheIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := outboxTreeStore(t, isolatedOutboxPool(t))

	checker, err := claim.NewToken("legion", "LEGION-208", claim.Role("checker"))
	if err != nil {
		t.Fatal(err)
	}
	impl1, err := claim.AgentToken("legion", "LEGION-208", claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", "LEGION-208", claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	otherIssue := mustClaimToken(t, "LEGION-209", claim.RoleImplementer)

	for _, tc := range []struct {
		token   claim.Token
		issue   string
		role    claim.Role
		state   supervise.ClaimState
		session string
	}{
		{checker, "LEGION-208", claim.Role("checker"), supervise.StateReady, "ses_checker"},
		{impl1, "LEGION-208", claim.RoleImplementer, supervise.StateIdle, "ses_impl_1"},
		{impl2, "LEGION-208", claim.RoleImplementer, supervise.StateRetired, "ses_impl_2"},
		{otherIssue, "LEGION-209", claim.RoleImplementer, supervise.StateIdle, "ses_other_issue"},
	} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: tc.token, Project: "legion", Tree: tc.issue, Issue: tc.issue,
			Role: tc.role, Generation: 1, Session: tc.session, State: tc.state}); err != nil {
			t.Fatalf("seed claim %s: %v", tc.token, err)
		}
		if _, err := st.HoldSessions(ctx, "legion", tc.token, []supervise.Hold{{Kind: supervise.HoldSessionID, Name: tc.session}}); err != nil {
			t.Fatalf("hold session for %s: %v", tc.token, err)
		}
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: checker, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.Role("checker"), Generation: 1, Session: "ses_checker", State: supervise.StateReady, Locator: workingPane(checker)}, ""); err != nil {
		t.Fatal(err)
	}
	pods := &releasePods{}
	r := &projectReleaser{ctx: ctx, project: "legion", store: releasingStore{st}, machines: sup, pods: pods,
		now: time.Now, log: quietLogger()}
	got := r.read(ctx, "LEGION-208")
	if !got.read {
		t.Fatalf("the read = %+v, want a read through the checker's shim", got)
	}
	pods.mu.Lock()
	reads := slices.Clone(pods.reads)
	pods.mu.Unlock()
	want := []string{"ses_checker", "ses_impl_1", "ses_impl_2"}
	if len(reads) != 1 || reads[0].Issue != "LEGION-208" || !slices.Equal(reads[0].Sessions, want) {
		t.Fatalf("the release asked the shim to read %+v, want LEGION-208 with sessions %v", reads, want)
	}
}

// The release's read of an issue's workspace carries whether the issue's merge merged
// (runtime.UnpushedRead.Merged), which decides the trailer term the shim counts the issue's commits
// by, and the issue's merge is the pull request of the task that merges, the one task of its plan
// that no task needs (releasingStore.PullRequestMerged, record.Store.MergePullRequestRow).
// LEGION-208's plan holds task a, done at its one step, and task b, which needs a and so merges,
// at its merge. b took legion/LEGION-208.b at its start and a, which started after it in this
// record, the issue's own branch legion/LEGION-208 (record.Store.AssignTaskBranch); a's pull
// request is #43 and b's #45. With a's #43 merged and b's #45 open the read carries not merged;
// once b's #45 merged too it carries merged. The cases run in that order because a write that does
// not say merged, onto a row that merged, writes nothing (record.Store.PutPullRequest): GitHub
// merges a pull request once.
//
// The fault it catches is another task's pull request read as the issue's merge (its control: the
// read of the issue's own pull request, the row of its branch, which is a's #43).
func TestTheReleaseReadsAnIssuesMergeFromTheTaskThatMerges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := outboxTreeStore(t, pool)
	records := record.NewStore()
	const key = "LEGION-208"
	branches := map[string]string{}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
			Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U"}); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskDone,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", Needs: []string{"a"}, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceMerge}},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for _, task := range []string{"b", "a"} {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task))
			if err != nil {
				return err
			}
			branches[task] = branch
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s and its two tasks: %v", key, err)
	}
	if branches["a"] != "legion/LEGION-208" || branches["b"] != "legion/LEGION-208.b" {
		t.Fatalf("the tasks of %s took the branches %v, want a on legion/LEGION-208 and b on legion/LEGION-208.b", key, branches)
	}
	r := &projectReleaser{ctx: ctx, project: "legion", store: releasingStore{st}, now: time.Now, log: quietLogger()}
	for _, tc := range []struct {
		name   string
		merged int
		want   bool
	}{
		{name: "only the other task's pull request merged", merged: 43, want: false},
		{name: "the merging task's pull request merged", merged: 45, want: true},
	} {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			for number, branch := range map[int]string{43: branches["a"], 45: branches["b"]} {
				pr := record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: number, Branch: branch,
					HeadSHA: fmt.Sprintf("head-%d", number), Failing: []string{}}
				if number == tc.merged {
					pr.State, pr.MergeSHA = record.PullRequestMerged, fmt.Sprintf("merge-%d", number)
				}
				if err := records.PutPullRequest(ctx, tx, pr); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: record the pull requests: %v", tc.name, err)
		}
		read, err := r.unpushedRead(ctx, key)
		if err != nil || read.Merged != tc.want {
			t.Errorf("%s: the read of %s's workspace = %+v, %v; want merged %t", tc.name, key, read, err, tc.want)
		}
	}
	if _, err := pool.Exec(ctx, `update plan_tasks set merges = true where issue = $1 and task = 'a'`, key); err != nil {
		t.Fatal(err)
	}
	if read, err := r.unpushedRead(ctx, key); err != nil || !read.Merged {
		t.Fatalf("the read of %s with both merging tasks' pull requests merged = %+v, %v; want merged", key, read, err)
	}
}

func TestTheReleaseAsksAndWaitsForEachAgentOfOneRole(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const podName = "legion-legion-legion-208"
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T, bound time.Duration, reach func(mark *projectRelease, token claim.Token)) (
		*projectReleaser, *releaseRecord, time.Time, *supervise.Machine, *supervise.Machine, chan []record.UpdateAsk,
	) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		reported := time.Now()
		var m1, m2 *supervise.Machine
		for i, spec := range []struct {
			token   claim.Token
			session string
		}{{impl1, "ses_impl_1"}, {impl2, "ses_impl_2"}} {
			m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: spec.token, Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleImplementer, Generation: 1, Session: spec.session, State: supervise.StateWorking,
				Locator: workingPane(spec.token), ActivityAt: reported}, "")
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				m1 = m
			} else {
				m2 = m
			}
		}
		pods := &releasePods{
			sandboxes: []runtime.ProjectSandbox{{Name: podName, Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
				PodUID: "uid-208", ConfiguredImage: true}},
			unpushed: &runtime.UnpushedWork{Commits: 1},
		}
		records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
		mark := &projectRelease{}
		r := testReleaser(ctx, mark, records, sup, pods)
		r.reread = 10 * time.Millisecond
		askedCh := make(chan []record.UpdateAsk, 1)
		r.enqueue = func(_ context.Context, gotIssue string, payloads ...record.OutboxPayload) (bool, error) {
			var asks []record.UpdateAsk
			for _, payload := range payloads {
				ask, ok := payload.(record.UpdateAsk)
				if !ok {
					return false, fmt.Errorf("the release wrote %T, want only its asks", payload)
				}
				if gotIssue != issue {
					return false, fmt.Errorf("the ask was queued on %s, want %s", gotIssue, issue)
				}
				asks = append(asks, ask)
				if reach != nil {
					if token, err := ask.ClaimOf("legion", gotIssue); err == nil {
						reach(mark, token)
					}
				}
			}
			askedCh <- asks
			return true, nil
		}
		view, started, err := r.Start(ctx, bound, false)
		if err != nil || !started {
			t.Fatalf("Start = started %v, %v; want the release recorded", started, err)
		}
		return r, records, view.BoundAt, m1, m2, askedCh
	}
	checkAsks := func(t *testing.T, asks []record.UpdateAsk) {
		t.Helper()
		var targets []claim.Token
		for _, ask := range asks {
			if ask.Role != claim.RoleImplementer {
				t.Fatalf("the ask named role %q, want implementer", ask.Role)
			}
			token, err := ask.ClaimOf("legion", issue)
			if err != nil {
				t.Fatalf("ClaimOf(%+v): %v", ask, err)
			}
			targets = append(targets, token)
		}
		slices.Sort(targets)
		if want := []claim.Token{impl1, impl2}; !slices.Equal(targets, want) {
			t.Fatalf("the release's asks targeted %v, want both keyed agents %v", targets, want)
		}
	}
	finishResult := func(t *testing.T, records *releaseRecord, timeout time.Duration) api.ProjectReleaseResult {
		t.Helper()
		select {
		case raw := <-records.finished:
			var res api.ProjectReleaseResult
			if err := json.Unmarshal(raw, &res); err != nil {
				t.Fatalf("decode finished result: %v", err)
			}
			return res
		case <-time.After(timeout):
			t.Fatalf("the release did not finish within %s", timeout)
			return api.ProjectReleaseResult{}
		}
	}
	askByToken := func(t *testing.T, line api.ReleasedSandbox, token claim.Token) api.ReleasedAsk {
		t.Helper()
		i := slices.IndexFunc(line.Asked, func(a api.ReleasedAsk) bool { return a.Token == token })
		if i < 0 {
			t.Fatalf("the pod's line %s has no ask for %s", lineJSON(line), token)
		}
		return line.Asked[i]
	}

	t.Run("an answer from one waits for the other until it answers", func(t *testing.T) {
		t.Parallel()
		r, records, _, m1, m2, askedCh := setup(t, 5*time.Second, func(mark *projectRelease, token claim.Token) {
			if hook := mark.runningHook(); hook != nil {
				hook.reached(token)
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)

		if err := r.Answer(context.Background(), impl1, "ses_impl_1", 1, passedOverHead); err != nil {
			t.Fatalf("first agent's answer: %v", err)
		}
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		// Neither agent is in a turn now, yet impl2 has not answered, so the release keeps waiting.
		select {
		case raw := <-records.finished:
			t.Fatalf("the release finished after only %s answered, while %s had not: %s", impl1, impl2, raw)
		case <-time.After(60 * time.Millisecond):
		}

		if err := r.Answer(context.Background(), impl2, "ses_impl_2", 1, passedOverHead); err != nil {
			t.Fatalf("second agent's answer: %v", err)
		}
		result := finishResult(t, records, 2*time.Second)
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 2 {
			t.Fatalf("the pod's asked list is %s, want both agents", lineJSON(line))
		}
		for _, token := range []claim.Token{impl1, impl2} {
			a := askByToken(t, line, token)
			if a.Role != claim.RoleImplementer || a.AnsweredAt == nil || a.Bound {
				t.Errorf("the ask of %s is %+v, want implementer answered before the bound", token, a)
			}
		}
	})

	t.Run("an answer from one waits for the other until the bound", func(t *testing.T) {
		t.Parallel()
		const bound = 150 * time.Millisecond
		r, records, boundAt, m1, m2, askedCh := setup(t, bound, func(mark *projectRelease, token claim.Token) {
			if hook := mark.runningHook(); hook != nil {
				hook.reached(token)
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)

		if err := r.Answer(context.Background(), impl1, "ses_impl_1", 1, passedOverHead); err != nil {
			t.Fatalf("first agent's answer: %v", err)
		}
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		result := finishResult(t, records, 2*time.Second)
		if time.Now().Before(boundAt) {
			t.Fatalf("the release finished before its bound %s while %s had not answered", boundAt, impl2)
		}
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 2 {
			t.Fatalf("the pod's asked list is %s, want both agents", lineJSON(line))
		}
		a1 := askByToken(t, line, impl1)
		if a1.Role != claim.RoleImplementer || a1.AnsweredAt == nil || a1.Bound {
			t.Errorf("the ask of %s is %+v, want implementer answered before the bound", impl1, a1)
		}
		a2 := askByToken(t, line, impl2)
		if a2.Role != claim.RoleImplementer || a2.AnsweredAt != nil || !a2.Bound {
			t.Errorf("the ask of %s is %+v, want implementer unanswered with the bound passed", impl2, a2)
		}
	})

	t.Run("at the bound an unreached agent is dropped while a reached agent of the same role keeps the bound", func(t *testing.T) {
		t.Parallel()
		const bound = 150 * time.Millisecond
		_, records, _, m1, m2, askedCh := setup(t, bound, func(mark *projectRelease, token claim.Token) {
			if token == impl1 {
				if hook := mark.runningHook(); hook != nil {
					hook.reached(token)
				}
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		result := finishResult(t, records, 2*time.Second)
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 1 || line.Asked[0].Token != impl1 || line.Asked[0].Role != claim.RoleImplementer || !line.Asked[0].Bound {
			t.Fatalf("the pod's asked list at the bound is %s, want %s alone with the bound passed and unreached %s dropped",
				lineJSON(line), impl1, impl2)
		}
	})
}

// heldBy names a keyed claim beside its role ("role (agent)") when its agent name differs from its
// role, so two suspended agents of one role are distinct rather than reading "implementer, implementer".
func TestProjectReleaseHeldByNamesKeyedAgents(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	workerA, err := claim.AgentToken("legion", issue, claim.Agent("worker-a"))
	if err != nil {
		t.Fatal(err)
	}
	held := func(token claim.Token, role claim.Role, by supervise.SuspendSource) supervise.ClaimView {
		return supervise.ClaimView{Claim: supervise.Claim{
			Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role,
			State: supervise.StateSuspended, SuspendedBy: by,
		}}
	}
	for _, tc := range []struct {
		name   string
		claims []supervise.ClaimView
		want   string
	}{
		{
			name:   "a role's own claim names the role alone",
			claims: []supervise.ClaimView{held(own, claim.RoleImplementer, supervise.SuspendedByOperator)},
			want:   "an operator suspended its implementer",
		},
		{
			name: "two keyed agents of one role name each agent beside its role",
			claims: []supervise.ClaimView{
				held(impl1, claim.RoleImplementer, supervise.SuspendedByOperator),
				held(impl2, claim.RoleImplementer, supervise.SuspendedByOperator),
			},
			want: "an operator suspended its implementer (implementer-1), implementer (implementer-2)",
		},
		{
			name: "operator and controller holds over keyed agents name each holder and agent",
			claims: []supervise.ClaimView{
				held(impl1, claim.RoleImplementer, supervise.SuspendedByOperator),
				held(workerA, claim.RoleTester, supervise.SuspendedByController),
			},
			want: "an operator suspended its implementer (implementer-1), and the controller suspended its tester (worker-a)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := heldBy(tc.claims); got != tc.want {
				t.Fatalf("heldBy = %q, want %q", got, tc.want)
			}
		})
	}
}

// The update_ask executor publishes a running project release's ask to the Envoy topic of the
// claim named on the row (payload.ClaimOf) and reports that same token to the release's reached
// hook; an ask without Claim still goes to the role's own token.
func TestUpdateAskPublishesToAndReachesTheNamedKeyedClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	keyed, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}

	var reached []claim.Token
	mark := &projectRelease{}
	mark.mark()
	mark.recorded(releaseAskHook{
		id:      1,
		bound:   time.Now().Add(time.Minute),
		reached: func(token claim.Token) { reached = append(reached, token) },
	})

	publisher := &outboxPublisher{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		log: quietLogger(), now: time.Now, release: mark}

	round := projectReleaseRound(1)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.UpdateAsk{
		Role: claim.RoleImplementer, Claim: keyed, Round: round, Pod: "uid-208", Text: "Push your work.",
	}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.UpdateAsk{
		Role: claim.RoleImplementer, Round: round, Pod: "uid-208", Text: "Push your work.",
	}, time.Now()))

	if ran := runDue(t, runner, time.Now().UTC()); ran != 2 {
		t.Fatalf("rows run = %d, want 2 asks", ran)
	}
	wantTopics := []string{notify.RoleTopicPrefix + string(keyed), notify.RoleTopicPrefix + string(own)}
	if got := publisher.topics(); !slices.Equal(got, wantTopics) {
		t.Fatalf("updateAsk published to topics %v, want %v", got, wantTopics)
	}
	wantReached := []claim.Token{keyed, own}
	if !slices.Equal(reached, wantReached) {
		t.Fatalf("updateAsk reported reached tokens %v, want %v", reached, wantReached)
	}
}

// A dry run lists every running keyed agent of a pod it would ask with each entry's own claim
// token, and reads the pod through the picked keyed claim.
func TestProjectReleaseDryRunNamesEachKeyedAgentAsked(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	const issue = "LEGION-208"
	const podName = "legion-legion-legion-208"
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	reported := time.Now()
	for _, spec := range []struct {
		token   claim.Token
		session string
	}{{impl1, "ses_impl_1"}, {impl2, "ses_impl_2"}} {
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: spec.token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, Generation: 1, Session: spec.session, State: supervise.StateReady,
			Locator: workingPane(spec.token), ActivityAt: reported}, ""); err != nil {
			t.Fatal(err)
		}
	}
	pods := &releasePods{
		sandboxes: []runtime.ProjectSandbox{{Name: podName, Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
			PodUID: "uid-208", ConfiguredImage: true}},
		unpushed: &runtime.UnpushedWork{Commits: 1},
	}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
	if err != nil || started || !view.DryRun {
		t.Fatalf("dry run Start = %+v, started %v, %v; want a dry run", view, started, err)
	}
	pods.mu.Lock()
	readClaims := slices.Clone(pods.readClaims)
	pods.mu.Unlock()
	if !slices.Equal(readClaims, []claim.Token{impl1}) {
		t.Fatalf("dry run read the pod through %v, want %v", readClaims, []claim.Token{impl1})
	}
	line := releaseLine(t, view, podName)
	wantAsked := []api.ReleasedAsk{
		{Token: impl1, Role: claim.RoleImplementer},
		{Token: impl2, Role: claim.RoleImplementer},
	}
	if !slices.Equal(line.Asked, wantAsked) {
		t.Fatalf("dry run asked = %+v, want %+v", line.Asked, wantAsked)
	}
}
