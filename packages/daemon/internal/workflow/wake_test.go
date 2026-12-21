package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// wakeAt is when every wake of these tests reaches the daemon, and wakeIssueGeneration the run
// the released pod was serving.
var wakeAt = time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

const wakeIssueGeneration = 7

// wakeRig is a released pod the tests wake: a root implementing at generation 7 on
// today's default plan (seedAt), its pull request sjawhar/legion#42 open at head1, and its
// implementer and architect claims both suspended with the source `released`, which is the state a
// release leaves a pod in.
type wakeRig struct {
	pool   *pgxpool.Pool
	engine *Engine
	logged *bytes.Buffer
	apply  func(id string, fact intake.Fact) intake.Result
	// clock is the engine's clock, at wakeAt until a row moves it.
	clock *checkClock
}

// newWakeRig is the rig, its issue implementing on today's default plan (seedAt).
func newWakeRig(t *testing.T) wakeRig {
	t.Helper()
	return newWakeRigOn(t, nil)
}

// newWakeRigOn is newWakeRig on the plan rows ownPlan writes once the issue is recorded, for a test
// of a plan of its own: ownPlan writes those rows and the copy of where they put the issue
// (standAsRows, or seedAt over them). With no ownPlan the issue stands at implementing on today's
// default plan (seedAt).
func newWakeRigOn(t *testing.T, ownPlan func(pool *pgxpool.Pool)) wakeRig {
	t.Helper()
	pool := migratedPool(t)
	logged := &bytes.Buffer{}
	clock := &checkClock{now: wakeAt}
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Pods: wakePods(t, pool), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, Clock: clock.Now},
		slog.New(slog.NewTextHandler(logged, nil)), testCore)
	issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: wakeIssueGeneration,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if ownPlan == nil {
		seedAt(t, pool, issue, phase.Implementing)
	} else {
		seedIssue(t, pool, issue)
		ownPlan(pool)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head1", Failing: []string{}})
	seedReleasedClaim(t, pool, claim.RoleImplementer, "session-implementer")
	seedReleasedClaim(t, pool, claim.RoleArchitect, "session-architect")
	return wakeRig{pool: pool, engine: engine, logged: logged, apply: applyFacts(t, pool, engine), clock: clock}
}

// wakePods is the project's pod records as the daemon hands them to the engine
// (store.Store.PodRecordsOf, over the project key alone): the engine carries no spelling of the
// project of its own, and the store derives the one its claim-keyed tables hold.
func wakePods(t *testing.T, pool *pgxpool.Pool) Pods {
	t.Helper()
	st, err := store.Open(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store over the test pool: %v", err)
	}
	t.Cleanup(st.Close)
	records, err := st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatalf("read the project's pod records: %v", err)
	}
	return records
}

// wakeProjectToken is the project as a claim token spells it, which is what `claims.project` and
// the pod tables of the release hold — never the key "LEGION", which only the record's own tables
// hold. The two differ (claim.ProjectToken lower-cases), and a fixture that seeded the key on both
// sides is what hid the engine reading those tables under the key.
func wakeProjectToken(t *testing.T) string {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	return project
}

// wakeToken is the claim token of LEGION-208's role, which a role topic is named by.
func wakeToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	return wakeTokenOf(t, "LEGION-208", role)
}

// wakeTokenOf is the claim token of issue's role.
func wakeTokenOf(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(wakeProjectToken(t), issue, role)
	if err != nil {
		t.Fatalf("derive the %s token of %s: %v", role, issue, err)
	}
	return token
}

// seedReleasedClaim records one claim of LEGION-208's pod as a release leaves it: suspended, with
// the source `released`, its session kept and the generation it was serving recorded.
func seedReleasedClaim(t *testing.T, pool *pgxpool.Pool, role claim.Role, session string) {
	t.Helper()
	seedReleasedClaimOf(t, pool, "LEGION-208", role, session, wakeIssueGeneration)
}

// seedReleasedClaimOf records the claim of issue's role, an issue of the rig's tree, as a release
// leaves it, serving the run of generation serving (0 for none).
func seedReleasedClaimOf(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, session string, serving int64) {
	t.Helper()
	token := wakeTokenOf(t, issue, role)
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $5, 'LEGION-208', $6, $2, 1, $3, '', 'suspended', 'released', $4, 0, 0, 0, 0)`,
		string(token), string(role), session, serving, wakeProjectToken(t), issue); err != nil {
		t.Fatalf("seed the released %s claim of %s: %v", role, issue, err)
	}
}

// claimSuspendedBy re-stamps a released claim's suspension source, which is what every path that
// takes a released claim over does (supervise's suspendedAgain).
func claimSuspendedBy(t *testing.T, pool *pgxpool.Pool, role claim.Role, source string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set suspended_by = $2 where token = $1`,
		string(wakeToken(t, role)), source); err != nil {
		t.Fatalf("take the %s claim over: %v", role, err)
	}
}

// wakeStart is one supervise start row a wake wrote: the role it starts, the task it carries, and
// whether the row says its task holds the daemon's two sentences of the review round
// (record.SuperviseRequest.RoundNamed).
type wakeStart struct {
	Role       claim.Role
	Task       string
	RoundNamed bool
}

