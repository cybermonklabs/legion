package daemon

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const cutoverRelease = "testdata/legion-v19.57.3"

var cutoverReleaseText = []string{"0052_dispatch_issues", "0067_phase_assignment",
	"20261109191929_outbox_write_mark", "20261110225246_backward_moves_and_cap_told",
	"20261110235320_design_gates_publish"}

const (
	cutoverRepairLine = "cutover merger repair:"
	cutoverOwedLine   = "workflow: the cutover owes a stopped merger its merging task"
	cutoverTold       = "cutover owed the merger its merging task"
)

const cutoverOldContract = 68

const cutoverStoredSeq = 5

const (
	cutoverWait = 90 * time.Second
	cutoverPoll = 100 * time.Millisecond
)

const cutoverIdleTick = 250 * time.Millisecond

const cutoverEntrySweep = time.Second

// A's merger gets the relaunch sentence at ready and a merging task from the outbox. The test
// holds that start (cutoverStartHold) to check both orders. If the relaunch turn ends first, the
// merging task reaches an idle claim with nothing to replace. If the relaunch turn still runs,
// the merging task is published into it and names the delivery it replaces. The relaunch
// sentence is told once in either order, because its card takes it before merging begins.
func TestTheCutoverStartsTheMergersTheOldBuildLeftStopped(t *testing.T) {
	t.Parallel()
	t.Run("the relaunch turn ends before the merging task", cutoverBootsTwice)
	t.Run("the merging task goes during the relaunch turn", cutoverReplacesTakenRelaunch)
}

// cutoverBootsTwice gives A's merging task after the relaunch sentence's turn has ended.
func cutoverBootsTwice(t *testing.T) {
	rig := newCutoverRig(t)
	ctx := context.Background()

	mark := rig.startOrOweMark(t)

	rig.boot(t)
	first := rig.logs

	passed := []struct {
		issue cutoverIssue
		by    supervise.SuspendSource
		why   string
	}{
		{rig.op, supervise.SuspendedByOperator, "O's merger: the operator suspended it, and that suspension holds until the operator resumes the agent"},
		{rig.b, supervise.SuspendedByReleased, "B's merger: its release armed a backstop, which wakes it"},
		{rig.n, supervise.SuspendedByReleased, "N's merger: its phase row holds no READY head, so the old build never moved N to awaiting_merge"},
		{rig.c, supervise.SuspendedByReleased, "C's merger: its pull request is closed without a merge, and the merger merges only an open one"},
		{rig.te, supervise.SuspendedByReleased, "T's merger: T stands in testing, whose owner is the tester, and the repair owes a start only to the owner of merging"},
	}
	for _, merger := range passed {
		rig.passedOver(t, merger.issue, merger.by, merger.why)
	}
	rig.keptItsReady(t, rig.s, "S's merger: the start the old record queued for it already covers it (StartFor)")

	rig.connect(t, rig.a)
	// Wait for the relaunch delivery to retire so the merging task has nothing to replace.
	rig.relaunchRetired(t, rig.a)
	rig.merging.release()
	rig.connect(t, rig.g)
	if resumed := rig.launches(rig.g.merger, 0); len(resumed) != 1 || resumed[0].Method != "Resume" {
		t.Fatalf("G's merger was launched by %v, want one Resume: the start resumes the claim the release kept", cutoverMethods(resumed))
	}
	rig.await(t, "the boot's own fact (DaemonBooted), with its resume by rule and admission's pass, to be applied", func() bool {
		return rig.bootsApplied(t) == 1
	})
	rig.settled(t, rig.a)
	rig.settled(t, rig.g)
	rig.toldOnce(t, rig.a)
	rig.toldOnce(t, rig.g)
	rig.connect(t, rig.s)
	rig.settled(t, rig.s)
	rig.toldTheQueuedTask(t, rig.s)

	repairs := cutoverLogged(t, first, cutoverRepairLine)
	if len(repairs) != 1 {
		t.Fatalf("the first boot wrote %d records starting %q, want one: %v", len(repairs), cutoverRepairLine, repairs)
	}
	if count, issues := repairs[0]["count"], cutoverIssues(repairs[0]["issues"]); count != float64(2) ||
		!slices.Equal(issues, []string{rig.g.key, rig.e.key}) {
		t.Fatalf("the first boot's repair record %v names %v mergers, %v; want 2, %s and %s: G's and E's mergers are the ones the old build left released with no backstop",
			repairs[0]["msg"], count, issues, rig.g.key, rig.e.key)
	}
	owed := cutoverLogged(t, first, cutoverOwedLine)
	if len(owed) != 2 {
		t.Fatalf("the repair wrote %d lines %q, want one for each of G and E: %v", len(owed), cutoverOwedLine, owed)
	}
	for _, line := range owed {
		if line["needsSlot"] != mark {
			t.Fatalf("the repair owed %v a start whose slot mark is %v, want %v, the mark StartOrOwe writes for a start of merging",
				line["issue"], line["needsSlot"], mark)
		}
	}

	rig.await(t, "E's merger start held by its tree's closed design gate", func() bool {
		return strings.Contains(rig.startWaits(t, rig.e.key), "design gate")
	})
	if launched := rig.launches(rig.e.merger, 0); len(launched) != 0 {
		t.Fatalf("E's merger was launched by %v while its tree's design gate was closed, want no start", cutoverMethods(launched))
	}
	approved := 2
	rig.board.approve("spec-"+rig.e.key, approved, 2)
	putOutboxGate(t, rig.pool, rig.records, record.DesignGate{Issue: rig.e.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + rig.e.key,
		LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true})
	if _, err := rig.pool.Exec(ctx, "update outbox set next_at = now() where issue = $1 and kind = 'supervise'", rig.e.key); err != nil {
		t.Fatalf("let the backoff of E's merger start go: %v", err)
	}
	rig.connect(t, rig.e)
	rig.settled(t, rig.e)
	rig.toldOnceWithNews(t, rig.e, 2)

	rig.notStarted(t, rig.d.merger, "D's merger has nothing to do: its pull request merged")
	claims := rig.daemon.claims()
	if held := listedClaim(t, claims, rig.d.merger); held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
		t.Fatalf("D's merger stands %s by %q, want suspended by released: no start reached it", held.State, held.SuspendedBy)
	}
	for _, issue := range []cutoverIssue{rig.g, rig.e} {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
			rig.staysReleased(t, issue.key, role, "the repair starts the merger and no other role")
		}
	}
	rig.staysReleased(t, rig.te.key, claim.RoleTester, "T's tester is released level with its entry, and no boot step starts such a claim")

	applyCompletion(t, rig.pool, "handoff:"+rig.g.key+":cutover", intake.HandoffComplete{Issue: rig.g.key, Role: claim.RoleMerger,
		Claim: rig.g.merger, Generation: 1, Commit: rig.g.head, Summary: "The pull request waits in the merge queue."}, startedAgainEngine(rig.cfg))
	rig.releaseAgain(t, rig.g)
	rig.matchesTheSelection(t, rig.g)
	rig.toldOnce(t, rig.a)
	rig.toldOnce(t, rig.g)
	rig.toldOnceWithNews(t, rig.e, 2)
	rig.toldTheQueuedTask(t, rig.s)
	rig.keptItsReady(t, rig.s, "S's merger: the start the old record queued for it already covers it (StartFor)")
	rig.daemon.stop()

	calls := len(rig.rt.Calls())
	rebindHeldPorts(t, &rig.cfg)
	rig.boot(t)
	rig.await(t, "the second boot's own fact (DaemonBooted), with its resume by rule and admission's pass, to be applied", func() bool {
		return rig.bootsApplied(t) == 2
	})
	if queued := rig.startsQueued(t, rig.g.key, claim.RoleMerger); queued != 0 {
		t.Fatalf("the second boot queued %d starts of G's merger, want none: the repair ran at the first boot", queued)
	}
	if launched := rig.launches(rig.g.merger, calls); len(launched) != 0 {
		t.Fatalf("the second boot launched G's merger by %v, want no start: the repair ran at the first boot", cutoverMethods(launched))
	}
	repairs = cutoverLogged(t, rig.logs, cutoverRepairLine)
	if len(repairs) != 1 || repairs[0]["count"] != float64(0) || len(cutoverIssues(repairs[0]["issues"])) != 0 ||
		!strings.Contains(fmt.Sprint(repairs[0]["msg"]), "0 mergers") {
		t.Fatalf("the second boot wrote the records %v starting %q, want one naming 0 mergers", repairs, cutoverRepairLine)
	}
	for _, merger := range passed {
		rig.passedOver(t, merger.issue, merger.by, merger.why)
	}
	rig.staysReleased(t, rig.te.key, claim.RoleTester, "T's tester is released level with its entry, and no boot step starts such a claim")

	rig.await(t, "the outbox to hold no Dispatch message", func() bool {
		var waiting int
		if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(record.OutboxKindDispatchMessage)).Scan(&waiting); err != nil {
			t.Fatalf("count the Dispatch messages the outbox holds: %v", err)
		}
		return waiting == 0
	})
	for _, want := range []struct {
		issue cutoverIssue
		told  int
	}{{rig.a, 0}, {rig.g, 1}, {rig.e, 1}, {rig.d, 0}, {rig.op, 0}, {rig.b, 0}, {rig.n, 0}, {rig.c, 0}, {rig.te, 0}, {rig.s, 0}} {
		if told := rig.cutoverMessages(want.issue.key); told != want.told {
			t.Errorf("Dispatch received %d cutover messages on %s over both boots, want %d", told, want.issue.key, want.told)
		}
	}
}

