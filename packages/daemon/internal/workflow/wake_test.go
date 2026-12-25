package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

var wakeAt = time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

const wakeIssueGeneration = 7

type wakeRig struct {
	pool   *pgxpool.Pool
	engine *Engine
	logged *bytes.Buffer
	apply  func(id string, fact intake.Fact) intake.Result
	clock  *checkClock
}

func newWakeRig(t *testing.T) wakeRig {
	t.Helper()
	return newWakeRigOn(t, nil)
}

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

func wakePods(t *testing.T, pool *pgxpool.Pool) Pods {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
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

func wakeProjectToken(t *testing.T) string {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	return project
}

func wakeToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	return wakeTokenOf(t, "LEGION-208", role)
}

func wakeTokenOf(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(wakeProjectToken(t), issue, role)
	if err != nil {
		t.Fatalf("derive the %s token of %s: %v", role, issue, err)
	}
	return token
}

func seedReleasedClaim(t *testing.T, pool *pgxpool.Pool, role claim.Role, session string) {
	t.Helper()
	seedReleasedClaimOf(t, pool, "LEGION-208", role, session, wakeIssueGeneration)
}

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

func claimSuspendedBy(t *testing.T, pool *pgxpool.Pool, role claim.Role, source string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set suspended_by = $2 where token = $1`,
		string(wakeToken(t, role)), source); err != nil {
		t.Fatalf("take the %s claim over: %v", role, err)
	}
}

type wakeStart struct {
	Role       claim.Role
	Task       string
	RoundNamed bool
}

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

func wakeResumes(t *testing.T, pool *pgxpool.Pool) [][2]string {
	t.Helper()
	return podResumesOf(t, pool, "LEGION-208")
}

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

func oneWake(t *testing.T, pool *pgxpool.Pool, role claim.Role, kind string, names ...string) {
	t.Helper()
	oneWakeOf(t, pool, "LEGION-208", role, kind, names...)
}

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

type listedCheck struct {
	name, word string
	run, app   int64
}

type listedStatus struct{ context, state string }

func readListed(t *testing.T, text string) (checks []listedCheck, checksLeft int, statuses []listedStatus, statusesLeft int) {
	t.Helper()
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

func seedOpenResume(t *testing.T, pool *pgxpool.Pool, release int64, role claim.Role, kind string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, seen_release)
		values ($1, $2, 'LEGION-208', $3, $6, $4, $5,
			coalesce((select max(id) from pod_releases where project = $2 and issue = 'LEGION-208'), 0))`,
		release, wakeProjectToken(t), string(role), kind, at, string(wakeToken(t, role))); err != nil {
		t.Fatalf("seed the open resume of the %s: %v", role, err)
	}
}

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

func TestARoleMessageReportedTwiceWakesThePodOnce(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	token := wakeToken(t, claim.RoleImplementer)
	fact := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "report-1"}
	rig.apply("role-message", fact)
	rig.apply("role-message-redelivered", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeRoleMessage, string(token))
}

func TestAnAgentMessageWakesTheReleasedSession(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("agent-message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "report-2"})
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeAgentMessage, "session-implementer", "sent to your session")
}

func TestAnAgentMessageForAnotherDaemonsSessionWakesNothing(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("agent-message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "somebody-elses-session", At: wakeAt, Report: "report-2"})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for another daemon's session", starts)
	}
}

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

func armBackstop(t *testing.T, pool *pgxpool.Pool, role claim.Role, due time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into pod_wake_backstops (project, issue, role, release_id, due_at)
		values ($3, 'LEGION-208', $1, 0, $2) returning id`, string(role), due, wakeProjectToken(t)).Scan(&id); err != nil {
		t.Fatalf("arm the %s backstop: %v", role, err)
	}
	return id
}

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

func armBackstopArmedAt(t *testing.T, pool *pgxpool.Pool, role claim.Role, armed, due time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into pod_wake_backstops (project, issue, role, release_id, armed_at, due_at)
		values ($4, 'LEGION-208', $1, 0, $2, $3) returning id`, string(role), armed, due, wakeProjectToken(t)).Scan(&id); err != nil {
		t.Fatalf("arm the %s backstop: %v", role, err)
	}
	return id
}

func rearmBackstopAt(t *testing.T, pool *pgxpool.Pool, id int64, armed time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update pod_wake_backstops set armed_at = $2 where id = $1`, id, armed); err != nil {
		t.Fatalf("move the arm time of backstop %d: %v", id, err)
	}
}

func backstopFired(t *testing.T, pool *pgxpool.Pool, id int64) bool {
	t.Helper()
	var fired bool
	if err := pool.QueryRow(context.Background(), `select fired from pod_wake_backstops where id = $1`, id).Scan(&fired); err != nil {
		t.Fatalf("read backstop %d: %v", id, err)
	}
	return fired
}

func releaseSlotForAWait(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutSlot(t.Context(), tx, record.Slot{Issue: key, Index: 0, AdmittedAt: at}); err != nil {
			return err
		}
		return records.ReleaseSlotForWait(t.Context(), tx, key, at)
	})
}

func giveTheSlotBack(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutSlot(t.Context(), tx, record.Slot{Issue: key, Index: 0, AdmittedAt: at}); err != nil {
			return err
		}
		return records.ClearReleasedForWait(t.Context(), tx, key)
	})
}

func TestSilentPhaseWorkerOfAnIssueWaitingOnAnotherGetsNoBackstopWakeUnderADay(t *testing.T) {
	t.Parallel()
	fact := func(id int64) intake.PodBackstopDue {
		return intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: wakeToken(t, claim.RoleImplementer), Role: claim.RoleImplementer}
	}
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

func TestAnArchitectGetsNoBackstop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		p    phase.Phase
		want claim.Role
	}{
		{name: "implementing", p: phase.Implementing, want: claim.RoleImplementer},
		{name: "testing", p: phase.Testing, want: claim.RoleTester},
		{name: "admitted is the architect's", p: phase.Admitted},
		{name: "accepting is the architect's", p: phase.Accepting},
		{name: "awaiting a person", p: phase.AwaitingPerson},
		{name: "awaiting its children, which no role works", p: phase.AwaitingChildren},
		{name: "done", p: phase.Done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standing := pods.StepStanding{Phase: tc.p}
			var got claim.Role
			if open := OpenStepsOf(record.IssueStanding("LEGION-208", standing)); len(open) > 0 {
				got = open[0].Role
			}
			if got != tc.want {
				t.Fatalf("the worker of the open step of an issue at %s = %q, want %q", tc.p, got, tc.want)
			}
		})
	}
}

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

func seedWakePause(t *testing.T, pool *pgxpool.Pool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'the model provider is down') returning id`, at).Scan(&id); err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	return id
}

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

func TestAWakeOfARoleThePauseStoppedLastIsToldThePauseStoppedIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		releaseAt time.Duration
		readyAt   time.Duration
		paused    bool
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

func setWakeIssuePhase(t *testing.T, pool *pgxpool.Pool, p phase.Phase) {
	t.Helper()
	seedAt(t, pool, *issueRecord(t, pool, "LEGION-208"), p)
}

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
