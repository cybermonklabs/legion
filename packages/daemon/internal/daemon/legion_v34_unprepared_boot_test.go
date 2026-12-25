package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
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

func TestABegunTaskThatMustStopIsToldToItsArchitectOnceAcrossABoot(t *testing.T) {
	t.Parallel()
	for _, c := range []joinedCase{
		{name: "its input passes after the upgrade", db: "after"},
		{name: "its input passed before the upgrade", db: "before", inputPassed: true},
		{name: "control: its open pull request's head lacks its input", db: "lacks", inputPassed: true, pull: pullRow},
		{name: "its open pull request's head cannot be read", db: "unreadable", inputPassed: true, pull: pullRow, unreadable: true},
		{name: "mixed ancestry: its pull request holds r but not i", db: "mixed", inputPassed: true, chain: true, pull: pullRow,
			holds: []string{"r", "work:r"}, missing: "i"},
		{name: "mixed ancestry: its pull request holds r and i but not r's work head", db: "mixedwork", inputPassed: true, chain: true,
			pull: pullRow, holds: []string{"r", "i"}, missing: "work:r"},
		{name: "several open pull requests on its branch", db: "several", inputPassed: true, chain: true, pull: pullSeveral,
			holds: []string{"r", "work:r", "i"}},
		{name: "no pull request anywhere", db: "nopull", inputPassed: true, chain: true, pull: pullNoneListed},
		{name: "an empty saved snapshot", db: "empty", inputPassed: true, noPassedHead: true, pull: pullRow},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			begunTaskStops(t, c)
		})
	}
}

func TestATaskAnEarlierReleaseJoinedAndOpenedThePullRequestOfStartsAsPrepared(t *testing.T) {
	t.Parallel()
	for _, c := range []joinedCase{
		{name: "its open pull request's head holds the full saved snapshot", db: "full", pull: pullRow},
		{name: "a pull request opened on GitHub but never recorded", db: "listed", pull: pullListed},
		{name: "its saved start names another pull request", db: "saved", pull: pullRowAndSaved40},
		{name: "a first start", db: "first", pull: pullRow, first: true},
		{name: "a closed pull request in the store and an open one on GitHub", db: "closedlisted", pull: pullClosedListed},
	} {
		c.inputPassed, c.chain, c.holds, c.prepared = true, true, []string{"r", "work:r", "i"}, true
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			begunTaskStops(t, c)
		})
	}
}

const (
	joinedPullHead = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
	inputAHead     = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
	inputIHead     = "1111111111111111111111111111111111111111"
	inputRHead     = "2222222222222222222222222222222222222222"
	inputRWorkHead = "3333333333333333333333333333333333333333"
)

type joinedPull int

const (
	pullNone joinedPull = iota
	pullRow
	pullListed
	pullRowAndSaved40
	pullClosedListed
	pullSeveral
	pullNoneListed
)

func (p joinedPull) openRow() bool { return p == pullRow || p == pullRowAndSaved40 }

func (p joinedPull) branchless() bool {
	return p == pullListed || p == pullSeveral || p == pullNoneListed
}

func (p joinedPull) listing() int {
	switch p {
	case pullListed, pullClosedListed:
		return 1
	case pullSeveral:
		return 2
	}
	return 0
}

type joinedCase struct {
	name, db, missing                                             string
	inputPassed, chain, unreadable, first, prepared, noPassedHead bool
	pull                                                          joinedPull
	holds                                                         []string
}

func (c joinedCase) snapshot() map[string]string {
	if c.noPassedHead {
		return map[string]string{}
	}
	if c.chain {
		return map[string]string{"r": inputRHead, "work:r": inputRWorkHead, "i": inputIHead}
	}
	return map[string]string{"a": inputAHead}
}

type joinedGitHub struct {
	heads      map[string]string
	holds      []string
	listing    int
	unreadable bool
	branchOf   func() string
	mu         sync.Mutex
	compared   []string
	looked     []string
	faults     []string
}

func (g *joinedGitHub) fault(format string, args ...any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.faults = append(g.faults, fmt.Sprintf(format, args...))
}

func (g *joinedGitHub) read() (looked, compared, faults []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.looked), slices.Clone(g.compared), slices.Clone(g.faults)
}

func (g *joinedGitHub) pullJSON(number int, state, head string) string {
	branch := g.branchOf()
	return fmt.Sprintf(`{"number":%d,"state":%q,"draft":false,"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},`+
		`"base":{"ref":"main","sha":%q,"repo":{"full_name":%q}}}`, number, state, branch, head, startedAgainRepo, branchBaseCommit, startedAgainRepo)
}

