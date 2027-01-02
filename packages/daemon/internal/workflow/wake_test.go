package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	seedWakeClaimOf(t, pool, "LEGION-208", claim.RoleImplementer, "session-implementer", wakeIssueGeneration)
	seedWakeClaimOf(t, pool, "LEGION-208", claim.RoleArchitect, "session-architect", wakeIssueGeneration)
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

func seedWakeClaimOf(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, session string, serving int64) {
	t.Helper()
	token := wakeTokenOf(t, issue, role)
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $5, 'LEGION-208', $6, $2, 1, $3, '', 'queued', $4, 0, 0, 0, 0)`,
		string(token), string(role), session, serving, wakeProjectToken(t), issue); err != nil {
		t.Fatalf("seed the queued %s claim of %s: %v", role, issue, err)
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

func TestAnAgentMessageForAnotherDaemonsSessionMarksNothing(t *testing.T) {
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

func TestAMessageToASessionTheDaemonDoesNotKnowLeavesNoProcessedEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		wake      intake.ListenerWake
		noPods    bool
		processed bool
	}{
		{"a message to an unclaimed session", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "unclaimed-session"}, false, false},
		{"control: a message to a claimed session", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer"}, false, true},
		{"a message to an unclaimed role, which no other project's daemon takes", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(wakeToken(t, claim.RoleTester))}, false, true},
		{"a message to a session, with no pod records", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer"}, true, false},
		{"a message on a followed topic, with no pod records", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: "session-implementer"}, true, false},
		{"a message to a role, with no pod records", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(wakeToken(t, claim.RoleImplementer))}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			if tc.noPods {
				rig.engine.cfg.Pods = nil
			}
			tc.wake.At, tc.wake.Report = wakeAt, "report-unclaimed"
			rig.apply("the-wake", tc.wake)
			if processed := processedEvent(t, rig.pool, "the-wake"); processed != tc.processed {
				t.Errorf("processed_events holds the wake: %t, want %t", processed, tc.processed)
			}
		})
	}
}

func sessionWakeStartOf(t *testing.T, pool *pgxpool.Pool, kind, detail string) record.SuperviseRequest {
	t.Helper()
	starts := superviseRowsOf(t, pool, "LEGION-208", "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleArchitect || starts[0].WakeKind != kind || starts[0].WakeDetail != detail ||
		starts[0].Phase != "" || starts[0].RetroWake || starts[0].Task != SessionWakeTask(kind, detail) || strings.Contains(starts[0].Task, "released") {
		t.Fatalf("start rows = %+v, want the one %s wake of the architect naming %s, its task SessionWakeTask's", starts, kind, detail)
	}
	return starts[0]
}

func openWakePause(t *testing.T, pool *pgxpool.Pool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'test pause') returning id`, at.Add(-time.Minute)).Scan(&id); err != nil {
		t.Fatalf("pause the project: %v", err)
	}
	return id
}

func requirePauseHolds(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the rows the pause holds: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	held, err := record.NewStore().PauseHeldRows(ctx, tx, "LEGION", time.Now())
	if err != nil {
		t.Fatalf("read the rows the pause holds: %v", err)
	}
	if !slices.ContainsFunc(held, func(row record.PauseHeldRow) bool { return row.ID == id }) {
		t.Fatalf("the rows the pause holds = %+v, want row %d among them", held, id)
	}
}

