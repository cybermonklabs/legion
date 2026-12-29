package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testnats"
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
		return startedAgainDispatch(t, project, nil)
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
	seedV34Tree(t, pool, cfg, key)
	recordOutboxWrites(t, pool)

	rolesTable, tasksTable := "plan_steps", "plan_tasks"
	stepsOf := func(tasks ...string) []string {
		t.Helper()
		return textRows(t, pool, `select row(task, position, role, type, agent_key, agent, together)::text from `+rolesTable+`
			where issue = $1 and task = any($2) order by task, position`, key, tasks)
	}
	planRows := func() []string {
		t.Helper()
		return slices.Concat(stepsOf(append(inputs, "cutover")...),
			textRows(t, pool, `select row(task, plan_version, needs, state, running_kind, position)::text from `+tasksTable+` where issue = $1 order by task`, key),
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
		rolesTable, tasksTable = "retained_roles", "retained_tasks"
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
			textRows(t, pool, `select row(task, kind, place, run, claim)::text from retained_runs where issue = $1 order by task, kind, place, starts`, key))
	}
	passLegacyV34Review(t, ctx, pool, records, cfg, key, "e", reviewer, head)
	if got := textRows(t, pool, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'e'`, key); !slices.Equal(got, []string{"done"}) {
		t.Fatalf("task e stands %q after its reviewer's approval, want done: the approval of its pull request passes its last step", got)
	}

	want := []string{"1 implementer implementer-6", "2 tester tester", "3 reviewer reviewer-6", "4 acceptance "}
	if got := textRows(t, pool, `select position || ' ' || role || ' ' || agent from retained_roles
		where issue = $1 and generation = 1 and task = 'cutover' order by position`, key); !slices.Equal(got, want) {
		t.Fatalf("cutover's steps once e passed = %q, want %q: an implementer named for no agent of the issue before its tester", got, want)
	}
	if got := stepsOf(inputs...); !slices.Equal(got, inputSteps) {
		t.Fatalf("the inputs' steps once e passed = %q, want them as seeded, %q", got, inputSteps)
	}
	if got := textRows(t, pool, `select state || ' ' || running_kind || ' ' || position from retained_tasks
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
		paid := slices.ContainsFunc(loggedLines(t, logs.String(), "admission: pass"), func(line map[string]any) bool {
			began, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["began"]))
			return err == nil && began.After(since)
		})
		queued := textRows(t, pool, `select kind || ' ' || coalesce(payload->>'op', payload->>'kind', '') from outbox
			where issue = $1 and kind in ('supervise', 'notice') order by id`, key)
		last = fmt.Sprintf("an admission pass began after the boot: %v; starts and notices still queued: %q", paid, queued)
		return paid && len(queued) == 0
	}) {
		t.Fatalf("the %s boot did not finish its start processing: %s", boot, last)
	}
}

func TestABegunTaskWaitingForAJoinIsPreservedAcrossTheUpgrade(t *testing.T) {
	t.Parallel()
	for _, c := range []joinedCase{
		{name: "its input passes after the upgrade", db: "after"},
		{name: "its input passed before the upgrade", db: "before", inputPassed: true},
		{name: "the original reviewer already serves its attempt", db: "original", inputPassed: true, original: true},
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
		{name: "Dispatch observes a different head for the saved pull", db: "wronghead", inputPassed: true, chain: true, pull: pullRow,
			holds: []string{"r", "work:r", "i"}, changedPull: "head"},
		{name: "the recorded joined head differs from the listed pull head", db: "wronglistedhead", inputPassed: true, chain: true, pull: pullListed,
			holds: []string{"r", "work:r", "i"}, savedHead: joinedPullHead, changedPull: "head"},
		{name: "Dispatch observes a different open pull", db: "wrongpull", inputPassed: true, chain: true, pull: pullRow,
			holds: []string{"r", "work:r", "i"}, changedPull: "number"},
		{name: "the staged pull closed and another opened on the same head", db: "stagedclosed", inputPassed: true, chain: true, pull: pullPreparedClosed,
			holds: []string{"r", "work:r", "i"}, savedHead: joinedPullHead},
		{name: "Dispatch observes a pull in another repository", db: "wrongrepo", inputPassed: true, chain: true, pull: pullRow,
			holds: []string{"r", "work:r", "i"}, changedPull: "repository"},
		{name: "the earlier saved input changed", db: "stale", inputPassed: true, chain: true, pull: pullRow,
			holds: []string{"r", "work:r", "i"}, staleInputs: true},
		{name: "a work input changes while Dispatch checks the head", db: "stalerace", inputPassed: true, chain: true, pull: pullRow,
			holds: []string{"r", "work:r", "i"}, changedWhileRead: true},
		{name: "the observed pull holds only the newer input", db: "archive_stale", inputPassed: true, pull: pullRow, archive: "stale"},
		{name: "the earlier checkpoint never recorded its inputs", db: "archive_missing", inputPassed: true, pull: pullRow, archive: "missing"},
		{name: "two earlier checkpoints name the same attempt", db: "archive_ambiguous", inputPassed: true, pull: pullRow, archive: "ambiguous"},
		{name: "the earlier checkpoint contradicts the saved input", db: "archive_contradictory", inputPassed: true, pull: pullRow, archive: "contradictory"},
		{name: "a checkpoint only belongs to the previous generation", db: "archive_old_generation", inputPassed: true, pull: pullRow, archive: "wrong_generation"},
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
		{name: "the stored open pull holds the full saved snapshot and starts the reviewer", db: "full", pull: pullRow},
		{name: "the stored full snapshot keeps the same import and launch through restart", db: "full_retry", pull: pullRow, rollback: true},
		{name: "a pull request opened on GitHub but never recorded", db: "listed", pull: pullListed, savedHead: joinedPullHead},
		{name: "the stored open pull holds its archived input", db: "archive_stored", pull: pullRow, archive: "valid"},
		{name: "the listed-only pull holds its archived input", db: "archive_listed", pull: pullListed, archive: "valid"},
		{name: "an earlier completed review does not occupy the prepared join", db: "earlier_review", pull: pullRow, archive: "valid", olderCompleted: true},
		{name: "a multi step source keeps its exact work and review inputs", db: "work_edge", pull: pullRow, multiStepInput: true},
		{name: "the native snapshot contradicts the checked pull head", db: "conflicting_snapshot", pull: pullListed, archive: "valid", conflictingSnapshot: true},
		{name: "Dispatch can check the pull but cannot retain the placement", db: "old_proof", pull: pullListed, archive: "valid", oldProof: true},
		{name: "Dispatch advertises support but drops the placement before readback", db: "stripped_readback", pull: pullListed, archive: "valid", strippedReadback: true},
		{name: "its saved start names another pull request", db: "saved", pull: pullRowAndSaved40},
		{name: "a first start", db: "first", pull: pullRow, first: true},
		{name: "a closed pull request in the store and an open one on GitHub", db: "closedlisted", pull: pullClosedListed},
		{name: "a merged row hides the open one", db: "mergedopen", pull: pullMergedHidesOpen},
	} {
		c.inputPassed, c.chain, c.holds, c.prepared = true, true, []string{"r", "work:r", "i"}, true
		if c.archive != "" {
			c.chain, c.holds = false, []string{"a"}
		}
		if c.multiStepInput {
			c.holds = []string{"r", "work:r"}
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			begunTaskPreserved(t, c)
		})
	}
}

func TestAV34ImplementationKeepsItsArchivedMergedAndUnmergedInputs(t *testing.T) {
	t.Parallel()
	begunTaskPreserved(t, joinedCase{db: "mixed_archived", mixedMerged: true, inputPassed: true,
		pull: pullRow, prepared: true, holds: []string{"a", "c"}})
}

func TestAV34ImplementationRefusesUnprovedArchivedInputs(t *testing.T) {
	t.Parallel()
	for _, c := range []joinedCase{
		{name: "a changed merged head", db: "mixed_changed", mixedInputChange: "changed"},
		{name: "a replaced dependency with the same head", db: "mixed_replaced", mixedInputChange: "replaced"},
		{name: "a foreign archived key", db: "mixed_foreign", mixedInputChange: "foreign"},
		{name: "a missing required input", db: "mixed_missing", mixedInputChange: "missing"},
		{name: "a dependency no longer delivered", db: "mixed_unmerged", mixedInputChange: "unmerged"},
		{name: "the open pull lacks the merged head", db: "mixed_ancestry", holds: []string{"c"}},
		{name: "the merged head changes during the provider read", db: "mixed_race",
			holds: []string{"a", "c"}, changedWhileRead: true},
	} {
		c.mixedMerged, c.inputPassed, c.pull = true, true, pullRow
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			begunTaskPreserved(t, c)
		})
	}
}

const (
	inputCHead      = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	archiveJoinHead = "7925dd4758d77f08a958d85baca5399172dc2cad"
)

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
	pullPreparedClosed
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
	case pullPreparedClosed:
		return joinedRows{{47, record.PullRequestClosed, joinedPullHead, 1}}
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
	name, db, missing   string
	pull                joinedPull
	holds               []string
	changedPull         string
	savedHead           string
	archive             string
	inputPassed         bool
	chain               bool
	unreadable          bool
	first               bool
	prepared            bool
	noPassedHead        bool
	rollback            bool
	original            bool
	staleInputs         bool
	changedWhileRead    bool
	conflictingSnapshot bool
	oldProof            bool
	strippedReadback    bool
	olderCompleted      bool
	multiStepInput      bool
	mixedMerged         bool
	mixedInputChange    string
}

