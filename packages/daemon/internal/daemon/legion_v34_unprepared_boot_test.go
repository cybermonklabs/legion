package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestALegionV34StoreBootsTwiceAndItsUnpreparedTaskStartsAtTheImplementer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == bootFixtureLastMigration })
	if cut < 0 {
		t.Fatalf("no embedded migration has version %d, the newest of legion-v34.1.0", bootFixtureLastMigration)
	}
	dsn := testdb.Database(t, "legion_v34_unprepared")
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	applyMigrationsByHand(t, st, all[:cut+1])
	pool := st.Pool()

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = startedAgainGitHub(t)
	o.controllerFirstWake = stopTickInterval
	o.outboxSweep = time.Second
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return startedAgainDispatchShowing(t, project, &shownApprovals{})
	})
	cfg.PostgresDSN = dsn
	cfg.ControllerWakeInterval = stopTickInterval
	listener := newNoticeListener()
	envoy := httptest.NewServer(listener)
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	key := cfg.Project + "-1424"
	agent := func(name claim.Agent) claim.Token {
		t.Helper()
		token, err := claim.AgentToken(project, key, name)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	inputs := []string{"a", "b", "c", "d", "e"}
	given := &pgx.Batch{}
	given.Queue(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 3, 'owner', 'plan-doc', $2, now())`, key, string(agent("architect")))
	for i, input := range inputs {
		suffix, state := "", "done"
		if i > 0 {
			suffix = "-" + strconv.Itoa(i+1)
		}
		if input == "e" {
			state = "running"
		}
		given.Queue(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position)
			values ($1, 1, $2, 3, 'Port one part.', '{}', $3, 'step', 2)`, key, input, state)
		given.Queue(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, $2, 1, 'implementer', 'implementation', '', $3), ($1, 1, $2, 2, 'reviewer', 'review', '', $4)`,
			key, input, "implementer"+suffix, "reviewer"+suffix)
	}
	given.Queue(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
		values ($1, 1, 'cutover', 3, 'Cut over to the ported parts.', $2, 'waiting')`, key, inputs)
	given.Queue(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		values ($1, 1, 'cutover', 1, 'tester', 'testing', '', 'tester'), ($1, 1, 'cutover', 2, 'reviewer', 'review', '', 'reviewer-6'),
			($1, 1, 'cutover', 3, 'acceptance', 'review', 'owner', '')`, key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.SendBatch(ctx, given).Close()
	}); err != nil {
		t.Fatalf("seed the plan of %s as legion-v34.1.0 left it: %v", key, err)
	}
	seedWorkflowTreeIn(t, st, project, startedAgainIssue(cfg, key, key, phase.Reviewing))
	recordOutboxWrites(t, pool)

	stepsOf := func(tasks ...string) []string {
		t.Helper()
		return textRows(t, pool, `select row(task, position, role, type, agent_key, agent, together)::text from plan_steps
			where issue = $1 and task = any($2) order by task, position`, key, tasks)
	}
	planRows := func() []string {
		t.Helper()
		return slices.Concat(stepsOf(append(inputs, "cutover")...),
			textRows(t, pool, `select row(task, plan_version, needs, state, running_kind, position)::text from plan_tasks where issue = $1 order by task`, key),
			textRows(t, pool, `select row(generation, version, source, artifact_id)::text from issue_plans where issue = $1 order by generation, version`, key))
	}
	seeded, inputSteps := planRows(), stepsOf(inputs...)
	if len(seeded) != 13+6+1 {
		t.Fatalf("the seeded plan rows of %s = %q, want the 13 steps, the 6 tasks and the one version of OSSV-1424's shape", key, seeded)
	}

	for boot := 1; boot <= 2; boot++ {
		d := startDaemon(t, cfg, o)
		testwait.Eventually(t, "boot "+strconv.Itoa(boot)+" to apply its fact", func() bool {
			return len(textRows(t, pool, `select event_id from processed_events where source = 'daemon' and event_id like $1`, "boot:"+cfg.Project+":%")) == boot
		})
		d.stop()
		rebindHeldPorts(t, &cfg)
		if got := planRows(); !slices.Equal(got, seeded) {
			t.Fatalf("the plan rows of %s after boot %d = %q, want them as legion-v34.1.0 left them, %q", key, boot, got, seeded)
		}
		if added := writtenNotices(t, pool, key, "plan-not-taken"); len(added) != 0 {
			t.Fatalf("boot %d queued the plan-not-taken notices %+v, want none: no step of cutover has started", boot, added)
		}
	}
	var newer []string
	for _, migration := range all[cut+1:] {
		newer = append(newer, strconv.Itoa(migration.Version))
	}
	if got := textRows(t, pool, `select version::text from schema_version where version > $1 order by version`, bootFixtureLastMigration); !slices.Equal(got, newer) {
		t.Fatalf("the boots applied the migrations %q, want every one newer than legion-v34.1.0, %q", got, newer)
	}

	const head = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	records := record.NewStore()
	var reviewer claim.Token
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if run.Ref.Task().String() == "e" && run.Role == claim.RoleReviewer {
				reviewer = run.Claim
			}
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		e, _ := stored.TaskOf("e")
		branch, err := records.AssignTaskBranch(ctx, tx, e.ID)
		if err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Task: "e", Generation: 1,
			Repo: startedAgainRepo, Number: 45, Branch: branch, Base: "main", HeadSHA: head, Failing: []string{}, Cancelled: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatalf("record the pull request of task e of %s: %v", key, err)
	}
	if reviewer == "" {
		t.Fatalf("after the boots %s holds no open run of e's reviewer; its runs are %q", key,
			textRows(t, pool, `select row(task, kind, place, run, claim)::text from step_starts where issue = $1 order by task, kind, place, starts`, key))
	}
	const reviewApp = "legion-review[bot]"
	engineCfg := engineConfig(cfg, reviewApp, nil)
	engineCfg.Repositories = testRepositories
	engine := workflow.New(records, engineCfg, quietLogger(), workflowtest.Core)
	applyFact(t, pool, "github", "review:"+key+":e", intake.PullRequestReview{Repo: startedAgainRepo, Number: 45, State: "approved",
		CommitID: head, HeadSHA: head, Author: reviewApp, Body: "Approved.", Submitted: &record.SubmittedReview{Claim: reviewer, Head: head}}, engine)
	if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'e'`, key); !slices.Equal(got, []string{"done"}) {
		t.Fatalf("task e stands %q after its reviewer's approval, want done: the approval of its pull request passes its last step", got)
	}

	want := []string{"1 implementer implementer-6", "2 tester tester", "3 reviewer reviewer-6", "4 acceptance "}
	if got := textRows(t, pool, `select position || ' ' || role || ' ' || agent from plan_steps
		where issue = $1 and generation = 1 and task = 'cutover' order by position`, key); !slices.Equal(got, want) {
		t.Fatalf("cutover's steps once e passed = %q, want %q: an implementer named for no agent of the issue before its tester", got, want)
	}
	if got := stepsOf(inputs...); !slices.Equal(got, inputSteps) {
		t.Fatalf("the inputs' steps once e passed = %q, want them as seeded, %q", got, inputSteps)
	}
	if got := textRows(t, pool, `select state || ' ' || running_kind || ' ' || position from plan_tasks
		where issue = $1 and generation = 1 and task = 'cutover'`, key); !slices.Equal(got, []string{"running step 1"}) {
		t.Fatalf("cutover stands %q once e passed, want running at step 1", got)
	}
	if got := textRows(t, pool, `select payload->>'role' from outbox_written where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'planTask' = 'cutover' order by id`, key); !slices.Equal(got, []string{"implementer"}) {
		t.Fatalf("the starts written for cutover = %q, want the one of its implementer and none of its tester", got)
	}
	told := "Legion added the implementer implementer-6 as step 1 of task cutover of " + key + " "
	if added := writtenNotices(t, pool, key, "plan-not-taken"); len(added) != 1 || added[0].Role != claim.RoleArchitect ||
		!strings.HasPrefix(added[0].Reason, told) {
		t.Fatalf("the plan-not-taken notices once e passed = %+v, want one to the architect starting %q", added, told)
	}

	implementer, tester := agent("implementer-6"), agent("tester")
	if launched := launchesOf(rt, implementer); len(launched) != 0 {
		t.Fatalf("%s was launched %d times before the third boot, want none: no daemon ran since cutover started", implementer, len(launched))
	}
	booted := func(boot int) {
		t.Helper()
		testwait.Eventually(t, "boot "+strconv.Itoa(boot)+" to apply its fact", func() bool {
			return len(textRows(t, pool, `select event_id from processed_events where source = 'daemon' and event_id like $1`, "boot:"+cfg.Project+":%")) == boot
		})
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	received := func() int {
		t.Helper()
		n := 0
		for _, published := range listener.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
			if kind, reason := decodeNotice(t, published.Payload); kind == "plan-not-taken" && strings.HasPrefix(reason, told) {
				n++
			}
		}
		return n
	}
	thirdLogs, thirdAt := &syncBuffer{}, time.Now()
	third := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(thirdLogs, nil)))
	booted(3)
	testwait.Eventually(t, "the architect to receive the notice of the added implementer", func() bool { return received() == 1 })
	startsSettled(t, pool, key, thirdLogs, thirdAt, "third")
	third.stop()
	rebindHeldPorts(t, &cfg)
	if launched := launchesOf(rt, implementer); len(launched) != 1 || launched[0].Spec.Role != claim.RoleImplementer || launched[0].Spec.Issue != key {
		t.Fatalf("the third boot launched %s %d times (%+v), want once, as the implementer of %s", implementer, len(launched), launched, key)
	}
	fourthLogs, fourthAt := &syncBuffer{}, time.Now()
	fourth := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(fourthLogs, nil)))
	booted(4)
	startsSettled(t, pool, key, fourthLogs, fourthAt, "fourth")
	fourth.stop()
	if n := received(); n != 1 {
		t.Fatalf("the architect received the notice of the added implementer %d times after the fourth boot, want once", n)
	}
	if launched := launchesOf(rt, implementer); len(launched) != 1 {
		t.Fatalf("after a fourth boot %s was launched %d times, want still once: the boot starts no second implementer", implementer, len(launched))
	}
	if got := textRows(t, pool, `select payload->>'role' from outbox_written where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'planTask' = 'cutover' order by id`, key); !slices.Equal(got, []string{"implementer"}) {
		t.Fatalf("the starts written for cutover after the fourth boot = %q, want still the one of its implementer", got)
	}
	if added := writtenNotices(t, pool, key, "plan-not-taken"); len(added) != 1 {
		t.Fatalf("the plan-not-taken notices queued after the fourth boot = %d, want still one: no boot queues it again", len(added))
	}
	if launched := launchesOf(rt, tester); len(launched) != 0 {
		t.Fatalf("the boots launched cutover's tester %s %d times, want none before its implementer prepares the branch", tester, len(launched))
	}
}

