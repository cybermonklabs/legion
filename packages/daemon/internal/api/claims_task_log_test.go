package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The tests of the log entry claims/task writes for each request it answers (claimTask), the
// receipt a staging check of the plugin's asks reads (v-silence-sweep).

// claimTaskLogMessage is the message of that entry.
const claimTaskLogMessage = "api: answered a claim's ask for its task"

// claimTaskEntryFields is every field the entry carries, each of which every entry names, empty or
// not.
var claimTaskEntryFields = []string{"claim", "session", "task_attempt", "head", "delivery", "rule", "at"}

// answeredOnce posts c's ask and answers the one entry that ask wrote, each field by its key
// (statusLines), failing the test where the ask wrote none or more than one.
func answeredOnce(t *testing.T, c liveClaim) map[string]string {
	t.Helper()
	before := len(statusLines(t, c.h, claimTaskLogMessage))
	c.task(t)
	entries := statusLines(t, c.h, claimTaskLogMessage)
	if len(entries) != before+1 {
		t.Fatalf("the ask of %s wrote %d entries %q, want one", c.token, len(entries)-before, c.h.serverLog.lines(claimTaskLogMessage))
	}
	return entries[before]
}

// attemptPrefix is how the task attempt of c's entry starts, its issue and that issue's
// generation, where c runs a run there as the store holds it (record.Store.RunOfClaim), and ""
// where it runs none, whose entry names no attempt.
func attemptPrefix(t *testing.T, c liveClaim) string {
	t.Helper()
	generation := issueGeneration(t, c.h, c.issue)
	var runs bool
	if err := store.Transact(context.Background(), c.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		_, runs, err = record.NewStore().RunOfClaim(ctx, tx, c.issue, generation, c.token)
		return err
	}); err != nil {
		t.Fatalf("read the run of %s: %v", c.token, err)
	}
	if !runs {
		return ""
	}
	return fmt.Sprintf("%s/%d/", c.issue, generation)
}

// wantEntry holds one entry to every field it must name and to the values this ask gave it: the
// asking claim and session, the rule that answered, the delivery it names, a task attempt of the
// claim's run where it runs one (attemptPrefix), a time, and its level: Debug for D6, nothing to
// start, which every idle claim's plugin is given every reminder interval, and Info for D2 to D5.
func wantEntry(t *testing.T, entry map[string]string, c liveClaim, rule, delivery string) {
	t.Helper()
	for _, field := range claimTaskEntryFields {
		if _, named := entry[field]; !named {
			t.Fatalf("the entry %v names no %s; every entry names %v", entry, field, claimTaskEntryFields)
		}
	}
	if entry["claim"] != string(c.token) || entry["session"] != c.session {
		t.Fatalf("the entry names claim %q and session %q, want the asking claim %s and session %s", entry["claim"], entry["session"], c.token, c.session)
	}
	if entry["rule"] != rule || entry["delivery"] != delivery {
		t.Fatalf("the entry names rule %q and delivery %q, want %s and %q", entry["rule"], entry["delivery"], rule, delivery)
	}
	if want := map[bool]string{true: "DEBUG", false: "INFO"}[rule == "D6"]; entry["level"] != want {
		t.Fatalf("the %s entry is at level %q, want %s", rule, entry["level"], want)
	}
	prefix := attemptPrefix(t, c)
	if attempt := entry["task_attempt"]; (prefix == "" && attempt != "") || (prefix != "" && (!strings.HasPrefix(attempt, prefix) || attempt == prefix)) {
		t.Fatalf("the entry names task attempt %q, want the claim's run (%q, then its task, step and starts)", attempt, prefix)
	}
	if at, err := time.Parse(time.RFC3339Nano, entry["at"]); err != nil || at.IsZero() {
		t.Fatalf("the entry names at %q (%v), want the daemon's clock", entry["at"], err)
	}
}

