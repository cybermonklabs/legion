package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
		if err := tx.SendBatch(ctx, given).Close(); err != nil {
			return err
		}
		return seedV34TaskBranch(ctx, tx, key, "e", claim.TaskBranch(key, "e"))
	}); err != nil {
		t.Fatalf("seed the plan of %s as legion-v34.1.0 left it: %v", key, err)
	}
	seedV34ReviewingTree(t, st, project, startedAgainIssue(cfg, key, key, phase.Reviewing))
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

	requireV34Store(t, pool)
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

func seedV34ReviewingTree(t *testing.T, st *store.Store, project string, root record.Issue) {
	t.Helper()
	ctx := t.Context()
	records := record.NewStore()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutStanding(ctx, tx, root, record.PhaseCopy{Phase: root.Phase}); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("record the v34 issue and slot of %s: %v", root.Key, err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, project, root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the v34 lifecycle of %s: %v", root.Key, err)
	}
}

func seedV34TaskBranch(ctx context.Context, tx pgx.Tx, issue, task, branch string) error {
	written, err := tx.Exec(ctx, `with given as (
			update plan_tasks set branch = $3 where issue = $1 and generation = 1 and task = $2 returning issue, generation, branch)
		insert into plan_branches (issue, generation, branch) select issue, generation, branch from given`, issue, task, branch)
	if err != nil {
		return fmt.Errorf("record the v34 branch of task %s of %s: %w", task, issue, err)
	}
	if written.RowsAffected() != 1 {
		return fmt.Errorf("record the v34 branch of task %s of %s: the plan holds no such task", task, issue)
	}
	return nil
}

func requireV34Store(t *testing.T, pool *store.Pool) {
	t.Helper()
	var latest int64
	var carriedAttestations bool
	err := pool.QueryRow(t.Context(), `select (select max(version) from schema_version), exists (
		select 1 from pg_attribute where attrelid = 'issue_plans'::regclass
		and attname = 'carried_task_attestations' and not attisdropped)`).Scan(&latest, &carriedAttestations)
	if err != nil {
		t.Fatalf("read the store's schema before the first boot: %v", err)
	}
	const releaseMigration = 20261223125516
	if latest != releaseMigration || carriedAttestations {
		t.Fatalf("the store before the first boot has last migration %d and carried_task_attestations present = %t; want legion-v34.1.0 at %d without that column",
			latest, carriedAttestations, releaseMigration)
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

// A task that began under legion-v34.1.0, waiting for a join nobody prepares, is preserved by the
// upgrade: it keeps its saved start, runs its own step across every boot, and the architect is told
// nothing. The upgrade preserves a running agent's attempt (R20), so no reading of the records makes
// it stop.
func TestABegunTaskWaitingForAJoinIsPreservedAcrossTheUpgrade(t *testing.T) {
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
		{name: "several open rows in the store", db: "severalrows", inputPassed: true, chain: true, pull: pullSeveralRows,
			holds: []string{"r", "work:r", "i"}},
		{name: "an open row an earlier generation recorded", db: "oldgen", inputPassed: true, chain: true, pull: pullEarlierGeneration,
			holds: []string{"r", "work:r", "i"}},
		{name: "an open row with no head", db: "headless", inputPassed: true, chain: true, pull: pullHeadless,
			holds: []string{"r", "work:r", "i"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			begunTaskPreserved(t, c)
		})
	}
}

func TestATaskAnEarlierReleaseJoinedAndOpenedThePullRequestOfStartsAsPrepared(t *testing.T) {
	t.Parallel()
	for _, c := range []joinedCase{
		{name: "its open pull request's head holds the full saved snapshot", db: "full", pull: pullRow, rollback: true},
		{name: "a pull request opened on GitHub but never recorded", db: "listed", pull: pullListed},
		{name: "its saved start names another pull request", db: "saved", pull: pullRowAndSaved40},
		{name: "a first start", db: "first", pull: pullRow, first: true},
		{name: "a closed pull request in the store and an open one on GitHub", db: "closedlisted", pull: pullClosedListed},
		{name: "a merged row hides the open one", db: "mergedopen", pull: pullMergedHidesOpen},
	} {
		c.inputPassed, c.chain, c.holds, c.prepared = true, true, []string{"r", "work:r", "i"}, true
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			begunTaskPreserved(t, c)
		})
	}
}