func (c joinedCase) snapshot() map[string]string {
	if c.mixedMerged {
		return map[string]string{"a": inputAHead, "c": inputCHead}
	}
	if c.noPassedHead {
		return map[string]string{}
	}
	if c.multiStepInput {
		return map[string]string{"r": inputRHead, "work:r": inputRWorkHead}
	}
	if c.chain {
		return map[string]string{"r": inputRHead, "work:r": inputRWorkHead, "i": inputIHead}
	}
	return map[string]string{"a": inputAHead}
}

const joinedNativeAttempt = "981cf62e-8e14-433d-bfc1-b8ca38564ac3"
const joinedNativeTaskKey = "default/d"
const joinedOriginalAttempt = "8e722518-8a42-4c58-8112-cf5ee88b215b"
const joinedOriginalSession = "original-v34-review"

type joinedPullObservation struct {
	check  dispatch.PreparedPullCheck
	answer dispatch.PreparedPullAnswer
}

type joinedImportRequest struct {
	raw      []byte
	input    dispatch.TaskWorkflowImport
	attempts []joinedImportAttempt
}

type joinedImportAttempt struct {
	PreparedPlacement *report.Placement `json:"prepared_placement"`
}

type joinedAttemptRead struct {
	dispatch.WorkflowAttempt
	PreparedPlacement *report.Placement `json:"prepared_placement,omitempty"`
}

type joinedWorkflowRead struct {
	dispatch.WorkflowSnapshot
	Attempts []joinedAttemptRead `json:"attempts"`
}

type joinedLaunchRequest struct {
	attempt string
	number  string
	binding report.Binding
}

type joinedUpgradeBoard struct {
	checks     chan joinedPullObservation
	imports    chan joinedImportRequest
	snapshots  chan struct{}
	launches   chan joinedLaunchRequest
	retry      chan struct{}
	inputReady chan struct{}

	checkRequests atomic.Int64
	lastRead      atomic.Pointer[joinedWorkflowRead]
}

func newJoinedUpgradeBoard() *joinedUpgradeBoard {
	return &joinedUpgradeBoard{
		checks:     make(chan joinedPullObservation, 16),
		imports:    make(chan joinedImportRequest, 16),
		snapshots:  make(chan struct{}, 16),
		launches:   make(chan joinedLaunchRequest, 16),
		retry:      make(chan struct{}),
		inputReady: make(chan struct{}),
	}
}

func (b *joinedUpgradeBoard) workflow(project, issue string, imported joinedImportRequest, team string, c joinedCase) joinedWorkflowRead {
	input := imported.input
	view := joinedWorkflowRead{WorkflowSnapshot: dispatch.WorkflowSnapshot{
		Issue: issue, Project: project, Open: true, Labeled: true, Status: "in_progress", Revision: 2,
		Repository: new(startedAgainRepo), Plan: new(input.Plan.WorkflowPlan),
	}}
	if c.conflictingSnapshot {
		view.PullRequests = []dispatch.WorkflowPull{
			{Repository: startedAgainRepo, Number: 47, Head: closedPullHead, State: "open", Base: "main"},
		}
	}
	for _, task := range input.Plan.Tasks {
		definition := task.WorkflowTask
		definition.Text = task.Text
		view.Plan.Tasks = append(view.Plan.Tasks, definition)
		if definition.ID != "d" {
			continue
		}
		slot := dispatch.WorkflowTaskSlot{ID: definition.ID, Key: joinedNativeTaskKey, Role: definition.Role, ReadinessRevision: 2}
		attempt := dispatch.WorkflowAttempt{
			Task: definition.ID, TaskKey: slot.Key, PlanID: view.Plan.ID, Definition: definition, TeamProject: project, Current: true,
			ID: joinedNativeAttempt, TeamRun: team,
		}
		var prepared *report.Placement
		for i, saved := range input.Attempts {
			if saved.Task == definition.ID && saved.Current {
				attempt.ID, attempt.TeamRun, attempt.Report = saved.ID, saved.TeamRun, saved.Report
				attempt.Inputs = saved.Inputs
				attempt.LegacyReviewID = saved.LegacyReviewID
				for _, launch := range saved.Launches {
					attempt.Launches = append(attempt.Launches, launch.WorkflowLaunch)
				}
				prepared = imported.attempts[i].PreparedPlacement
				if c.strippedReadback {
					select {
					case <-b.retry:
					default:
						prepared = nil
					}
				}
				break
			}
		}
		ready := false
		select {
		case <-b.inputReady:
			ready = true
		default:
		}
		if attempt.TeamRun == "" {
			slot.Ready = ready
		} else {
			slot.Attempt, slot.TeamRun = attempt.ID, attempt.TeamRun
			slot.LaunchReady = ready && attempt.Report == nil
			view.Attempts = append(view.Attempts, joinedAttemptRead{WorkflowAttempt: attempt, PreparedPlacement: prepared})
		}
		view.Tasks = append(view.Tasks, slot)
	}
	for _, saved := range input.Attempts {
		if slices.ContainsFunc(view.Attempts, func(attempt joinedAttemptRead) bool { return attempt.ID == saved.ID }) {
			continue
		}
		read := dispatch.WorkflowAttempt{
			ID: saved.ID, Task: saved.Task, PlanID: view.Plan.ID, TeamRun: saved.TeamRun, Current: saved.Current,
			LegacyReviewID: saved.LegacyReviewID,
		}
		for _, launch := range saved.Launches {
			read.Launches = append(read.Launches, launch.WorkflowLaunch)
		}
		view.Attempts = append(view.Attempts, joinedAttemptRead{WorkflowAttempt: read})
	}
	return view
}