// wakeStarts is every supervise `start` row in the outbox, oldest first.
func wakeStarts(t *testing.T, pool *pgxpool.Pool) []wakeStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where kind = 'supervise' order by id`)
	if err != nil {
		t.Fatalf("read the supervise rows: %v", err)
	}
	defer rows.Close()
	var starts []wakeStart
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a supervise row: %v", err)
		}
		var request record.SuperviseRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			t.Fatalf("decode a supervise row: %v", err)
		}
		if request.Op != "start" {
			continue
		}
		starts = append(starts, wakeStart{Role: request.Role, Task: request.Task, RoundNamed: request.RoundNamed})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the supervise rows: %v", err)
	}
	return starts
}

// wakeResumes is every pod_resumes row of LEGION-208, oldest first, as (role, kind) pairs.
func wakeResumes(t *testing.T, pool *pgxpool.Pool) [][2]string {
	t.Helper()
	return podResumesOf(t, pool, "LEGION-208")
}

// podResumesOf is every pod_resumes row of issue, oldest first, as (role, kind) pairs.
func podResumesOf(t *testing.T, pool *pgxpool.Pool, issue string) [][2]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select role, kind from pod_resumes where issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the pod resumes: %v", err)
	}
	defer rows.Close()
	var resumes [][2]string
	for rows.Next() {
		var role, kind string
		if err := rows.Scan(&role, &kind); err != nil {
			t.Fatalf("read a pod resume: %v", err)
		}
		resumes = append(resumes, [2]string{role, kind})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pod resumes: %v", err)
	}
	return resumes
}

// oneWake fails the test unless exactly one start row woke LEGION-208's role with a task naming
// each of names (oneWakeOf).
func oneWake(t *testing.T, pool *pgxpool.Pool, role claim.Role, kind string, names ...string) {
	t.Helper()
	oneWakeOf(t, pool, "LEGION-208", role, kind, names...)
}

// oneWakeOf fails the test unless the outbox holds exactly one start row, a kind wake of issue's
// role with a task naming each of names, and issue's pod exactly one resume, that wake's. It
// answers the start, whose generation a caller that cares checks.
func oneWakeOf(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, kind string, names ...string) record.SuperviseRequest {
	t.Helper()
	if all := wakeStarts(t, pool); len(all) != 1 {
		t.Fatalf("supervise start rows = %+v, want the one wake of %s's %s", all, issue, role)
	}
	starts := superviseRowsOf(t, pool, issue, "start")
	if len(starts) != 1 {
		t.Fatalf("start rows of %s = %+v, want the one wake of its %s", issue, starts, role)
	}
	start := starts[0]
	if start.Role != role || start.WakeKind != kind {
		t.Fatalf("the wake started %s of %s with kind %q, want %s with kind %q", start.Role, issue, start.WakeKind, role, kind)
	}
	for _, name := range names {
		if !strings.Contains(start.Task, name) {
			t.Fatalf("the woken role's task = %q, want it to name %q", start.Task, name)
		}
	}
	if resumes := podResumesOf(t, pool, issue); len(resumes) != 1 || resumes[0] != [2]string{string(role), kind} {
		t.Fatalf("pod resumes of %s = %v, want the one %s wake of its %s", issue, resumes, kind, role)
	}
	return start
}

// settlement is one CI settlement of LEGION-208's pull request at head.
func settlement(head string, failing ...string) intake.PullRequestChecks {
	return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, Generation: 1,
		Snapshot: head + "-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: failing}
}

// listedCheck is one check run a CI list names (checksListed): its name, the word it is named by,
// the id of its run where the list names one, and its App, 0 where the list says none was named.
type listedCheck struct {
	name, word string
	run, app   int64
}

// listedStatus is one commit status a CI list names: its context and its state.
type listedStatus struct{ context, state string }

// readListed reads back the check runs and the commit statuses that the CI list in text names, in
// order, and how many of each the list says it left out. It is program code over the list's form,
// its named parts (listedChecksLead and the rest) and its quoted names, and reads none of its
// words, so a test asserts the list's data and not its text.
func readListed(t *testing.T, text string) (checks []listedCheck, checksLeft int, statuses []listedStatus, statusesLeft int) {
	t.Helper()
	// entries reads the quoted entries of one list: each name and what follows it, up to the
	// parenthesis's close where an entry has one (a check), else up to the list's next mark (a
	// status's state), and what follows the last entry.
	entries := func(list string, parenthesis bool) (names, rests []string, after string) {
		for {
			quoted, err := strconv.QuotedPrefix(list)
			if err != nil {
				return names, rests, list
			}
			name, err := strconv.Unquote(quoted)
			if err != nil {
				t.Fatalf("unquote the listed name %s: %v", quoted, err)
			}
			rest := list[len(quoted):]
			end := strings.IndexAny(rest, ",;.")
			if parenthesis {
				end = strings.Index(rest, ")") + 1
			}
			if end <= 0 {
				end = len(rest)
			}
			names, rests = append(names, name), append(rests, strings.TrimSpace(rest[:end]))
			next, more := strings.CutPrefix(rest[end:], ", ")
			if !more {
				return names, rests, rest[end:]
			}
			list = next
		}
	}
	left := func(after string) int {
		var n int
		if _, err := fmt.Sscanf(after, listedLeftOut, &n); err != nil {
			return 0
		}
		return n
	}
	_, list, found := strings.Cut(text, listedChecksLead)
	if !found && !strings.Contains(text, listedNoChecks) {
		t.Fatalf("the text %q lists no check runs", text)
	}
	if found {
		names, rests, after := entries(list, true)
		for i, name := range names {
			word, about, ok := strings.Cut(rests[i], " (")
			if !ok {
				t.Fatalf("the listed check %q reads %q, want its word and its parenthesis", name, rests[i])
			}
			check := listedCheck{name: name, word: word}
			for part := range strings.SplitSeq(strings.TrimSuffix(about, ")"), ", ") {
				var err error
				switch {
				case strings.HasPrefix(part, listedRun):
					check.run, err = strconv.ParseInt(strings.TrimPrefix(part, listedRun), 10, 64)
				case strings.HasPrefix(part, listedApp):
					check.app, err = strconv.ParseInt(strings.TrimPrefix(part, listedApp), 10, 64)
				case part == listedNoApp:
				default:
					t.Fatalf("the listed check %q has the part %q", name, part)
				}
				if err != nil {
					t.Fatalf("the listed check %q has the part %q: %v", name, part, err)
				}
			}
			checks = append(checks, check)
		}
		checksLeft = left(after)
	}
	if _, list, found := strings.Cut(text, listedStatusesLead); found {
		names, rests, after := entries(list, false)
		for i, name := range names {
			statuses = append(statuses, listedStatus{context: name, state: rests[i]})
		}
		statusesLeft = left(after)
	}
	return checks, checksLeft, statuses, statusesLeft
}

// laterSettlement is the listener's settlement of head at a later generation of the head's record,
// as it settles a head again when another of its checks finishes. It is newer than settlement's
// (classify.ClassifySettlement), so it applies, and a wake reads it as a settlement of the head
// rather than as a redelivery, which wakes nobody (wakeOnSettlement).
func laterSettlement(head string, generation int64, failing ...string) intake.PullRequestChecks {
	fact := settlement(head, failing...)
	fact.Generation, fact.Snapshot = generation, fmt.Sprintf("%s-snapshot-%d", head, generation)
	return fact
}

// R2: a settlement on the head of the issue's pull request wakes the released phase worker whose
// phase is open, and the woken role's task names the head and what the settlement came to.
func TestACISettlementWakesTheReleasedPhaseWorker(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("settled", settlement("head1", "build"))
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1", "build")
}

// A second settlement of the head that woke the implementer, applied before the woken session is
// back, takes no second wake, and its CI message is addressed to the woken implementer: the wake's
// task names only the first settlement. The outbox holds that message for the role until its
// session holds its topic (internal/daemon's wokenMessageOwed).
func TestASecondSettlementBeforeTheWokenRoleIsBackIsToldToIt(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("settled", settlement("head1", "build"))
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1", "build")
	implementer := string(wakeToken(t, claim.RoleImplementer))
	if told := roleMessageTokens(t, rig.pool); slices.Contains(told, implementer) {
		t.Fatalf("role messages after the first settlement = %v, want none to the implementer it woke", told)
	}
	rig.apply("settled-again", laterSettlement("head1", 2))
	if told := roleMessageTokens(t, rig.pool); !slices.Contains(told, implementer) {
		t.Fatalf("role messages after the second settlement = %v, want one to the woken implementer %s", told, implementer)
	}
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1")
}

// A settlement wake's task lists the head's check runs as the record holds them once the
// settlement applied, which is what the woken role reads in place of GitHub's check runs: each
// name with the word it is named by, the id of its run where the check failed or was cancelled,
// and the App that posted the run, or that no settlement named one; the failed and cancelled
// checks first, then the rest, each in name order. After them it lists the commit statuses the
// record keeps for the head, and the list ends the task.
func TestASettlementWakeListsTheHeadsChecksAndTheirApps(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	fact := settlement("head1", "unit")
	fact.CheckRuns = []record.AttemptRun{
		{Name: "build", ID: 11, GitHubConclusion: "success", AppID: 15368},
		{Name: "image", ID: 12, GitHubConclusion: "cancelled", AppID: 15368},
		{Name: "merge-window", ID: 13, GitHubConclusion: "success", AppID: 5341305},
		{Name: "old", ID: 14, GitHubConclusion: "success"},
		{Name: "unit", ID: 15, GitHubConclusion: "timed_out", AppID: 15368},
	}
	fact.Cancelled = []string{"image"}
	fact.Statuses = []record.CommitStatus{{Context: "deploy", State: record.CommitStatusFailure, CreatedAt: wakeAt.Add(-time.Minute)}}
	rig.apply("settled", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
	task := wakeStarts(t, rig.pool)[0].Task
	if summary, _, _ := strings.Cut(task, listedChecksLead); summary != strings.TrimSuffix(WakeTask(pods.WakeChecks, settlementDetail(fact), StoppedByRelease), ".") {
		t.Fatalf("the woken role's task opens %q, want what the settlement came to and then its list", summary)
	}
	checks, checksLeft, statuses, statusesLeft := readListed(t, task)
	wantChecks := []listedCheck{
		{name: "image", word: "cancelled", run: 12, app: 15368},
		{name: "unit", word: "timed_out", run: 15, app: 15368},
		{name: "build", word: "success", app: 15368},
		{name: "merge-window", word: "success", app: 5341305},
		{name: "old", word: "success"},
	}
	if !slices.Equal(checks, wantChecks) || checksLeft != 0 {
		t.Fatalf("the task lists the checks %+v, %d left out; want %+v, none left out", checks, checksLeft, wantChecks)
	}
	if want := []listedStatus{{context: "deploy", state: string(record.CommitStatusFailure)}}; !slices.Equal(statuses, want) || statusesLeft != 0 {
		t.Fatalf("the task lists the statuses %+v, %d left out; want %+v, none left out", statuses, statusesLeft, want)
	}
	if !strings.HasSuffix(task, listedStatusesEnd+".") {
		t.Fatalf("the woken role's task = %q, want the list's last sentence to end it", task)
	}
}

// A settlement can name thousands of checks, and the task is read into the woken agent's prompt,
// so the list stops at wakeChecksBytes and says how many checks it left out. The failed check
// comes first, so the cut never takes it, whatever its name.
func TestASettlementWakeCutsALongListOfChecks(t *testing.T) {
	t.Parallel()
	const checks = 2000
	rig := newWakeRig(t)
	fact := settlement("head1", "zz-unit")
	fact.CheckRuns = []record.AttemptRun{{Name: "zz-unit", ID: checks + 1, GitHubConclusion: "failure", AppID: 15368}}
	for i := range checks {
		fact.CheckRuns = append(fact.CheckRuns, record.AttemptRun{Name: fmt.Sprintf("check-%04d-%s", i, strings.Repeat("x", 40)),
			ID: int64(i + 1), GitHubConclusion: "success", AppID: 15368})
	}
	rig.apply("settled", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
	task := wakeStarts(t, rig.pool)[0].Task
	listed, left, _, _ := readListed(t, task)
	if len(listed) < 2 || listed[0] != (listedCheck{name: "zz-unit", word: "failure", run: checks + 1, app: 15368}) || listed[1].name != fact.CheckRuns[1].Name {
		t.Fatalf("the list opens with %+v, want the failed check first and then the others in name order", listed[:min(len(listed), 2)])
	}
	if left == 0 || len(listed)+left != checks+1 {
		t.Fatalf("the list names %d checks and says it left out %d, want a list cut short that accounts for all %d", len(listed), left, checks+1)
	}
	_, list, _ := strings.Cut(task, listedChecksLead)
	if size := strings.Index(list, fmt.Sprintf(listedLeftOut, left)); size > wakeChecksBytes {
		t.Fatalf("the listed checks take %d bytes, want at most wakeChecksBytes (%d)", size, wakeChecksBytes)
	}
}

// The list's bound takes the failed and cancelled checks first, then the commit statuses, then
// the checks that passed: a head with more statuses than the bound holds keeps its failed check
// and that check's run id. A cut list of statuses keeps its lead and says how many it left out,
// and the list's last sentence ends the task whatever the cut.
func TestASettlementWakeBoundsTheStatusesAfterTheFailedChecks(t *testing.T) {
	t.Parallel()
	const statuses = 400
	rig := newWakeRig(t)
	fact := settlement("head1", "unit")
	fact.CheckRuns = []record.AttemptRun{
		{Name: "build", ID: 1, GitHubConclusion: "success", AppID: 15368},
		{Name: "unit", ID: 2, GitHubConclusion: "failure", AppID: 15368},
	}
	for i := range statuses {
		fact.Statuses = append(fact.Statuses, record.CommitStatus{Context: fmt.Sprintf("status-%03d-%s", i, strings.Repeat("s", 40)),
			State: record.CommitStatusSuccess, CreatedAt: wakeAt.Add(-time.Minute)})
	}
	rig.apply("settled", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
	task := wakeStarts(t, rig.pool)[0].Task
	checks, checksLeft, listed, statusesLeft := readListed(t, task)
	if want := []listedCheck{{name: "unit", word: "failure", run: 2, app: 15368}}; !slices.Equal(checks, want) || checksLeft != 1 {
		t.Fatalf("the task lists the checks %+v, %d left out; want %+v and the passed check left out", checks, checksLeft, want)
	}
	if len(listed) == 0 || statusesLeft == 0 || len(listed)+statusesLeft != statuses {
		t.Fatalf("the task lists %d statuses and says it left out %d, want a cut list that accounts for all %d", len(listed), statusesLeft, statuses)
	}
	if !strings.HasSuffix(task, listedStatusesEnd+".") {
		t.Fatalf("the woken role's task ends %q, want the list's last sentence", task[len(task)-200:])
	}
}

// The task's summary names the failed commit statuses the record keeps for the head once the
// settlement applied, the ones its list names: a settlement that carries an older state of a
// context than the one kept says nothing of that older state in either.
func TestASettlementWakesSummaryAndListAgreeOnTheStatuses(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: "head1", CheckedHead: "head1", Generation: 1, Snapshot: "head1-1",
		CheckRuns: []record.AttemptRun{{Name: "build", ID: 1, Head: "head1", Conclusion: record.RunSucceeded}},
		Failing:   []string{}, Cancelled: []string{}, Statuses: []record.CommitStatus{keptStatus("deploy", record.CommitStatusSuccess, 2, "head1")}})
	fact := laterSettlement("head1", 2, "build")
	fact.Statuses = []record.CommitStatus{status("deploy", record.CommitStatusFailure, 1)}
	rig.apply("settled", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
	task := wakeStarts(t, rig.pool)[0].Task
	kept := fact
	kept.Statuses = []record.CommitStatus{keptStatus("deploy", record.CommitStatusSuccess, 2, "head1")}
	summary, _, _ := strings.Cut(task, listedChecksLead)
	if want := strings.TrimSuffix(WakeTask(pods.WakeChecks, settlementDetail(kept), StoppedByRelease), "."); summary != want {
		t.Fatalf("the woken role's task opens %q, want the summary of the kept statuses, %q", summary, want)
	}
	if _, _, statuses, _ := readListed(t, task); !slices.Equal(statuses, []listedStatus{{context: "deploy", state: string(record.CommitStatusSuccess)}}) {
		t.Fatalf("the task lists the statuses %+v, want deploy's kept success", statuses)
	}
}

// A settlement whose commit statuses the decoder could not read says so in the list, beside the
// statuses the record keeps from an earlier settlement of the head, and the list ends by saying
// where a status's current state is, since the record keeps a context's last state that reached an
// end and no pending one.
func TestASettlementWakeSaysItsStatusesWereUnread(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: "head1", CheckedHead: "head1", Generation: 1, Snapshot: "head1-1",
		CheckRuns: []record.AttemptRun{{Name: "build", ID: 1, Head: "head1", Conclusion: record.RunSucceeded}},
		Failing:   []string{}, Cancelled: []string{}, Statuses: []record.CommitStatus{keptStatus("deploy", record.CommitStatusSuccess, 2, "head1")}})
	fact := laterSettlement("head1", 2, "build")
	fact.StatusesUnread = true
	rig.apply("settled", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
	task := wakeStarts(t, rig.pool)[0].Task
	if _, _, statuses, _ := readListed(t, task); !slices.Equal(statuses, []listedStatus{{context: "deploy", state: string(record.CommitStatusSuccess)}}) {
		t.Fatalf("the task lists the statuses %+v, want deploy's kept success", statuses)
	}
	if !strings.Contains(task, listedStatusesUnread) || !strings.HasSuffix(task, listedStatusesEnd+".") {
		t.Fatalf("the woken role's task = %q, want it to say this settlement's statuses were unread, and to end with where a status's state is", task)
	}
}

// A settlement can name thousands of checks failed, and the summary names each, so the summary
// stops at wakeChecksBytes too and says how many names it left out.
func TestASettlementWakesSummaryIsBounded(t *testing.T) {
	t.Parallel()
	const failed = 2000
	rig := newWakeRig(t)
	fact := settlement("head1")
	fact.CheckRuns = nil
	for i := range failed {
		name := fmt.Sprintf("fail-%04d-%s", i, strings.Repeat("f", 40))
		fact.CheckRuns = append(fact.CheckRuns, record.AttemptRun{Name: name, ID: int64(i + 1)})
		fact.Failing = append(fact.Failing, name)
	}
	rig.apply("settled", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
	task := wakeStarts(t, rig.pool)[0].Task
	summary, _, found := strings.Cut(task, listedChecksLead)
	if !found {
		t.Fatalf("the woken role's task = %.300q, want its list after the summary", task)
	}
	var left int
	if cut := strings.LastIndex(summary, " and "); cut < 0 {
		t.Fatalf("the summary ends %q, want it to say how many names it left out", summary[max(0, len(summary)-200):])
	} else if _, err := fmt.Sscanf(summary[cut:], summaryLeftOut, &left); err != nil || left == 0 {
		t.Fatalf("the summary ends %q, want the count it left out: %v", summary[cut:], err)
	}
	if named := strings.Count(summary, "fail-"); named+left != failed {
		t.Fatalf("the summary names %d checks and says it left out %d, want all %d accounted for", named, left, failed)
	}
	if preamble := strings.TrimSuffix(WakeTask(pods.WakeChecks, "", StoppedByRelease), "."); len(summary)-len(preamble) > wakeChecksBytes+len("head1 failed ")+len(fmt.Sprintf(summaryLeftOut, left)) {
		t.Fatalf("the summary takes %d bytes after the preamble, want at most wakeChecksBytes (%d) of names", len(summary)-len(preamble), wakeChecksBytes)
	}
}

// The summary's bound takes a sole failed commit status as it takes a list of them: a context
// longer than the bound is left out and counted, not written whole.
func TestASettlementWakesSummaryBoundsASoleFailedStatus(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	long := "deploy-" + strings.Repeat("d", wakeChecksBytes)
	fact := settlement("head1", "build")
	fact.Statuses = []record.CommitStatus{status(long, record.CommitStatusFailure, 1)}
	rig.apply("settled", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
	task := wakeStarts(t, rig.pool)[0].Task
	summary, _, found := strings.Cut(task, listedChecksLead)
	if !found {
		t.Fatalf("the woken role's task = %.300q, want its list after the summary", task)
	}
	if strings.Contains(summary, long) || !strings.HasSuffix(summary, fmt.Sprintf(summaryLeftOut, 1)) {
		t.Fatalf("the summary ends %q, want the status left out and counted", summary[max(0, len(summary)-200):])
	}
}

// R2: one head settles again as each of its checks finishes, and each settlement of that head
// wakes the pod at most once. The second settlement is of a later generation, so it applies and is
// turned away by the role's open resume, not as the redelivery of the first.
func TestASecondSettlementOfTheSameHeadWakesThePodNoSecondTime(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("settled", settlement("head1", "build"))
	rig.apply("settled-again", laterSettlement("head1", 2))
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1")
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 1 {
		t.Fatalf("pod resumes after a second settlement of the same head = %v, want the one", resumes)
	}
}

// R2 and the late-apply rule of dispatch://INFRA-1575: a settlement wakes a released worker only
// when it is one the record applies for the pull request's head now. A settlement of a head the
// pull request has left, or one of the head that is older than the settlement the record holds
// (classify.SettlementStale), wakes nobody, however late it arrives: a webhook delivered late, or a
// message the intake gave up on and replayed. The woken worker's task would name a verdict that is
// no longer the head's. In every case after the first the newer settlement woke the pod, the worker
// came back and its pod was released again, so the late settlement finds the role released with no
// open resume, which is the one state a wake can be taken in. The pull request closed and reopened
// at the head between the two empties its check fence; the late settlement is then weighed against
// the fence the record remembers for the head (classify.SettlementFor), so one that names fewer
// checks than the newer one, or an older commit status, is stale as it is with the fence standing.
func TestASettlementOfAnotherHeadWakesNoReleasedWorker(t *testing.T) {
	t.Parallel()
	ofRun := func(head string, id, generation int64, failing ...string) intake.PullRequestChecks {
		return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, Generation: generation,
			Snapshot: fmt.Sprintf("%s-%d", head, generation), CheckRuns: []record.AttemptRun{{Name: "build", ID: id}}, Failing: failing}
	}
	// wokeBy applies newer, which wakes the implementer with a task naming each of names, and has
	// the worker take the resume up, after which a later idle release leaves its claim released
	// again; reopened then closes and reopens the pull request at head1.
	wokeBy := func(newer intake.PullRequestChecks, reopened bool, names ...string) func(t *testing.T, rig wakeRig) {
		return func(t *testing.T, rig wakeRig) {
			rig.apply("settled", newer)
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, names...)
			if _, err := rig.pool.Exec(context.Background(), `update pod_resumes set first_turn_at = $1 where issue = 'LEGION-208'`, wakeAt); err != nil {
				t.Fatalf("take the resume up: %v", err)
			}
			if !reopened {
				return
			}
			rig.apply("closed", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head1", UpdatedAt: wakeAt.Add(time.Minute)})
			rig.apply("reopened", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head1",
				URL: "https://github.com/sjawhar/legion/pull/42", UpdatedAt: wakeAt.Add(2 * time.Minute), Reopened: true})
			if pr := latePullRequest(t, rig.pool); pr.State != record.PullRequestOpen || pr.HeadSHA != "head1" || pr.CheckedHead != "" {
				t.Fatalf("after the reopen the pull request is %s at %s, its fence at %q; want it open at head1 with its fence emptied", pr.State, pr.HeadSHA, pr.CheckedHead)
			}
		}
	}
	withLint := ofRun("head1", 5, 2, "lint")
	withLint.CheckRuns = append(withLint.CheckRuns, record.AttemptRun{Name: "lint", ID: 7})
	withStatus := func(generation int64, state record.CommitStatusState, at time.Time) intake.PullRequestChecks {
		settlement := ofRun("head1", 5, generation)
		settlement.Statuses = []record.CommitStatus{{Context: "deploy", State: state, CreatedAt: at}}
		return settlement
	}
	for _, tc := range []struct {
		name string
		// newer is what the record applied before the late settlement.
		newer func(t *testing.T, rig wakeRig)
		// wakes is how many wakes the outbox holds at the end: the newer settlement's own, if any.
		wakes int
		late  intake.PullRequestChecks
	}{
		{name: "a settlement of the head before a push", newer: func(t *testing.T, rig wakeRig) {
			rig.apply("pushed", latePush("head1", "head2", "legion-implementer[bot]"))
			rig.apply("moved", lateSync("head2", wakeAt))
			if pr := latePullRequest(t, rig.pool); pr.HeadSHA != "head2" {
				t.Fatalf("after the push the pull request is at %s, want head2", pr.HeadSHA)
			}
		}, late: ofRun("head1", 1, 1, "build")},
		{name: "a settlement of the head older than the one that woke the pod",
			newer: wokeBy(ofRun("head1", 5, 2), false, "head1", "passed every check"), wakes: 1, late: ofRun("head1", 4, 1, "build")},
		{name: "a settlement of the head naming fewer checks than the one that woke the pod, after a reopen",
			newer: wokeBy(withLint, true, "head1", "lint"), wakes: 1, late: ofRun("head1", 5, 1)},
		{name: "a settlement of the head with an older commit status than the one that woke the pod, after a reopen",
			newer: wokeBy(withStatus(2, record.CommitStatusSuccess, wakeAt.Add(-time.Minute)), true, "head1", "passed every check"),
			wakes: 1, late: withStatus(1, record.CommitStatusFailure, wakeAt.Add(-2*time.Minute))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			tc.newer(t, rig)
			rig.apply("late-settled", tc.late)
			if starts := wakeStarts(t, rig.pool); len(starts) != tc.wakes {
				t.Fatalf("supervise start rows after the late settlement = %+v, want %d: the late settlement wakes nobody", starts, tc.wakes)
			}
		})
	}
}

// seedRelease records one release of LEGION-208's pod as the idle rule and the unowned rule write
// them: roles names the roles it suspended, empty for a release of a pod no claim of the issue can
// use, which suspends none. It answers the row's id, which is what a resume is recorded against.
func seedRelease(t *testing.T, pool *pgxpool.Pool, roles string, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into pod_releases (project, issue, generation, roles, at, bundle_bytes)
		values ($1, 'LEGION-208', $2, $3, $4, 0) returning id`,
		wakeProjectToken(t), int64(wakeIssueGeneration), roles, at).Scan(&id); err != nil {
		t.Fatalf("seed the release of roles %q: %v", roles, err)
	}
	return id
}