func TestARoleMessageWakesARootArchitectWhoseOwnExitEndedItsSession(t *testing.T) {
	t.Parallel()
	architect := func(t *testing.T) string { return string(wakeToken(t, claim.RoleArchitect)) }
	roleMessage := func(t *testing.T) intake.ListenerWake {
		return intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: architect(t), At: wakeAt, Report: "report-exit"}
	}
	setArchitectState := func(t *testing.T, pool *pgxpool.Pool, state supervise.ClaimState) {
		t.Helper()
		stored, exhausted := storedClaimState(state)
		if _, err := pool.Exec(context.Background(), `update claims set state = $1, exhausted_at = case when $3 then now() end where token = $2`,
			stored, architect(t), exhausted); err != nil {
			t.Fatalf("move the architect's claim to %s: %v", state, err)
		}
	}

	t.Run("every claim state", func(t *testing.T) {
		wakes := map[supervise.ClaimState]bool{
			supervise.StateQueued:        true,
			supervise.StateLaunching:     false,
			supervise.StateShimConnected: false,
			supervise.StateRegistered:    false,
			supervise.StateReady:         false,
			supervise.StateWorking:       false,
			supervise.StateIdle:          false,
			supervise.StateFailed:        false,
			supervise.StateExhausted:     false,
		}
		for _, state := range supervise.States() {
			want, ok := wakes[state]
			if !ok {
				t.Fatalf("claim state %q has no row: say whether a role message starts a root architect in it", state)
			}
			t.Run(string(state), func(t *testing.T) {
				rig := newWakeRig(t)
				setArchitectState(t, rig.pool, state)
				rig.apply("role-message", roleMessage(t))
				if want {
					sessionWakeStartOf(t, rig.pool, pods.WakeRoleMessage, architect(t))
					return
				}
				if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
					t.Fatalf("supervise start rows after a role message to an architect %s = %+v, want none", state, starts)
				}
			})
		}
	})

	for _, tc := range []struct {
		name         string
		report       intake.ListenerWake
		kind, detail string
	}{
		{"a message to its session", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-architect", At: wakeAt, Report: "report-agent"},
			pods.WakeAgentMessage, "session-architect"},
		{"a message on a topic it follows", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: "session-architect", Topic: "notifications.team.review", At: wakeAt, Report: "report-followed"},
			pods.WakeFollowedTopic, "notifications.team.review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			rig.apply("report", tc.report)
			sessionWakeStartOf(t, rig.pool, tc.kind, tc.detail)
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
			rig.apply("role-message", roleMessage(t))
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("supervise start rows when %s = %+v, want none", tc.name, starts)
			}
		})
	}

	t.Run("a start already queued takes the wake", func(t *testing.T) {
		rig := newWakeRig(t)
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
		openWakePause(t, rig.pool, wakeAt)
		rig.apply("role-message", roleMessage(t))
		sessionWakeStartOf(t, rig.pool, pods.WakeRoleMessage, architect(t))
		rows := rowsSince(t, rig.pool, "LEGION-208", string(record.OutboxKindSupervise), 0)
		if len(rows) != 1 {
			t.Fatalf("supervise rows = %d, want the one start of the wake", len(rows))
		}
		requirePauseHolds(t, rig.pool, rows[0].id)
	})

	architectToken := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	closedTree := func(t *testing.T, state supervise.ClaimState) *retroRig {
		t.Helper()
		r := newRetroRig(t)
		r.engine.cfg.Pods = wakePods(t, r.pool)
		r.root(t, phase.Admitted)
		startRetroFixtureRun(t, r, "LEGION-208")
		r.person(t, "LEGION-208", "done")
		lingering(t, r.pool, "LEGION-208")
		stored, exhausted := storedClaimState(state)
		seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, stored, "session-architect")
		if exhausted {
			execSQL(t, r.pool, `update claims set exhausted_at = now() where issue = 'LEGION-208' and role = 'architect'`)
		}
		return r
	}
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
	oneRetroWake := func(t *testing.T, starts []outboxRow, state supervise.ClaimState) {
		t.Helper()
		if len(starts) != 1 {
			t.Fatalf("starts of the root architect %s after a role message = %d, want one retro's wake", state, len(starts))
		}
		if request := decodeSupervise(t, starts[0]); !request.RetroWake || request.Task != retroArchitectWakeTask(architectToken) {
			t.Fatalf("the start of the root architect %s = %+v, want a retro's wake with the retro's task", state, request)
		}
	}

	t.Run("a retro after the tree's close, every claim state", func(t *testing.T) {
		for _, state := range supervise.States() {
			t.Run(string(state), func(t *testing.T) {
				t.Parallel()
				starts := architectStarts(t, closedTree(t, state))
				if state != supervise.StateQueued {
					if len(starts) != 0 {
						t.Fatalf("starts of the root architect %s after a role message = %d, want none", state, len(starts))
					}
					return
				}
				oneRetroWake(t, starts, state)
			})
		}
	})

	t.Run("a full retro start leaves the next kept delivery for a second start", func(t *testing.T) {
		t.Parallel()
		r := closedTree(t, supervise.StateQueued)
		mark := lastOutboxID(t, r.pool)
		full := make([]string, record.MaxStartDeliveries)
		for i := range full {
			full[i] = "kept-retro-" + strconv.Itoa(i)
		}
		r.apply("registered-retro-wake", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: architectToken,
			At: r.clock.now, Kept: true, Report: "retro-report-first", Messages: full})
		if got := startDeliveriesOf(t, r.pool, mark); len(got) != 1 || !slices.Equal(got[0], full) {
			t.Fatalf("premise: start deliveries %q, want one full retro start", got)
		}
		const next = "kept-retro-after-full"
		r.apply("next-retro-wake", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: architectToken,
			At: r.clock.now, Kept: true, Report: "retro-report-next", Messages: []string{next}})
		if got := startDeliveriesOf(t, r.pool, mark); len(got) != 2 || !slices.Equal(got[0], full) || !slices.Equal(got[1], []string{next}) {
			t.Fatalf("starts after the next retro delivery: %d, want the full start and a second start carrying %s", len(got), next)
		}
	})

	t.Run("a retro after the tree's close while a pause holds the project", func(t *testing.T) {
		t.Parallel()
		r := closedTree(t, supervise.StateQueued)
		openWakePause(t, r.pool, r.clock.now)
		starts := architectStarts(t, r)
		oneRetroWake(t, starts, supervise.StateQueued)
		requirePauseHolds(t, r.pool, starts[0].id)
	})
}