func (b *joinedUpgradeBoard) serve(t *testing.T, pool *store.Pool, project string, c joinedCase) string {
	t.Helper()
	origin, err := url.Parse(startedAgainDispatch(t, project, nil))
	if err != nil {
		t.Fatal(err)
	}
	board := httputil.NewSingleHostReverseProxy(origin)
	var mu sync.Mutex
	var accepted *joinedImportRequest
	var team string
	var editOnce sync.Once
	var editErr error
	issue := project + "-1425"
	var provider *httptest.Server
	var providerReads *joinedGitHub
	if c.mixedMerged {
		providerReads = &joinedGitHub{t: t, repo: startedAgainRepo, heads: c.snapshot(), holds: c.holds,
			listing: 1, branchOf: func() string { return claim.TaskBranch(issue, "d") }}
		provider = githubtest.Serve(t, githubtest.Spec{Token: joinedProviderToken, Handle: providerReads.handle})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := "/api/v2/issues/" + issue
		if c.mixedMerged && (r.URL.Path == path+"/workflow/prepared-pull-check" ||
			r.URL.Path == path+"/workflow/import" || r.URL.Path == path+"/workflow") {
			caller, ok := sharedScratchBroker().presented(r)
			if !ok || caller.Session != dispatch.DaemonSession(project) ||
				!slices.Equal(caller.Projects, []string{project}) || caller.Thumbprint != proofThumbprint(r.Header.Get("DPoP")) {
				t.Error("the archived join request lacked the proved daemon identity")
				http.Error(w, "the issue's daemon is required", http.StatusUnauthorized)
				return
			}
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "DPoP ")
			requireDPoP(t, "http://"+r.Host, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header}, token)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/openapi":
			_, _ = io.WriteString(w, `{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+project+"/outside-task-grants":
			writeOutsideTaskTestJSON(t, w, map[string][]dispatch.OutsideTaskGrant{"grants": {}})
			return
		case r.Method == http.MethodPut && r.URL.Path == path+"/workflow/import":
			raw, err := io.ReadAll(r.Body)
			var input dispatch.TaskWorkflowImport
			if err == nil {
				err = json.Unmarshal(raw, &input)
			}
			if err != nil || input.ID == "" || input.Plan == nil {
				t.Errorf("invalid task import %s: %v", raw, err)
				http.Error(w, "bad task import", http.StatusBadRequest)
				return
			}
			var wire struct {
				Attempts []joinedImportAttempt `json:"attempts"`
			}
			if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Attempts) != len(input.Attempts) {
				t.Errorf("invalid task import attempts %s: %v", raw, err)
				http.Error(w, "bad task import attempts", http.StatusBadRequest)
				return
			}
			imported := joinedImportRequest{raw: raw, input: input, attempts: wire.Attempts}
			select {
			case b.imports <- imported:
			case <-r.Context().Done():
				return
			}
			if c.rollback {
				select {
				case <-b.retry:
				default:
					http.Error(w, "lost task import response", http.StatusServiceUnavailable)
					return
				}
			}
			mu.Lock()
			accepted = &imported
			mu.Unlock()
			writeOutsideTaskTestJSON(t, w, dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
			return
		case r.Method == http.MethodGet && r.URL.Path == path+"/workflow":
			select {
			case b.snapshots <- struct{}{}:
			default:
			}
			mu.Lock()
			defer mu.Unlock()
			if accepted == nil {
				http.Error(w, "task import is still owed", http.StatusServiceUnavailable)
				return
			}
			view := b.workflow(project, issue, *accepted, team, c)
			b.lastRead.Store(&view)
			writeOutsideTaskTestJSON(t, w, view)
			return
		case r.Method == http.MethodPost && r.URL.Path == path+"/tasks/"+joinedNativeTaskKey+"/take":
			var input dispatch.TaskTake
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.TeamRun == "" ||
				input.RequestID == "" || input.ReadinessRevision != 2 {
				t.Errorf("invalid take of converted task d: %+v, %v", input, err)
				http.Error(w, "bad task take", http.StatusBadRequest)
				return
			}
			mu.Lock()
			team = input.TeamRun
			mu.Unlock()
			writeOutsideTaskTestJSON(t, w, map[string]string{"task": joinedNativeTaskKey, "attempt": joinedNativeAttempt, "team_run": input.TeamRun})
			return
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, path+"/runs/"):
			attempt, number, launch := strings.Cut(strings.TrimPrefix(r.URL.Path, path+"/runs/"), "/launches/")
			if !launch {
				break
			}
			if r.URL.Query().Get("report_write_route") != report.DurableWriteRoute {
				t.Errorf("native launch did not request the durable report route: %s", r.URL)
				http.Error(w, "the durable report route is required", http.StatusBadRequest)
				return
			}
			var binding report.Binding
			if err := json.NewDecoder(r.Body).Decode(&binding); err != nil {
				t.Errorf("decode native launch %s: %v", r.URL.Path, err)
				http.Error(w, "bad task launch", http.StatusBadRequest)
				return
			}
			select {
			case b.launches <- joinedLaunchRequest{attempt: attempt, number: number, binding: binding}:
			case <-r.Context().Done():
				return
			}
			if c.prepared && !c.rollback {
				mu.Lock()
				var placement *report.Placement
				if accepted != nil {
					for i, saved := range accepted.input.Attempts {
						if saved.ID == attempt && saved.Current {
							placement = accepted.attempts[i].PreparedPlacement
							break
						}
					}
				}
				mu.Unlock()
				if placement == nil || binding.Repository != placement.Repository || binding.PullRequest != placement.PullRequest || binding.Revision != placement.Revision {
					t.Errorf("native launch %+v did not use the saved prepared placement %+v", binding, placement)
					http.Error(w, "the launch does not name its prepared placement", http.StatusConflict)
					return
				}
				writeOutsideTaskTestJSON(t, w, report.Confirmation{Placement: placement, ReportWriteRoute: report.DurableWriteRoute})
				return
			}
			http.Error(w, "fixture records the launch request", http.StatusConflict)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != path+"/workflow/prepared-pull-check" {
			board.ServeHTTP(w, r)
			return
		}
		b.checkRequests.Add(1)
		var proof dispatch.PreparedPullCheck
		if err := json.NewDecoder(r.Body).Decode(&proof); err != nil {
			t.Errorf("decode the prepared pull check: %v", err)
			http.Error(w, "bad prepared pull check", http.StatusBadRequest)
			return
		}
		wantNumber, wantHead := 0, c.savedHead
		if c.pull.openRow() {
			wantNumber, wantHead = 47, joinedPullHead
		}
		if c.pull == pullPreparedClosed {
			wantNumber, wantHead = 47, joinedPullHead
		}
		if proof.Task != "d" || proof.Generation != 1 || proof.Attempt != 1 || proof.Repository != startedAgainRepo ||
			proof.Branch != claim.TaskBranch(issue, "d") || proof.Number != wantNumber || proof.Head != wantHead ||
			!maps.Equal(proof.Inputs, c.snapshot()) {
			t.Errorf("prepared pull request = %+v, want d at generation 1 attempt 1 on its branch with pull %d, head %q and inputs %v",
				proof, wantNumber, wantHead, c.snapshot())
			http.Error(w, "wrong prepared pull check", http.StatusBadRequest)
			return
		}
		answer := dispatch.PreparedPullAnswer{Reason: c.dispatchHold()}
		if c.mixedMerged {
			beforePulls, beforeInputs, _ := providerReads.read()
			var err error
			answer, err = readV34MixedProvider(r.Context(), provider, proof)
			if err != nil {
				t.Errorf("the authenticated prepared check could not read the open pull: %v", err)
				http.Error(w, "could not read the open pull", http.StatusBadGateway)
				return
			}
			looked, compared, faults := providerReads.read()
			if len(looked) != len(beforePulls)+1 || !slices.Equal(compared[len(beforeInputs):], []string{"a", "c"}) || len(faults) != 0 {
				t.Errorf("provider reads for the archived join: open pulls %q, comparisons %q, faults %q", looked, compared, faults)
			}
		}
		if c.changedWhileRead {
			editOnce.Do(func() {
				query, changed, previous := `update plan_tasks set joined_head = $2
					where issue = $1 and generation = 1 and task = 'r' and joined_head = $3`, inputAHead, inputRWorkHead
				if c.mixedMerged {
					query, changed, previous = `update plan_tasks set passed_head = $2
						where issue = $1 and generation = 1 and task = 'a' and passed_head = $3`, closedPullHead, inputAHead
				}
				tag, err := pool.Exec(r.Context(), query, issue, changed, previous)
				if err != nil || tag.RowsAffected() != 1 {
					editErr = fmt.Errorf("change a saved input while Dispatch is reading: %s, %v", tag, err)
				}
			})
			if editErr != nil {
				t.Error(editErr)
				http.Error(w, "could not change r's saved work", http.StatusInternalServerError)
				return
			}
		}
		if !c.mixedMerged && answer.Reason == "" {
			answer.Reason = "prepared"
			answer.Pull = &dispatch.PreparedPull{
				Repository: startedAgainRepo, Branch: proof.Branch, Number: 47, Head: joinedPullHead, Base: "main",
			}
			switch {
			case c.pull == pullPreparedClosed:
				answer.Pull.Number = 48
				if proof.Number != 0 && proof.Number != answer.Pull.Number {
					answer = dispatch.PreparedPullAnswer{Reason: "pull_mismatch"}
				}
			case c.changedPull == "head":
				answer.Pull.Head = closedPullHead
			case c.changedPull == "number":
				answer.Pull.Number++
			case c.changedPull == "repository":
				answer.Pull.Repository = "other/widgets"
			}
		}
		select {
		case b.checks <- joinedPullObservation{check: proof, answer: answer}:
		case <-r.Context().Done():
			return
		}
		answer.PreparedPlacementSupported = answer.Reason == "prepared" && !c.oldProof
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("write prepared pull answer: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func assertV34MixedBeforeBoot(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	var wait, branch, head, passed string
	var attempt int
	var inputs map[string]string
	err := pool.QueryRow(t.Context(), `select step_wait, join_attempt, branch, joined_head, passed_head, joined_inputs
		from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, issue).
		Scan(&wait, &attempt, &branch, &head, &passed, &inputs)
	if err != nil || wait != "join" || attempt != 1 || branch != claim.TaskBranch(issue, "d") || head != "" || passed != "" || len(inputs) != 0 {
		t.Fatalf("released d: wait %q attempt %d branch %q joined %q passed %q inputs %v (%v)", wait, attempt, branch, head, passed, inputs, err)
	}
	if got := textRows(t, pool, `select concat_ws(' ', task, state, running_kind, position, merges::text, passed_head, joined_head)
		from plan_tasks where issue = $1 and generation = 1 and task in ('a', 'c') order by task`, issue); !slices.Equal(got, []string{
		"a done merge 0 true " + inputAHead + " " + inputAHead,
		"c done step 1 false " + inputCHead + " ",
	}) {
		t.Fatalf("released dependencies = %q, want merged a at %s and passed step c at %s", got, inputAHead, inputCHead)
	}
}

func assertV34MixedArchive(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	project, _, _ := strings.Cut(issue, "-")
	var exact bool
	err := pool.QueryRow(t.Context(), `select count(*) = 1 and coalesce(bool_and(payload = jsonb_build_object(
		'task', 'd', 'attempt', 1, 'generation', 1, 'heads', jsonb_build_object($3::text, $4::text, $5::text, $5::text, $6::text, $6::text))), false)
		from daemon_task_writes_removed where issue = $1 and project = $2 and kind = 'task_branch'`,
		issue, project, claim.TaskBranch(issue, "d")+".join", archiveJoinHead, inputAHead, inputCHead).Scan(&exact)
	if err != nil || !exact {
		t.Fatalf("archived writer row for %s = exact %t, error %v", issue, exact, err)
	}
	var wait, head string
	var attempt int
	err = pool.QueryRow(t.Context(), `select step_wait, join_attempt, joined_head from plan_tasks
		where issue = $1 and generation = 1 and task = 'd'`, issue).Scan(&wait, &attempt, &head)
	if err != nil || wait != "join" || attempt != 1 || head != "" {
		t.Fatalf("recovery moved d from its archived join: wait %q attempt %d joined head %q (%v)", wait, attempt, head, err)
	}
}

func changeV34MixedAfterArchive(t *testing.T, st *store.Store, issue, change string) {
	t.Helper()
	ctx := t.Context()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("archive the released checkpoint before changing the live plan: %v", err)
	}
	assertV34MixedArchive(t, st.Pool(), issue)
	var saved map[string]string
	if err := st.Pool().QueryRow(ctx, `select joined_inputs from plan_tasks
		where issue = $1 and generation = 1 and task = 'd' and legacy_join_evidence = 'archived'`, issue).Scan(&saved); err != nil ||
		!maps.Equal(saved, map[string]string{"a": inputAHead, "c": inputCHead}) {
		t.Fatalf("before the control, recovered inputs = %v (%v), want a and c from the checkpoint", saved, err)
	}
	query := map[string]string{
		"changed": `update plan_tasks set passed_head = $2 where issue = $1 and generation = 1 and task = 'a'`,
		"foreign": `update plan_tasks set joined_inputs = joined_inputs || jsonb_build_object('foreign', $2::text)
			where issue = $1 and generation = 1 and task = 'd'`,
		"missing": `update plan_tasks set joined_inputs = joined_inputs - 'c' where issue = $1 and generation = 1 and task = 'd'`,
		"unmerged": `update plan_tasks set running_kind = 'step',
			progress = row(2, (progress).join_reported, (progress).join_return_to)::retained_progress
			where issue = $1 and generation = 1 and task = 'a'`,
		"replaced": `update plan_tasks set block_id = 'another-block' where issue = $1 and generation = 1 and task = 'a'`,
	}[change]
	args := []any{issue}
	if change == "changed" || change == "foreign" {
		args = append(args, closedPullHead)
	}
	if tag, err := st.Pool().Exec(ctx, query, args...); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change the live input for %s control: %s (%v)", change, tag, err)
	}
}