func TestABegunTaskThatMustStopIsToldToItsArchitectOnceAcrossABoot(t *testing.T) {
	t.Parallel()
	t.Run("its input passes after the upgrade", func(t *testing.T) {
		t.Parallel()
		begunTaskStops(t, false, "")
	})
	t.Run("its input passed before the upgrade", func(t *testing.T) {
		t.Parallel()
		begunTaskStops(t, true, "")
	})
	t.Run("control: its open pull request's head lacks its input", func(t *testing.T) {
		t.Parallel()
		begunTaskStops(t, true, "lacks")
	})
	t.Run("its open pull request's head cannot be read", func(t *testing.T) {
		t.Parallel()
		begunTaskStops(t, true, "unreadable")
	})
}

func TestATaskAnEarlierReleaseJoinedAndOpenedThePullRequestOfStartsAsPrepared(t *testing.T) {
	t.Parallel()
	begunTaskStops(t, true, "holds")
}

func startsSettled(t *testing.T, pool *store.Pool, key string, logs *syncBuffer, since time.Time, boot string) {
	t.Helper()
	var last string
	if !testwait.Holds(2*time.Minute, 50*time.Millisecond, func() bool {
		read := len(loggedMessages(t, logs.String(), "boot_read_summary")) > 0
		paid := slices.ContainsFunc(loggedLines(t, logs.String(), "admission: pass"), func(line map[string]any) bool {
			began, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["began"]))
			return err == nil && began.After(since)
		})
		queued := textRows(t, pool, `select kind || ' ' || coalesce(payload->>'op', payload->>'kind', '') from outbox
			where issue = $1 and kind in ('supervise', 'notice') order by id`, key)
		last = fmt.Sprintf("start reads ended: %v; an admission pass began after the boot: %v; starts and notices still queued: %q", read, paid, queued)
		return read && paid && len(queued) == 0
	}) {
		t.Fatalf("the %s boot did not finish its start processing: %s", boot, last)
	}
}