func startDeliveriesOf(t *testing.T, pool *pgxpool.Pool, after int64) [][]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select deliveries, payload ? 'deliveries' from outbox
		where issue = 'LEGION-208' and kind = 'supervise' and payload->>'op' = 'start' and id > $1 order by id`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var carried [][]string
	for rows.Next() {
		var ids []string
		var inPayload bool
		if err := rows.Scan(&ids, &inPayload); err != nil {
			t.Fatal(err)
		}
		if inPayload {
			t.Fatal("an architect start puts delivery IDs in the strict payload")
		}
		carried = append(carried, ids)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return carried
}

func startsCarrying(carried [][]string, delivery string) int {
	starts := 0
	for _, start := range carried {
		if slices.Contains(start, delivery) {
			starts++
		}
	}
	return starts
}

func queueArchitectStart(t *testing.T, pool *pgxpool.Pool, running bool) {
	t.Helper()
	queued, err := record.NewOutboxRow("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208",
		Role: claim.RoleArchitect, Generation: wakeIssueGeneration, Task: "Your admission start."}, wakeAt)
	if err != nil {
		t.Fatalf("encode the queued start: %v", err)
	}
	lease := ""
	if running {
		lease = "the-outbox-runs-it"
	}
	if _, err := pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values ($1, 'LEGION-208', $2, 0, now(), '', $3, case when $3 <> '' then now() + interval '1 hour' end)`,
		string(queued.Kind), string(queued.Payload), lease); err != nil {
		t.Fatalf("queue the start: %v", err)
	}
}