func assertV34MixedRefusalKeepsAttempt(t *testing.T, pool *store.Pool, issue string, stage store.TaskWorkflowImportStage) {
	t.Helper()
	ctx := t.Context()
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, joinedNativeAttempt, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if selectedPreparedAttempt(&input, "d") != nil {
		t.Fatal("released d already had a selected attempt before the control")
	}
	input.Attempts = append(input.Attempts, dispatch.TaskImportAttempt{
		ID: joinedOriginalAttempt, Task: "d", TeamRun: joinedNativeAttempt, Current: true,
		Launches: []dispatch.TaskImportLaunch{{WorkflowLaunch: dispatch.WorkflowLaunch{
			Number: 3, Session: joinedOriginalSession, Retired: true,
		}, BindingID: joinedOriginalAttempt}},
	})
	before, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	w := workflowRuntime{pool: pool}
	err = w.keepPreparedTaskBranches(ctx, issue, joinedNativeAttempt, &stage, &input)
	if err == nil || !strings.HasSuffix(err.Error(), ": stale_inputs") {
		t.Fatalf("the changed basis reached past the local refusal: %v", err)
	}
	after, err := json.Marshal(input)
	if err != nil || !bytes.Equal(before, after) || stage.PreparedBasis != nil {
		t.Fatalf("stale input changed the selected attempt, its launch or the prepared basis: before %s, after %s, basis %s (%v)",
			before, after, stage.PreparedBasis, err)
	}
}

const joinedProviderToken = "v34-prepared-pull-fixture"

func readV34MixedProvider(ctx context.Context, provider *httptest.Server, proof dispatch.PreparedPullCheck) (dispatch.PreparedPullAnswer, error) {
	read := func(path string, value any) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, provider.URL+path, nil)
		if err != nil {
			return err
		}
		request.Header.Set("Authorization", "Bearer "+joinedProviderToken)
		response, err := provider.Client().Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("provider GET %s returned HTTP %d", path, response.StatusCode)
		}
		return json.NewDecoder(response.Body).Decode(value)
	}
	path := "/repos/" + proof.Repository
	owner, _, _ := strings.Cut(proof.Repository, "/")
	query := url.Values{"head": {owner + ":" + proof.Branch}, "state": {"open"}}
	var pulls []struct {
		Number int
		State  string
		Head   struct{ Ref, SHA string }
		Base   struct{ Ref string }
	}
	if err := read(path+"/pulls?"+query.Encode(), &pulls); err != nil {
		return dispatch.PreparedPullAnswer{}, err
	}
	if len(pulls) != 1 || pulls[0].Number != proof.Number || pulls[0].State != "open" ||
		pulls[0].Head.Ref != proof.Branch || pulls[0].Head.SHA != proof.Head || pulls[0].Base.Ref != "main" {
		return dispatch.PreparedPullAnswer{}, fmt.Errorf("provider returned open pulls %+v, want %s#%d at %s", pulls, proof.Repository, proof.Number, proof.Head)
	}
	pull := pulls[0]
	containsAll := true
	for _, id := range slices.Sorted(maps.Keys(proof.Inputs)) {
		var comparison struct{ Status string }
		if err := read(path+"/compare/"+proof.Inputs[id]+"..."+pull.Head.SHA, &comparison); err != nil {
			return dispatch.PreparedPullAnswer{}, err
		}
		containsAll = containsAll && (comparison.Status == "ahead" || comparison.Status == "identical")
	}
	if !containsAll {
		return dispatch.PreparedPullAnswer{Reason: "input_missing"}, nil
	}
	return dispatch.PreparedPullAnswer{Reason: "prepared", Pull: &dispatch.PreparedPull{
		Repository: proof.Repository, Branch: pull.Head.Ref, Number: pull.Number, Head: pull.Head.SHA, Base: pull.Base.Ref,
	}}, nil
}

func (c joinedCase) dispatchHold() string {
	if c.mixedMerged && len(c.holds) == 2 {
		return ""
	}
	switch {
	case c.unreadable:
		return "input_unavailable"
	case c.pull == pullSeveral:
		return "pull_ambiguous"
	case c.pull == pullNone || c.pull == pullNoneListed:
		return "pull_missing"
	case c.archive == "stale":
		return ""
	case !c.prepared && c.changedPull == "" && !c.staleInputs && !c.changedWhileRead && c.pull != pullPreparedClosed:
		return "input_missing"
	}
	return ""
}

func (c joinedCase) wantPreparedHold() string {
	switch {
	case c.staleInputs || c.changedWhileRead || c.archive == "stale" || c.mixedInputChange != "":
		return "stale_inputs"
	case c.noPassedHead || c.archive == "wrong_generation":
		return "legacy_inputs_missing"
	case c.archive == "missing" || c.archive == "ambiguous" || c.archive == "contradictory":
		return "legacy_inputs_" + c.archive
	case c.pull == pullSeveralRows:
		return "ambiguous_saved_pull"
	case c.pull == pullHeadless || c.pull == pullEarlierGeneration:
		return "invalid_saved_pull"
	case c.pull == pullPreparedClosed:
		return "pull_mismatch"
	case c.changedPull != "":
		return "wrong_" + c.changedPull
	default:
		return c.dispatchHold()
	}
}

func (c joinedCase) assertPreparedObservation(t *testing.T, b *joinedUpgradeBoard, held bool) {
	t.Helper()
	n := len(b.checks)
	switch {
	case c.original || !c.inputPassed || c.noPassedHead || c.staleInputs || c.mixedInputChange != "" ||
		c.pull == pullSeveralRows || c.pull == pullHeadless || c.pull == pullEarlierGeneration ||
		c.archive != "" && c.archive != "valid" && !c.mixedMerged:
		if requests := b.checkRequests.Load(); requests != 0 {
			t.Fatalf("no usable earlier basis: Dispatch received %d prepared checks, want none", requests)
		}
		return
	case n == 0, n != 1 && (!held || c.changedWhileRead):
		t.Fatalf("Dispatch received %d prepared checks, want one for the frozen import", n)
	}
	wantReason := c.dispatchHold()
	if wantReason == "" {
		wantReason = "prepared"
	}
	if c.pull == pullPreparedClosed {
		wantReason = "pull_mismatch"
	}
	for range n {
		observed := <-b.checks
		if observed.answer.Reason != wantReason {
			t.Fatalf("prepared pull check %+v returned reason %q, want %q", observed.check, observed.answer.Reason, wantReason)
		}
		if c.pull == pullPreparedClosed && (observed.check.Number != 47 || observed.check.Head != joinedPullHead) {
			t.Fatalf("check for the closed pull = %+v, want exactly #47 at %s even though #48 has the same head", observed.check, joinedPullHead)
		}
		if c.prepared {
			want := dispatch.PreparedPull{Repository: startedAgainRepo, Number: 47, Branch: observed.check.Branch, Head: joinedPullHead, Base: "main"}
			if observed.answer.Pull == nil || *observed.answer.Pull != want {
				t.Fatalf("prepared answer = %+v, want %+v", observed.answer.Pull, want)
			}
		}
	}
}