// seedOpenResume records a wake of role that no first turn ever stamped, against release: the row
// that says a pod is coming back for that role, which the role's next wake is refused by.
//
// seen_release is read here as the take reads it (store's newestPodRelease): the issue's newest
// release of whatever kind at this moment. So a resume seeded before a release is one the heal
// finds stale and a resume seeded after every release there is, is one it leaves alone, which is
// the difference the cases below turn on.
func seedOpenResume(t *testing.T, pool *pgxpool.Pool, release int64, role claim.Role, kind string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, seen_release)
		values ($1, $2, 'LEGION-208', $3, $6, $4, $5,
			coalesce((select max(id) from pod_releases where project = $2 and issue = 'LEGION-208'), 0))`,
		release, wakeProjectToken(t), string(role), kind, at, string(wakeToken(t, role))); err != nil {
		t.Fatalf("seed the open resume of the %s: %v", role, err)
	}
}

// openResumes is how many resumes of LEGION-208's role no first turn has stamped and nothing has
// closed: what the one-open-resume index counts, and what a refused wake reads.
func openResumes(t *testing.T, pool *pgxpool.Pool, role claim.Role) int {
	t.Helper()
	var open int
	if err := pool.QueryRow(context.Background(), `select count(*) from pod_resumes
		where issue = 'LEGION-208' and role = $1 and first_turn_at is null and closed_at is null`,
		string(role)).Scan(&open); err != nil {
		t.Fatalf("count the open resumes of the %s: %v", role, err)
	}
	return open
}

// R2 and R5: a wake of a role whose open resume is of a pod that has gone away arrives rather
// than being refused, and the wake after it is refused as any second wake is. The state is the
// one an unowned release leaves (internal/daemon's
// TestAnIssueWithNoLiveClaimHasItsSandboxReleased): the idle release that suspended the
// implementer, a wake of it that no first turn ever stamped, and then the release of the pod no
// claim of the issue could use, which suspends no role and so closes no resume. Without the heal
// that open row refuses every later wake of the role for as long as the issue lives — the
// settlement below queues nothing, and the backstop is spent on the refusal, since podBackstopDue
// fires the row first.
//
// The second wake is what tells a sound heal from one that reads the resume it has just taken as
// stale: the row this wake wrote was written after every release there is, so nothing stands
// above it, and a heal keyed on the release a wake pairs with would close it and queue a second
// start row against R6's one task per wake.
func TestAWakeTakesOverAResumeOfAPodSinceReleased(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		wake func(rig wakeRig)
		kind string
		task string
	}{
		{
			name: "a CI settlement",
			wake: func(rig wakeRig) { rig.apply("settled", settlement("head1", "build")) },
			kind: pods.WakeChecks,
			task: "head1",
		},
		{
			name: "the backstop",
			wake: func(rig wakeRig) {
				id := armBackstop(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
				rig.apply("backstop", intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: wakeToken(t, claim.RoleImplementer), Role: claim.RoleImplementer})
			},
			kind: pods.WakeBackstop,
			task: "backstop",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			idle := seedRelease(t, rig.pool, "implementer", wakeAt.Add(-2*time.Hour))
			seedOpenResume(t, rig.pool, idle, claim.RoleImplementer, pods.WakeRoleMessage, wakeAt.Add(-90*time.Minute))
			seedRelease(t, rig.pool, "", wakeAt.Add(-time.Hour))

			tc.wake(rig)

			starts := wakeStarts(t, rig.pool)
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || !strings.Contains(starts[0].Task, tc.task) {
				t.Fatalf("supervise start rows = %+v, want the one wake of the implementer naming %q: the resume it met is of a pod the unowned release took away",
					starts, tc.task)
			}
			if open := openResumes(t, rig.pool, claim.RoleImplementer); open != 1 {
				t.Fatalf("open resumes of the implementer = %d, want the one this wake took: the row of the released pod is closed and this wake's own stands", open)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 2 || resumes[1] != [2]string{string(claim.RoleImplementer), tc.kind} {
				t.Fatalf("pod resumes = %v, want the stale one and then this wake's %s", resumes, tc.kind)
			}

			// The pod this wake brought back is coming, and the next wake of the role writes
			// nothing: not a start row, not a resume, and it does not close the resume that is
			// bringing the pod. The settlement is of a later generation of the head than the first
			// wake of the CI settlement row, so in each row it applies and reaches the take, where a
			// redelivery of that first settlement would wake nobody before it (wakeOnSettlement).
			rig.apply("settled-again", laterSettlement("head1", 2))

			if starts := wakeStarts(t, rig.pool); len(starts) != 1 {
				t.Fatalf("supervise start rows after the second wake = %+v, want the one the first wake queued: the pod is already coming back", starts)
			}
			if open := openResumes(t, rig.pool, claim.RoleImplementer); open != 1 {
				t.Fatalf("open resumes of the implementer after the second wake = %d, want the one the first wake took, untouched", open)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 2 {
				t.Fatalf("pod resumes after the second wake = %v, want the stale one and the first wake's", resumes)
			}
		})
	}
}

// R2: a wake of a role whose open resume is of the pod now coming back is refused, which is the
// case the heal must not swallow. The resume is the newest fact of the issue in both of these:
// in the first no release followed it, and in the second a release of a pod no claim could use
// came before the wake, which is the state that fools a heal reading the release a wake pairs
// with — that release is roleless, so the pairing passes over it and the resume's own pairing
// release stays older than it for ever.
func TestAWakeIsRefusedWhileThePodOfTheOpenResumeIsComingBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(rig wakeRig)
	}{
		{
			name: "no release since the wake",
			seed: func(rig wakeRig) {
				idle := seedRelease(t, rig.pool, "implementer", wakeAt.Add(-2*time.Hour))
				seedOpenResume(t, rig.pool, idle, claim.RoleImplementer, pods.WakeRoleMessage, wakeAt.Add(-90*time.Minute))
			},
		},
		{
			name: "a release of a pod no claim could use before the wake",
			seed: func(rig wakeRig) {
				idle := seedRelease(t, rig.pool, "implementer", wakeAt.Add(-3*time.Hour))
				seedRelease(t, rig.pool, "", wakeAt.Add(-2*time.Hour))
				seedOpenResume(t, rig.pool, idle, claim.RoleImplementer, pods.WakeRoleMessage, wakeAt.Add(-90*time.Minute))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			tc.seed(rig)

			rig.apply("settled", settlement("head1", "build"))

			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("supervise start rows = %+v, want none: the pod is already coming back for the implementer", starts)
			}
			if open := openResumes(t, rig.pool, claim.RoleImplementer); open != 1 {
				t.Fatalf("open resumes of the implementer = %d, want the one the wake was refused by, untouched", open)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 1 {
				t.Fatalf("pod resumes = %v, want the seeded one alone: a refused wake records none", resumes)
			}
		})
	}
}

// R3: a message published to the role topic of a role of the pod wakes that role, whatever the
// publish kept, and the woken role's task says a message was sent to its topic.
func TestARoleMessageWakesTheReleasedRole(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	token := wakeToken(t, claim.RoleImplementer)
	rig.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "report-1"})
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeRoleMessage, string(token), "role topic")
}

// R3: the same report delivered twice wakes the pod once; the mark is keyed on the listener's own
// report id.
func TestARoleMessageReportedTwiceWakesThePodOnce(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	token := wakeToken(t, claim.RoleImplementer)
	fact := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "report-1"}
	rig.apply("role-message", fact)
	rig.apply("role-message-redelivered", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeRoleMessage, string(token))
}

// R3: a role message for a released sub-architect wakes the architect, which stays the message's
// owner.
func TestARoleMessageWakesAReleasedArchitect(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	token := wakeToken(t, claim.RoleArchitect)
	rig.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "report-1"})
	oneWake(t, rig.pool, claim.RoleArchitect, pods.WakeRoleMessage, string(token))
}

// R4: a message sent to the agent subject of a released session wakes the role that kept that
// session, and the woken role's task names the session.
func TestAnAgentMessageWakesTheReleasedSession(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("agent-message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "report-2"})
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeAgentMessage, "session-implementer", "sent to your session")
}

// R4: a report naming a session no released claim of this daemon's project kept wakes nothing.
// Every daemon consumes the subject, and only the one that owns the session acts.
func TestAnAgentMessageForAnotherDaemonsSessionWakesNothing(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("agent-message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "somebody-elses-session", At: wakeAt, Report: "report-2"})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for another daemon's session", starts)
	}
}

// A followed-topic wake stores the topic, not the session used to find the claim, and names
// the topic in the woken role's task.
func TestAFollowedTopicWakeNamesTheTopic(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	const topic = "notifications.team.review"
	rig.apply("followed-topic", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: "session-implementer", Topic: topic, At: wakeAt, Report: "report-followed"})
	start := oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleImplementer, pods.WakeFollowedTopic, "a topic your session follows (`"+topic+"`)")
	if start.WakeDetail != topic {
		t.Fatalf("wake detail = %q, want the topic %q", start.WakeDetail, topic)
	}
}

// R7: the listener's liveness report is recorded and wakes nothing.
func TestAListenerReadyReportIsRecordedAndWakesNothing(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("ready", intake.ListenerWake{Kind: intake.ListenerWakeReady, At: wakeAt, Report: "report-3"})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for a liveness report", starts)
	}
	var at time.Time
	if err := rig.pool.QueryRow(context.Background(), `select ready_at from listener_reports where project = $1`, wakeProjectToken(t)).Scan(&at); err != nil {
		t.Fatalf("read the listener's report: %v", err)
	}
	if !at.UTC().Equal(wakeAt) {
		t.Fatalf("the listener's report is stamped %s, want the listener's own %s", at.UTC(), wakeAt)
	}
}

// armBackstop arms one backstop of LEGION-208's role, due at due, and answers its row id.
func armBackstop(t *testing.T, pool *pgxpool.Pool, role claim.Role, due time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into pod_wake_backstops (project, issue, role, release_id, due_at)
		values ($3, 'LEGION-208', $1, 0, $2) returning id`, string(role), due, wakeProjectToken(t)).Scan(&id); err != nil {
		t.Fatalf("arm the %s backstop: %v", role, err)
	}
	return id
}