func TestEachStartOfARootArchitectWhoseSessionEndedCarriesEachKeptMessageOnce(t *testing.T) {
	t.Parallel()
	architect := func(t *testing.T) string { return string(wakeToken(t, claim.RoleArchitect)) }
	kept := func(t *testing.T, report string, messages ...string) intake.ListenerWake {
		return intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: architect(t), At: wakeAt, Kept: true, Messages: messages, Report: report}
	}
	var ids []string
	for i := range 33 {
		ids = append(ids, "event-"+strconv.Itoa(i))
	}
	oneStartCarriesEach := func(t *testing.T, pool *pgxpool.Pool, want []string) {
		t.Helper()
		carried := startDeliveriesOf(t, pool, 0)
		if len(carried) != 1 || !slices.Equal(carried[0], want) {
			t.Fatalf("the starts of the architect carry %q, want one start that carries %q", carried, want)
		}
		for _, delivery := range want {
			if starts := startsCarrying(carried, delivery); starts != 1 {
				t.Errorf("%d starts carry %s, want exactly one", starts, delivery)
			}
		}
	}

	t.Run("distinct messages join the one start, a repeated one changes nothing, and after a restart the 33rd joins it", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		rig.apply("wake-1", kept(t, "report-1", ids[0]))
		oneStartCarriesEach(t, rig.pool, ids[:1])
		rig.apply("wake-2", kept(t, "report-2", ids[1]))
		rig.apply("wake-3", kept(t, "report-3", ids[1], ids[0], "", ids[1]))
		oneStartCarriesEach(t, rig.pool, ids[:2])
		if !strings.Contains(rig.logged.String(), "this wake joins its deliveries to that start") {
			t.Errorf("the log says no wake joined its deliveries to the queued start:\n%s", rig.logged)
		}

		restarted := New(record.NewStore(), rig.engine.cfg, slog.New(slog.NewTextHandler(rig.logged, nil)), testCore)
		again := applyFacts(t, rig.pool, restarted)
		again("wake-1", kept(t, "report-1", ids[0]))
		again("wake-4", kept(t, "report-4", ids[:32]...))
		again("wake-5", kept(t, "report-5", ids[:32]...))
		oneStartCarriesEach(t, rig.pool, ids[:32])
		again("wake-6", kept(t, "report-6", ids[32:]...))
		again("wake-7", kept(t, "report-7", ids[:32]...))
		oneStartCarriesEach(t, rig.pool, ids)
	})

	t.Run("a new report after settlement and a daemon restart does not start the architect again", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		first := ids[0]
		rig.apply("first-wake", kept(t, "first-report", first))
		oneStartCarriesEach(t, rig.pool, []string{first})
		var settled int64
		if err := rig.pool.QueryRow(t.Context(), `delete from outbox where issue = 'LEGION-208' and kind = 'supervise'
			and payload->>'op' = 'start' returning id`).Scan(&settled); err != nil {
			t.Fatalf("settle the first start: %v", err)
		}
		restarted := New(record.NewStore(), rig.engine.cfg, slog.New(slog.NewTextHandler(rig.logged, nil)), testCore)
		again := applyFacts(t, rig.pool, restarted)
		again("new-wake", kept(t, "new-report", first))
		if starts := startDeliveriesOf(t, rig.pool, 0); len(starts) != 0 {
			t.Fatalf("the fresh report of the settled delivery queued starts carrying %q, want none", starts)
		}
		var linked int64
		if err := rig.pool.QueryRow(t.Context(), `select start_row from architect_start_causes
			where architect = $1 and kind = 'delivery' and cause = $2`, architect(t), first).Scan(&linked); err != nil || linked != settled {
			t.Fatalf("the delivery links to start %d (%v), want the settled start %d", linked, err, settled)
		}
		again("another-wake", kept(t, "another-report", first, ids[1]))
		oneStartCarriesEach(t, rig.pool, ids[1:2])
	})

	t.Run("a start queued before the wake carries the wake's message", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		queueArchitectStart(t, rig.pool, false)
		rig.apply("wake-1", kept(t, "report-1", ids[0]))
		oneStartCarriesEach(t, rig.pool, ids[:1])
		if starts := wakeStarts(t, rig.pool); len(starts) != 1 || starts[0].Task != "Your admission start." {
			t.Fatalf("supervise start rows = %+v, want the one start already queued", starts)
		}
	})

	t.Run("a wake joins a running start without queuing another", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		queueArchitectStart(t, rig.pool, true)
		rig.apply("wake-1", kept(t, "report-1", ids[0]))
		oneStartCarriesEach(t, rig.pool, ids[:1])
		if _, err := rig.pool.Exec(t.Context(), `update claims set state = 'launching',
			last_start_row = (select id from outbox where issue = 'LEGION-208' and kind = 'supervise' and lease_token = 'the-outbox-runs-it')
			where token = $1`, architect(t)); err != nil {
			t.Fatal(err)
		}
		rig.apply("wake-2", kept(t, "report-2", ids[1]))
		oneStartCarriesEach(t, rig.pool, ids[:2])
		if _, err := rig.pool.Exec(t.Context(), `update outbox set lease_token = '', lease_until = null
			where issue = 'LEGION-208' and lease_token = 'the-outbox-runs-it'`); err != nil {
			t.Fatal(err)
		}
		rig.apply("wake-3", kept(t, "report-3", ids[2]))
		oneStartCarriesEach(t, rig.pool, ids[:3])
		if !strings.Contains(rig.logged.String(), "this wake joins its deliveries to that start") {
			t.Errorf("the log says no wake joined the running start:\n%s", rig.logged)
		}
	})

	t.Run("control: a wake that names no kept message queues a start that carries no id", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		rig.apply("wake-1", kept(t, "report-1"))
		carried := startDeliveriesOf(t, rig.pool, 0)
		if len(carried) != 1 || startsCarrying(carried, ids[0]) != 0 || len(carried[0]) != 0 {
			t.Fatalf("the starts of the architect carry %q, want one start that carries no delivery", carried)
		}
	})

	t.Run("an unkept wake carries no unverified delivery", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		report := kept(t, "report-unkept", ids[0])
		report.Kept = false
		rig.apply("unkept-wake", report)
		if got := startDeliveriesOf(t, rig.pool, 0); len(got) != 1 || len(got[0]) != 0 {
			t.Fatalf("the unkept wake queued starts carrying %q, want one start without the unverified ID", got)
		}
	})
}

func TestTheWakeTaskOfARootArchitectWhoseSessionEndedSaysItEnded(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic} {
		task := SessionWakeTask(kind, "detail-"+strconv.Quote(kind))
		if !strings.HasPrefix(task, "Your session ended") || !strings.Contains(task, "detail-"+strconv.Quote(kind)) {
			t.Errorf("the %s wake task of a root architect whose session ended = %q, want it to say the session ended and name what the message was sent to", kind, task)
		}
		if strings.Contains(task, "released") || strings.Contains(task, "pod") {
			t.Errorf("the %s wake task of a root architect whose session ended = %q, want no word of a release or a pod", kind, task)
		}
	}
}

func TestTheOpenStepOfAPhaseIsItsWorkersAndNoneIsTheArchitects(t *testing.T) {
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

func storedClaimState(state supervise.ClaimState) (string, bool) {
	if state == supervise.StateExhausted {
		return string(supervise.StateFailed), true
	}
	return string(state), false
}
