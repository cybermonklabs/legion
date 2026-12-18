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
		slog.New(slog.NewTextHandler(logged, nil)))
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