// R5: the backstop wakes the phase worker it was armed for, and its task says the backstop ran
// out.
func TestTheBackstopWakesThePhaseWorker(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	id := armBackstop(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
	rig.apply("backstop", intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: wakeToken(t, claim.RoleImplementer), Role: claim.RoleImplementer})
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeBackstop, "backstop")
}

// R5: a backstop two passes read fires once. The row's conditional fire is what decides it, so
// the second fact changes nothing even under a different event id.
func TestABackstopReadTwiceFiresOnce(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	id := armBackstop(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
	fact := intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: wakeToken(t, claim.RoleImplementer), Role: claim.RoleImplementer}
	rig.apply("backstop", fact)
	rig.apply("backstop-again", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeBackstop, "backstop")
	var fired bool
	if err := rig.pool.QueryRow(context.Background(), `select fired from pod_wake_backstops where id = $1`, id).Scan(&fired); err != nil {
		t.Fatalf("read the backstop: %v", err)
	}
	if !fired {
		t.Fatalf("the backstop is not marked fired")
	}
}

// armBackstopArmedAt arms one backstop of LEGION-208's role as a release arms it, armed at armed
// and due at due (store.Store.ArmPodBackstop), and answers its row id.
func armBackstopArmedAt(t *testing.T, pool *pgxpool.Pool, role claim.Role, armed, due time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into pod_wake_backstops (project, issue, role, release_id, armed_at, due_at)
		values ($4, 'LEGION-208', $1, 0, $2, $3) returning id`, string(role), armed, due, wakeProjectToken(t)).Scan(&id); err != nil {
		t.Fatalf("arm the %s backstop: %v", role, err)
	}
	return id
}

// rearmBackstopAt moves backstop id's arm time to armed, which is the clock a waiting issue's
// backstop is measured on (podBackstopDue).
func rearmBackstopAt(t *testing.T, pool *pgxpool.Pool, id int64, armed time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update pod_wake_backstops set armed_at = $2 where id = $1`, id, armed); err != nil {
		t.Fatalf("move the arm time of backstop %d: %v", id, err)
	}
}