const cutoverStalePluginEnd = "Your previous process ended because it ran an older plugin and was started again on the current one."

// cutoverReplacesTakenRelaunch proves the merging task is published during the relaunch turn,
// and that replacing its taken delivery does not put the sentence back into the merging task.
func cutoverReplacesTakenRelaunch(t *testing.T) {
	rig := newCutoverRig(t)
	endTurn := rig.holdRelaunchResult(t, rig.a)
	rig.boot(t)
	rig.connect(t, rig.a)

	var relaunchID string
	rig.await(t, "A's merger to take the relaunch card and stay in its turn", func() bool {
		c := rig.daemon.claim(rig.a.merger)
		if c.State != string(supervise.StateWorking) || c.Pending == nil || c.Pending.ConfirmedAt == nil ||
			!(supervise.Delivery{ID: c.Pending.ID}).Relaunch() {
			return false
		}
		relaunchID = c.Pending.ID
		return true
	})
	rig.merging.release()
	rig.await(t, "A's merging task to be published during its relaunch turn", func() bool {
		c := rig.daemon.claim(rig.a.merger)
		return c.State == string(supervise.StateWorking) && c.Pending != nil && c.Pending.ID != relaunchID &&
			c.Pending.Phase == phase.Merging && c.Pending.DeliveredAt != nil && c.Pending.ConfirmedAt == nil
	})
	endTurn()
	rig.settled(t, rig.a)

	if relaunches := rig.relaunchPrompts(rig.a.merger); len(relaunches) != 1 || !strings.HasPrefix(relaunches[0], cutoverStalePluginEnd) {
		t.Fatalf("A's merger was sent the relaunch prompts %q, want one that opens %q", relaunches, cutoverStalePluginEnd)
	}
	want := resumeTaskOf(t, rig.pool, rig.engine, rig.a.key)
	told := rig.tasks(rig.a.merger)
	if len(told) != 1 {
		t.Fatalf("A's merger was given the tasks %q, want its merging task %q once", told, want)
	}
	replacement := "This task replaces the earlier task " + relaunchID + "."
	if !strings.Contains(told[0], replacement) || !strings.HasSuffix(told[0], "\n\n"+want) ||
		strings.Contains(told[0], cutoverStalePluginEnd) {
		t.Fatalf("A's merger was given %q, want the task %q naming its replacement of %s without repeating the relaunch sentence",
			told[0], want, relaunchID)
	}
}