const (
	joinedPullHead = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
	closedPullHead = "4040404040404040404040404040404040404040"
	mergedPullHead = "3939393939393939393939393939393939393939"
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
	pullSeveralRows
	pullEarlierGeneration
	pullHeadless
	pullMergedHidesOpen
)

type joinedRows []joinedRow

type joinedRow struct {
	number     int
	state      record.PullRequestState
	head       string
	generation int64
}

// openRow is the shape where the store already holds one open row of the task, with a head, at the
// issue's generation: those cases make no lookup, and every other shape makes one.
func (p joinedPull) openRow() bool {
	switch p {
	case pullRow, pullRowAndSaved40, pullSeveralRows:
		return true
	}
	return false
}

// rowsOf gives the pull request rows the store holds for d before the first boot.
// byNumber gives the fake the state and head of each row the store holds, so that a read of one by
// number answers what the store says, and a number no case seeded answers as open.
func (rows joinedRows) byNumber() map[int]joinedRow {
	named := map[int]joinedRow{}
	for _, row := range rows {
		named[row.number] = row
	}
	return named
}

func (p joinedPull) rowsOf() joinedRows {
	switch p {
	case pullRow:
		return joinedRows{{47, record.PullRequestOpen, joinedPullHead, 1}}
	case pullRowAndSaved40:
		return joinedRows{{40, record.PullRequestClosed, closedPullHead, 1}, {47, record.PullRequestOpen, joinedPullHead, 1}}
	case pullClosedListed:
		return joinedRows{{40, record.PullRequestClosed, closedPullHead, 1}}
	case pullSeveralRows:
		return joinedRows{{47, record.PullRequestOpen, joinedPullHead, 1}, {48, record.PullRequestOpen, joinedPullHead, 1}}
	case pullEarlierGeneration:
		return joinedRows{{47, record.PullRequestOpen, joinedPullHead, 0}}
	case pullHeadless:
		return joinedRows{{47, record.PullRequestOpen, "", 1}}
	case pullMergedHidesOpen:
		// The store holds d's merged pull request as its own and no open one, so the lookup discovers
		// #47 on GitHub. The task-wide selector prefers the merged-as-own row over the one just
		// recorded, which is why the daemon reads the recorded row back by its number.
		return joinedRows{{39, record.PullRequestMerged, mergedPullHead, 1}}
	}
	return nil
}

// startsOn gives the number the case's task must start on, or zero where it must stop.
func (p joinedPull) startsOn() int {
	switch p {
	case pullSeveralRows, pullEarlierGeneration:
		return 0
	}
	return 47
}

func (p joinedPull) branchless() bool {
	return p == pullListed || p == pullSeveral || p == pullNoneListed
}

func (p joinedPull) listing() int {
	switch p {
	case pullListed, pullClosedListed, pullMergedHidesOpen:
		return 1
	case pullSeveral:
		return 2
	}
	return 0
}

type joinedCase struct {
	name, db, missing                                                       string
	inputPassed, chain, unreadable, first, prepared, noPassedHead, rollback bool
	pull                                                                    joinedPull
	holds                                                                   []string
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
	t            *testing.T
	repo         string
	heads        map[string]string
	holds        []string
	listing      int
	unreadable   bool
	expectFaults bool
	rows         map[int]joinedRow
	branchOf     func() string
	mu           sync.Mutex
	compared     []string
	looked       []string
	faults       []string
}

func (g *joinedGitHub) fault(format string, args ...any) {
	recorded := fmt.Sprintf(format, args...)
	g.mu.Lock()
	g.faults = append(g.faults, recorded)
	g.mu.Unlock()
	if !g.expectFaults {
		g.t.Errorf("the daemon sent GitHub a request this case does not expect: %s", recorded)
	}
}