// backstopFired is whether backstop id is marked fired.
func backstopFired(t *testing.T, pool *pgxpool.Pool, id int64) bool {
	t.Helper()
	var fired bool
	if err := pool.QueryRow(context.Background(), `select fired from pod_wake_backstops where id = $1`, id).Scan(&fired); err != nil {
		t.Fatalf("read backstop %d: %v", id, err)
	}
	return fired
}

// R9 of dispatch://INFRA-2746, the backstop handler's half. A due backstop of a released role of
// an issue the daemon records as waiting on another issue (record.Issue.ReleasedForWaitAt) wakes
// nothing while it was armed less than WaitSilenceBound ago: the fact leaves the row unfired and
// is not spent, so the next wake tick reads the row again. Armed more than a day ago, it wakes
// the pod. With the mark cleared, as admission clears it when the issue takes a slot again, it
// wakes the pod at the next application. The control, an issue with no mark, wakes at its due
// time, from a row inserted with no armed_at, which takes the column's default.
func TestSilentPhaseWorkerOfAnIssueWaitingOnAnotherGetsNoBackstopWakeUnderADay(t *testing.T) {
	t.Parallel()
	fact := func(id int64) intake.PodBackstopDue {
		return intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: wakeToken(t, claim.RoleImplementer), Role: claim.RoleImplementer}
	}
	// heldUnderADay applies the backstop and fails the test unless it woke nothing, left the row
	// unfired and left the fact unspent.
	heldUnderADay := func(t *testing.T, rig wakeRig, id int64) {
		t.Helper()
		if result := rig.apply("backstop", fact(id)); !result.Unspent {
			t.Errorf("the backstop of a waiting issue armed under a day ago was spent, want it unspent: the next tick reads the row again")
		}
		if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
			t.Fatalf("supervise start rows = %+v, want none: the backstop of an issue waiting on another issue wakes its pod a day after the release armed it", starts)
		}
		if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
			t.Fatalf("pod resumes = %v, want none", resumes)
		}
		if backstopFired(t, rig.pool, id) {
			t.Fatalf("the backstop is marked fired, want it open: a fired row is never read again, and the pod would never come back")
		}
	}

	t.Run("armed under a day ago, then more than a day ago", func(t *testing.T) {
		rig := newWakeRig(t)
		releaseSlotForAWait(t, rig.pool, "LEGION-208", wakeAt.Add(-3*time.Hour))
		id := armBackstopArmedAt(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-2*time.Hour), wakeAt.Add(-time.Minute))

		heldUnderADay(t, rig, id)

		rearmBackstopAt(t, rig.pool, id, wakeAt.Add(-WaitSilenceBound-time.Minute))
		rig.apply("backstop", fact(id))
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeBackstop, "backstop")
	})

	t.Run("the mark cleared", func(t *testing.T) {
		rig := newWakeRig(t)
		releaseSlotForAWait(t, rig.pool, "LEGION-208", wakeAt.Add(-3*time.Hour))
		id := armBackstopArmedAt(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-2*time.Hour), wakeAt.Add(-time.Minute))

		heldUnderADay(t, rig, id)

		giveTheSlotBack(t, rig.pool, "LEGION-208", wakeAt)
		rig.apply("backstop", fact(id))
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeBackstop, "backstop")
	})

	t.Run("the control: an issue with no mark", func(t *testing.T) {
		rig := newWakeRig(t)
		id := armBackstop(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
		rig.apply("backstop", fact(id))
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeBackstop, "backstop")
	})
}

// R5: an architect gets no backstop. OpenStepsOf is each running step of an issue that takes work,
// read here of an issue at a phase with no plan rows, as the idle view reads it
// (record.IssueStanding), and at step with the one plan row of its running step. Each open step's
// role (record.RunningStep.Role) identifies the role whose worker can take its work. OpenStepsOf
// answers none for a phase the architect works, none for a phase no role works, and at step the
// role the plan names for the running step. Admitted and accepting are the two the architect works
// (its own at admitted, and the owner's acceptance, record.PlaceRole);
// a settlement of an issue in accepting wakes the architect that owns its acceptance
// (TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt).
func TestAnArchitectGetsNoBackstop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		p    phase.Phase
		step claim.Role
		want claim.Role
	}{
		{name: "implementing", p: phase.Implementing, want: claim.RoleImplementer},
		{name: "testing", p: phase.Testing, want: claim.RoleTester},
		{name: "admitted is the architect's", p: phase.Admitted},
		{name: "accepting is the architect's", p: phase.Accepting},
		{name: "awaiting a person", p: phase.AwaitingPerson},
		{name: "awaiting its children, which no role works", p: phase.AwaitingChildren},
		{name: "done", p: phase.Done},
		{name: "step is its running step's role", p: phase.Step, step: "checker", want: "checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standing := pods.StepStanding{Phase: tc.p}
			if tc.step != "" {
				standing.Planned = true
				standing.Running = []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 1, Role: string(tc.step), At: 1}}
			}
			var got claim.Role
			if open := OpenStepsOf(record.IssueStanding("LEGION-208", standing)); len(open) > 0 {
				got = open[0].Role
			}
			if got != tc.want {
				t.Fatalf("the worker of the open step of an issue at %s, step role %q = %q, want %q", tc.p, tc.step, got, tc.want)
			}
		})
	}
}

// R8: a linger, a park and a close each take the issue out of the workflow or stop its tree, and
// a wake of any kind then does nothing.
func TestAWakeDoesNothingOnceTheIssueHasLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	lingerUntil := wakeAt.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		issue record.Issue
	}{
		{name: "a park", issue: record.Issue{Status: "backlog", Phase: phase.Implementing}},
		{name: "a close", issue: record.Issue{Status: "done", Phase: phase.Done}},
		{name: "a linger", issue: record.Issue{Status: "in_progress", Phase: phase.Done, LingerUntil: &lingerUntil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			issue := tc.issue
			issue.Key, issue.Tree, issue.Project, issue.Title = "LEGION-208", "LEGION-208", "LEGION", "root"
			issue.Repo, issue.GitHubRepo, issue.DefaultBranch = "sjawhar/legion", "sjawhar/legion", "main"
			issue.Generation, issue.Rank, issue.LastDispatchSeq = wakeIssueGeneration, "U", 2
			seedAt(t, rig.pool, issue, issue.Phase)
			token := wakeToken(t, claim.RoleImplementer)
			rig.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "report-1"})
			rig.apply("agent-message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "report-2"})
			id := armBackstop(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
			rig.apply("backstop", intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: wakeToken(t, claim.RoleImplementer), Role: claim.RoleImplementer})
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("supervise start rows after %s = %+v, want none", tc.name, starts)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
				t.Fatalf("pod resumes after %s = %v, want none", tc.name, resumes)
			}
		})
	}
}