type cutoverRig struct {
	cfg                            config.Config
	project                        string
	pool                           *store.Pool
	records                        *record.Postgres
	rt                             *releaseRuntime
	built                          *built
	board                          *liveDispatch
	o                              overrides
	engine                         *workflow.Engine
	daemon                         *daemon
	logs                           *syncBuffer
	a, g, e, d, op, b, n, c, te, s cutoverIssue
	child                          string
	upgraded                       map[string]cutoverMergerRow
	mu                             sync.Mutex
	agents                         map[claim.Token][]*cutoverAgent
	notices                        *noticeListener
	merging                        *cutoverStartHold
	results                        map[claim.Token]<-chan struct{}
}

type cutoverIssue struct {
	key    string
	number int
	head   string
	merger claim.Token
}

func (r *cutoverRig) roots() []cutoverIssue {
	return []cutoverIssue{r.a, r.g, r.e, r.d, r.op, r.b, r.n, r.c, r.te, r.s}
}

type cutoverMergerRow struct {
	handoff, verdict, summary, completed string
	entry                                int64
	task                                 string
}

func (r *cutoverRig) mergerRow(t *testing.T, issue cutoverIssue) cutoverMergerRow {
	t.Helper()
	var row cutoverMergerRow
	var rowEntry int64
	var rowTask string
	if err := r.pool.QueryRow(context.Background(), `select handoff_commit, verdict, summary, completed_at::text, entry, entry_task
		from phases where issue = $1 and role = $2`, issue.key, string(claim.RoleMerger)).Scan(
		&row.handoff, &row.verdict, &row.summary, &row.completed, &rowEntry, &rowTask); err != nil {
		t.Fatalf("read %s's merger phases row: %v", issue.key, err)
	}
	var run record.Run
	var found bool
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := record.NewStore().EntryRuns(ctx, tx, []string{issue.key})
		run, found = record.RoleEntryRun(runs, issue.key, claim.RoleMerger)
		return err
	}); err != nil {
		t.Fatalf("read the entry runs of %s: %v", issue.key, err)
	}
	if found {
		row.entry, row.task = run.Entry.Entry, run.Entry.Task
	} else {
		row.entry, row.task = rowEntry, rowTask
	}
	return row
}

func newCutoverRig(t *testing.T) *cutoverRig {
	t.Helper()
	ctx := context.Background()
	st, dsn := cutoverReleaseStore(t)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN = dsn
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 24 * 60}
	cfg.AdmissionCap = 16
	notices := newNoticeListener()
	listener := httptest.NewServer(notices)
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	rig := &cutoverRig{cfg: cfg, project: project, pool: st.Pool(), records: record.NewStore(), built: &built{}, notices: notices,
		engine: workflow.New(record.NewStore(), engineConfig(cfg, "", nil), quietLogger(), workflowtest.Core),
		board:  newLiveDispatch(t, cfg.Project), agents: map[claim.Token][]*cutoverAgent{}, upgraded: map[string]cutoverMergerRow{}}
	rig.board.lists = true
	rig.cfg.DispatchURL = rig.board.url
	for i, issue := range []*cutoverIssue{&rig.a, &rig.g, &rig.e, &rig.d, &rig.op, &rig.b, &rig.n, &rig.c, &rig.te, &rig.s} {
		key := cfg.Project + "-" + strconv.Itoa(i+1)
		*issue = cutoverIssue{key: key, number: 400 + i + 1, head: fmt.Sprintf("%040x", 0xa11ce00000+i+1), merger: rig.token(t, key, claim.RoleMerger)}
		stands := phase.Merging
		if issue == &rig.te {
			stands = phase.Testing
		}
		rig.board.show(key, workflow.PhaseStatus(stands))
	}
	rig.child = cfg.Project + "-11"
	rig.board.place(rig.child, workflow.PhaseStatus(phase.Implementing), rig.d.key, false)
	rig.board.approve("spec-"+rig.e.key, 1, 2)
	rig.seed(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the record legion-v19.57.3 left to this head's schema: %v", err)
	}
	for _, issue := range rig.roots() {
		var entry, given, served int64
		var task string
		if err := st.Pool().QueryRow(ctx, `select p.entry, p.entry_task, c.given_entry, c.served_entry from phases p
			join claims c on c.token = $2 where p.issue = $1 and p.role = 'merger'`, issue.key, string(issue.merger)).Scan(
			&entry, &task, &given, &served); err != nil {
			t.Fatalf("read the entry of %s's merger after the upgrade: %v", issue.key, err)
		}
		if entry != 1 || task != "" || given != 1 || served != 1 {
			t.Fatalf("%s's merger stands at entry %d with task %q, given %d and served %d after the upgrade; want entry 1 with no task, given 1 and served 1, where the fill puts a merger that took its merging task",
				issue.key, entry, task, given, served)
		}
		rig.upgraded[issue.key] = rig.mergerRow(t, issue)
	}
	var entry, given, served int64
	if err := st.Pool().QueryRow(ctx, `select p.entry, c.given_entry, c.served_entry from phases p
		join claims c on c.token = $2 where p.issue = $1 and p.role = 'tester'`, rig.te.key, string(rig.token(t, rig.te.key, claim.RoleTester))).Scan(
		&entry, &given, &served); err != nil {
		t.Fatalf("read the entry of %s's tester after the upgrade: %v", rig.te.key, err)
	}
	if entry != 1 || given != 1 || served != 1 {
		t.Fatalf("%s's tester stands at entry %d, given %d and served %d after the upgrade; want entry 1, given 1 and served 1, where the fill puts a tester that took its testing task",
			rig.te.key, entry, given, served)
	}

	rig.rt = &releaseRuntime{Runtime: fake.NewRuntime(), image: runtime.PodImageConfigured, sandboxName: "legion-" + project + "-cutover"}
	rig.rt.InPod = true
	rig.o = fakeRuntime(rig.rt, rig.built)
	rig.o.clock = supervise.RealClock{}
	rig.o.workflowTokens = &workflowTokenRecorder{}
	rig.o.githubAPI = rig.github(t)
	rig.o.idleTick = cutoverIdleTick
	rig.o.entrySweep = cutoverEntrySweep
	relaunchable := true
	rig.o.pluginRelaunchable = &relaunchable
	rig.merging = &cutoverStartHold{issue: rig.a.key, released: make(chan struct{})}
	rig.o.beforeStartTask = rig.merging.before
	rig.results = map[claim.Token]<-chan struct{}{}
	return rig
}

func cutoverReleaseStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dsn := testdb.Database(t, "legion_cutover")
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store legion-v19.57.3 leaves: %v", err)
	}
	t.Cleanup(st.Close)
	listed, err := os.ReadFile(filepath.Join(cutoverRelease, "migrations.txt"))
	if err != nil {
		t.Fatalf("read legion-v19.57.3's migration list: %v", err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	embedded := make(map[int]migrations.Migration, len(all))
	for _, migration := range all {
		embedded[migration.Version] = migration
	}
	var release []migrations.Migration
	for _, name := range strings.Fields(string(listed)) {
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("legion-v19.57.3's migration %q names no version: %v", name, err)
		}
		migration, ok := embedded[version]
		if !ok || migration.Name != name+".up.sql" {
			t.Fatalf("legion-v19.57.3 embeds %s, and this head embeds %q at version %d", name, migration.Name, version)
		}
		if slices.Contains(cutoverReleaseText, name) {
			text, err := os.ReadFile(filepath.Join(cutoverRelease, migration.Name))
			if err != nil {
				t.Fatalf("read legion-v19.57.3's text of %s: %v", migration.Name, err)
			}
			migration.SQL = string(text)
		}
		release = append(release, migration)
	}
	slices.SortFunc(release, func(x, y migrations.Migration) int { return cmp.Compare(x.Version, y.Version) })
	applyMigrationsByHand(t, st, release)
	return st, dsn
}