// joinedPaths holds every path shape the daemon legitimately reads while a case runs: the ones its
// prepared check makes, and the ones the reviewer's own run makes once it starts. A path outside it
// is a fault, so a check that reaches GitHub by a way the case does not describe fails the case.
var joinedPaths = []*regexp.Regexp{
	regexp.MustCompile(`^$`),
	regexp.MustCompile(`^compare/[^/]+$`),
	regexp.MustCompile(`^pulls$`),
	regexp.MustCompile(`^pulls/[0-9]+$`),
	regexp.MustCompile(`^pulls/[0-9]+/(reviews|files|commits|requested_reviewers|merge)$`),
	regexp.MustCompile(`^issues/[0-9]+(/(comments|labels|timeline))?$`),
	regexp.MustCompile(`^git/ref/heads/.+$`),
	regexp.MustCompile(`^git/(refs|commits/.+|trees/.+|blobs/.+)$`),
	regexp.MustCompile(`^commits/[^/]+(/(check-runs|status|statuses|pulls))?$`),
	regexp.MustCompile(`^branches/.+$`),
	regexp.MustCompile(`^contents/.*$`),
	regexp.MustCompile(`^check-runs(/.*)?$`),
	regexp.MustCompile(`^actions/runs(/.*)?$`),
	regexp.MustCompile(`^collaborators(/.*)?$`),
	regexp.MustCompile(`^activity$`),
}

func joinedPathAllowed(method, tail string) bool {
	if method == http.MethodPost && tail == "git/refs" {
		return true
	}
	if method != http.MethodGet {
		return false
	}
	return slices.ContainsFunc(joinedPaths, func(shape *regexp.Regexp) bool { return shape.MatchString(tail) })
}

func (g *joinedGitHub) read() (looked, compared, faults []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.looked), slices.Clone(g.compared), slices.Clone(g.faults)
}

func (g *joinedGitHub) pullJSON(number int, state, head string) string {
	branch := g.branchOf()
	return fmt.Sprintf(`{"number":%d,"state":%q,"draft":false,"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},`+
		`"base":{"ref":"main","sha":%q,"repo":{"full_name":%q}}}`, number, state, branch, head, g.repo, branchBaseCommit, g.repo)
}