// R8: an operator's suspend of a released claim re-stamps its suspension source, and a wake then
// finds no released claim to act on.
func TestAWakeDoesNothingOnceAnOperatorTookTheClaimOver(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "operator")
	token := wakeToken(t, claim.RoleImplementer)
	rig.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "report-1"})
	rig.apply("settled", settlement("head1", "build"))
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows after an operator suspend = %+v, want none", starts)
	}
}

// R8: a daemon suspension — a linger, a park, a close or a hand-over — takes a released claim
// over the same way, and a wake then does nothing either.
func TestAWakeDoesNothingOnceTheDaemonTookTheClaimOver(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "daemon")
	rig.apply("settled", settlement("head1", "build"))
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows after a daemon suspend = %+v, want none", starts)
	}
}

// seedWakePause opens a pause of project LEGION at at, as the pause's own transaction writes it,
// and answers its id.
func seedWakePause(t *testing.T, pool *pgxpool.Pool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'the model provider is down') returning id`, at).Scan(&id); err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	return id
}

// Decision 15 of dispatch://INFRA-3759: a wake taken while the project is paused is held by the
// pause. Its resume records the pause and pairs with release 0, though the issue has a release
// recorded, and its start row names the wake's kind and the pause. A wake taken once the pause has
// ended is an ordinary wake again.
func TestAWakeTakenWhileThePausedProjectHoldsItRecordsThePauseAndNoRelease(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := context.Background()
	if _, err := rig.pool.Exec(ctx, `insert into pod_releases (project, issue, generation, roles, at)
		values ($1, 'LEGION-208', 7, 'architect,implementer', $2)`, wakeProjectToken(t), wakeAt.Add(-time.Hour)); err != nil {
		t.Fatalf("record the release: %v", err)
	}
	pause := seedWakePause(t, rig.pool, wakeAt.Add(-time.Minute))

	rig.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(wakeToken(t, claim.RoleImplementer)), At: wakeAt, Report: "report-1"})

	var release, held int64
	if err := rig.pool.QueryRow(ctx, `select release_id, coalesce(pause_id, 0) from pod_resumes
		where issue = 'LEGION-208' and role = 'implementer'`).Scan(&release, &held); err != nil {
		t.Fatalf("read the implementer's resume: %v", err)
	}
	if release != 0 || held != pause {
		t.Fatalf("the held resume pairs with release %d and pause %d, want release 0 and pause %d", release, held, pause)
	}
	var kind string
	var startPause int64
	if err := rig.pool.QueryRow(ctx, `select payload->>'wakeKind', (payload->>'pause')::bigint from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'implementer'`).Scan(&kind, &startPause); err != nil {
		t.Fatalf("read the implementer's start row: %v", err)
	}
	if kind != pods.WakeRoleMessage || startPause != pause {
		t.Fatalf("the start row names wake %q and pause %d, want %q and pause %d", kind, startPause, pods.WakeRoleMessage, pause)
	}

	if _, err := rig.pool.Exec(ctx, `update project_pauses set ended_at = $2, ended_by_kind = 'operator', ended_by_session = ''
		where id = $1`, pause, wakeAt.Add(time.Minute)); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
	rig.apply("role-message-architect", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(wakeToken(t, claim.RoleArchitect)), At: wakeAt.Add(2 * time.Minute), Report: "report-2"})
	if err := rig.pool.QueryRow(ctx, `select release_id, coalesce(pause_id, 0) from pod_resumes
		where issue = 'LEGION-208' and role = 'architect'`).Scan(&release, &held); err != nil {
		t.Fatalf("read the architect's resume: %v", err)
	}
	if release == 0 || held != 0 {
		t.Fatalf("the wake after the resume pairs with release %d and pause %d, want the issue's release and no pause", release, held)
	}
}

// Decision 16 of dispatch://INFRA-3759, through the engine: the task of a wake says the pause
// stopped the session when the role's newest stop is a pause's stop that ended as `stopped` after
// both the issue's newest pod release and the role's last ready, and says the release did once a
// release is recorded after that stop. The same read decides whose wake it is (decision 15): a
// wake of a role the ended pause stopped last is that pause's held wake, which pairs with no
// release, and the wake of a role a later release stopped pairs with that release and names no
// pause. A role whose agent was ready after the pause's stop was launched since, by the resume:
// an idle release that stops it suspends it before its teardown records the release, and a wake
// taken in between is the release's, which names no pause and pairs with the issue's newest
// release.
func TestAWakeOfARoleThePauseStoppedLastIsToldThePauseStoppedIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		releaseAt time.Duration
		// readyAt is when the role's agent was last ready, relative to the wake; 0 for never.
		readyAt time.Duration
		paused  bool
	}{
		{name: "the pause's stop is newer than the release", releaseAt: -2 * time.Hour, paused: true},
		{name: "a release is newer than the pause's stop", releaseAt: -10 * time.Minute, paused: false},
		{name: "the role was ready after the pause's stop, and an idle release stopped it before its teardown",
			releaseAt: -2 * time.Hour, readyAt: -4 * time.Minute, paused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			if _, err := rig.pool.Exec(ctx, `insert into pod_releases (project, issue, generation, roles, at)
				values ($1, 'LEGION-208', 7, 'implementer', $2)`, wakeProjectToken(t), wakeAt.Add(tc.releaseAt)); err != nil {
				t.Fatalf("record the release: %v", err)
			}
			pause := seedWakePause(t, rig.pool, wakeAt.Add(-time.Hour))
			if _, err := rig.pool.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
				values ($1, 'LEGION', $2, 'LEGION-208', 'implementer', $3, $3, 'stopped')`,
				pause, string(wakeToken(t, claim.RoleImplementer)), wakeAt.Add(-30*time.Minute)); err != nil {
				t.Fatalf("record the pause's stop: %v", err)
			}
			if _, err := rig.pool.Exec(ctx, `update project_pauses set ended_at = $2, ended_by_kind = 'operator', ended_by_session = ''
				where id = $1`, pause, wakeAt.Add(-5*time.Minute)); err != nil {
				t.Fatalf("resume LEGION: %v", err)
			}
			if tc.readyAt != 0 {
				if _, err := rig.pool.Exec(ctx, `update claims set last_ready = $2 where token = $1`,
					string(wakeToken(t, claim.RoleImplementer)), wakeAt.Add(tc.readyAt)); err != nil {
					t.Fatalf("record the implementer's ready after the resume: %v", err)
				}
			}

			rig.apply("agent-message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "report-1"})

			starts := wakeStarts(t, rig.pool)
			if len(starts) != 1 {
				t.Fatalf("start rows = %+v, want the implementer's one wake", starts)
			}
			want, other := WakeTask(pods.WakeAgentMessage, "session-implementer", StoppedByRelease), WakeTask(pods.WakeAgentMessage, "session-implementer", StoppedByPause)
			if tc.paused {
				want, other = other, want
			}
			if starts[0].Task != want {
				t.Fatalf("the wake's task = %q, want %q (not %q)", starts[0].Task, want, other)
			}
			var release, held int64
			if err := rig.pool.QueryRow(ctx, `select release_id, coalesce(pause_id, 0) from pod_resumes
				where issue = 'LEGION-208' and role = 'implementer'`).Scan(&release, &held); err != nil {
				t.Fatalf("read the implementer's resume: %v", err)
			}
			if tc.paused && (held != pause || release != 0) {
				t.Fatalf("the wake of the role the pause stopped last pairs with release %d and pause %d, want release 0 and pause %d", release, held, pause)
			}
			if !tc.paused && (held != 0 || release == 0) {
				t.Fatalf("the wake of the role a release stopped last pairs with release %d and pause %d, want the release and no pause", release, held)
			}
		})
	}
}

// A settlement that wakes a released worker also tells the roles what it says (tellChecks), and
// one of those roles is the very worker it woke. Its message's listener report then arrives while
// the claim is still released, and the mark's key, the wake's own identity, does not hold it: a
// second kind is a second wake. Two things keep R6's one task per wake — the woken role is told no
// message of the settlement that woke it, and a release takes one resume whatever else reaches it
// — so the record names the cause that brought the pod back, `checks`, rather than describing the
// daemon's own settlement to the worker as a message somebody published to its topic. The
// architect is told as before: a settlement wakes an architect only where the issue stands in
// accepting (TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt).
func TestASettlementTellsTheRoleItWokeNoMessageOfItself(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		woken claim.Role
		// told is every role the settlement must still reach, each exactly once: the roles
		// tellChecks addresses less the one this settlement woke.
		told []claim.Role
	}{
		{"the implementer holds the phase", phase.Implementing, claim.RoleImplementer,
			[]claim.Role{claim.RoleArchitect}},
		{"the tester holds it, and the implementer is told", phase.Testing, claim.RoleTester,
			[]claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			setWakeIssuePhase(t, rig.pool, tc.phase)
			if tc.woken != claim.RoleImplementer {
				seedReleasedClaim(t, rig.pool, tc.woken, "session-"+string(tc.woken))
			}
			rig.apply("settled", settlement("head1", "build"))

			told := roleMessageTokens(t, rig.pool)
			want := make([]string, 0, len(tc.told))
			for _, role := range tc.told {
				want = append(want, string(wakeToken(t, role)))
			}
			slices.Sort(told)
			slices.Sort(want)
			if !slices.Equal(told, want) {
				t.Errorf("the settlement's role messages = %v, want %v: the %s it woke is told by its wake task alone",
					told, want, tc.woken)
			}

			// The listener reports that very message, which is the sequence the defect was in.
			rig.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole,
				Role: string(wakeToken(t, tc.woken)), At: wakeAt, Report: "report-1"})
			oneWake(t, rig.pool, tc.woken, pods.WakeChecks, "head1", "build")
		})
	}
}