// Each request the route answers, by whichever of D2 to D6, writes one entry naming every field:
// the claim, the session, the task attempt, the head, the delivery, the rule and the time, at Info
// for D2 to D5 and at Debug for D6 (wantEntry). Its controls (red-run.sh): the entry with one field
// taken out fails each case; the D6 entry at Info fails the D6 case.
func TestClaimTaskWritesOneEntryNamingEveryFieldForEachAnswer(t *testing.T) {
	t.Run("D2", func(t *testing.T) {
		h, clock, tester := taskHarness(t)
		promptRanNoTurn(t, h, clock, tester, "outbox:42")
		standingRunWait(t, h, tester, "wait-a", time.Now().UTC().Add(time.Hour))
		wantEntry(t, answeredOnce(t, tester), tester, "D2", "")
		if attemptPrefix(t, tester) == "" {
			t.Fatal("the tester whose wait stands runs no run, want the run its wait is on")
		}
	})
	t.Run("D3", func(t *testing.T) {
		h, clock, tester := taskHarness(t)
		promptRanNoTurn(t, h, clock, tester, "outbox:42")
		entry := answeredOnce(t, tester)
		wantEntry(t, entry, tester, "D3", "outbox:42")
		if entry["head"] != "" {
			t.Fatalf("the entry names head %q for a task whose delivery starts nothing, want none", entry["head"])
		}
	})
	t.Run("D4", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		seedIssueAt(t, h, "LEGION-208", phase.Testing)
		seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
		tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
		takeTask(t, h, tester.token, "outbox:entry-1", "test LEGION-208", 1, 1)
		tester.betweenTurns(t)
		wantEntry(t, answeredOnce(t, tester), tester, "D4", "")
	})
	t.Run("D5", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		seedIssueAt(t, h, "LEGION-208", phase.Accepting)
		architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
		architect.betweenTurns(t)
		wantEntry(t, answeredOnce(t, architect), architect, "D5", "")
	})
	t.Run("D6", func(t *testing.T) {
		h, _, tester := taskHarness(t)
		setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Reviewing })
		wantEntry(t, answeredOnce(t, tester), tester, "D6", "")
	})
}

// The commits the steps of seedOwnersLine's plan reported, each distinct, so an entry naming any
// but the one it should fails.
const (
	implementedHead = "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
	testedHead      = "2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
)

// seedOwnersLine gives key, before it is seeded at a phase of the line, its owner's plan at
// generation 1: one task a whose steps are implementer, tester and the owner's acceptance, each
// step its role's own agent's, so each step after the first resumes with the report of the step
// before it.
func seedOwnersLine(t *testing.T, h *harness, key string) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing"},
			{Issue: key, Generation: 1, Task: "a", Position: 3, Role: "acceptance", Type: "review", AgentKey: "owner"},
		}
		return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the owner's plan of %s: %v", key, err)
	}
}

// reportedStep records role's completion of step place of task a of key at commit, the row of
// that step the completion route writes.
func reportedStep(t *testing.T, h *harness, key string, role claim.Role, place int, commit string) {
	t.Helper()
	token, err := claim.NewToken(testProject, key, role)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: "a", StepPlace: place,
			HandoffCommit: commit, Summary: string(role) + " done", CompletedAt: time.Now().UTC().Add(-time.Hour)})
	}); err != nil {
		t.Fatalf("seed the %s's report of step %d of %s: %v", role, place, key, err)
	}
}