func (r *cutoverRig) seed(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in legion-v19.57.3's columns: %v", what, err)
		}
	}
	for _, issue := range r.roots() {
		stands, status := "awaiting_merge", workflow.PhaseStatus(phase.Merging)
		switch issue {
		case r.n:
			stands = string(phase.Merging)
		case r.te:
			stands, status = string(phase.Testing), workflow.PhaseStatus(phase.Testing)
		}
		exec("the root "+issue.key, `insert into issues (key, tree, project, title, phase, generation, status, rank,
			last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, $2, $1, $6, 1, $3, $1, $4, true, $3, $5, 'main', $5)`,
			issue.key, r.cfg.Project, status, cutoverStoredSeq, startedAgainRepo, stands)
		exec("the tree of "+issue.key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`,
			r.project, issue.key)
		state, mergeSHA := string(record.PullRequestOpen), ""
		switch issue {
		case r.d:
			state, mergeSHA = string(record.PullRequestMerged), fmt.Sprintf("%040x", 0xd0e0000000+issue.number)
		case r.c:
			state = string(record.PullRequestClosed)
		}
		exec("the pull request of "+issue.key, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
			values ($1, $2, $3, $4, $5, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', $6, 'MERGEABLE', $7)`,
			issue.key, startedAgainRepo, issue.number, claim.IssueBranch(issue.key), issue.head, state, mergeSHA)
		if issue == r.n {
			exec("the merger's phase row on "+issue.key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
				assignment) values ($1, 'merger', $2, '', 0, '', '', $3)`, issue.key, string(issue.merger), cutoverAssignment(issue.key, phase.Merging))
			continue
		}
		exec("the merger's READY on "+issue.key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary, completed_at,
			assignment) values ($1, 'merger', $2, $3, 1, '', 'READY: the reviewed head is ready to merge.', now() - interval '2 hours', $4)`,
			issue.key, string(issue.merger), issue.head, cutoverAssignment(issue.key, phase.Merging))
	}
	exec("the open child of "+r.d.key, `insert into issues (key, tree, project, title, parent, phase, generation, status, rank,
		last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $2, $3, $1, $2, 'implementing', 1, $4, $1, $5, false, $4, $6, 'main', $6)`,
		r.child, r.d.key, r.cfg.Project, workflow.PhaseStatus(phase.Implementing), cutoverStoredSeq, startedAgainRepo)
	exec("the slot of "+r.child, `insert into slots (issue, index, admitted_at) values ($1, 1, now() - interval '1 day')`, r.child)
	exec("the tester's phase row on "+r.te.key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
		assignment) values ($1, 'tester', $2, '', 1, '', '', $3)`, r.te.key, string(r.token(t, r.te.key, claim.RoleTester)),
		cutoverAssignment(r.te.key, phase.Testing))
	exec("the slot of "+r.te.key, `insert into slots (issue, index, admitted_at) values ($1, 2, now() - interval '1 day')`, r.te.key)

	locator, err := json.Marshal(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: r.a.merger, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}})
	if err != nil {
		t.Fatal(err)
	}
	claimRow := `insert into claims (token, project, tree, issue, role, generation, session, session_file, locator, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation, tree_epoch,
		suspended_by, plugin_contract, serving_assignment)
		values ($1, $2, $3, $3, $4, 1, $5, $6, $7::jsonb, $8, 0, 0, 0, 0, $9, 1, 1, $10, $11, $12)`
	session := func(issue string, role claim.Role) (string, string) {
		return "ses_" + string(role) + "_" + issue, filepath.Join(r.cfg.StateDir, issue+"-"+string(role)+".jsonl")
	}
	name, file := session(r.a.key, claim.RoleMerger)
	exec("A's idle merger", claimRow, string(r.a.merger), r.project, r.a.key, string(claim.RoleMerger), name, file, string(locator),
		string(supervise.StateIdle), supervise.HashBootToken("cutover-a-"+randomSuffix(t)), "", cutoverOldContract,
		cutoverAssignment(r.a.key, phase.Merging))
	suspended := func(issue string, role claim.Role, by supervise.SuspendSource) {
		name, file := session(issue, role)
		served := ""
		switch {
		case role == claim.RoleMerger:
			served = cutoverAssignment(issue, phase.Merging)
		case issue == r.te.key && role == claim.RoleTester:
			served = cutoverAssignment(issue, phase.Testing)
		}
		exec(issue+"'s "+string(role)+" suspended by "+string(by), claimRow, string(r.token(t, issue, role)), r.project, issue, string(role),
			name, file, nil, string(supervise.StateSuspended), nil, string(by), cutoverOldContract, served)
	}
	for _, issue := range []cutoverIssue{r.g, r.e} {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
			suspended(issue.key, role, supervise.SuspendedByReleased)
		}
	}
	suspended(r.d.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.op.key, claim.RoleMerger, supervise.SuspendedByOperator)
	suspended(r.b.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.n.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.c.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.te.key, claim.RoleTester, supervise.SuspendedByReleased)
	suspended(r.te.key, claim.RoleMerger, supervise.SuspendedByReleased)
	suspended(r.s.key, claim.RoleMerger, supervise.SuspendedByReleased)
	exec("the open backstop of "+r.b.key+"'s merger", `insert into pod_wake_backstops (project, issue, role, due_at)
		values ($1, $2, 'merger', now() + interval '1 day')`, r.project, r.b.key)

	owed, err := json.Marshal(map[string]any{"op": "start", "tree": r.s.key, "role": string(claim.RoleMerger),
		"task": cutoverSlotRepairTask(r.s.key), "generation": 1, "phase": string(phase.Merging),
		"assignment": cutoverAssignment(r.s.key, phase.Merging), "needsSlot": true})
	if err != nil {
		t.Fatal(err)
	}
	exec("the start of "+r.s.key+"'s merger that release queued", `insert into outbox (kind, issue, payload, attempts, next_at, last_error,
		created_at) values ('supervise', $1, $2::jsonb, 0, now() - interval '150 minutes', '', now() - interval '150 minutes')`,
		r.s.key, string(owed))

	exec("the closed design gate of "+r.e.key, `insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
		values ($1, $2, 2, 1, true, 'spec')`, r.e.key, "spec-"+r.e.key)
	exec("the listener's ready report", `insert into listener_reports (project, ready_at) values ($1, now())`, r.project)
}

func cutoverAssignment(issue string, p phase.Phase) string {
	return string(p) + "-" + issue
}

func cutoverSlotRepairTask(issue string) string {
	return fmt.Sprintf("Continue %s. Issue: %s. Phase: merging. Resume the existing phase work.", issue, issue)
}

func (r *cutoverRig) startOrOweMark(t *testing.T) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	control := startedAgainIssue(r.cfg, r.cfg.Project+"-99", r.cfg.Project+"-99", phase.Merging)
	if _, err := seedIssueAt(ctx, tx, r.records, control, phase.Merging); err != nil {
		t.Fatalf("record the control issue: %v", err)
	}
	s, err := r.engine.PromotedScope(ctx, tx, control, claim.RoleMerger)
	if err != nil {
		t.Fatalf("read the control issue's scope for its merger: %v", err)
	}
	task, err := r.engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the control issue's resume task: %v", err)
	}
	if err := workflow.StartOrOwe(ctx, tx, r.records, control.Key, record.SuperviseRequest{Op: "start", Tree: control.Tree,
		Role: claim.RoleMerger, Generation: control.Generation, Phase: phase.Merging, Task: task,
		ResumeTask: true, RuleResume: true}, time.Now()); err != nil {
		t.Fatalf("owe the control issue's merger a start: %v", err)
	}
	run, err := r.records.RoleRun(ctx, tx, r.token(t, control.Key, claim.RoleMerger), control, claim.RoleMerger)
	if err != nil {
		t.Fatalf("read the control issue's queued start: %v", err)
	}
	if len(run.Queued) != 1 {
		t.Fatalf("StartOrOwe queued %v for the control issue's merger, want one start", run.Queued)
	}
	return run.Queued[0].Request.NeedsSlot
}

func (r *cutoverRig) boot(t *testing.T) {
	t.Helper()
	logs := &syncBuffer{}
	r.logs = logs
	t.Cleanup(func() {
		if t.Failed() {
			log := logs.String()
			t.Logf("the end of a boot's log:\n%s", log[max(0, len(log)-idleRigLogTailBytes):])
		}
	})
	r.daemon = startDaemonLogging(t, r.cfg, r.o, slog.New(slog.NewJSONHandler(logs, nil)))
}

func (r *cutoverRig) await(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, cutoverWait, time.Second), cutoverPoll, what, condition)
}

func (r *cutoverRig) token(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (r *cutoverRig) launches(token claim.Token, since int) []fake.Call {
	calls := r.rt.Calls()
	var launched []fake.Call
	for _, call := range calls[min(since, len(calls)):] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launched = append(launched, call)
		}
	}
	return launched
}

func (r *cutoverRig) notStarted(t *testing.T, token claim.Token, why string) {
	t.Helper()
	if launched := r.launches(token, 0); len(launched) != 0 {
		t.Fatalf("%s was launched by %v, want no start: %s", token, cutoverMethods(launched), why)
	}
}

// claim recorded, takes its role's tasks on the rig's listener and says ready, as the plugin does.
// The ready is what gives a relaunched merger its task (workflow's readyWorkerTask), and what a
// task already pending waits for.
func (r *cutoverRig) connect(t *testing.T, issue cutoverIssue) {
	t.Helper()
	r.await(t, "a launch of "+issue.key+"'s merger", func() bool {
		return len(r.launches(issue.merger, 0)) != 0
	})
	launch := lastLaunch(t, r.rt.Runtime, issue.merger)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	agent := dialCutoverAgent(t, address, launch.BootToken, r.results[issue.merger])
	r.mu.Lock()
	r.agents[issue.merger] = append(r.agents[issue.merger], agent)
	r.mu.Unlock()
	r.await(t, "the hello of "+issue.key+"'s merger to reach its machine", func() bool {
		return r.daemon.claim(issue.merger).State == string(supervise.StateShimConnected)
	})
	held := r.daemon.claim(issue.merger)
	status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: held.Session, OmpSessionFile: held.SessionFile, AgentID: "agent-" + issue.key, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s's merger = %d; body %s", issue.key, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s's merger: %v", issue.key, err)
	}
	agent.takeFrom(t.Context(), r.notices.takeTasks(issue.merger, held.Session))
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: issue.merger,
		SessionID: held.Session, Secret: registered.Secret, Generation: registered.Generation}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s's merger = %d; body %s", issue.key, status, body)
	}
}

// relaunchRetired waits until issue's merger has been published the daemon's own delivery of what
// its relaunch ended and its claim no longer holds that delivery. The agent works the task in a
// whole turn at once, and a delivery a turn took is retired only once that turn has ended
// (supervise's endTaskTurn), so the claim then holds nothing, and the take that confirmed the
// delivery told the record for good.
func (r *cutoverRig) relaunchRetired(t *testing.T, issue cutoverIssue) {
	t.Helper()
	r.await(t, "the relaunch delivery of "+issue.key+"'s merger to have its turn end and be retired", func() bool {
		return len(r.relaunchPrompts(issue.merger)) != 0 && r.daemon.claim(issue.merger).Pending == nil
	})
}

// holdRelaunchResult has the processes of issue's merger hold the end of each relaunch task's
// turn, once that turn has taken the task and its model answered, until the returned release is
func (r *cutoverRig) holdRelaunchResult(t *testing.T, issue cutoverIssue) (release func()) {
	t.Helper()
	held := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	t.Cleanup(release)
	r.results[issue.merger] = held
	return release
}

func (r *cutoverRig) settled(t *testing.T, issue cutoverIssue) {
	t.Helper()
	r.await(t, issue.key+"'s merger to be told its task and hold nothing more", func() bool {
		if len(r.tasks(issue.merger)) == 0 || r.startsQueued(t, issue.key, claim.RoleMerger) != 0 {
			return false
		}
		held := r.daemon.claim(issue.merger)
		return held.State == string(supervise.StateIdle) && held.Pending == nil
	})
}

func (r *cutoverRig) toldOnce(t *testing.T, issue cutoverIssue) {
	t.Helper()
	want := resumeTaskOf(t, r.pool, r.engine, issue.key)
	if told := r.tasks(issue.merger); len(told) != 1 || told[0] != want {
		t.Fatalf("%s's merger was given the tasks %q, want once with its merging task %q", issue.key, told, want)
	}
}

func (r *cutoverRig) toldOnceWithNews(t *testing.T, issue cutoverIssue, version int) {
	t.Helper()
	task := resumeTaskOf(t, r.pool, r.engine, issue.key)
	read := fmt.Sprintf("dispatch doc-read --issue %s --artifact spec-%s --version %d", issue.key, issue.key, version)
	told := r.tasks(issue.merger)
	merging, news := 0, 0
	for _, given := range told {
		switch {
		case given == task:
			merging++
		case strings.Contains(given, read):
			news++
		}
	}
	if len(told) != 2 || merging != 1 || news != 1 {
		t.Fatalf("%s's merger was given the tasks %q, want its merging task %q once and once the news that names %q", issue.key, told, task, read)
	}
}

func (r *cutoverRig) toldTheQueuedTask(t *testing.T, issue cutoverIssue) {
	t.Helper()
	want := cutoverSlotRepairTask(issue.key)
	if told := r.tasks(issue.merger); len(told) != 1 || told[0] != want {
		t.Fatalf("%s's merger was given the tasks %q, want once with the task of the start the old record queued for it, %q: no other start gives it a second task",
			issue.key, told, want)
	}
}

func (r *cutoverRig) tasks(token claim.Token) []string {
	r.mu.Lock()
	agents := slices.Clone(r.agents[token])
	r.mu.Unlock()
	var told []string
	for _, agent := range agents {
		told = append(told, agent.told()...)
	}
	return told
}

func (r *cutoverRig) relaunchPrompts(token claim.Token) []string {
	r.mu.Lock()
	agents := slices.Clone(r.agents[token])
	r.mu.Unlock()
	var sent []string
	for _, agent := range agents {
		sent = append(sent, agent.relaunched()...)
	}
	return sent
}

func (r *cutoverRig) startsQueued(t *testing.T, issue string, role claim.Role) int {
	t.Helper()
	var queued int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'start' and payload->>'role' = $3`, issue, string(record.OutboxKindSupervise), string(role)).Scan(&queued); err != nil {
		t.Fatalf("count the starts of %s's %s: %v", issue, role, err)
	}
	return queued
}