// setWakeIssuePhase moves the rig's issue to p, whose role a settlement wakes: the phase's worker,
// or in accepting the architect that owns the acceptance. Its task moves to p's place on today's
// default plan, as the work coming round to it would (seedAt).
func setWakeIssuePhase(t *testing.T, pool *pgxpool.Pool, p phase.Phase) {
	t.Helper()
	seedAt(t, pool, *issueRecord(t, pool, "LEGION-208"), p)
}

// roleMessageTokens is the role topic of every role message queued, in the order they were.
func roleMessageTokens(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'role' from outbox where kind = 'role_message' order by id`)
	if err != nil {
		t.Fatalf("read the role messages: %v", err)
	}
	defer rows.Close()
	var tokens []string
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			t.Fatalf("read a role message: %v", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the role messages: %v", err)
	}
	return tokens
}

// Every wake reads the start the outbox already holds for its role (wakeReleased,
// Pods.StartQueued). A cancelled release queues a start for each claim it suspended, and the claim
// reads `released` until that start runs; the pod never went away. So a CI settlement and a
// backstop of such a role take no wake, record no resume and queue no second start, as a
// listener's report does. The settlement still reaches the role: a settlement that woke nobody is
// told to the phase's worker by a role message (tellChecks). A backstop owes the role only its
// return, which the queued start brings. The start here is the cancel's resume, written as the
// daemon's builder writes it (a start of the role at the issue's generation, with no task).
func TestAWakeOfARoleWhoseStartIsQueuedTakesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		wake func(t *testing.T, rig wakeRig)
		// told is whether the role is sent a role message in place of the wake's task.
		told bool
	}{
		{name: "a CI settlement", told: true, wake: func(t *testing.T, rig wakeRig) {
			rig.apply("settled", settlement("head1", "build"))
		}},
		{name: "a backstop", wake: func(t *testing.T, rig wakeRig) {
			id := armBackstop(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
			rig.apply("backstop", intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: wakeToken(t, claim.RoleImplementer), Role: claim.RoleImplementer})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			resume, err := record.NewOutboxRow("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208",
				Role: claim.RoleImplementer, Generation: wakeIssueGeneration}, wakeAt)
			if err != nil {
				t.Fatalf("encode the cancel's resume: %v", err)
			}
			if _, err := rig.pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
				values ($1, 'LEGION-208', $2, 0, now(), '', '')`, string(resume.Kind), string(resume.Payload)); err != nil {
				t.Fatalf("queue the cancel's resume: %v", err)
			}
			tc.wake(t, rig)

			if starts := wakeStarts(t, rig.pool); len(starts) != 1 || starts[0] != (wakeStart{Role: claim.RoleImplementer}) {
				t.Fatalf("supervise start rows = %+v, want the cancel's one start of the implementer: the wake queues no second one", starts)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
				t.Fatalf("pod resumes = %v, want none: the pod never went away", resumes)
			}
			implementer := string(wakeToken(t, claim.RoleImplementer))
			if told := slices.ContainsFunc(roleMessageTokens(t, rig.pool), func(token string) bool {
				return strings.HasSuffix(token, implementer)
			}); told != tc.told {
				t.Fatalf("a role message to the implementer was queued = %t, want %t (role messages to %v)", told, tc.told, roleMessageTokens(t, rig.pool))
			}
		})
	}
}

// exitWakeStart is the one start row a wake of LEGION-208's architect its own exit suspended
// queued, failing the test unless the outbox holds exactly that start, of the architect with kind,
// marked as an exit's wake (record.SuperviseRequest.ExitWake), whose task names the exit and none
// of a release, and no pod resume: an exit pairs with no release.
func exitWakeStart(t *testing.T, pool *pgxpool.Pool, kind string) record.SuperviseRequest {
	t.Helper()
	starts := superviseRowsOf(t, pool, "LEGION-208", "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleArchitect || starts[0].WakeKind != kind || !starts[0].ExitWake {
		t.Fatalf("start rows = %+v, want the one %s wake of the architect, marked as an exit's wake", starts, kind)
	}
	if task := starts[0].Task; !strings.HasPrefix(task, exitWakePreamble) || strings.Contains(task, "released") {
		t.Fatalf("the woken architect's task = %q, want it to begin %q and name no release", task, exitWakePreamble)
	}
	if resumes := wakeResumes(t, pool); len(resumes) != 0 {
		t.Fatalf("pod resumes = %v, want none: an exit pairs with no release", resumes)
	}
	return starts[0]
}