// The head a D4 or a D5 entry names is the commit of the report of the step before the claim's,
// the commit its answered task names (`Handoff commit:`): the tester at step 2 of an owner's plan
// is answered with the implementer's commit of step 1, and the owner at the acceptance of step 3
// with the tester's commit of step 2, not the implementer's of step 1. Its controls
// (red-run-jc.sh): the entry naming no head fails both cases, and the entry naming the commit of
// the task's first step fails the owner's.
func TestClaimTaskEntryNamesTheHeadOfTheReportBefore(t *testing.T) {
	const key = "LEGION-208"
	t.Run("D4", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		seedOwnersLine(t, h, key)
		seedIssueAt(t, h, key, phase.Testing)
		reportedStep(t, h, key, claim.RoleImplementer, 1, implementedHead)
		seedEntry(t, h, key, claim.RoleTester, 1)
		tester := newLiveClaim(t, h, key, claim.RoleTester)
		takeTask(t, h, tester.token, "outbox:entry-1", "test "+key, 1, 1)
		tester.betweenTurns(t)
		if got := tester.task(t); !strings.Contains(got.Task, " Handoff commit: "+implementedHead+".") {
			t.Fatalf("the tester was answered %q, want its resume task naming the implementer's commit %s", got.Task, implementedHead)
		}
		entry := answeredOnce(t, tester)
		wantEntry(t, entry, tester, "D4", "")
		if entry["head"] != implementedHead {
			t.Fatalf("the entry names head %q, want the implementer's commit of step 1, %s", entry["head"], implementedHead)
		}
	})
	t.Run("D5", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		seedOwnersLine(t, h, key)
		seedIssueAt(t, h, key, phase.Accepting)
		reportedStep(t, h, key, claim.RoleImplementer, 1, implementedHead)
		reportedStep(t, h, key, claim.RoleTester, 2, testedHead)
		architect := newLiveClaim(t, h, key, claim.RoleArchitect)
		architect.betweenTurns(t)
		if got := architect.task(t); !strings.Contains(got.Task, " Handoff commit: "+testedHead+".") {
			t.Fatalf("the owner was answered %q, want its owner step naming the tester's commit %s", got.Task, testedHead)
		}
		entry := answeredOnce(t, architect)
		wantEntry(t, entry, architect, "D5", "")
		if entry["head"] != testedHead {
			t.Fatalf("the entry names head %q, want the tester's commit of step 2, %s", entry["head"], testedHead)
		}
	})
}

// The entry names the session that asked, never one it read from elsewhere: a claim that records
// no session takes an ask from any session it is authenticated by, and its entry names that
// asking session, not the empty one the claim records; and of two claims of one issue asking in
// turn, each entry names its own asker's claim and session. Its control (red-run.sh): the entry
// naming the session the claim records in place of the asking one.
func TestClaimTaskEntryNamesTheAskingSession(t *testing.T) {
	t.Run("a claim that records no session", func(t *testing.T) {
		h := newHarness(t)
		seedIssueAt(t, h, "LEGION-208", phase.Testing)
		token, _ := h.launch("LEGION-208", claim.RoleTester)
		const secret = "the tester's secret"
		hash := sha256.Sum256([]byte(secret))
		if _, err := h.store.Pool().Exec(context.Background(), `update claims set state = 'ready', capability_hash = $2, plugin_contract = $3
			where token = $1`, string(token), hash[:], DaemonAPIVersion()); err != nil {
			t.Fatalf("authenticate the tester's claim with no session: %v", err)
		}
		h.supervisor.restart(t, token)
		if held := h.stored(token); held.Session != "" {
			t.Fatalf("the tester's claim records session %q, want none: the case's own premise", held.Session)
		}
		asker := liveClaim{h: h, token: token, session: "ses_asking", secret: secret, tree: "LEGION-208", issue: "LEGION-208"}
		entry := answeredOnce(t, asker)
		if entry["session"] != "ses_asking" {
			t.Fatalf("the entry names session %q, want the asking session ses_asking", entry["session"])
		}
	})
	t.Run("two claims of one issue", func(t *testing.T) {
		h, _, tester := taskHarness(t)
		implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		for _, asker := range []liveClaim{tester, implementer, tester} {
			entry := answeredOnce(t, asker)
			if entry["claim"] != string(asker.token) || entry["session"] != asker.session {
				t.Fatalf("the ask of %s as %s wrote an entry naming %s as %s", asker.token, asker.session, entry["claim"], entry["session"])
			}
		}
	})
}
