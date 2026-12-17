package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// wakeAt is when every fact of these tests reaches the daemon, and wakeIssueGeneration the run the
// rig's claims serve.
var wakeAt = time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

const wakeIssueGeneration = 7

// wakeRig is a root implementing at generation 7 on today's default plan (seedAt), its pull
// request sjawhar/legion#42 open at head1, and its implementer and architect claims both suspended
// by the daemon with their sessions kept, as a pause's stop leaves them.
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
	pool := migratedPool(t)
	logged := &bytes.Buffer{}
	clock := &checkClock{now: wakeAt}
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Pods: wakePods(t, pool), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, Clock: clock.Now},
		slog.New(slog.NewTextHandler(logged, nil)))
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: wakeIssueGeneration,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head1", Failing: []string{}})
	seedWakeClaimOf(t, pool, "LEGION-208", claim.RoleImplementer, "session-implementer", wakeIssueGeneration)
	seedWakeClaimOf(t, pool, "LEGION-208", claim.RoleArchitect, "session-architect", wakeIssueGeneration)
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
// the pod tables hold — never the key "LEGION", which only the record's own tables hold. The two
// differ (claim.ProjectToken lower-cases), and a fixture that seeded the key on both sides is what
// hid the engine reading those tables under the key.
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

// seedWakeClaimOf records the claim of issue's role, an issue of the rig's tree, suspended by the
// daemon with its session kept, serving the run of generation serving (0 for none).
func seedWakeClaimOf(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, session string, serving int64) {
	t.Helper()
	token := wakeTokenOf(t, issue, role)
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $5, 'LEGION-208', $6, $2, 1, $3, '', 'suspended', 'daemon', $4, 0, 0, 0, 0)`,
		string(token), string(role), session, serving, wakeProjectToken(t), issue); err != nil {
		t.Fatalf("seed the suspended %s claim of %s: %v", role, issue, err)
	}
}

// wakeStart is one supervise start row: the role it starts, the task it carries, and whether the
// row says its task holds the daemon's two sentences of the review round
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

// messageMarked is the token of every claim the store holds marked for a waiting Envoy message
// (claims.message_mark_at), in token order.
func messageMarked(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select token from claims where message_mark_at is not null order by token`)
	if err != nil {
		t.Fatalf("read the marked claims: %v", err)
	}
	defer rows.Close()
	var tokens []string
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			t.Fatalf("read a marked claim: %v", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the marked claims: %v", err)
	}
	return tokens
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
// (classify.ClassifySettlement), so it applies rather than being read as a redelivery.
func laterSettlement(head string, generation int64, failing ...string) intake.PullRequestChecks {
	fact := settlement(head, failing...)
	fact.Generation, fact.Snapshot = generation, fmt.Sprintf("%s-snapshot-%d", head, generation)
	return fact
}

<<<<<<< ours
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
||||||| base
// R2: a settlement on the head of the issue's pull request wakes the released phase worker whose
// phase is open, and the woken role's task names the head and what the settlement came to.
func TestACISettlementWakesTheReleasedPhaseWorker(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("settled", settlement("head1", "build"))
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1", "build")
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
=======
// A report naming a session no claim of this daemon's project kept marks no claim and starts
// nothing. Every daemon consumes the subject, and only the one that owns the session acts.
func TestAnAgentMessageForAnotherDaemonsSessionMarksNothing(t *testing.T) {
>>>>>>> theirs
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("agent-message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "somebody-elses-session", At: wakeAt, Report: "report-2"})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for another daemon's session", starts)
	}
	if marked := messageMarked(t, rig.pool); len(marked) != 0 {
		t.Fatalf("claims marked for a message = %v, want none for another daemon's session", marked)
	}
}

// OpenStepsOf is each running step of an issue that takes work, read here of an issue at a phase
// with no plan rows, as the daemon's pod keep reads it (record.IssueStanding), and at step with the
// one plan row of its running step. Each open step's role (record.RunningStep.Role) identifies the
// role whose worker can take its work. OpenStepsOf answers none for a phase the architect works,
// none for a phase no role works, and at step the role the plan names for the running step.
// Admitted and accepting are the two the architect works (its own at admitted, and the owner's
// acceptance, record.PlaceRole).
func TestTheOpenStepOfAPhaseIsItsWorkersAndNoneIsTheArchitects(t *testing.T) {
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

// setWakeIssuePhase moves the rig's issue to p, the phase whose roles a settlement tells. Its task
// moves to p's place on today's default plan, as the work coming round to it would (seedAt).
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