// Each listener report kind that wakes a released claim wakes a tree
// root's architect its own exit suspended, through the released claim's gate: a role message, a
// message to its session and a message on a topic it follows each queue one start of it, marked as
// an exit's wake, whose task says its own exit stopped the session, and record no pod resume. Over
// every suspension source supervise records (supervise.SuspendSources), a role message wakes the
// architect only where its own exit or an idle release suspended it: the operator's, the
// controller's, the daemon's and an unknown suspension hold, and a source with no row fails the
// test. An exit suspension of an issue that left the workflow, or of a lingering tree, wakes
// nothing, a start already queued for the architect takes the wake, and a wake while a pause holds
// the project carries the pause on its start. With listenerWakeExited taken away, listenerWake
// marks the exit-suspended claim and queues no start.
//
// A role message to the root architect of a closed tree, while a retro after that close is open,
// is the wake of a retro's finding (retroWake), over every suspension source too: one start of a
// retro's wake where its own exit, the tree's close (the daemon's suspension) or an idle release
// (wakeReleased) suspended it, and no start where the operator, the controller or an unknown
// source did. The exit's start is the retro's wake, with the retro's task and no exit's mark.
// While a pause holds the project, that start is queued and the pause holds it in the outbox
// (record.Store.PauseHeldRows). With retroWake's acceptance of an exit's suspension taken away,
// the exit's case and the pause's case queue no start.
func TestARoleMessageWakesARootArchitectItsOwnExitSuspended(t *testing.T) {
	t.Parallel()
	architect := func(t *testing.T) string { return string(wakeToken(t, claim.RoleArchitect)) }
	roleMessage := func(t *testing.T) intake.ListenerWake {
		return intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: architect(t), At: wakeAt, Report: "report-exit"}
	}

	t.Run("every suspension source", func(t *testing.T) {
		wakes := map[supervise.SuspendSource]bool{
			supervise.SuspendedByExit:       true,
			supervise.SuspendedByReleased:   true,
			supervise.SuspendedByOperator:   false,
			supervise.SuspendedByController: false,
			supervise.SuspendedByDaemon:     false,
			supervise.SuspendedByUnknown:    false,
		}
		for _, source := range supervise.SuspendSources() {
			want, ok := wakes[source]
			if !ok {
				t.Fatalf("suspension source %q has no row: say whether a role message wakes a root architect it suspended", source)
			}
			t.Run(string(source), func(t *testing.T) {
				rig := newWakeRig(t)
				claimSuspendedBy(t, rig.pool, claim.RoleArchitect, string(source))
				rig.apply("role-message", roleMessage(t))
				switch {
				case source == supervise.SuspendedByExit:
					exitWakeStart(t, rig.pool, pods.WakeRoleMessage)
				case want:
					oneWake(t, rig.pool, claim.RoleArchitect, pods.WakeRoleMessage, architect(t))
				default:
					if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
						t.Fatalf("supervise start rows after a role message to an architect suspended by %s = %+v, want none", source, starts)
					}
				}
			})
		}
	})

	for _, tc := range []struct {
		name   string
		report intake.ListenerWake
		kind   string
	}{
		{"a message to its session", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-architect", At: wakeAt, Report: "report-agent"}, pods.WakeAgentMessage},
		{"a message on a topic it follows", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: "session-architect", Topic: "notifications.team.review", At: wakeAt, Report: "report-followed"}, pods.WakeFollowedTopic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			claimSuspendedBy(t, rig.pool, claim.RoleArchitect, string(supervise.SuspendedByExit))
			rig.apply("report", tc.report)
			exitWakeStart(t, rig.pool, tc.kind)
		})
	}

	lingerUntil := wakeAt.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		issue record.Issue
	}{
		{"its issue left the workflow", record.Issue{Status: "backlog", Phase: phase.Implementing}},
		{"its tree lingers", record.Issue{Status: "in_progress", Phase: phase.Done, LingerUntil: &lingerUntil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			issue := tc.issue
			issue.Key, issue.Tree, issue.Project, issue.Title = "LEGION-208", "LEGION-208", "LEGION", "root"
			issue.Repo, issue.GitHubRepo, issue.DefaultBranch = "sjawhar/legion", "sjawhar/legion", "main"
			issue.Generation, issue.Rank, issue.LastDispatchSeq = wakeIssueGeneration, "U", 2
			seedIssue(t, rig.pool, issue)
			claimSuspendedBy(t, rig.pool, claim.RoleArchitect, string(supervise.SuspendedByExit))
			rig.apply("role-message", roleMessage(t))
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("supervise start rows when %s = %+v, want none", tc.name, starts)
			}
		})
	}

	t.Run("a start already queued takes the wake", func(t *testing.T) {
		rig := newWakeRig(t)
		claimSuspendedBy(t, rig.pool, claim.RoleArchitect, string(supervise.SuspendedByExit))
		queued, err := record.NewOutboxRow("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208",
			Role: claim.RoleArchitect, Generation: wakeIssueGeneration, Task: "Your admission start."}, wakeAt)
		if err != nil {
			t.Fatalf("encode the queued start: %v", err)
		}
		if _, err := rig.pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '')`, string(queued.Kind), string(queued.Payload)); err != nil {
			t.Fatalf("queue the start: %v", err)
		}
		rig.apply("role-message", roleMessage(t))
		if starts := wakeStarts(t, rig.pool); len(starts) != 1 || starts[0].Task != "Your admission start." {
			t.Fatalf("supervise start rows = %+v, want the one start already queued: the wake queues no second one", starts)
		}
	})

	t.Run("a pause holds the project", func(t *testing.T) {
		rig := newWakeRig(t)
		claimSuspendedBy(t, rig.pool, claim.RoleArchitect, string(supervise.SuspendedByExit))
		pause := seedWakePause(t, rig.pool, wakeAt.Add(-time.Minute))
		rig.apply("role-message", roleMessage(t))
		if start := exitWakeStart(t, rig.pool, pods.WakeRoleMessage); start.Pause != pause {
			t.Fatalf("the exit wake's start names pause %d, want the open pause %d", start.Pause, pause)
		}
	})

	architectToken := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	// closedTree is the root LEGION-208 closed with its tree lingering and its own retro after the
	// close open, its architect's claim suspended by source.
	closedTree := func(t *testing.T, source supervise.SuspendSource) *retroRig {
		t.Helper()
		r := newRetroRig(t)
		r.engine.cfg.Pods = wakePods(t, r.pool)
		r.root(t, phase.Admitted)
		r.runTo(t, "LEGION-208", phase.Implementing)
		r.person(t, "LEGION-208", "done")
		lingering(t, r.pool, "LEGION-208")
		seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "suspended", string(source), "session-architect")
		return r
	}
	// architectStarts applies a role message to the root architect and answers the starts of the
	// architect it queued.
	architectStarts := func(t *testing.T, r *retroRig) []outboxRow {
		t.Helper()
		mark := lastOutboxID(t, r.pool)
		r.apply("finding", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: architectToken, At: r.clock.now, Report: "report-finding"})
		var starts []outboxRow
		for _, row := range rowsSince(t, r.pool, "LEGION-208", string(record.OutboxKindSupervise), mark) {
			if request := decodeSupervise(t, row); request.Op == "start" && request.Role == claim.RoleArchitect {
				starts = append(starts, row)
			}
		}
		return starts
	}
	// oneRetroWake fails unless starts is one start of a retro's wake of the architect, and answers
	// its request.
	oneRetroWake := func(t *testing.T, starts []outboxRow, source supervise.SuspendSource) record.SuperviseRequest {
		t.Helper()
		if len(starts) != 1 {
			t.Fatalf("starts of the root architect suspended by %s after a role message = %d, want one retro's wake", source, len(starts))
		}
		request := decodeSupervise(t, starts[0])
		if !request.RetroWake {
			t.Fatalf("the start of the root architect suspended by %s = %+v, want it marked as a retro's wake", source, request)
		}
		return request
	}

	t.Run("a retro after the tree's close, every suspension source", func(t *testing.T) {
		wakes := map[supervise.SuspendSource]bool{
			supervise.SuspendedByExit:       true,
			supervise.SuspendedByDaemon:     true,
			supervise.SuspendedByReleased:   true,
			supervise.SuspendedByOperator:   false,
			supervise.SuspendedByController: false,
			supervise.SuspendedByUnknown:    false,
		}
		for _, source := range supervise.SuspendSources() {
			want, ok := wakes[source]
			if !ok {
				t.Fatalf("suspension source %q has no row: say whether a role message in a retro after the close wakes a root architect it suspended", source)
			}
			t.Run(string(source), func(t *testing.T) {
				t.Parallel()
				starts := architectStarts(t, closedTree(t, source))
				if !want {
					if len(starts) != 0 {
						t.Fatalf("starts of the root architect suspended by %s after a role message = %d, want none", source, len(starts))
					}
					return
				}
				request := oneRetroWake(t, starts, source)
				if source == supervise.SuspendedByExit && (request.ExitWake || request.Task != retroArchitectWakeTask(architectToken)) {
					t.Fatalf("the start of the root architect its own exit suspended = %+v, want the retro's wake task and no exit's mark", request)
				}
			})
		}
	})

	t.Run("a retro after the tree's close while a pause holds the project", func(t *testing.T) {
		t.Parallel()
		r := closedTree(t, supervise.SuspendedByExit)
		seedWakePause(t, r.pool, r.clock.now.Add(-time.Minute))
		starts := architectStarts(t, r)
		oneRetroWake(t, starts, supervise.SuspendedByExit)
		ctx := context.Background()
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the read of the rows the pause holds: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		held, err := record.NewStore().PauseHeldRows(ctx, tx, "LEGION", time.Now())
		if err != nil {
			t.Fatalf("read the rows the pause holds: %v", err)
		}
		if !slices.ContainsFunc(held, func(row record.PauseHeldRow) bool { return row.ID == starts[0].id }) {
			t.Fatalf("the rows the pause holds = %+v, want the retro's wake start, row %d, among them", held, starts[0].id)
		}
	})
}

func TestA28RoleMessageIndependentOperatorAndControllerBypassesQueueAStart(t *testing.T) {
	for _, source := range []supervise.SuspendSource{supervise.SuspendedByOperator, supervise.SuspendedByController} {
		t.Run(string(source), func(t *testing.T) {
			rig := newWakeRig(t)
			claimSuspendedBy(t, rig.pool, claim.RoleArchitect, string(source))
			token := wakeToken(t, claim.RoleArchitect)
			report := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt,
				Report: "a28-held-message-" + string(source), Kept: true}
			rig.apply(report.Report, report)
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("held input %s unexpectedly queued %v", report.Report, starts)
			}
			// Bypass only the classification that protects the still-held claim. The
			// real exit-route writer receives the same role and publishes its normal start.
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				held, found, err := rig.engine.cfg.Pods.ClaimByToken(ctx, tx, string(token))
				if err != nil || !found || held.SuspendedBy != source {
					return fmt.Errorf("read original held claim: %+v, %t, %v", held, found, err)
				}
				return rig.engine.listenerWakeExited(ctx, tx, held, pods.WakeRoleMessage, report.Role, report.Kind, report.KeptDeliveryID)
			}); err != nil {
				t.Fatal(err)
			}
			exitWakeStart(t, rig.pool, pods.WakeRoleMessage)
		})
	}
}

func TestA28KeptRoleReportCarriesTheExactDeliveryIntoOneStart(t *testing.T) {
	const delivery = "kept-event-a28"
	for _, reported := range []string{"", delivery} {
		name := "kept delivery ID"
		if reported == "" {
			name = "start without the kept ID"
		}
		t.Run(name, func(t *testing.T) {
			rig := newWakeRig(t)
			claimSuspendedBy(t, rig.pool, claim.RoleArchitect, string(supervise.SuspendedByExit))
			role := string(wakeToken(t, claim.RoleArchitect))
			report := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: role, At: wakeAt,
				Kept: true, KeptDeliveryID: reported, Report: "distinct-wake-report-id"}
			rig.apply(report.Report, report)
			report.Report = "duplicate-notification-for-the-same-kept-event"
			rig.apply(report.Report, report)
			start := exitWakeStart(t, rig.pool, pods.WakeRoleMessage)
			if start.WakeDetail != role {
				t.Fatalf("start changed its wake task's recipient: %+v", start)
			}
			if matches := start.KeptDeliveryID == delivery; matches != (reported != "") {
				t.Fatalf("start correlation read = %t for %s, start = %+v", matches, name, start)
			}
		})
	}
}

// The task of a wake of a role its own exit stopped says the exit stopped the session and that
// this wake starts it again, for each wake kind, and says nothing of a pod a release took.
func TestTheWakeTaskOfARoleItsOwnExitStoppedSaysTheExit(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic, pods.WakeChecks, pods.WakeBackstop} {
		task := WakeTask(kind, "detail", StoppedByExit)
		if !strings.HasPrefix(task, "Your session ended on its own, and its exit stopped your role.") {
			t.Errorf("the %s wake task of an exit = %q, want it to say the exit stopped the session", kind, task)
		}
		if strings.Contains(task, "released") || strings.Contains(task, releaseAway) || strings.Contains(task, releaseBackstop) {
			t.Errorf("the %s wake task of an exit = %q, want no word of a release", kind, task)
		}
	}
}

// A tree root's architect starts at the tree's run, which a next change of the root leaves behind
// the root's own generation (record.Issue.GenerationOf). A cancelled release queued the
// architect's start at that run, as the daemon's builder writes it (outbox.releaseResume), so a
// role message for the architect takes nothing: the wake looks for the start at the run it serves
// (wakeReleased, Pods.StartQueued), records no resume and queues no second start. The control is
// the implementer, whose start serves the root's own generation.
func TestAWakeOfARootsArchitectWhoseStartIsQueuedAtTheTreesRunTakesNothing(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			ctx := context.Background()
			moved := issueRecord(t, rig.pool, "LEGION-208")
			moved.Generation = wakeIssueGeneration + 1
			seedAt(t, rig.pool, *moved, phase.Implementing)
			root := record.Issue{Key: "LEGION-208"}
			var generation, treeGeneration int64
			if err := rig.pool.QueryRow(ctx, `select tree, generation, tree_generation from issues where key = 'LEGION-208'`).Scan(
				&root.Tree, &generation, &treeGeneration); err != nil {
				t.Fatalf("read the root: %v", err)
			}
			root.Generation, root.TreeGeneration = uint64(generation), uint64(treeGeneration)
			if root.Tree != "LEGION-208" || root.Generation != wakeIssueGeneration+1 || root.TreeGeneration != wakeIssueGeneration {
				t.Fatalf("the root after its next change = %+v, want its own generation %d and its tree's run %d: the case's premise",
					root, wakeIssueGeneration+1, wakeIssueGeneration)
			}
			resume, err := record.NewOutboxRow("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208",
				Role: role, Generation: root.GenerationOf("start", role)}, wakeAt)
			if err != nil {
				t.Fatalf("encode the cancel's resume: %v", err)
			}
			if _, err := rig.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
				values ($1, 'LEGION-208', $2, 0, now(), '', '')`, string(resume.Kind), string(resume.Payload)); err != nil {
				t.Fatalf("queue the cancel's resume: %v", err)
			}

			token := wakeToken(t, role)
			rig.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "report-1"})

			if starts := wakeStarts(t, rig.pool); len(starts) != 1 || starts[0] != (wakeStart{Role: role}) {
				t.Errorf("supervise start rows = %+v, want the cancel's one start of the %s: the wake queues no second one", starts, role)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
				t.Errorf("pod resumes = %v, want none: the pod never went away", resumes)
			}
		})
	}
}