func joinedPullGitHub(t *testing.T, pull string) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case !isRepository || len(parts) < 2:
		case r.Method == http.MethodGet && len(parts) >= 3 && parts[2] == "compare" && pull == "unreadable":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		case r.Method == http.MethodGet && len(parts) >= 3 && parts[2] == "compare":
			status := "ahead"
			if pull != "holds" {
				status = "diverged"
			}
			_, _ = io.WriteString(w, `{"status":"`+status+`","ahead_by":1}`)
			return
		case r.Method == http.MethodGet && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/pulls":
			_, _ = io.WriteString(w, `[]`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/pulls/47":
			_, _ = io.WriteString(w, `{"number":47,"state":"open","head":{"sha":"d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0","ref":"task-d"},`+
				`"base":{"sha":"`+branchBaseCommit+`","ref":"main"}}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
}

func begunTaskStops(t *testing.T, inputPassed bool, pull string) {
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	name := "legion_v34_stopped_join"
	inputState := record.TaskRunning
	if inputPassed {
		name, inputState = name+"_passed", record.TaskDone
	}
	if pull != "" {
		name += "_" + pull
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == bootFixtureLastMigration })
	if cut < 0 {
		t.Fatalf("no embedded migration has version %d, the newest of legion-v34.1.0", bootFixtureLastMigration)
	}
	dsn := testdb.Database(t, name)
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	applyMigrationsByHand(t, st, all[:cut+1])
	pool := st.Pool()

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = startedAgainGitHub(t)
	if pull != "" {
		o.githubAPI = joinedPullGitHub(t, pull)
	}
	o.controllerFirstWake = stopTickInterval
	o.outboxSweep = time.Second
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return startedAgainDispatchShowing(t, project, &shownApprovals{})
	})
	cfg.PostgresDSN = dsn
	cfg.ControllerWakeInterval = stopTickInterval
	listener := newNoticeListener()
	envoy := httptest.NewServer(listener)
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	key := cfg.Project + "-1425"
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.AgentToken(project, key, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-doc", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, PlanVersion: 1, Task: "a", BlockText: "Port one part.", State: inputState,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
			{Issue: key, Generation: 1, PlanVersion: 1, Task: "d", BlockText: "Review the port.", Needs: []string{"a"}, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
			{Issue: key, Generation: 1, Task: "d", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, 1, "a", "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"); err != nil {
			return err
		}
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "d", time.Now().UTC()); err != nil {
			return err
		}
		if err := records.KeepWaitedStart(ctx, tx, key, 1, "d",
			record.WaitedStart{StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: "Continue with the saved review brief."}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('task_branch', $1, '{"generation":1,"task":"d","attempt":1}'::jsonb, 0, now(), '')`, key); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed task d of %s waiting for its join as legion-v34.1.0 left it: %v", key, err)
	}
	seedWorkflowTreeIn(t, st, project, startedAgainIssue(cfg, key, key, phase.Reviewing))
	if got := textRows(t, pool, `select version || ' ' || source from issue_plans where issue = $1 order by version`, key); !slices.Equal(got, []string{"1 owner"}) {
		t.Fatalf("the plan versions of %s = %q, want only the architect's version 1", key, got)
	}
	if pull != "" {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			d, _ := stored.TaskOf("d")
			branch, err := records.AssignTaskBranch(ctx, tx, d.ID)
			if err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Task: "d", Generation: 1,
				Repo: startedAgainRepo, Number: 47, Branch: branch, Base: "main", HeadSHA: "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0",
				Failing: []string{}, Cancelled: []string{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
		}); err != nil {
			t.Fatalf("record the pull request legion-v34.1.0 opened for task d of %s: %v", key, err)
		}
	}
	recordOutboxWrites(t, pool)

	told := "task d of " + key + " was stopped before its step 1"
	received := func() int {
		t.Helper()
		n := 0
		for _, published := range listener.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
			if kind, reason := decodeNotice(t, published.Payload); kind == "task-stopped" && strings.Contains(reason, told) {
				n++
			}
		}
		return n
	}
	booted := func(boot int) {
		t.Helper()
		testwait.Eventually(t, "boot "+strconv.Itoa(boot)+" to apply its fact", func() bool {
			return len(textRows(t, pool, `select event_id from processed_events where source = 'daemon' and event_id like $1`, "boot:"+cfg.Project+":%")) == boot
		})
	}
	firstLogs, firstAt := &syncBuffer{}, time.Now()
	first := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(firstLogs, nil)))
	booted(1)
	if pull == "holds" {
		startsSettled(t, pool, key, firstLogs, firstAt, "first")
	}
	first.stop()
	rebindHeldPorts(t, &cfg)
	if pull == "holds" {
		if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"running"}) {
			t.Fatalf("task d stands %q after the first boot, want running: its open pull request's head holds its input, so its branch was prepared", got)
		}
		if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 0 {
			t.Fatalf("the first boot queued %d task-stopped notices, want none", len(stopped))
		}
		if launched := launchesOf(rt, reviewer); len(launched) != 1 {
			t.Fatalf("the first boot launched d's reviewer %d times, want once: it starts on the prepared branch", len(launched))
		}
		return
	}
	if got := textRows(t, pool, `select concat_ws(' ', (select count(*) from schema_version where version = 20261224031758),
		(select count(*) from task_branch_rows_removed where issue = $1), (select count(*) from outbox where issue = $1 and kind = 'task_branch'))`, key); !slices.Equal(got, []string{"1 1 0"}) {
		t.Fatalf("after the first boot the task-preparation migration, d's kept branch row and its queued ones = %q, want \"1 1 0\": the boot upgrades the legion-v34.1.0 store", got)
	}
	if !inputPassed {
		if got := textRows(t, pool, `select state || ' ' || step_wait from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"running join"}) {
			t.Fatalf("task d stands %q after the first boot, want still running and waiting for its join: its input a has not passed", got)
		}
		passInput(t, ctx, pool, records, cfg, key)
	}
	if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"stopped"}) {
		t.Fatalf("task d stands %q once its input a passed, want stopped: nobody joined a into its branch, and no step of it before step 1 does", got)
	}
	if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 1 {
		t.Fatalf("the task-stopped notices queued once a passed = %d, want one", len(stopped))
	}
	for boot := 2; boot <= 3; boot++ {
		d := startDaemon(t, cfg, o)
		booted(boot)
		testwait.Eventually(t, "the architect to receive the stop of task d", func() bool { return received() > 0 })
		testwait.Eventually(t, "boot "+strconv.Itoa(boot)+"'s outbox to hold no notice of "+key, func() bool {
			return len(textRows(t, pool, `select id::text from outbox where issue = $1 and kind = 'notice'`, key)) == 0
		})
		d.stop()
		rebindHeldPorts(t, &cfg)
		if n := received(); n != 1 {
			t.Fatalf("the architect received the stop of task d %d times after boot %d, want once", n, boot)
		}
		if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 1 {
			t.Fatalf("the task-stopped notices queued after boot %d = %d, want still one", boot, len(stopped))
		}
		if launched := launchesOf(rt, reviewer); len(launched) != 0 {
			t.Fatalf("boot %d launched d's reviewer %d times, want none", boot, len(launched))
		}
	}
}

func passInput(t *testing.T, ctx context.Context, pool *store.Pool, records *record.Postgres, cfg config.Config, key string) {
	t.Helper()
	const head = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
	var inspector claim.Token
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if run.Ref.Task().String() == "a" && run.Role == claim.RoleReviewer {
				inspector = run.Claim
			}
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		branch, err := records.AssignTaskBranch(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Task: "a", Generation: 1,
			Repo: startedAgainRepo, Number: 46, Branch: branch, Base: "main", HeadSHA: head, Failing: []string{}, Cancelled: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatalf("record the pull request of task a of %s: %v", key, err)
	}
	if inspector == "" {
		t.Fatalf("after the first boot %s holds no open run of a's reviewer; its runs are %q", key,
			textRows(t, pool, `select row(task, kind, place, run, claim)::text from step_starts where issue = $1 order by task, kind, place, starts`, key))
	}
	const reviewApp = "legion-review[bot]"
	engineCfg := engineConfig(cfg, reviewApp, nil)
	engineCfg.Repositories = testRepositories
	engine := workflow.New(records, engineCfg, quietLogger(), workflowtest.Core)
	applyFact(t, pool, "github", "review:"+key+":a", intake.PullRequestReview{Repo: startedAgainRepo, Number: 46, State: "approved",
		CommitID: head, HeadSHA: head, Author: reviewApp, Body: "Approved.", Submitted: &record.SubmittedReview{Claim: inspector, Head: head}}, engine)
	if got := textRows(t, pool, `select row(state, running_kind, position, passed_head)::text from plan_tasks
		where issue = $1 and generation = 1 and task = 'a'`, key); len(got) != 1 || strings.HasPrefix(got[0], "(running,") {
		t.Fatalf("task a stands %q after its approval, want its last step passed", got)
	}
}