func (r *cutoverRig) startWaits(t *testing.T, issue string) string {
	t.Helper()
	var waits string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(last_error), '') from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'start' and payload->>'role' = $3`, issue, string(record.OutboxKindSupervise), string(claim.RoleMerger)).Scan(&waits); err != nil {
		t.Fatalf("read the wait of %s's merger start: %v", issue, err)
	}
	return waits
}

func (r *cutoverRig) bootsApplied(t *testing.T) int {
	t.Helper()
	var applied int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
		"boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
		t.Fatalf("count the boots applied: %v", err)
	}
	return applied
}

func (r *cutoverRig) releaseAgain(t *testing.T, issue cutoverIssue) {
	t.Helper()
	ctx := context.Background()
	r.await(t, "the idle release to suspend "+issue.key+"'s merger and forget its mark", func() bool {
		if _, err := r.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
			activity_at = now() - interval '25 minutes', activity_background = false, activity_kinds = '',
			activity_next_reminder_at = null where issue = $1`, issue.key); err != nil {
			t.Fatalf("back-date the claims of %s: %v", issue.key, err)
		}
		if _, err := r.pool.Exec(ctx, `insert into listener_reports (project, ready_at) values ($1, now())
			on conflict (project) do update set ready_at = excluded.ready_at`, r.project); err != nil {
			t.Fatalf("refresh the listener's ready report: %v", err)
		}
		held := r.daemon.claim(issue.merger)
		if held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
			return false
		}
		var releasing bool
		if err := r.pool.QueryRow(ctx, `select exists (select 1 from issue_releases where issue = $1)`, issue.key).Scan(&releasing); err != nil {
			t.Fatalf("read the release of %s: %v", issue.key, err)
		}
		return !releasing
	})
	var armed int
	if err := r.pool.QueryRow(ctx, `select count(*) from pod_wake_backstops where issue = $1 and role = $2 and not fired`,
		issue.key, string(claim.RoleMerger)).Scan(&armed); err != nil {
		t.Fatalf("read the backstops of %s's merger: %v", issue.key, err)
	}
	if armed != 0 {
		t.Fatalf("the release of %s armed %d open backstops for its merger, want none: its completion stands, so it owes its phase nothing (dispatch://INFRA-2746 R1)",
			issue.key, armed)
	}
}