func (c joinedCase) assertPreparedImport(t *testing.T, observed joinedImportRequest) {
	t.Helper()
	var count int
	for i, attempt := range observed.input.Attempts {
		if attempt.Task != "d" || !attempt.Current {
			continue
		}
		count++
		placement := observed.attempts[i].PreparedPlacement
		if !c.prepared {
			if placement != nil {
				t.Fatalf("unprepared import attached a placement to d: %+v", placement)
			}
			continue
		}
		if placement == nil || placement.Repository != startedAgainRepo || placement.PullRequest != 47 || placement.Revision != joinedPullHead {
			t.Fatalf("d's frozen placement = %+v, want %s#47 at %s", placement, startedAgainRepo, joinedPullHead)
		}
		if len(attempt.Launches) != 0 || attempt.ID == joinedOriginalAttempt {
			t.Fatalf("prepared d imported an already-serving attempt: %+v", attempt)
		}
		if c.olderCompleted && attempt.Previous != joinedEarlierReview {
			t.Fatalf("the current prepared attempt names previous %q, want the earlier review %s", attempt.Previous, joinedEarlierReview)
		}
		wantInputs := []dispatch.WorkflowInput{
			{Attempt: joinedInputAReview}, {Attempt: joinedInputAWork, Attests: true},
		}
		if c.mixedMerged {
			wantInputs = []dispatch.WorkflowInput{{Attempt: joinedInputAReview}, {Attempt: joinedInputCWork}}
			for id, head := range map[string]string{joinedInputAWork: inputAHead, joinedInputAReview: inputAHead, joinedInputCWork: inputCHead} {
				source := findImportAttempt(observed.input.Attempts, id)
				if source == nil || !source.Current || source.Decision != "pass" || source.Report == nil || source.Report.Commit != head {
					t.Fatalf("imported legacy input %s = %+v, want the current pass at %s", id, source, head)
				}
			}
		}
		if c.chain {
			wantInputs = []dispatch.WorkflowInput{{Attempt: joinedInputRReview}}
			reviewed := findImportAttempt(observed.input.Attempts, joinedInputRReview)
			if reviewed == nil || reviewed.Report == nil || reviewed.Report.Commit != inputRHead {
				t.Fatalf("r's imported review = %+v, want the saved result at %s", reviewed, inputRHead)
			}
			if !c.multiStepInput && slices.ContainsFunc(observed.input.Attempts, func(a dispatch.TaskImportAttempt) bool {
				return a.LegacyTask == "r" && a.ID != joinedInputRReview && a.Report != nil
			}) {
				t.Fatal("the single-position r supplied an extra native result for the work head")
			}
		}
		if c.multiStepInput {
			wantInputs = []dispatch.WorkflowInput{{Attempt: joinedInputRReview}, {Attempt: joinedInputRWork, Attests: true}}
		}
		if len(attempt.Inputs) != len(wantInputs) || slices.ContainsFunc(wantInputs, func(want dispatch.WorkflowInput) bool {
			return !slices.Contains(attempt.Inputs, want)
		}) {
			t.Fatalf("prepared d imported inputs %+v, want the exact earlier attempts %+v", attempt.Inputs, wantInputs)
		}
	}
	if count > 1 || c.prepared && count != 1 {
		t.Fatalf("frozen import has %d current attempts for d: %s", count, observed.raw)
	}
	if c.olderCompleted {
		old := findImportAttempt(observed.input.Attempts, joinedEarlierReview)
		if old == nil || old.Current || old.Report == nil || old.Report.Commit != closedPullHead {
			t.Fatalf("older completed review should remain as history beside the current prepared attempt: %+v", old)
		}
	}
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
	case strings.HasPrefix(tail, "commits/") && strings.HasSuffix(tail, "/pulls"):
		g.fault("direct commit pull request read: %s %s", r.Method, r.URL.Path)
		notFound()
	case strings.HasPrefix(tail, "pulls/"):
		g.fault("direct pull request read: %s %s", r.Method, r.URL.Path)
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
		{http.MethodGet, "/repos/" + startedAgainRepo + "/pulls/47"},
		{http.MethodGet, "/repos/" + startedAgainRepo + "/commits/" + joinedPullHead + "/pulls"},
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

// joinedWayBack rolls back the two branch-removal migrations and the later changes
// to refusal keys, outbox send faults and retained task history.
// The live schema has retired write_mark, which a full rollback recreates with new
// values. Compare the original and restored rows without it.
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
	waysBack := []string{
		"_retained_task_history.up.sql",
		"_outbox_send_fault.up.sql",
		"_refusal_keys.up.sql",
		"_task_preparation_removed.up.sql",
		"_daemon_task_writes_removed.up.sql",
	}
	for _, suffix := range waysBack {
		if _, err := pool.Exec(ctx, wayBackOf(t, suffix), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back of the migration ending %s: %v", suffix, err)
		}
	}
	var marksRemoved bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from schema_version where version = 20261225235303)
		and not exists (select 1 from pg_attribute where attrelid = 'outbox'::regclass
			and attname = 'write_mark' and not attisdropped)`).Scan(&marksRemoved); err != nil {
		t.Fatalf("read the outbox schema after the ways back: %v", err)
	}
	if !marksRemoved {
		t.Fatal("the ways back must leave migration 20261225235303 applied and outbox.write_mark absent")
	}
	for id, whole := range queuedBeforeBoot {
		want := textRows(t, pool, `select ($1::jsonb #- '{row,write_mark}')::text`, whole)
		if got := textRows(t, pool, `select `+v34OutboxSnapshot+` from outbox o where id = $1::bigint`, id); !slices.Equal(got, want) {
			t.Fatalf("the way back restored queued row %s as %q, want %q", id, got, want)
		}
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != len(waysBack) {
		t.Fatalf("reapply the %d migrations: applied %d, error %v", len(waysBack), applied, err)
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
	board := newJoinedUpgradeBoard()
	if c.inputPassed {
		close(board.inputReady)
	}
	natsURL := workflowNATS(t)
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		return board.serve(t, pool, project, c)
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
		if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, artifact_id, source, given_by, given_at)
			values ($1, 1, 1, 'plan-doc', 'owner', $2, now())`, key, architect); err != nil {
			return err
		}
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
		if c.mixedMerged {
			tasks[0].Place = record.TaskPlace{Kind: record.PlaceMerge}
			tasks[0].Merges = true
			tasks[1].BlockText, tasks[1].Needs = "Implement the dependent task.", []string{"a", "c"}
			tasks = append(tasks, record.PlanTask{Task: "c", BlockText: "Port another part.", State: record.TaskDone,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps[2].Role, steps[2].Type, steps[2].Agent = "implementer", "implementation", "implementer-2"
			steps = append(steps, record.PlanStep{Task: "c", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"})
			passed["c"] = inputCHead
			if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, task_attestations)
				values ($1, 1, $1, now(), true)`, key); err != nil {
				return err
			}
		}
		if c.noPassedHead || !c.inputPassed {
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
		if c.multiStepInput {
			tasks[1].Place.Position = 2
			steps[1] = record.PlanStep{Issue: key, Generation: 1, Task: "r", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"}
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "r", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"})
		}
		for _, row := range tasks {
			if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position, merges)
				values ($1, 1, $2, 1, $3, coalesce($4::text[], '{}'), $5, $6, $7, $8)`,
				key, row.Task, row.BlockText, row.Needs, row.State, row.Place.Kind, row.Place.Position, row.Merges); err != nil {
				return err
			}
		}
		for _, row := range steps {
			if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
				values ($1, 1, $2, $3, $4, $5, '', $6)`, key, row.Task, row.Position, row.Role, row.Type, row.Agent); err != nil {
				return err
			}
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
		if c.mixedMerged {
			if err := records.SetJoinedHeads(ctx, tx, key, 1, "a", inputAHead, map[string]string{}); err != nil {
				return err
			}
			if err := seedV34TaskBranch(ctx, tx, key, "a", claim.TaskBranch(key, "a")); err != nil {
				return err
			}
		}
		if c.chain {
			if err := records.SetJoinedHeads(ctx, tx, key, 1, "r", inputRWorkHead, map[string]string{"i": inputIHead}); err != nil {
				return err
			}
		}
		if c.inputPassed && !c.noPassedHead {
			if err := seedJoinedCompletedInputs(ctx, tx, key, project, c); err != nil {
				return err
			}
		}
		if c.original {
			return seedJoinedOriginal(ctx, tx, key, string(project), reviewer)
		}
		if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "d", time.Now().UTC()); err != nil {
			return err
		}
		if c.inputPassed && !c.noPassedHead && !c.mixedMerged && (c.archive == "" || c.archive == "contradictory") {
			snapshot := c.snapshot()
			if c.staleInputs {
				snapshot["work:r"] = inputAHead
			}
			if err := records.SetJoinedHeads(ctx, tx, key, 1, "d", c.savedHead, snapshot); err != nil {
				return err
			}
		}
		saved := record.WaitedStart{StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: "Continue with the saved review brief."}
		switch {
		case c.mixedMerged:
			saved = record.WaitedStart{StepWaitFrom: phase.Implementing, StartFirst: true}
		case c.first:
			saved = record.WaitedStart{StepWaitFrom: phase.Reviewing, StartFirst: true}
		case c.pull == pullRowAndSaved40:
			saved.StartPull = record.PullRequestSnapshot{Known: true, Repo: startedAgainRepo, Number: 40}
		case c.pull == pullPreparedClosed:
			saved.StartPull = record.PullRequestSnapshot{Known: true, Repo: startedAgainRepo, Number: 47}
		}
		if err := records.KeepWaitedStart(ctx, tx, key, 1, "d", saved); err != nil {
			return err
		}
		payload := map[string]any{"generation": 1, "task": "d", "attempt": 1}
		checkpoint := func() error {
			_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('task_branch', $1, $2::jsonb, 0, now(), '')`, key, payload)
			return err
		}
		switch c.archive {
		case "valid", "ambiguous":
			payload["heads"] = map[string]string{claim.IssueBranch(key): inputAHead}
		case "stale", "contradictory":
			payload["heads"] = map[string]string{claim.IssueBranch(key): inputIHead}
		case "wrong_generation":
			payload["generation"] = 0
			payload["heads"] = map[string]string{claim.IssueBranch(key): inputAHead}
		}
		if c.mixedMerged {
			payload["heads"] = map[string]string{claim.TaskBranch(key, "d") + ".join": archiveJoinHead, inputAHead: inputAHead, inputCHead: inputCHead}
		}
		if err := checkpoint(); err != nil {
			return err
		}
		if c.archive == "ambiguous" {
			payload["heads"] = map[string]string{claim.IssueBranch(key): inputIHead}
			if err := checkpoint(); err != nil {
				return err
			}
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
	seedV34Tree(t, pool, cfg, key)
	if got := textRows(t, pool, `select version || ' ' || source from issue_plans where issue = $1 order by version`, key); !slices.Equal(got, []string{"1 owner"}) {
		t.Fatalf("the plan versions of %s = %q, want only the architect's version 1", key, got)
	}
	taskBranch := claim.TaskBranch(key, "d")
	if github != nil {
		github.branchOf = func() string { return taskBranch }
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedV34TaskBranch(ctx, tx, key, "d", taskBranch)
	}); err != nil {
		t.Fatalf("record d's v34 task branch: %v", err)
	}
	if github != nil {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			branch := taskBranch
			if c.mixedMerged {
				if _, err := tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
					failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha,
					base, merged_at, merged_as_own)
					values ($1, $2, 39, $3, $4, now() - interval '1 hour', '[]', 0, 0, '[]', 1, '', '', 'merged', 'MERGEABLE', $5, 'main', now(), true)`,
					key, startedAgainRepo, claim.TaskBranch(key, "a"), inputAHead, mergedPullHead); err != nil {
					return err
				}
			}
			if !c.pull.branchless() {
				for _, row := range c.pull.rowsOf() {
					var mergedAt *time.Time
					if row.state == record.PullRequestMerged {
						mergedAt = new(time.Now().UTC().Add(-time.Hour))
					}
					if _, err := tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
						failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha,
						base, merged_at, merged_as_own)
						values ($1, $2, $3, $4, $5, now() - interval '1 hour', '[]', 0, 0, '[]', $6, '', '', $7, 'MERGEABLE', '', 'main', $8::timestamptz, $8::timestamptz is not null)`,
						key, startedAgainRepo, row.number, branch, row.head, row.generation, row.state, mergedAt); err != nil {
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
	assertPreserved := func() {
		t.Helper()
		if github != nil {
			looked, compared, faults := github.read()
			if len(looked) != 0 || len(compared) != 0 || len(faults) != 0 {
				t.Fatalf("the daemon consulted GitHub directly for legacy preparation: listings %q, comparisons %q, faults %q", looked, compared, faults)
			}
		}
		wantStarts := "0"
		if c.original || c.olderCompleted {
			wantStarts = "1"
		}
		if got := textRows(t, pool, `select count(*)::text from step_starts where issue = $1 and task = 'd'`, key); !slices.Equal(got, []string{wantStarts}) {
			t.Fatalf("d has %q positional starts after the upgrade, want %s from the earlier release", got, wantStarts)
		}
		if got := textRows(t, pool, `select id::text from outbox_written where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key); len(got) != 0 {
			t.Fatalf("boot queued positional starts %v for %s", got, key)
		}
		if n := received(); n != 0 {
			t.Fatalf("the architect received %d task-stopped notices", n)
		}
		if stopped := writtenNotices(t, pool, key, "task-stopped"); len(stopped) != 0 {
			t.Fatalf("boot queued %d task-stopped notices", len(stopped))
		}
		wantRows := "1 1 0"
		switch {
		case c.mixedMerged || c.original || c.archive == "wrong_generation":
			wantRows = "1 0 0"
		case c.archive == "ambiguous":
			wantRows = "1 2 0"
		}
		if got := textRows(t, pool, `select concat_ws(' ', (select count(*) from schema_version where version = 20261224031758),
			(select count(*) from task_branch_rows_removed where issue = $1),
			(select count(*) from outbox where issue = $1 and kind = 'task_branch'))`, key); !slices.Equal(got, []string{wantRows}) {
			t.Fatalf("task-preparation migration, archived rows and remaining queued rows = %q, want %s", got, wantRows)
		}
		if c.archive == "wrong_generation" {
			got := textRows(t, pool, `select payload->>'generation' from daemon_task_writes_removed where issue = $1 and kind = 'task_branch'`, key)
			if !slices.Equal(got, []string{"0"}) {
				t.Fatalf("the retired writer archive holds generations %q, want only 0", got)
			}
		}
		if !c.original {
			want := map[string]string{}
			evidence := ""
			switch {
			case c.mixedMerged:
				want, evidence = c.snapshot(), "archived"
				switch c.mixedInputChange {
				case "foreign":
					want["foreign"] = closedPullHead
				case "missing":
					delete(want, "c")
				}
			case c.archive == "stale":
				want["a"] = inputIHead
				evidence = "archived"
			case c.archive == "valid":
				want, evidence = c.snapshot(), "archived"
			case c.archive == "contradictory":
				want, evidence = c.snapshot(), c.archive
			case c.archive == "ambiguous":
				evidence = c.archive
			case !c.inputPassed || c.noPassedHead || c.archive == "missing" || c.archive == "wrong_generation":
				evidence = "missing"
			default:
				want = c.snapshot()
			}
			if c.staleInputs {
				want["work:r"] = inputAHead
			}
			got := textRows(t, pool, `select joined_inputs::text from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key)
			var saved map[string]string
			if len(got) != 1 || json.Unmarshal([]byte(got[0]), &saved) != nil || !maps.Equal(saved, want) {
				t.Fatalf("d's durable joined_inputs = %q, want %v", got, want)
			}
			if got := textRows(t, pool, `select legacy_join_evidence from plan_tasks where issue = $1 and generation = 1 and task = 'd'`, key); !slices.Equal(got, []string{evidence}) {
				t.Fatalf("d's migrated checkpoint assessment = %q, want %q", got, evidence)
			}
		}
		if c.mixedMerged {
			assertV34MixedArchive(t, pool, key)
			if c.mixedInputChange == "" {
				basis, err := store.ReadTaskImportPreparedBasis(ctx, pool, key, 1)
				if err != nil {
					t.Fatal(err)
				}
				var live preparedImportBasis
				if err := json.Unmarshal(basis, &live); err != nil {
					t.Fatal(err)
				}
				if resolved, ready := live.storedPlan(1).JoinInputs("d"); !ready || !maps.Equal(resolved, map[string]string{"c": inputCHead}) {
					t.Fatalf("current dependency policy resolved d to %v, ready %t, want only c at %s", resolved, ready, inputCHead)
				}
			}
		}
		if c.changedWhileRead {
			id, column, head := "r", "joined_head", inputAHead
			if c.mixedMerged {
				id, column, head = "a", "passed_head", closedPullHead
			}
			if got := textRows(t, pool, `select `+column+` from plan_tasks where issue = $1 and generation = 1 and task = $2`, key, id); !slices.Equal(got, []string{head}) {
				t.Fatalf("%s's durable %s after the raced read = %q, want %s", id, column, got, head)
			}
		}
	}
	requireV34Store(t, pool)
	if c.mixedMerged {
		assertV34MixedBeforeBoot(t, pool, key)
	}
	if c.mixedInputChange != "" {
		changeV34MixedAfterArchive(t, st, key, c.mixedInputChange)
	}
	defer func() {
		if !t.Failed() {
			return
		}
		readCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var local json.RawMessage
		err := pool.QueryRow(readCtx, `select jsonb_build_object(
			'issue', (select jsonb_build_object('phase', phase, 'generation', generation, 'status', status,
				'dispatch_status', dispatch_status, 'stopped_by', stopped_by, 'released_for_wait_at', released_for_wait_at,
				'last_dispatch_seq', last_dispatch_seq) from issues where key = $1),
			'slots', (select jsonb_agg(to_jsonb(s)) from slots s where issue = $1),
			'joined_task', (select to_jsonb(t) from plan_tasks t where issue = $1 and task = 'd' and generation = 1),
			'branch_archive', (select jsonb_agg(to_jsonb(a) order by id) from task_branch_rows_removed a where issue = $1),
			'known_starts', (select jsonb_agg(to_jsonb(s) order by task, started_at) from retained_runs s where issue = $1),
			'outbox_writes', (select jsonb_agg(to_jsonb(o) order by id) from outbox_written o where issue = $1),
			'launches', (select jsonb_agg(jsonb_build_object('task', task_key, 'attempt', attempt, 'launch', launch,
				'process_generation', process_generation, 'ended_at', ended_at)) from task_agent_launches where issue = $1))`, key).Scan(&local)
		t.Logf("v34 local admission and launch facts for %s: %s (%v)", key, local, err)
		if view := board.lastRead.Load(); view != nil {
			t.Logf("v34 Dispatch readiness for %s at revision %d: admission %+v, tasks %+v, attempts %+v",
				key, view.Revision, view.Admission, view.Tasks, view.Attempts)
		}
	}()
	logs := &syncBuffer{}
	daemon := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	const wait = 30 * time.Second
	queueRefusal := func(reason string) bool {
		return slices.ContainsFunc(loggedLines(t, logs.String(), "could not reconcile a task issue"), func(line map[string]any) bool {
			return line["issue"] == key && strings.Contains(strings.ToLower(fmt.Sprint(line["error"])), reason)
		})
	}
	workerRole := claim.RoleReviewer
	if c.mixedMerged {
		workerRole = claim.RoleImplementer
	}
	workerSpawns := func(token claim.Token) int {
		n := 0
		for _, call := range rt.CallsOf("Spawn") {
			if call.Spec.Issue == key && call.Spec.Role == workerRole && (token == "" || call.Spec.Claim == token) {
				n++
			}
		}
		return n
	}
	if c.oldProof {
		testwait.WithinPolling(t, wait, testwait.Poll, "the queue to refuse the old proof capability", func() bool {
			select {
			case sent := <-board.imports:
				t.Fatalf("a prepared proof without capability reached the import route: %s", sent.raw)
			default:
			}
			return queueRefusal("prepared_placement_unsupported") && len(board.checks) != 0
		})
		daemon.stop()
		stage, err := store.ReadTaskWorkflowImport(ctx, pool, key)
		if err != nil || stage.ID == "" || stage.Imported || stage.Payload != nil ||
			len(board.imports) != 0 || len(board.snapshots) != 0 || len(board.launches) != 0 || workerSpawns("") != 0 {
			t.Fatalf("old proof advanced the staged import: id %q, complete %t, payload %s, imports %d, reads %d, launches %d, error %v",
				stage.ID, stage.Imported, stage.Payload, len(board.imports), len(board.snapshots), len(board.launches), err)
		}
		c.assertPreparedObservation(t, board, true)
		assertPreserved()
		return
	}
	reason := c.wantPreparedHold()
	held := c.inputPassed && !c.prepared && !c.original
	if held && reason == "" {
		t.Fatal("a refusal case needs an exact expected reason")
	}
	var observed joinedImportRequest
	testwait.WithinPolling(t, wait, testwait.Poll, "the queued workflow import or refusal "+reason, func() bool {
		select {
		case observed = <-board.imports:
			return true
		default:
		}
		if c.mixedMerged && c.prepared && queueRefusal("stale_inputs") {
			daemon.stop()
			assertPreserved()
			stage, err := store.ReadTaskWorkflowImport(ctx, pool, key)
			t.Fatalf("the exact archived join hit stale_inputs; prepared-pull checks %d, import %q payload %s complete %t, launches %d (stage read %v)",
				board.checkRequests.Load(), stage.ID, stage.Payload, stage.Imported, len(board.launches), err)
		}
		return held && queueRefusal(reason) && (!c.mixedMerged || !c.changedWhileRead || len(board.checks) != 0)
	})
	if held && observed.raw != nil {
		t.Fatalf("prepared case should hold for %s, but sent an import: %s", reason, observed.raw)
	}
	if observed.raw == nil {
		daemon.stop()
		stage, err := store.ReadTaskWorkflowImport(ctx, pool, key)
		if err != nil || stage.ID == "" || stage.Imported || stage.Payload != nil ||
			len(board.imports) != 0 || len(board.snapshots) != 0 || len(board.launches) != 0 || workerSpawns("") != 0 {
			t.Fatalf("refused import advanced: id %q, imported %t, payload %s, %d writes, %d launches, error %v",
				stage.ID, stage.Imported, stage.Payload, len(board.imports), len(board.launches), err)
		}
		c.assertPreparedObservation(t, board, true)
		assertPreserved()
		if c.mixedMerged {
			if got := textRows(t, pool, `select launch::text from task_agent_launches where issue = $1 and task_key = $2`, key, joinedNativeTaskKey); len(got) != 0 {
				t.Fatalf("a refused archive reserved native launches for d: %q", got)
			}
		}
		if c.mixedInputChange != "" {
			assertV34MixedRefusalKeepsAttempt(t, pool, key, stage)
		}
		return
	}

	waitStripped := func() {
		testwait.ReceiveWithin(t, wait, "the readback from the receiver that stripped the placement", "the receipt alone cannot prove the placement survived", board.snapshots)
		testwait.WithinPolling(t, wait, testwait.Poll, "the queue to refuse the incomplete prepared import readback", func() bool {
			stage, err := store.ReadTaskWorkflowImport(ctx, pool, key)
			if err != nil {
				t.Fatal(err)
			}
			if stage.Imported || len(board.launches) != 0 || workerSpawns("") != 0 {
				t.Fatalf("an import receipt without preserved placement completed locally or launched: complete=%t launches=%d",
					stage.Imported, len(board.launches))
			}
			return queueRefusal("prepared_placement_missing")
		})
	}
	if c.strippedReadback {
		waitStripped()
	}
	stopWhileOwed := func() {
		t.Helper()
		daemon.stop()
		stage, err := store.ReadTaskWorkflowImport(ctx, pool, key)
		var frozen bytes.Buffer
		if err != nil || stage.ID != observed.input.ID || stage.Imported || json.Compact(&frozen, stage.Payload) != nil ||
			!bytes.Equal(frozen.Bytes(), observed.raw) || len(board.launches) != 0 || workerSpawns("") != 0 {
			t.Fatalf("after the incomplete import: id %q, saved %s, complete %t, launch requests %d, error %v",
				stage.ID, stage.Payload, stage.Imported, len(board.launches), err)
		}
		for len(board.imports) > 0 {
			again := <-board.imports
			if !bytes.Equal(observed.raw, again.raw) {
				t.Fatalf("another request before reboot changed the frozen import: first %s, retry %s", observed.raw, again.raw)
			}
		}
		for len(board.snapshots) > 0 {
			<-board.snapshots
		}
	}
	restartWithFrozenImport := func() {
		t.Helper()
		rebindHeldPorts(t, &cfg)
		logs = &syncBuffer{}
		daemon = startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
		again := testwait.ReceiveWithin(t, wait, "the import retry", "the next boot must resend the frozen bytes", board.imports)
		if !bytes.Equal(observed.raw, again.raw) {
			t.Fatalf("reboot changed the frozen import: first %s, retry %s", observed.raw, again.raw)
		}
	}
	if c.rollback || c.strippedReadback {
		stopWhileOwed()
		if c.strippedReadback {
			restartWithFrozenImport()
			waitStripped()
			stopWhileOwed()
		}
		if c.rollback {
			tag, err := pool.Exec(ctx, `update plan_tasks set joined_head = $2
				where issue = $1 and generation = 1 and task = 'r' and joined_head = $3`, key, inputAHead, inputRWorkHead)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("change the durable input before retrying the saved import: %s, %v", tag, err)
			}
		}
		close(board.retry)
		restartWithFrozenImport()
	}
	imported := observed.input
	taskIndex := slices.IndexFunc(imported.Plan.Tasks, func(task dispatch.TaskImportPlanTask) bool { return task.ID == "d" })
	if imported.Plan.Generation != 1 || taskIndex < 0 || slices.Contains(imported.Stopped, "d") {
		t.Fatalf("imported plan = %+v, stopped tasks = %v, want the equivalent active task d at generation 1", imported.Plan, imported.Stopped)
	}
	task := imported.Plan.Tasks[taskIndex]
	wantRole, wantType, wantBrief := "reviewer", "review", "Review the port."
	if c.mixedMerged {
		wantRole, wantType, wantBrief = "implementer", "implementation", "Implement the dependent task."
	}
	if task.Role != wantRole || task.Type != wantType || !strings.Contains(task.Text, wantBrief) {
		t.Fatalf("imported task d = %+v, want %s %s with brief %q", task, wantRole, wantType, wantBrief)
	}
	c.assertPreparedImport(t, observed)
	testwait.ReceiveWithin(t, wait, "the imported workflow snapshot read", "the queue must read the converted issue", board.snapshots)
	testwait.WithinPolling(t, wait, testwait.Poll, "the import receipt to be saved", func() bool {
		stage, err := store.ReadTaskWorkflowImport(ctx, pool, key)
		if err != nil {
			t.Fatal(err)
		}
		return stage.Imported && stage.ID == imported.ID
	})
	if c.mixedMerged {
		view := board.lastRead.Load()
		if view == nil || !slices.ContainsFunc(view.Attempts, func(a joinedAttemptRead) bool {
			return a.TaskKey == joinedNativeTaskKey && a.Task == "d" && a.Current &&
				a.PreparedPlacement != nil && a.PreparedPlacement.PullRequest == 47 && a.PreparedPlacement.Revision == joinedPullHead &&
				slices.Equal(a.Inputs, []dispatch.WorkflowInput{{Attempt: joinedInputAReview}, {Attempt: joinedInputCWork}})
		}) {
			t.Fatalf("prepared open pull and both exact input edges are missing from the authenticated workflow readback: %+v", view)
		}
	}

	if c.original {
		daemon.stop()
		attempt := findImportAttempt(imported.Attempts, joinedOriginalAttempt)
		if attempt == nil || !attempt.Current || attempt.Task != "d" || len(attempt.Launches) != 1 {
			t.Fatalf("imported attempts = %+v, want d's original attempt with its serving launch", imported.Attempts)
		}
		launch := attempt.Launches[0]
		if launch.Number != 3 || launch.Session != joinedOriginalSession || launch.Retired || launch.Placement == nil ||
			launch.Placement.Revision != inputAHead {
			t.Fatalf("imported original launch = %+v, want launch 3 for the same session and checkout", launch)
		}
		if got := textRows(t, pool, `select concat_ws(' ', attempt::text, launch, session, process_generation)
			from task_agent_launches where issue = $1 and task_key = $2`, key, joinedNativeTaskKey); !slices.Equal(got, []string{joinedOriginalAttempt + " 3 " + joinedOriginalSession + " 3"}) {
			t.Fatalf("d's adopted native custody = %q, want the original attempt, launch and process", got)
		}
		if len(board.launches) != 0 {
			t.Fatal("boot sent a new launch request for d's serving attempt")
		}
		if spawned := launchesOf(rt, reviewer); len(spawned) != 0 {
			t.Fatalf("boot started %d replacement processes for the original reviewer", len(spawned))
		}
	} else if c.conflictingSnapshot {
		attempt := slices.IndexFunc(imported.Attempts, func(a dispatch.TaskImportAttempt) bool { return a.Task == "d" && a.Current })
		if attempt < 0 {
			t.Fatal("the contradictory snapshot has no prepared current attempt")
		}
		testwait.WithinPolling(t, wait, testwait.Poll, "the contradictory snapshot to reach native launch custody", func() bool {
			_, found, err := st.LatestTaskLaunch(ctx, key, joinedNativeTaskKey, imported.Attempts[attempt].ID)
			if err != nil {
				t.Fatal(err)
			}
			return found
		})
		reconcileJoinedPull(t, natsURL, cfg.Project, key)
		daemon.stop()
		if len(board.launches) != 0 || workerSpawns("") != 0 {
			t.Fatalf("a contradictory snapshot sent %d native launch requests and started %d reviewers", len(board.launches), workerSpawns(""))
		}
	} else {
		if !c.inputPassed {
			daemon.stop()
			if len(board.launches) != 0 {
				t.Fatal("d launched while its input was pending")
			}
			close(board.inputReady)
			rebindHeldPorts(t, &cfg)
			daemon = startDaemon(t, cfg, o)
		}
		wantAttempt := joinedNativeAttempt
		for _, attempt := range imported.Attempts {
			if attempt.Task == "d" && attempt.Current {
				wantAttempt = attempt.ID
				if len(attempt.Launches) != 0 {
					t.Fatalf("waiting d already imported launches: %+v", attempt.Launches)
				}
			}
		}
		launch := testwait.ReceiveWithin(t, wait, "the first native launch request", "the imported task must become launchable", board.launches)
		team, err := st.TaskTeamRun(ctx, key)
		if err != nil || team == "" || launch.attempt != wantAttempt || launch.number != "1" ||
			launch.binding.BindingID == "" || launch.binding.TeamRun != team || launch.binding.Session != "" {
			t.Fatalf("first native launch = %+v, want a new binding for %s launch 1 owned by team %s, error %v", launch, wantAttempt, team, err)
		}
		wantNumber, wantHead := 0, ""
		if c.prepared {
			wantNumber, wantHead = 47, joinedPullHead
		}
		if launch.binding.Repository != startedAgainRepo || launch.binding.PullRequest != wantNumber || launch.binding.Revision != wantHead {
			t.Fatalf("first native launch bound %s#%d at %q, want %s#%d at %q",
				launch.binding.Repository, launch.binding.PullRequest, launch.binding.Revision, startedAgainRepo, wantNumber, wantHead)
		}
		var worker claim.Token
		if c.prepared && !c.rollback {
			testwait.WithinPolling(t, wait, testwait.Poll, "the first native prepared worker to start", func() bool {
				saved, found, err := st.LatestTaskLaunch(ctx, key, joinedNativeTaskKey, wantAttempt)
				if err != nil {
					t.Fatal(err)
				}
				if !found || saved.Launch != 1 || saved.BindingID != launch.binding.BindingID || saved.ProcessGeneration == 0 {
					return false
				}
				worker = saved.Claim
				return worker != "" && workerSpawns(worker) != 0
			})
		}
		daemon.stop()
		if worker != "" && (workerSpawns(worker) != 1 || workerSpawns("") != 1) {
			t.Fatalf("prepared launch %s/1 spawned claim %s %d times with %d total reviewers, want one",
				wantAttempt, worker, workerSpawns(worker), workerSpawns(""))
		}
		if c.rollback {
			for len(board.launches) > 0 {
				<-board.launches
			}
			rebindHeldPorts(t, &cfg)
			daemon = startDaemon(t, cfg, o)
			repeated := testwait.ReceiveWithin(t, wait, "the same first native launch after restart", "launch 1 has no confirmation yet", board.launches)
			daemon.stop()
			if repeated != launch {
				t.Fatalf("restarted launch = %+v, want the same request %+v", repeated, launch)
			}
		}
	}
	c.assertPreparedObservation(t, board, false)
	assertPreserved()
	if c.rollback {
		joinedWayBack(t, ctx, st, key, queuedBeforeBoot)
	}
}

const (
	joinedInputAWork    = "e3257ed6-0bf9-43f1-b49f-134f09131d59"
	joinedInputAReview  = "1eef03c9-19c0-43f5-b178-20ea1924c667"
	joinedInputIWork    = "727169d4-3756-4e74-8659-9b77ea2c4d3c"
	joinedInputRReview  = "7db243f3-faa3-4e66-8ee4-5cf5c4088e1f"
	joinedInputRWork    = "17c543e5-215c-4197-8bf3-ea376eb813d8"
	joinedEarlierReview = "df24abb1-349c-40cb-88ca-1fb706d34e27"
	joinedInputCWork    = "7fb06e00-185c-4142-a334-7e776dd41336"
)

func seedJoinedCompletedInputs(ctx context.Context, tx pgx.Tx, issue, project string, c joinedCase) error {
	type endedStep struct {
		task, attempt string
		role          claim.Role
		place         int
		input, output string
	}
	steps := []endedStep{
		{"a", joinedInputAWork, claim.RoleImplementer, 1, branchBaseCommit, inputAHead},
		{"a", joinedInputAReview, claim.RoleReviewer, 2, inputAHead, inputAHead},
	}
	if c.mixedMerged {
		steps = append(steps, endedStep{"c", joinedInputCWork, claim.RoleImplementer, 1, branchBaseCommit, inputCHead})
	}
	if c.chain {
		steps = []endedStep{
			{"i", joinedInputIWork, claim.RoleImplementer, 1, branchBaseCommit, inputIHead},
			{"r", joinedInputRReview, claim.RoleReviewer, 1, inputIHead, inputRHead},
		}
	}
	if c.multiStepInput {
		steps = []endedStep{
			{"i", joinedInputIWork, claim.RoleImplementer, 1, branchBaseCommit, inputIHead},
			{"r", joinedInputRWork, claim.RoleImplementer, 1, inputIHead, inputRWorkHead},
			{"r", joinedInputRReview, claim.RoleReviewer, 2, inputRWorkHead, inputRHead},
		}
	}
	if c.olderCompleted {
		steps = append(steps, endedStep{"d", joinedEarlierReview, claim.RoleReviewer, 1, inputAHead, closedPullHead})
	}
	for order, step := range steps {
		token, err := claim.NewToken(project, issue, step.role)
		if err != nil {
			return err
		}
		started := time.Now().UTC().Add(time.Duration(order-3) * time.Minute)
		if _, err := tx.Exec(ctx, `insert into step_starts (issue, task, generation, kind, place, starts, started_at, entry, claim,
			role, run, record, branch, start_commit, end_commit)
			values ($1, $2, 1, 'step', $3, 1, $4, $5, $6, $7, 'ended',
				jsonb_build_object('id', $8::text, 'session', $9::text, 'result', 'passed', 'endCommit', $11::text),
				$10, $12, $11)`, issue, step.task, step.place, started, order+1, token, step.role, step.attempt,
			"input-"+step.attempt, claim.IssueBranch(issue), step.output, step.input); err != nil {
			return err
		}
	}
	return nil
}

func seedJoinedOriginal(ctx context.Context, tx pgx.Tx, issue, project string, reviewer claim.Token) error {
	locator, err := json.Marshal(workingPane(reviewer))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, locator,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, given_entry, served_entry)
		values ($1, $2, $3, $3, 'reviewer', 3, $4, '', $5::jsonb, 'working', 0, 0, 0, 0, 1, 7, 7)`,
		reviewer, project, issue, joinedOriginalSession, locator); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into step_starts (issue, task, generation, kind, place, starts, started_at, entry, claim,
		role, run, record, branch, start_commit)
		values ($1, 'd', 1, 'step', 1, 1, now(), 7, $2, 'reviewer', 'open',
			jsonb_build_object('id', $3::text, 'session', $4::text), $5, $6)`,
		issue, reviewer, joinedOriginalAttempt, joinedOriginalSession, claim.TaskBranch(issue, "d"), inputAHead)
	return err
}

func passLegacyV34Review(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, cfg config.Config, issue, task string, reviewer claim.Token, head string) {
	t.Helper()
	if reviewer == "" {
		t.Fatalf("the release left no open reviewer run for task %s of %s", task, issue)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: reviewer,
			StepTask: task, StepPlace: 2, Decision: &record.ReviewDecision{State: "approved", Head: head, Body: "Approved."}})
	}); err != nil {
		t.Fatalf("retain the earlier release's approval of task %s: %v", task, err)
	}
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Repositories = testRepositories
	engine := workflow.New(records, engineCfg, quietLogger(), workflowtest.Core)
	applyCompletion(t, pool, "review:"+issue+":"+task, intake.HandoffComplete{Issue: issue, Task: task, Place: 2,
		Generation: 1, Role: claim.RoleReviewer, Claim: reviewer, Commit: head, Summary: "Approved.", Verdict: "pass",
		HandoffRecord: "retained-review-" + task, HandoffVersion: 1}, engine)
}

func seedV34Tree(t *testing.T, pool *store.Pool, cfg config.Config, key string) {
	t.Helper()
	issue := startedAgainIssue(cfg, key, key, phase.Reviewing)
	if _, err := pool.Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status,
		rank, last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $1, $2, $1, 'reviewing', 1, $3, $1, $4, true, $3, $5, 'main', $5)`,
		key, cfg.Project, issue.Status, issue.LastDispatchSeq, startedAgainRepo); err != nil {
		t.Fatalf("seed the v34 issue %s: %v", key, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into slots (issue, index, admitted_at)
		select $1, count(*)::integer, $2 from slots`, key, time.Now().UTC()); err != nil {
		t.Fatalf("seed the v34 admission slot of %s: %v", key, err)
	}
	openTree(t, pool, cfg.Project, key)
}

func reconcileJoinedPull(t *testing.T, natsURL, project, issue string) {
	t.Helper()
	const kind = "pull_request.finalized"
	event := busEvent{
		ID: 987654321, Key: issue, Type: kind, Seq: 2, At: time.Now().UTC(),
		Actor: map[string]any{"kind": "system", "id": "pull-request-finalized"},
		Payload: map[string]any{
			"repository": startedAgainRepo, "number": 47, "head": closedPullHead,
			"merge": inputIHead, "state": "merged", "base": "main", "protected": true,
		},
	}
	subject := fmt.Sprintf("notifications.dispatch.issue.%s.%s.%s", project, issue, kind)
	raw, err := json.Marshal(dispatchEnvelope(subject, event.ID, event.raw()))
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(t.Context(), subject, raw)
	if err != nil {
		t.Fatal(err)
	}
	dispatchHandled(t, js, project, ack.Sequence)
}