func (g *joinedGitHub) handle(w http.ResponseWriter, r *http.Request) {
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
	rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.SplitN(rest, "/", 3)
	if !isRepository || len(parts) < 2 {
		g.fault("%s %s", r.Method, r.URL.Path)
		notFound()
		return
	}
	repo, tail := parts[0]+"/"+parts[1], ""
	if len(parts) == 3 {
		tail = parts[2]
	}
	if repo != g.repo || !joinedPathAllowed(r.Method, tail) {
		g.fault("%s %s", r.Method, r.URL.Path)
		notFound()
		return
	}
	if r.Method == http.MethodPost {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"Reference already exists"}`)
		return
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
		if !ok || head != joinedPullHead || key == "" {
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
		if owner != strings.Split(g.repo, "/")[0] || query.Get("state") != "open" {
			// The filter's owner is the one the serving repository has. A listing under the old owner of
			// a transferred repository lists nothing on GitHub, which is the fault item 5 names.
			g.fault("pull requests on %s: %s", repo, r.URL.RawQuery)
			notFound()
			return
		}
		if branch != g.branchOf() {
			// another branch of the same issue: the daemon reads those while a case runs, and the
			// case describes none of them, so the answer is empty and nothing is counted.
			_, _ = io.WriteString(w, "[]")
			return
		}
		g.mu.Lock()
		g.looked = append(g.looked, repo+" "+branch)
		g.mu.Unlock()
		listed := []string{}
		for n := range g.listing {
			listed = append(listed, g.pullJSON(47+n, "open", joinedPullHead))
		}
		_, _ = io.WriteString(w, "["+strings.Join(listed, ",")+"]")
	case strings.HasPrefix(tail, "pulls/"):
		number, err := strconv.Atoi(strings.TrimPrefix(tail, "pulls/"))
		if err != nil {
			g.fault("%s %s", r.Method, r.URL.Path)
			notFound()
			return
		}
		state, head := "open", joinedPullHead
		if row, named := g.rows[number]; named {
			state, head = string(row.state), row.head
		}
		_, _ = io.WriteString(w, g.pullJSON(number, state, head))
	default:
		notFound()
	}
}

func TestTheJoinedPullFakeRecordsEveryRequestACaseDoesNotExpect(t *testing.T) {
	t.Parallel()
	c := joinedCase{chain: true}
	github := &joinedGitHub{t: t, repo: startedAgainRepo, expectFaults: true, heads: c.snapshot(), holds: []string{"r", "work:r", "i"}, listing: 1,
		branchOf: func() string { return "task-d" }}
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
	send := func(method, path string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_ = response.Body.Close()
	}
	get("/repos/" + startedAgainRepo + "/compare/" + inputRHead + "..." + joinedPullHead + "?per_page=1")
	send(http.MethodPost, "/repos/"+startedAgainRepo+"/git/refs")
	// Another branch of the same repository is read while a case runs, by the architect's own task and
	// by the reviewer once it starts, so the fake answers it empty and counts neither a fault nor a
	// lookup of d's branch.
	get("/repos/" + startedAgainRepo + "/pulls?head=acme:task-other&state=open")
	if looked, _, faults := github.read(); len(faults) != 0 || len(looked) != 0 {
		t.Fatalf("a listing of another branch recorded faults %q and lookups %q, want neither", faults, looked)
	}
	if _, compared, faults := github.read(); len(faults) != 0 || !slices.Equal(compared, []string{"r"}) {
		t.Fatalf("a valid compare and a branch creation recorded faults %q and compares %q, want no fault and one compare of r", faults, compared)
	}
	for _, unexpected := range []struct{ method, path string }{
		{http.MethodGet, "/repos/" + startedAgainRepo + "/compare/" + joinedPullHead + "..." + inputRHead},
		{http.MethodGet, "/repos/" + startedAgainRepo + "/compare/" + inputRHead + "...4040404040404040404040404040404040404040"},
		{http.MethodGet, "/repos/" + startedAgainRepo + "/compare/" + inputAHead + "..." + joinedPullHead},
		{http.MethodGet, "/repos/acme/gadgets/compare/" + inputRHead + "..." + joinedPullHead},
		{http.MethodGet, "/repos/acme/gadgets/pulls?head=acme:task-d&state=open"},
		{http.MethodGet, "/repos/" + startedAgainRepo + "/pulls?head=acme:task-d&state=closed"},
		{http.MethodGet, "/repos/" + startedAgainRepo + "/pulls?head=other:task-d&state=open"},
		{http.MethodGet, "/repos/" + startedAgainRepo + "/pulls?state=open"},
		{http.MethodGet, "/repos/acme/gadgets/pulls/47"},
		{http.MethodPut, "/repos/" + startedAgainRepo + "/pulls/47"},
		{http.MethodGet, "/repos/" + startedAgainRepo + "/secrets/every"},
	} {
		_, _, earlier := github.read()
		before := len(earlier)
		send(unexpected.method, unexpected.path)
		if _, _, faults := github.read(); len(faults) != before+1 {
			t.Errorf("%s %s recorded %d new faults, want one", unexpected.method, unexpected.path, len(faults)-before)
		}
	}
}

// JSON renders a SQL NULL and a JSONB null alike; a retry replaces only SQL NULL.
const v34OutboxSnapshot = `jsonb_build_object('row', to_jsonb(o), 'first_publish_is_sql_null', o.first_publish is null)::text`

func joinedWayBack(t *testing.T, ctx context.Context, st *store.Store, key string, queuedBeforeBoot map[string]string) {
	t.Helper()
	pool := st.Pool()
	kept := func() []string {
		t.Helper()
		return textRows(t, pool, `select concat_ws(' ', (select count(*) from task_branch_rows_removed where issue = $1),
			(select count(*) from daemon_task_writes_removed where issue = $1),
			(select count(*) from outbox where issue = $1 and kind in ('task_branch', 'issue_branch')))`, key)
	}
	if got := kept(); !slices.Equal(got, []string{"1 1 0"}) {
		t.Fatalf("after the boot the kept branch rows, the kept writer rows and the queued ones of %s = %q, want \"1 1 0\"", key, got)
	}
	for id, whole := range queuedBeforeBoot {
		if got := textRows(t, pool, `select `+v34OutboxSnapshot+` from daemon_task_writes_removed o
			where id = $1::bigint and ($2::jsonb #>> '{row,kind}') = 'issue_branch'
			union all
			select `+v34OutboxSnapshot+` from task_branch_rows_removed o
			where id = $1::bigint and ($2::jsonb #>> '{row,kind}') = 'task_branch'`, id, whole); !slices.Equal(got, []string{whole}) {
			t.Fatalf("the migrations archived queued row %s as %q, want %q", id, got, whole)
		}
	}
	archives := func() []string {
		t.Helper()
		return textRows(t, pool, `select whole from (
			select id, `+v34OutboxSnapshot+` as whole from daemon_task_writes_removed o where issue = $1
			union all select id, `+v34OutboxSnapshot+` from task_branch_rows_removed o where issue = $1) saved order by id`, key)
	}
	saved := archives()
	const fences = `select concat_ws('|', c.relname, t.tgname, t.tgtype::int, p.proname,
		t.tgnargs, encode(t.tgargs, 'hex'), t.tgenabled)
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace
		and c.relname in ('daemon_task_writes_removed', 'task_branch_rows_removed') order by c.relname, t.tgname`
	wantFences := []string{
		"daemon_task_writes_removed|daemon_task_writes_removed_tree_fence|29|legion_tree_fence|1|6578636c757369766500|O",
		"daemon_task_writes_removed|daemon_task_writes_removed_truncate_fence|34|legion_tree_fence|0||O",
		"task_branch_rows_removed|task_branch_rows_removed_tree_fence|29|legion_tree_fence|1|6578636c757369766500|O",
		"task_branch_rows_removed|task_branch_rows_removed_truncate_fence|34|legion_tree_fence|0||O",
	}
	if got := textRows(t, pool, fences); !slices.Equal(got, wantFences) {
		t.Fatalf("after the boot the archive fences = %q, want %q", got, wantFences)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	selected := map[string]migrations.Migration{}
	for _, suffix := range []string{"_daemon_task_writes_removed.up.sql", "_task_preparation_removed.up.sql", "_removed_task_rows_fences.up.sql"} {
		at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) })
		if at < 0 {
			t.Fatalf("no embedded migration ends %s", suffix)
		}
		selected[suffix] = all[at]
	}
	oldest := selected["_daemon_task_writes_removed.up.sql"].Version
	fenceVersion := selected["_removed_task_rows_fences.up.sql"].Version
	order := textRows(t, pool, `select sv.version::text from schema_version sv where sv.version >= $1::bigint
		order by sv.applied_at desc, sv.version desc`, oldest)
	preparationVersion := selected["_task_preparation_removed.up.sql"].Version
	fenceIndex := slices.Index(order, strconv.Itoa(fenceVersion))
	preparationIndex := slices.Index(order, strconv.Itoa(preparationVersion))
	writesIndex := slices.Index(order, strconv.Itoa(oldest))
	if fenceIndex < 0 || preparationIndex < 0 || writesIndex < 0 || fenceIndex > preparationIndex || preparationIndex > writesIndex {
		t.Fatalf("recorded rollback chain = %q, want the archive fence before preparation removal before task-write removal", order)
	}
	beforeVersions := textRows(t, pool, `select sv.version::text from schema_version sv order by sv.version`)
	byVersion := map[int]migrations.Migration{}
	for _, migration := range all {
		byVersion[migration.Version] = migration
	}
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the rollback connection: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	fenceRemoved := false
	for _, text := range order {
		version, err := strconv.Atoi(text)
		if err != nil {
			t.Fatal(err)
		}
		migration, found := byVersion[version]
		if !found {
			t.Fatalf("recorded version %d has no embedded migration", version)
		}
		if version == preparationVersion || version == oldest {
			if !fenceRemoved {
				t.Fatal("an archive owner would run its way back before the archive fence")
			}
			if got := textRows(t, pool, `select count(*)::text from information_schema.columns
				where table_schema = current_schema() and table_name = 'outbox' and column_name = 'write_mark'`); !slices.Equal(got, []string{"1"}) {
				t.Fatalf("before restoring archived rows outbox.write_mark = %q, want its column restored by the newer way back", got)
			}
		}
		block, err := migrations.WayBack(version)
		if errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		if err != nil {
			t.Fatalf("read the way back of %s: %v", migration.Name, err)
		}
		if _, err := conn.Exec(ctx, strings.ReplaceAll(block, "<PROJECT>", strings.Split(key, "-")[0])); err != nil {
			t.Fatalf("run the newest-first way back of %s: %v", migration.Name, err)
		}
		if version == fenceVersion {
			fenceRemoved = true
			if got := archives(); !slices.Equal(got, saved) {
				t.Fatalf("the archive fence's way back changed %q, want the whole saved rows %q", got, saved)
			}
			if got := textRows(t, pool, fences); len(got) != 0 {
				t.Fatalf("the archive fence's way back left %q, want no archive trigger", got)
			}
		}
	}
	for id, whole := range queuedBeforeBoot {
		if got := textRows(t, pool, `select `+v34OutboxSnapshot+` from outbox o where id = $1::bigint`, id); !slices.Equal(got, []string{whole}) {
			t.Fatalf("the way back restored the queued row %s as %q, want the row the fixture queued, %q", id, got, whole)
		}
	}
	afterVersions := textRows(t, pool, `select sv.version::text from schema_version sv order by sv.version`)
	for _, migration := range selected {
		if slices.Contains(afterVersions, strconv.Itoa(migration.Version)) {
			t.Fatalf("the way back left selected migration %s recorded", migration.Name)
		}
	}
	wantApplied := len(beforeVersions) - len(afterVersions)
	if applied, err := st.Migrate(ctx); err != nil || applied != wantApplied {
		t.Fatalf("the real roll forward applied %d migrations, error %v; want the %d removed versions", applied, err, wantApplied)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("the second roll forward applied %d migrations, error %v; want zero", applied, err)
	}
	if got := textRows(t, pool, `select sv.version::text from schema_version sv order by sv.version`); !slices.Equal(got, beforeVersions) {
		t.Fatalf("the roll forward recorded %q, want the original versions %q", got, beforeVersions)
	}
	if got := archives(); !slices.Equal(got, saved) {
		t.Fatalf("the roll forward kept %q, want the whole saved rows %q", got, saved)
	}
	if got := textRows(t, pool, fences); !slices.Equal(got, wantFences) {
		t.Fatalf("the roll forward restored archive fences %q, want %q", got, wantFences)
	}
	if got := kept(); !slices.Equal(got, []string{"1 1 0"}) {
		t.Fatalf("after the way back and the second forward run the kept branch rows, the kept writer rows and the queued ones of %s = %q, want \"1 1 0\"", key, got)
	}
	if got := textRows(t, pool, `select concat_ws(' ', t.state, p.repo, p.number::text) from plan_tasks t
		join pull_requests p on p.issue = t.issue and p.number = 47
		where t.issue = $1 and t.generation = 1 and t.task = 'd'`, key); !slices.Equal(got, []string{"running " + startedAgainRepo + " 47"}) {
		t.Fatalf("after the way back and the second forward run task d and its pull request = %q, want it running on %s#47 as the boot left it", got, startedAgainRepo)
	}
}