func (r *cutoverRig) matchesTheSelection(t *testing.T, issue cutoverIssue) {
	t.Helper()
	var stands, pull, head, state, by string
	var armed bool
	if err := r.pool.QueryRow(context.Background(), `select i.phase, p.state, ph.handoff_commit, c.state, c.suspended_by,
		exists (select 1 from pod_wake_backstops b where b.issue = i.key and b.role = c.role and not b.fired)
		from issues i join pull_requests p on p.issue = i.key join phases ph on ph.issue = i.key and ph.role = $2
		join claims c on c.token = $3 where i.key = $1`, issue.key, string(claim.RoleMerger), string(issue.merger)).Scan(
		&stands, &pull, &head, &state, &by, &armed); err != nil {
		t.Fatalf("read %s as the repair selects it: %v", issue.key, err)
	}
	if stands != string(phase.Merging) || pull != string(record.PullRequestOpen) || head != issue.head ||
		state != string(supervise.StateSuspended) || by != string(supervise.SuspendedByReleased) || armed {
		t.Fatalf("%s stands in %s on a %s pull request, its merger's READY head %q, its claim %s by %q, a backstop open %t; want it as the repair selects one again",
			issue.key, stands, pull, head, state, by, armed)
	}
}

func (r *cutoverRig) passedOver(t *testing.T, issue cutoverIssue, by supervise.SuspendSource, why string) {
	t.Helper()
	r.keptItsReady(t, issue, why)
	var state, suspendedBy string
	if err := r.pool.QueryRow(context.Background(), `select state, suspended_by from claims where token = $1`, string(issue.merger)).Scan(
		&state, &suspendedBy); err != nil {
		t.Fatalf("read %s's merger claim: %v", issue.key, err)
	}
	if state != string(supervise.StateSuspended) || suspendedBy != string(by) {
		t.Fatalf("%s's merger stands %s by %q, want suspended by %s: the repair must pass over %s", issue.key, state, suspendedBy, by, why)
	}
	if queued := r.startsQueued(t, issue.key, claim.RoleMerger); queued != 0 {
		t.Fatalf("the outbox holds %d starts of %s's merger, want none: the repair must pass over %s", queued, issue.key, why)
	}
	r.notStarted(t, issue.merger, "the repair must pass over "+why)
}

func (r *cutoverRig) keptItsReady(t *testing.T, issue cutoverIssue, why string) {
	t.Helper()
	if row, upgraded := r.mergerRow(t, issue), r.upgraded[issue.key]; row != upgraded {
		t.Fatalf("%s's merger's phase row is %+v, want %+v, the row the upgrade left: the repair must pass over %s",
			issue.key, row, upgraded, why)
	}
	if told := r.cutoverMessages(issue.key) + r.cutoverMessagesQueued(t, issue.key); told != 0 {
		t.Fatalf("%s has %d cutover messages queued or posted, want none: the repair must pass over %s", issue.key, told, why)
	}
}

func (r *cutoverRig) staysReleased(t *testing.T, issue string, role claim.Role, why string) {
	t.Helper()
	token := r.token(t, issue, role)
	r.notStarted(t, token, why)
	if queued := r.startsQueued(t, issue, role); queued != 0 {
		t.Fatalf("the outbox holds %d starts of %s, want none: %s", queued, token, why)
	}
	if held := r.daemon.claim(token); held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
		t.Fatalf("%s stands %s by %q, want suspended by released: %s", token, held.State, held.SuspendedBy, why)
	}
}

