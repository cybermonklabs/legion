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

// wakeAt is when every fact of these tests reaches the daemon, and wakeIssueGeneration the run the
// rig's claims serve.
var wakeAt = time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

const wakeIssueGeneration = 7

// wakeRig is a root implementing at generation 7 on today's default plan (seedAt), its pull
// request sjawhar/legion#42 open at head1, and its implementer and architect claims both queued
// with their sessions kept.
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

// newWakeRigOn is the rig with the plan ownPlan seeds in place of today's default plan, where
// ownPlan is not nil: the issue is then seeded with no plan of its own (seedIssue) before ownPlan
// runs.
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

// wakePods is the project's pod records as the daemon hands them to the engine
// (store.Store.PodRecordsOf, over the project key alone): the engine carries no spelling of the
// project of its own, and the store derives the one its claim-keyed tables hold.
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

// seedWakeClaimOf records the claim of issue's role, queued with its session kept and serving
// the run of generation serving (0 for none). It records the session's owner in claim_sessions
// so the wake takes the tree that holds it.
func seedWakeClaimOf(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, session string, serving int64) {
	t.Helper()
	token := wakeTokenOf(t, issue, role)
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $5, 'LEGION-208', $6, $2, 1, $3, '', 'queued', $4, 0, 0, 0, 0)`,
		string(token), string(role), session, serving, wakeProjectToken(t), issue); err != nil {
		t.Fatalf("seed the queued %s claim of %s: %v", role, issue, err)
	}
	if session == "" {
		return
	}
	if _, err := pool.Exec(context.Background(), `insert into claim_sessions (project, kind, name, claim) values ($1, 'session', $2, $3)`,
		wakeProjectToken(t), session, string(token)); err != nil {
		t.Fatalf("hold the session of the queued %s claim of %s: %v", role, issue, err)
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

// listedCheck is one check run a CI list names (ciListed): its name, the word it is named by,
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

// A report naming a session no claim of this daemon's project kept marks no claim and starts
// nothing. Every daemon consumes the subject, and only the one that owns the session acts.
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

// sessionWakeStartOf is the one start row a wake of LEGION-208's architect whose session ended
// queued, failing the test unless the outbox holds exactly that start: of the architect, of kind,
// naming detail and no phase, no retro's wake, its task the one that says the session ended and
// names what the message was sent to (SessionWakeTask), and no word of a release.
func sessionWakeStartOf(t *testing.T, pool *pgxpool.Pool, kind, detail string) record.SuperviseRequest {
	t.Helper()
	starts := superviseRowsOf(t, pool, "LEGION-208", "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleArchitect || starts[0].WakeKind != kind || starts[0].WakeDetail != detail ||
		starts[0].Phase != "" || starts[0].RetroWake || starts[0].Task != SessionWakeTask(kind, detail) || strings.Contains(starts[0].Task, "released") {
		t.Fatalf("start rows = %+v, want the one %s wake of the architect naming %s, its task SessionWakeTask's", starts, kind, detail)
	}
	return starts[0]
}

// openWakePause opens a pause of the project a minute before at, as the operator's pause writes
// its row, and answers its id.
func openWakePause(t *testing.T, pool *pgxpool.Pool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'test pause') returning id`, at.Add(-time.Minute)).Scan(&id); err != nil {
		t.Fatalf("pause the project: %v", err)
	}
	return id
}

// requirePauseHolds fails t unless the open pause of the project holds the outbox row id
// (record.Store.PauseHeldRows).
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

// Each listener report kind that marks a claim for a message starts again a tree root's architect
// whose own exit ended its session, which leaves its claim queued with its session kept (supervise's
// exit): a role message, a message to its session and a message on a topic it follows each queue
// one start of the architect, of the report's kind, whose task says its session ended and names
// what the message was sent to (SessionWakeTask). Over every claim state supervise has
// (supervise.States), a role message starts the architect only where its claim is queued with its
// session kept: a live claim hears the message itself, a failed one comes back only through a new
// start, and a state with no row fails the test. A root whose issue left the workflow, or whose
// tree lingers, starts nothing; a start already queued for the architect takes the wake; and a wake
// while a pause holds the project queues its start, which the pause holds in the outbox
// (record.Store.PauseHeldRows).
//
// A role message to the root architect of a closed tree, while a retro after that close is open,
// is the wake of a retro's finding (retroWake), over every claim state too: one start of a retro's
// wake, with the retro's task, where the claim is queued, and none in any other state. While a
// pause holds the project, that start is queued and the pause holds it in the outbox.
//
// The control: with sessionWake taken away from listenerWake, the message marks the queued claim
// and queues no start, and every row that wants the architect's start fails.
func TestARoleMessageWakesARootArchitectWhoseOwnExitEndedItsSession(t *testing.T) {
	t.Parallel()
	architect := func(t *testing.T) string { return string(wakeToken(t, claim.RoleArchitect)) }
	roleMessage := func(t *testing.T) intake.ListenerWake {
		return intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: architect(t), At: wakeAt, Report: "report-exit"}
	}
	// setArchitectState moves the rig's architect claim, which its exit left queued with its
	// session kept, to state.
	setArchitectState := func(t *testing.T, pool *pgxpool.Pool, state supervise.ClaimState) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), `update claims set state = $1 where token = $2`, string(state), architect(t)); err != nil {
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

	t.Run("a start already queued for the tree run takes the wake", func(t *testing.T) {
		rig := newWakeRig(t)
		root := issueRecord(t, rig.pool, "LEGION-208")
		root.Generation++
		seedAt(t, rig.pool, *root, phase.Implementing)
		stored := issueRecord(t, rig.pool, root.Key)
		generation := stored.GenerationOf("start", claim.RoleArchitect)
		if generation != wakeIssueGeneration || generation == stored.Generation {
			t.Fatalf("the root's architect starts at generation %d, issue generation is %d; want the older tree run %d", generation, stored.Generation, wakeIssueGeneration)
		}
		queued, err := record.NewOutboxRow(root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree,
			Role: claim.RoleArchitect, Generation: generation, Task: "Your admission start."}, wakeAt)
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
	// closedTree is the root LEGION-208 closed with its tree lingering and its own retro after the
	// close open, its architect's claim in state with its session kept.
	closedTree := func(t *testing.T, state supervise.ClaimState) *retroRig {
		t.Helper()
		r := newRetroRig(t)
		r.engine.cfg.Pods = wakePods(t, r.pool)
		r.root(t, phase.Admitted)
		r.runTo(t, "LEGION-208", phase.Implementing)
		r.person(t, "LEGION-208", "done")
		lingering(t, r.pool, "LEGION-208")
		seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, string(state), "session-architect")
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
	// oneRetroWake fails unless starts is one start of a retro's wake of the architect, with the
	// retro's task.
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

	t.Run("a retro after the tree's close while a pause holds the project", func(t *testing.T) {
		t.Parallel()
		r := closedTree(t, supervise.StateQueued)
		openWakePause(t, r.pool, r.clock.now)
		starts := architectStarts(t, r)
		oneRetroWake(t, starts, supervise.StateQueued)
		requirePauseHolds(t, r.pool, starts[0].id)
	})
}

// The task of a root architect a message starts again, whose session ended, says its session ended
// and names what the message was sent to, for each message kind, and says nothing of a pod a
// release took.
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