func begunTaskPreserved(t *testing.T, c joinedCase) {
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
		github = &joinedGitHub{t: t, repo: startedAgainRepo, heads: c.snapshot(), holds: c.holds, listing: c.pull.listing(), unreadable: c.unreadable,
			rows: c.pull.rowsOf().byNumber()}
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
		if !c.inputPassed {
			if err := seedV34TaskBranch(ctx, tx, key, "a", claim.TaskBranch(key, "a")); err != nil {
				return err
			}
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
		if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('task_branch', $1, '{"generation":1,"task":"d","attempt":1}'::jsonb, 0, now(), '')`, key); err != nil {
			return err
		}
		if !c.rollback {
			return nil
		}
		// A second queued writer row, of the kind 20261224031636 archives: d's task_branch row above is
		// archived by 20261224031758 instead, since d has no implementation step.
		_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('issue_branch', $1, '{"generation":1,"attempt":1}'::jsonb, 0, now(), '')`, key)
		return err
	}); err != nil {
		t.Fatalf("seed task d of %s waiting for its join as legion-v34.1.0 left it: %v", key, err)
	}
	legacyPlanRows := func() []string {
		t.Helper()
		return textRows(t, pool, `select kind || ':' || whole from (
			select 'version' as kind, to_jsonb(p)::text as whole from issue_plans p where issue = $1
			union all select 'task', to_jsonb(p)::text from plan_tasks p where issue = $1
			union all select 'step', to_jsonb(p)::text from plan_steps p where issue = $1) planned order by kind, whole`, key)
	}
	beforeTree := legacyPlanRows()
	wantPlanRows := 6
	if c.chain {
		wantPlanRows = 7
	}
	if len(beforeTree) != wantPlanRows {
		t.Fatalf("the historical plan holds %d rows, want %d version, task and step rows", len(beforeTree), wantPlanRows)
	}
	seedV34ReviewingTree(t, st, project, startedAgainIssue(cfg, key, key, phase.Reviewing))
	if got := legacyPlanRows(); !slices.Equal(got, beforeTree) {
		t.Fatalf("seeding the historical tree changed the plan rows to %q, want %q", got, beforeTree)
	}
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
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := seedV34TaskBranch(ctx, tx, key, "d", taskBranch); err != nil {
				return err
			}
			if !c.pull.branchless() {
				for _, row := range c.pull.rowsOf() {
					seeded := record.PullRequest{State: row.state, Issue: key, Generation: row.generation,
						Repo: startedAgainRepo, Number: row.number, Branch: taskBranch, Base: "main", HeadSHA: row.head,
						Failing: []string{}, Cancelled: []string{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
					if row.state == record.PullRequestMerged {
						seeded.MergedAsOwn, seeded.MergedAt = true, time.Now().UTC().Add(-time.Hour)
					}
					if err := records.PutPullRequest(ctx, tx, seeded); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("record the pull request legion-v34.1.0 opened for task d of %s: %v", key, err)
		}
	}
	recordOutboxWrites(t, pool)
	var seededVersions []string
	for _, migration := range all[:cut+1] {
		seededVersions = append(seededVersions, strconv.Itoa(migration.Version))
	}
	if got := textRows(t, pool, `select sv.version::text from schema_version sv order by sv.version`); !slices.Equal(got, seededVersions) {
		t.Fatalf("before the first boot the historical store records %q, want only legion-v34.1.0's migrations %q", got, seededVersions)
	}
	queuedBeforeBoot := map[string]string{}
	if c.rollback {
		for _, row := range textRows(t, pool, `select concat_ws(' ', o.id::text, `+v34OutboxSnapshot+`) from outbox o where issue = $1 order by id`, key) {
			id, whole, _ := strings.Cut(row, " ")
			queuedBeforeBoot[id] = whole
		}
		if len(queuedBeforeBoot) != 2 {
			t.Fatalf("the fixture queued %d writer rows, want two: d's task_branch row and the issue_branch row", len(queuedBeforeBoot))
		}
	}

	// Every task-stopped notice the architect receives counts, whatever its words: a check keyed on a
	// sentence nothing writes could not fail.
	received := func() int {
		t.Helper()
		n := 0
		for _, published := range listener.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
			if kind, _ := decodeNotice(t, published.Payload); kind == "task-stopped" {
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
	requireV34Store(t, pool)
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
			if branch := dBranch(); !slices.Equal(slices.Compact(slices.Clone(looked)), []string{startedAgainRepo + " " + taskBranch}) || branch != taskBranch || branch == claim.IssueBranch(key) {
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
		if (c.pull == pullSeveral || c.pull == pullNoneListed || c.pull == pullSeveralRows || c.pull == pullEarlierGeneration || c.pull == pullHeadless || c.noPassedHead) && len(compared) != 0 {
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
			where issue = $1 and task = 'd' order by starts desc limit 1`, key); !slices.Equal(got, []string{fmt.Sprintf("true %s %d", startedAgainRepo, c.pull.startsOn())}) {
			t.Fatalf("d's reviewer run was given the pull request %q, want %s#%d, the one whose head the daemon checked", got, startedAgainRepo, c.pull.startsOn())
		}
		// The task-wide selector prefers a merged-as-own row (store_pull_request_readers.go:70-75), so
		// where the case seeds one the row the boot recorded is read by its own number instead, which is
		// the read the daemon itself now makes.
		var own *record.PullRequest
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if c.pull == pullMergedHidesOpen {
				var err error
				own, err = records.PullRequestRowByNumber(ctx, tx, startedAgainRepo, c.pull.startsOn())
				return err
			}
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
		if own == nil || own.Number != c.pull.startsOn() || own.State != record.PullRequestOpen || own.HeadSHA != joinedPullHead || own.Branch != dBranch() {
			t.Fatalf("d's own pull request after the first boot = %+v, want #%d open at %s on %s", own, c.pull.startsOn(), joinedPullHead, dBranch())
		}
		if c.rollback {
			joinedWayBack(t, ctx, st, key, queuedBeforeBoot)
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
	if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"running"}) {
		t.Fatalf("task d stands %q once its input passed, want running: the upgrade preserves a task that began, and its agent finishes under its original attempt", got)
	}
	if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 0 {
		t.Fatalf("the task-stopped notices queued once its input passed = %d, want none: nothing of the upgrade stops a begun task", len(stopped))
	}
	if got := textRows(t, pool, `select concat_ws(' ', role, place::text) from step_starts
		where issue = $1 and task = 'd' order by starts desc limit 1`, key); !slices.Equal(got, []string{"reviewer 1"}) {
		t.Fatalf("d's last start once its input passed = %q, want its reviewer's at step 1: the saved start resumes", got)
	}

	for boot := 2; boot <= 3; boot++ {
		d := startDaemon(t, cfg, o)
		booted(boot)
		testwait.Eventually(t, "boot "+strconv.Itoa(boot)+"'s outbox to hold no notice of "+key, func() bool {
			return len(textRows(t, pool, `select id::text from outbox where issue = $1 and kind = 'notice'`, key)) == 0
		})
		d.stop()
		rebindHeldPorts(t, &cfg)
		noFault()
		if n := received(); n != 0 {
			t.Fatalf("the architect received a stop of task d %d times after boot %d, want none", n, boot)
		}
		if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 0 {
			t.Fatalf("the task-stopped notices queued after boot %d = %d, want none", boot, len(stopped))
		}
		if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{"running"}) {
			t.Fatalf("task d stands %q after boot %d, want running: every boot preserves it", got, boot)
		}
		// The records keep the task and its start; the launch itself is not asserted here. In this
		// fixture the launcher never attempts a reviewer whose task has no prepared pull request (its
		// log holds no launch line at all), while the same fixture launches it once where a prepared
		// pull request is found, which the prepared test asserts. Nothing in this change touches the
		// launcher.
		if launched := launchesOf(rt, reviewer); len(launched) != 0 {
			t.Fatalf("d's reviewer was launched %d times through boot %d, want none here: its task has no prepared pull request", len(launched), boot)
		}
		if got := textRows(t, pool, `select count(*)::text from step_starts where issue = $1 and task = 'd'`, key); !slices.Equal(got, []string{"1"}) {
			t.Fatalf("d's starts after boot %d = %q, want the one: a preserved start is written once", boot, got)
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