func (r *cutoverRig) cutoverMessagesQueued(t *testing.T, issue string) int {
	t.Helper()
	var queued int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2
		and strpos(payload->>'body', $3) > 0`, issue, string(record.OutboxKindDispatchMessage), cutoverTold).Scan(&queued); err != nil {
		t.Fatalf("count the cutover messages the outbox holds for %s: %v", issue, err)
	}
	return queued
}

func (r *cutoverRig) cutoverMessages(issue string) int {
	told := 0
	for _, write := range r.board.writes() {
		if write.Issue == issue && strings.Contains(write.Body, cutoverTold) {
			told++
		}
	}
	return told
}

func (r *cutoverRig) github(t *testing.T) string {
	t.Helper()
	pulls := map[string]cutoverIssue{}
	for _, issue := range r.roots() {
		pulls[strconv.Itoa(issue.number)] = issue
	}
	repo := "/repos/" + startedAgainRepo
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		write := func(value any) {
			_ = json.NewEncoder(w).Encode(value)
		}
		number, tail, _ := strings.Cut(strings.TrimPrefix(path, repo+"/pulls/"), "/")
		issue, isPull := pulls[number]
		isPull = isPull && strings.HasPrefix(path, repo+"/pulls/")
		switch {
		case req.Method == http.MethodPost && path == repo+"/git/refs":
			status, answer := branchExists()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
			return
		case req.Method != http.MethodGet:
		case path == repo:
			write(map[string]string{"full_name": startedAgainRepo, "default_branch": "main"})
			return
		case path == repo+"/pulls":
			write([]any{})
			return
		case path == repo+"/git/ref/heads/main":
			write(map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": branchBaseCommit, "type": "commit"}})
			return
		case isPull && tail == "reviews":
			write([]any{})
			return
		case isPull && tail == "":
			answer := map[string]any{"number": issue.number, "state": "open", "merged": false,
				"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", startedAgainRepo, issue.number), "mergeable": true,
				"mergeable_state": "clean", "base": map[string]string{"ref": "main"},
				"head": map[string]string{"ref": claim.IssueBranch(issue.key), "sha": issue.head}}
			switch issue {
			case r.d:
				answer["state"], answer["merged"], answer["merge_commit_sha"] = "closed", true, fmt.Sprintf("%040x", 0xd0e0000000+issue.number)
			case r.c:
				answer["state"] = "closed"
			}
			write(answer)
			return
		}
		t.Logf("the GitHub stand-in has no answer for %s %s", req.Method, path)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
}

func cutoverLogged(t *testing.T, logs *syncBuffer, prefix string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedLines(t, logs.String(), prefix), func(entry map[string]any) bool {
		msg, _ := entry["msg"].(string)
		return !strings.HasPrefix(msg, prefix)
	})
}

func cutoverIssues(value any) []string {
	listed, _ := value.([]any)
	keys := make([]string, 0, len(listed))
	for _, key := range listed {
		keys = append(keys, fmt.Sprint(key))
	}
	slices.Sort(keys)
	return keys
}

func cutoverMethods(calls []fake.Call) []string {
	methods := make([]string, 0, len(calls))
	for _, call := range calls {
		methods = append(methods, call.Method)
	}
	return methods
}

type cutoverStartHold struct {
	issue    string
	released chan struct{}
	once     sync.Once
}

func (h *cutoverStartHold) before(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) {
	if row.Issue != h.issue || payload.Role != claim.RoleMerger {
		return
	}
	select {
	case <-h.released:
	case <-ctx.Done():
	}
}

func (h *cutoverStartHold) release() { h.once.Do(func() { close(h.released) }) }

// each task it is given (every task but the daemon's own delivery of a relaunch's record) and,
// apart, each task of that delivery, and works each task in a whole turn at once, so a task the
// daemon gives it is over before the next one could arrive and every task it is ever given is one
// it recorded. Where the rig holds the end of a relaunch task's turn (holdRelaunchResult), the agent
// writes that task's card, its turn's start and its model's answer at once and the turn's end only
// once the hold is let go. It is the shape of daemon_test.go's shim and
// wake_wave_refresh_test.go's waveTurn, serving the daemon's frames on a goroutine of its own and
// the tasks Envoy hands its session on another (takeFrom).
type cutoverAgent struct {
	conn       net.Conn
	lines      *bufio.Reader
	resultHeld <-chan struct{}
	// mu orders the serving goroutines' writes and its record of tasks against the test's reads.
	mu         sync.Mutex
	writer     *shimwire.Writer
	tasks      []string
	relaunches []string
}

// daemon has acknowledged its hello with bootToken. resultHeld is what the end of each relaunch
// task's turn the process is given waits for, nil for none.
func dialCutoverAgent(t *testing.T, address, bootToken string, resultHeld <-chan struct{}) *cutoverAgent {
	t.Helper()
	network, socket := "tcp", strings.TrimPrefix(address, "tcp://")
	if path, isUnix := strings.CutPrefix(address, "unix://"); isUnix {
		network, socket = "unix", path
	}
	conn, err := net.Dial(network, socket)
	if err != nil {
		t.Fatalf("dial the worker stream %s: %v", address, err)
	}
	t.Cleanup(func() { conn.Close() })
	a := &cutoverAgent{conn: conn, lines: bufio.NewReader(conn), resultHeld: resultHeld, writer: shimwire.NewWriter(conn)}
	a.send(shimwire.Hello2{BootToken: bootToken})
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	line, err := a.lines.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read the daemon's answer to the hello: %v", err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil || frame.FrameType() != shimwire.TypeHelloAck {
		t.Fatalf("the daemon answered the hello with %q (%v), want hello_ack", line, err)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear the read deadline: %v", err)
	}
	go a.serve()
	return a
}

func (a *cutoverAgent) serve() {
	for {
		line, err := a.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			streaming := false
			data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if err != nil {
				return
			}
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Shutdown:
			_ = a.conn.Close()
			return
		}
	}
}

// takeFrom works each task Envoy hands the process's session from queue, on a goroutine of its
// own, until the session holds the role no more. The daemon's own delivery of a relaunch's record
// (supervise.Delivery.Relaunch) is no task: it tells the relaunched process what its relaunch
// ended. The relaunched merger gets that record before work, so the rig excludes it from the
// count of the merger's tasks.
func (a *cutoverAgent) takeFrom(ctx context.Context, queue <-chan rigTask) {
	go func() {
		for {
			var task rigTask
			select {
			case <-ctx.Done():
				return
			case next, ok := <-queue:
				if !ok {
					return
				}
				task = next
			}
			relaunch := (supervise.Delivery{ID: task.DeliveryID}).Relaunch()
			a.mu.Lock()
			if relaunch {
				a.relaunches = append(a.relaunches, task.Message)
			} else {
				a.tasks = append(a.tasks, task.Message)
			}
			a.mu.Unlock()
			a.send(envoyCard(task.EventID))
			a.send(shimwire.AgentStart{})
			a.send(workedAnswer())
			if relaunch && a.resultHeld != nil {
				<-a.resultHeld
			}
			a.send(shimwire.AgentEnd{})
		}
	}()
}

func (a *cutoverAgent) send(frame shimwire.Frame) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.writer.WriteFrame(frame)
}

// told is every task this process was given, oldest first: every task but the daemon's own
func (a *cutoverAgent) told() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.tasks)
}

// relaunched is every task of the daemon's own delivery of a relaunch's record this process was
// given, oldest first.
func (a *cutoverAgent) relaunched() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.relaunches)
}