func (g *joinedGitHub) handle(w http.ResponseWriter, r *http.Request) {
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
	rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.SplitN(rest, "/", 3)
	if !isRepository || len(parts) < 2 || r.Method != http.MethodGet {
		notFound()
		return
	}
	repo, tail := parts[0]+"/"+parts[1], ""
	if len(parts) == 3 {
		tail = parts[2]
	}
	switch {
	case strings.HasPrefix(tail, "compare/"):
		base, head, ok := strings.Cut(strings.TrimPrefix(tail, "compare/"), "...")
		key := ""
		for id, input := range g.heads {
			if input == base {
				key = id
			}
		}
		if repo != startedAgainRepo || !ok || head != joinedPullHead || key == "" {
			g.fault("compare on %s: %s", repo, tail)
			notFound()
			return
		}
		g.mu.Lock()
		g.compared = append(g.compared, key)
		g.mu.Unlock()
		if g.unreadable {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		status := "diverged"
		if slices.Contains(g.holds, key) {
			status = "ahead"
		}
		_, _ = io.WriteString(w, `{"status":"`+status+`","ahead_by":1}`)
	case tail == "":
		_, _ = io.WriteString(w, `{"full_name":"`+repo+`","default_branch":"main"}`)
	case tail == "git/ref/heads/main":
		_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
	case tail == "pulls":
		query := r.URL.Query()
		owner, branch, _ := strings.Cut(query.Get("head"), ":")
		ours := g.branchOf()
		if branch == "" || branch != ours {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		if repo != startedAgainRepo || owner != strings.Split(startedAgainRepo, "/")[0] || query.Get("state") != "open" {
			g.fault("pull requests of %s on %s: %s", ours, repo, r.URL.RawQuery)
			notFound()
			return
		}
		g.mu.Lock()
		g.looked = append(g.looked, branch)
		g.mu.Unlock()
		listed := []string{}
		for n := range g.listing {
			listed = append(listed, g.pullJSON(47+n, "open", joinedPullHead))
		}
		_, _ = io.WriteString(w, "["+strings.Join(listed, ",")+"]")
	case tail == "pulls/47":
		_, _ = io.WriteString(w, g.pullJSON(47, "open", joinedPullHead))
	case tail == "pulls/40":
		_, _ = io.WriteString(w, g.pullJSON(40, "closed", "4040404040404040404040404040404040404040"))
	default:
		notFound()
	}
}

func TestTheJoinedPullFakeRecordsEveryRequestACaseDoesNotExpect(t *testing.T) {
	t.Parallel()
	c := joinedCase{chain: true}
	github := &joinedGitHub{heads: c.snapshot(), holds: []string{"r", "work:r", "i"}, listing: 1, branchOf: func() string { return "task-d" }}
	server := httptest.NewServer(http.HandlerFunc(github.handle))
	t.Cleanup(server.Close)
	get := func(path string) {
		t.Helper()
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = response.Body.Close()
	}
	get("/repos/" + startedAgainRepo + "/compare/" + inputRHead + "..." + joinedPullHead + "?per_page=1")
	if _, compared, faults := github.read(); len(faults) != 0 || !slices.Equal(compared, []string{"r"}) {
		t.Fatalf("a valid compare recorded faults %q and compares %q, want no fault and one compare of r", faults, compared)
	}
	for _, path := range []string{
		"/repos/" + startedAgainRepo + "/compare/" + joinedPullHead + "..." + inputRHead,
		"/repos/" + startedAgainRepo + "/compare/" + inputRHead + "...4040404040404040404040404040404040404040",
		"/repos/" + startedAgainRepo + "/compare/" + inputAHead + "..." + joinedPullHead,
		"/repos/acme/gadgets/compare/" + inputRHead + "..." + joinedPullHead,
		"/repos/acme/gadgets/pulls?head=acme:task-d&state=open",
		"/repos/" + startedAgainRepo + "/pulls?head=acme:task-d&state=closed",
	} {
		_, _, earlier := github.read()
		before := len(earlier)
		get(path)
		if _, _, faults := github.read(); len(faults) != before+1 {
			t.Errorf("GET %s recorded %d new faults, want one", path, len(faults)-before)
		}
	}
}

func begunTaskStops(t *testing.T, c joinedCase) {
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == bootFixtureLastMigration })
	if cut < 0 {
		t.Fatalf("no embedded migration has version %d, the newest of legion-v34.1.0", bootFixtureLastMigration)
	}
	dsn := testdb.Database(t, "legion_v34_joined_"+c.db)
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
	var github *joinedGitHub
	if c.pull != pullNone {
		github = &joinedGitHub{heads: c.snapshot(), holds: c.holds, listing: c.pull.listing(), unreadable: c.unreadable}
		o.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: github.handle})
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
		inputState := record.TaskRunning
		if c.inputPassed {
			inputState = record.TaskDone
		}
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
		passed := map[string]string{"a": inputAHead}
		if c.noPassedHead {
			passed = map[string]string{}
		}
		if c.chain {
			tasks = []record.PlanTask{
				{Issue: key, Generation: 1, PlanVersion: 1, Task: "i", BlockText: "Port one part.", State: record.TaskDone,
					Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				{Issue: key, Generation: 1, PlanVersion: 1, Task: "r", BlockText: "Read the port.", Needs: []string{"i"}, State: record.TaskDone,
					Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				{Issue: key, Generation: 1, PlanVersion: 1, Task: "d", BlockText: "Review the port.", Needs: []string{"r"}, State: record.TaskRunning,
					Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			}
			steps = []record.PlanStep{
				{Issue: key, Generation: 1, Task: "i", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Issue: key, Generation: 1, Task: "r", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer"},
				{Issue: key, Generation: 1, Task: "d", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
			}
			passed = map[string]string{"i": inputIHead, "r": inputRHead}
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for id, head := range passed {
			if err := records.SetPassedHead(ctx, tx, key, 1, id, head); err != nil {
				return err
			}
		}
		if c.chain {
			if err := records.SetJoinedHeads(ctx, tx, key, 1, "r", inputRWorkHead, map[string]string{"i": inputIHead}); err != nil {
				return err
			}
		}
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "d", time.Now().UTC()); err != nil {
			return err
		}
		saved := record.WaitedStart{StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: "Continue with the saved review brief."}
		switch {
		case c.first:
			saved = record.WaitedStart{StepWaitFrom: phase.Reviewing, StartFirst: true}
		case c.pull == pullRowAndSaved40:
			saved.StartPull = record.PullRequestSnapshot{Known: true, Repo: startedAgainRepo, Number: 40}
		}
		if err := records.KeepWaitedStart(ctx, tx, key, 1, "d", saved); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('task_branch', $1, '{"generation":1,"task":"d","attempt":1}'::jsonb, 0, now(), '')`, key)
		return err
	}); err != nil {
		t.Fatalf("seed task d of %s waiting for its join as legion-v34.1.0 left it: %v", key, err)
	}
	seedWorkflowTreeIn(t, st, project, startedAgainIssue(cfg, key, key, phase.Reviewing))
	if got := textRows(t, pool, `select version || ' ' || source from issue_plans where issue = $1 order by version`, key); !slices.Equal(got, []string{"1 owner"}) {
		t.Fatalf("the plan versions of %s = %q, want only the architect's version 1", key, got)
	}
	dBranch := func() string {
		got := textRows(t, pool, `select branch from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key)
		if len(got) != 1 {
			return ""
		}
		return got[0]
	}
	taskBranch := claim.TaskBranch(key, "d")
	if github != nil {
		github.branchOf = func() string { return taskBranch }
	}
	if github != nil {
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
			if branch != taskBranch {
				return fmt.Errorf("d's seeded branch is %q, want %q", branch, taskBranch)
			}
			if !c.pull.branchless() {
				put := func(number int, state record.PullRequestState, head string) error {
					return records.PutPullRequest(ctx, tx, record.PullRequest{State: state, Issue: key, Task: "d", Generation: 1,
						Repo: startedAgainRepo, Number: number, Branch: branch, Base: "main", HeadSHA: head,
						Failing: []string{}, Cancelled: []string{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
				}
				if c.pull == pullRowAndSaved40 || c.pull == pullClosedListed {
					if err := put(40, record.PullRequestClosed, "4040404040404040404040404040404040404040"); err != nil {
						return err
					}
				}
				if c.pull.openRow() {
					return put(47, record.PullRequestOpen, joinedPullHead)
				}
				return nil
			}
			return nil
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
	noFault := func() {
		t.Helper()
		if github == nil {
			return
		}
		if _, _, faults := github.read(); len(faults) != 0 {
			t.Fatalf("the daemon sent GitHub requests the case does not expect: %q", faults)
		}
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
	if c.prepared {
		startsSettled(t, pool, key, firstLogs, firstAt, "first")
	}
	first.stop()
	rebindHeldPorts(t, &cfg)
	noFault()
	if github != nil && c.inputPassed {
		looked, compared, _ := github.read()
		if c.pull.openRow() {
			if len(looked) != 0 {
				t.Fatalf("the daemon looked up the open pull requests of d's branch %d times (%q), want none: d's stored row is open with a head", len(looked), looked)
			}
		} else {
			if len(looked) == 0 {
				t.Fatalf("the daemon never looked up the open pull requests of d's branch, want it to: d has no open stored row")
			}
			if branch := dBranch(); !slices.Equal(slices.Compact(slices.Clone(looked)), []string{taskBranch}) || branch != taskBranch || branch == claim.IssueBranch(key) {
				t.Fatalf("the daemon looked up the pull requests of %q; d holds %q and the issue branch is %q: want d's own branch, distinct from the issue branch",
					looked, branch, claim.IssueBranch(key))
			}
		}
		savedInputs := map[string]string{}
		if got := textRows(t, pool, `select joined_inputs::text from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); len(got) != 1 ||
			json.Unmarshal([]byte(got[0]), &savedInputs) != nil || !maps.Equal(savedInputs, c.snapshot()) {
			t.Fatalf("d's saved inputs after the first boot = %q, want %v", got, c.snapshot())
		}
		if c.missing != "" && !slices.Contains(compared, c.missing) {
			t.Fatalf("the daemon compared %q, want %s among them: its head is the one the pull request lacks", compared, c.missing)
		}
		if strings.Contains(firstLogs.String(), "could not be read") && !c.unreadable {
			t.Fatalf("the first boot logged a failed GitHub read: %s", firstLogs.String())
		}
		if (c.pull == pullSeveral || c.pull == pullNoneListed || c.noPassedHead) && len(compared) != 0 {
			t.Fatalf("the daemon compared %q, want no compare: no pull request was selected or nothing was saved to compare", compared)
		}
	}
	if c.prepared {
		if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"running"}) {
			t.Fatalf("task d stands %q after the first boot, want running: its open pull request's head holds every saved input, so its branch was prepared", got)
		}
		if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 0 {
			t.Fatalf("the first boot queued %d task-stopped notices, want none", len(stopped))
		}
		if launched := launchesOf(rt, reviewer); len(launched) != 1 {
			t.Fatalf("the first boot launched d's reviewer %d times, want once: it starts on the prepared branch", len(launched))
		}
		_, compared, _ := github.read()
		slices.Sort(compared)
		if want := slices.Sorted(maps.Keys(c.snapshot())); !slices.Equal(compared, want) {
			t.Fatalf("the daemon compared %q with the pull request head, want each saved input once: %q", compared, want)
		}
		if got := textRows(t, pool, `select concat_ws(' ', given_pull_known::text, given_pull_repo, given_pull_number) from step_starts
			where issue = $1 and task = 'd' order by starts desc limit 1`, key); !slices.Equal(got, []string{"true " + startedAgainRepo + " 47"}) {
			t.Fatalf("d's reviewer run was given the pull request %q, want %s#47, the one whose head the daemon checked", got, startedAgainRepo)
		}
		var own *record.PullRequest
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			d, _ := stored.TaskOf("d")
			own, err = records.PullRequestRowOfTask(ctx, tx, d.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if own == nil || own.Number != 47 || own.State != record.PullRequestOpen || own.HeadSHA != joinedPullHead || own.Branch != dBranch() {
			t.Fatalf("d's own pull request after the first boot = %+v, want #47 open at %s on %s", own, joinedPullHead, dBranch())
		}
		if c.first {
			text := textRows(t, pool, `select entry_task from step_starts where issue = $1 and task = 'd' order by starts desc limit 1`, key)
			if len(text) != 1 || !strings.Contains(text[0], "Pull request: "+startedAgainRepo+"#47") {
				t.Fatalf("d's reviewer was started with the brief %q, want it to name %s#47", text, startedAgainRepo)
			}
		}
		return
	}
	if got := textRows(t, pool, `select concat_ws(' ', (select count(*) from schema_version where version = 20261224031758),
		(select count(*) from task_branch_rows_removed where issue = $1), (select count(*) from outbox where issue = $1 and kind = 'task_branch'))`, key); !slices.Equal(got, []string{"1 1 0"}) {
		t.Fatalf("after the first boot the task-preparation migration, d's kept branch row and its queued ones = %q, want \"1 1 0\": the boot upgrades the legion-v34.1.0 store", got)
	}
	if !c.inputPassed {
		if got := textRows(t, pool, `select state || ' ' || step_wait from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"running join"}) {
			t.Fatalf("task d stands %q after the first boot, want still running and waiting for its join: its input a has not passed", got)
		}
		passInput(t, ctx, pool, records, cfg, key)
	}
	if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"stopped"}) {
		t.Fatalf("task d stands %q once its input passed, want stopped: nobody joined its inputs into its branch, and no step of it before step 1 does", got)
	}
	if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 1 {
		t.Fatalf("the task-stopped notices queued once its input passed = %d, want one", len(stopped))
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
		noFault()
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
