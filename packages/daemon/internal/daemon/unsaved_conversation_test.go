package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const unsavedPod = "pod-8"

var unsavedRun = taskway.Run{Generation: 8, PodUID: unsavedPod}

type unsavedRig struct {
	t      *testing.T
	st     *store.Store
	runs   *taskwayRuns
	agents *taskway.Registry
	since  time.Time
}

func newUnsavedRig(t *testing.T, st *store.Store) *unsavedRig {
	t.Helper()
	r := &unsavedRig{t: t, st: st, runs: newTaskwayRuns(), agents: taskway.NewRegistry(), since: time.Date(2026, 12, 31, 19, 0, 0, 123_000_000, time.UTC)}
	r.runs.serve(taskway.NewAgents(), r.agents, func(claim.Token, supervise.Event) bool { return true }, recordsRuns{}, time.Now, quietLogger())
	return r
}

func unsavedAtOnce(t *testing.T, st *store.Store) *unsavedConversations {
	unsaved := (&workflowRuntime{life: t.Context(), log: quietLogger()}).unsavedConversations(st)
	passed := make(chan time.Time)
	close(passed)
	unsaved.after = func(time.Duration) <-chan time.Time { return passed }
	return unsaved
}

func gatedUnsavedStore(t *testing.T, plain *store.Store) *store.Store {
	t.Helper()
	gated, err := store.OpenGated(t.Context(), plain.Pool().Config().ConnString(), pg.Gate{Project: "LEGION"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	if _, err := gated.PG().TakeEpoch(t.Context()); err != nil {
		t.Fatal(err)
	}
	return gated
}

func (r *unsavedRig) decide() {
	unsaved := unsavedAtOnce(r.t, r.st)
	r.runs.tellsUnsaved(unsaved.tell, unsaved.recovered)
}

func (r *unsavedRig) decideAt(now time.Time) (unsaved *unsavedConversations, waits chan time.Duration, settled chan time.Time) {
	waits, settled = make(chan time.Duration, 6), make(chan time.Time)
	unsaved = unsavedAtOnce(r.t, r.st)
	unsaved.now = func() time.Time { return now }
	unsaved.after = func(wait time.Duration) <-chan time.Time {
		waits <- wait
		return settled
	}
	r.runs.tellsUnsaved(unsaved.tell, unsaved.recovered)
	return unsaved, waits, settled
}

func (r *unsavedRig) controllerHeard(when string, want int) {
	r.t.Helper()
	var got int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&got); err != nil {
		r.t.Fatal(err)
	}
	if got != want {
		r.t.Fatalf("%s the controller has %d notices, want %d", when, got, want)
	}
}

func (r *unsavedRig) agent(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	r.agents.Ordered(token, unsavedRun)
	return token
}

func (r *unsavedRig) says(token claim.Token, pod string, generation uint64, unsaved *shimwire.LauncherUnsaved) {
	r.runs.AgentStateTold(token, pod, 3, shimwire.LauncherChild{Generation: generation,
		Agent: &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1", Unsaved: unsaved}})
}

func (r *unsavedRig) unsaved() *shimwire.LauncherUnsaved {
	return &shimwire.LauncherUnsaved{Since: r.since, Error: "ERROR: permission denied for table omp_session_files (SQLSTATE 42501)"}
}

func (r *unsavedRig) ages(by string) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `update processed_events set processed_at = processed_at - $3::text::interval where source in ($1, $2)`,
		unsavedNoticeSource, unsavedControllerSource, by); err != nil {
		r.t.Fatal(err)
	}
}

func (r *unsavedRig) marks() int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = $1`, unsavedNoticeSource).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func (r *unsavedRig) heard(issue string, want int) []record.Notice {
	r.t.Helper()
	testwait.Eventually(r.t, "the notices of the unsaved conversations", func() bool {
		return len(noticesOfKind(r.t, r.st.Pool(), issue, record.MessageRefusedNotice)) >= want
	})
	notices := noticesOfKind(r.t, r.st.Pool(), issue, record.MessageRefusedNotice)
	if len(notices) != want {
		r.t.Fatalf("the architect of %s has %d notices, want %d: %+v", issue, len(notices), want, notices)
	}
	return notices
}

func TestTheArchitectOfEachIssueHearsOnceOfAnUnsavedConversationAndNobodyElseDoes(t *testing.T) {
	t.Parallel()
	const other, later = "LEGION-977", "LEGION-978"
	st := taskCustodyTestStore(t)
	first := newUnsavedRig(t, st)
	first.decide()
	token := first.agent(custodyTestIssue, claim.RoleImplementer)
	for range 3 {
		first.says(token, unsavedPod, 8, first.unsaved())
		first.says(first.agent(other, claim.RoleTester), unsavedPod, 8, first.unsaved())
	}
	notice := first.heard(custodyTestIssue, 1)[0]
	first.heard(other, 1)
	if notice.Role != claim.RoleArchitect {
		t.Errorf("the notice is for %q, want the architect", notice.Role)
	}
	for _, part := range []string{"implementer", custodyTestIssue, string(token), "2026-12-31T19:00:00Z", "SQLSTATE 42501"} {
		if !strings.Contains(notice.Reason, part) {
			t.Errorf("the architect hears %q, want it to name %q", notice.Reason, part)
		}
	}

	restarted := newUnsavedRig(t, st)
	restarted.decide()
	restarted.says(restarted.agent(custodyTestIssue, claim.RoleImplementer), unsavedPod, 8, restarted.unsaved())
	restarted.says(restarted.agent(later, claim.RoleReviewer), unsavedPod, 8, restarted.unsaved())
	restarted.heard(later, 1)
	restarted.heard(custodyTestIssue, 1)

	var others int
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind <> 'notice'`).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if others != 0 {
		t.Errorf("%d rows are for somebody other than an architect, want none", others)
	}
}

func TestAnAgentCausesOneNoticeOfAnUnsavedConversationAnHour(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger()}).unsavedConversations(st)
	rig := newUnsavedRig(t, st)
	token := rig.agent(custodyTestIssue, claim.RoleImplementer)
	keep := func(when string, since time.Time, wantHeld bool, want int) {
		t.Helper()
		held, err := notices.keep(t.Context(), custodyTestIssue, token, unsavedRun, shimwire.LauncherUnsaved{Since: since, Error: "the store is away"})
		if err != nil {
			t.Fatal(err)
		}
		if held != wantHeld {
			t.Errorf("%s the notice is held back = %t, want %t", when, held, wantHeld)
		}
		rig.heard(custodyTestIssue, want)
	}
	next := rig.since.Add(10 * time.Minute)
	keep("at the first failure", rig.since, false, 1)
	keep("at the same failure", rig.since, false, 1)
	keep("at the next failure within the hour", next, true, 1)
	rig.ages("61 minutes")
	keep("at the first failure an hour later", rig.since, false, 1)
	keep("at the next failure an hour later", next, false, 2)
	if marks := rig.marks(); marks != 2 {
		t.Errorf("the store keeps %d told failures, want 2", marks)
	}
}

func TestTheControllerHearsOnceOfTheAgentsWhoseSavesFailTogether(t *testing.T) {
	t.Parallel()
	const other, third = "LEGION-977", "LEGION-978"
	st := taskCustodyTestStore(t)
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger()}).unsavedConversations(st)
	rig := newUnsavedRig(t, st)
	fails := func(issue string, role claim.Role, after time.Duration) bool {
		t.Helper()
		held, err := notices.keep(t.Context(), issue, mustClaimToken(t, issue, role), unsavedRun, shimwire.LauncherUnsaved{Since: rig.since.Add(after), Error: "the store is away"})
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	told := func(when string, want int) {
		t.Helper()
		if got := controllerNoticesOf(t, st.Pool(), other) + controllerNoticesOf(t, st.Pool(), third) + controllerNoticesOf(t, st.Pool(), custodyTestIssue); got != want {
			t.Fatalf("%s the controller has %d notices, want %d", when, got, want)
		}
	}

	fails(custodyTestIssue, claim.RoleArchitect, 0)
	fails(custodyTestIssue, claim.RoleImplementer, time.Minute)
	fails(custodyTestIssue, claim.RoleTester, 2*time.Minute)
	fails(other, claim.RoleArchitect, 3*time.Minute)
	fails(other, claim.RoleImplementer, 4*time.Minute)
	fails(other, claim.RoleImplementer, 4*time.Minute+time.Second)
	told("after the second failure of the fifth agent", 0)
	fails(other, claim.RoleTester, 5*time.Minute)
	told("after the saves of six agents began to fail within five minutes", 1)
	rig.heard(custodyTestIssue, 3)
	rig.heard(other, 2)

	var reason string
	if err := st.Pool().QueryRow(t.Context(), `select payload->>'reason' from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"6 agents", "the store is away", string(mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)), string(mustClaimToken(t, other, claim.RoleTester))} {
		if !strings.Contains(reason, want) {
			t.Errorf("the controller hears %q, want it to name %q", reason, want)
		}
	}

	if fails(third, claim.RoleTester, 4*time.Minute) {
		t.Error("the notice of a seventh agent in the same minutes waits, want it to belong to the notice that the controller has")
	}
	fails(other, claim.RoleTester, 5*time.Minute)
	told("after a seventh agent and a repeat of the sixth", 1)
	rig.heard(third, 0)
	rig.heard(other, 2)

	fails(third, claim.RoleArchitect, 30*time.Minute)
	told("after one agent alone half an hour later", 1)
	rig.heard(third, 1)
}

func TestNoArchitectHearsOfSixConversationsWhoseSavesFailTogether(t *testing.T) {
	t.Parallel()
	const other = "LEGION-977"
	for name, one := range map[string]struct{ heard, wait time.Duration }{
		"the daemon hears of each after a minute":                {heard: time.Minute, wait: 40 * time.Second},
		"the daemon was away and hears of each after 10 minutes": {heard: 10 * time.Minute, wait: 35 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newUnsavedRig(t, taskCustodyTestStore(t))
			notices, waits, settled := rig.decideAt(rig.since.Add(one.heard))
			var agents []claim.Token
			for _, issue := range []string{custodyTestIssue, other} {
				for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
					agents = append(agents, rig.agent(issue, role))
				}
			}
			for _, token := range agents {
				rig.says(token, unsavedPod, 8, rig.unsaved())
			}
			for range agents {
				if wait := testwait.Receive(t, "a failure to be counted", waits); wait != one.wait {
					t.Errorf("a failure waits %s, want %s", wait, one.wait)
				}
			}
			rig.heard(custodyTestIssue, 0)
			rig.heard(other, 0)
			rig.controllerHeard("before the wait ends", 0)
			close(settled)
			testwait.Eventually(t, "the controller to hear of the six failures", func() bool {
				return controllerNoticesOf(t, rig.st.Pool(), custodyTestIssue)+controllerNoticesOf(t, rig.st.Pool(), other) > 0
			})
			for _, token := range agents {
				issue, _ := token.IssueKey()
				if held, err := notices.keep(t.Context(), issue, token, unsavedRun, *rig.unsaved()); err != nil || held {
					t.Errorf("the failure of %s is held = %t, %v; want it to belong to the notice that the controller has", token, held, err)
				}
			}
			rig.heard(custodyTestIssue, 0)
			rig.heard(other, 0)
			rig.controllerHeard("after six failures together", 1)
			var reason string
			if err := rig.st.Pool().QueryRow(t.Context(), `select payload->>'reason' from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&reason); err != nil {
				t.Fatal(err)
			}
			for _, token := range agents {
				if !strings.Contains(reason, string(token)) {
					t.Errorf("the controller hears %q, want it to name %s", reason, token)
				}
			}
		})
	}
}

func TestNoArchitectHearsOfAFailureThatTheControllerHasHeardOf(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	notices := unsavedAtOnce(t, rig.st)
	issue := func(n int) string { return fmt.Sprintf("LEGION-%d", 980+n) }
	token := func(n int) claim.Token { return mustClaimToken(t, issue(n), claim.RoleTester) }
	failure := func(n int, after time.Duration) shimwire.LauncherUnsaved {
		return shimwire.LauncherUnsaved{Since: rig.since.Add(after), Error: "the store is away"}
	}
	for n := range 6 {
		if err := notices.count(t.Context(), token(n), unsavedRun, failure(n, time.Duration(n)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	keep := func(n int, after time.Duration) (held bool) {
		t.Helper()
		held, err := notices.keep(t.Context(), issue(n), token(n), unsavedRun, failure(n, after))
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	keep(0, 0)
	rig.controllerHeard("after the first of the six", 1)
	first := failure(0, 0)
	notices.recovered(token(0), unsavedRun, &first)
	for n := 1; n < 5; n++ {
		if keep(n, time.Duration(n)*time.Second) {
			t.Errorf("the failure of agent %d waits, want it to belong to the notice that the controller has", n)
		}
		rig.heard(issue(n), 0)
	}
	if !keep(5, 10*time.Minute) {
		t.Error("the next failure of an agent that the controller heard of within the hour is told, want it to wait")
	}
	rig.heard(issue(5), 0)
	rig.controllerHeard("after the other five", 1)
}

func TestTheHourOfAnAgentRunsFromTheControllersNoticeAndNotFromALaterDecision(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]int{"an agent that the notice names": 5, "a further agent of the same minutes": 6} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newUnsavedRig(t, taskCustodyTestStore(t))
			notices := unsavedAtOnce(t, rig.st)
			issue := func(n int) string { return fmt.Sprintf("LEGION-%d", 980+n) }
			keep := func(n int, after time.Duration) (held bool) {
				t.Helper()
				held, err := notices.keep(t.Context(), issue(n), mustClaimToken(t, issue(n), claim.RoleTester), unsavedRun,
					shimwire.LauncherUnsaved{Since: rig.since.Add(after), Error: "the store is away"})
				if err != nil {
					t.Fatal(err)
				}
				return held
			}
			for n := range 6 {
				if err := notices.count(t.Context(), mustClaimToken(t, issue(n), claim.RoleTester), unsavedRun,
					shimwire.LauncherUnsaved{Since: rig.since, Error: "the store is away"}); err != nil {
					t.Fatal(err)
				}
			}
			keep(0, 0)
			rig.controllerHeard("after the first of the six", 1)
			rig.ages("61 minutes")
			if keep(late, 0) {
				t.Error("a failure that the controller's notice covers waits, want it to end with that notice")
			}
			rig.heard(issue(late), 0)
			if keep(late, 30*time.Minute) {
				t.Error("the next failure waits more than an hour after the controller's notice, want it told")
			}
			rig.heard(issue(late), 1)
			rig.controllerHeard("after the late decision", 1)
		})
	}
}

func TestNobodyHearsOfAConversationThatIsSavedInTime(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	notices, waits, _ := rig.decideAt(rig.since.Add(-time.Hour))
	token := rig.agent(custodyTestIssue, claim.RoleImplementer)
	rig.says(token, unsavedPod, 8, rig.unsaved())
	if wait := testwait.Receive(t, "the failure to be counted", waits); wait != 100*time.Second {
		t.Errorf("a failure of a pod whose clock is an hour ahead waits %s, want 100s", wait)
	}
	rig.says(token, unsavedPod, 8, nil)
	for _, one := range []struct {
		when   string
		daemon *unsavedConversations
	}{{"by this daemon", notices}, {"by the next daemon", unsavedAtOnce(t, rig.st)}} {
		if held, err := one.daemon.keep(t.Context(), custodyTestIssue, token, unsavedRun, *rig.unsaved()); err != nil || held {
			t.Errorf("the failure is held = %t %s, %v; want it dropped", held, one.when, err)
		}
		rig.heard(custodyTestIssue, 0)
	}
}

func TestTheSameGroupOfUnsavedConversationsWaitsAnHourAndOtherAgentsDoNot(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger()}).unsavedConversations(st)
	rig := newUnsavedRig(t, st)
	group := func(from int, after time.Duration) (held int) {
		t.Helper()
		for i := range 6 {
			issue := fmt.Sprintf("LEGION-%d", from+i)
			waits, err := notices.keep(t.Context(), issue, mustClaimToken(t, issue, claim.RoleTester), unsavedRun, shimwire.LauncherUnsaved{Since: rig.since.Add(after), Error: "the store is away"})
			if err != nil {
				t.Fatal(err)
			}
			if waits {
				held++
			}
		}
		return held
	}
	group(980, 0)
	rig.controllerHeard("after the first group", 1)
	if held := group(980, 20*time.Minute); held != 6 {
		t.Errorf("%d agents of the same group wait within the hour, want all 6", held)
	}
	rig.controllerHeard("after the same group within the hour", 1)
	if held := group(981, 30*time.Minute); held != 5 {
		t.Errorf("%d agents of five named agents and one new agent wait, want the five named agents", held)
	}
	rig.controllerHeard("after five named agents and one new agent", 2)
	if held := group(990, 40*time.Minute); held != 0 {
		t.Errorf("%d of six other agents wait, want none", held)
	}
	rig.controllerHeard("after six other agents within the hour", 3)
	rig.ages("61 minutes")
	if held := group(980, 20*time.Minute); held != 0 {
		t.Errorf("%d agents of the first group still wait after the hour, want none", held)
	}
	rig.controllerHeard("after the hour", 4)
}

func TestAnUnsavedConversationNoticeDoesNotConsumeLaterGroups(t *testing.T) {
	t.Parallel()
	for name, one := range map[string]struct {
		agents     int
		waits      bool
		controller int
	}{
		"of other agents":    {agents: 12, controller: 2},
		"of the same agents": {agents: 6, waits: true, controller: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := taskCustodyTestStore(t)
			notices := unsavedAtOnce(t, st)
			rig := newUnsavedRig(t, st)
			rig.runs.tellsUnsaved(notices.tell, notices.recovered)
			issue := func(minute int) string { return fmt.Sprintf("LEGION-%d", 980+minute%one.agents) }
			failure := func(minute int) *shimwire.LauncherUnsaved {
				return &shimwire.LauncherUnsaved{Since: rig.since.Add(time.Duration(minute) * time.Minute), Error: "the store is away"}
			}
			fails := func(minute int) (held bool) {
				t.Helper()
				held, err := notices.keep(t.Context(), issue(minute), mustClaimToken(t, issue(minute), claim.RoleTester), unsavedRun, *failure(minute))
				if err != nil {
					t.Fatal(err)
				}
				return held
			}
			retried := rig.agent(issue(7), claim.RoleTester)
			for _, minute := range []int{0, 1, 2, 3, 4, 5, 6, 8, 9} {
				if minute == 8 {
					rig.says(retried, unsavedPod, 8, failure(7))
					if fails(7) {
						t.Fatal("the failure at minute 7 was held, want it handled with the first group")
					}
				}
				if fails(minute) {
					t.Fatalf("the failure at minute %d was held, want it handled with the first group", minute)
				}
			}
			rig.controllerHeard("after the first group", 1)
			for _, minute := range []int{11, 10} {
				if held := fails(minute); held != one.waits {
					t.Errorf("the failure at minute %d was held = %t, want %t", minute, held, one.waits)
				}
			}
			rig.controllerHeard("after the second group", one.controller)
			if !one.waits {
				return
			}
			rig.ages("61 minutes")
			rig.says(retried, unsavedPod, 8, failure(7))
			testwait.Eventually(t, "the controller notice after another member reports again", func() bool {
				return controllerNoticesOf(t, st.Pool(), issue(7)) == 1
			})
		})
	}
}

func TestRecoveredConversationsDoNotCountInTheNextUnsavedGroup(t *testing.T) {
	t.Parallel()
	plain := taskCustodyTestStore(t)
	gated := gatedUnsavedStore(t, plain)
	decide := func(rig *unsavedRig) {
		notices := unsavedAtOnce(t, gated)
		rig.runs.tellsUnsaved(notices.tell, notices.recovered)
	}
	rig := newUnsavedRig(t, plain)
	decide(rig)
	var recovered []claim.Token
	for n := range 5 {
		issue := fmt.Sprintf("LEGION-%d", 980+n)
		token := rig.agent(issue, claim.RoleTester)
		recovered = append(recovered, token)
		rig.says(token, unsavedPod, 8, rig.unsaved())
		rig.heard(issue, 1)
	}
	restarted := newUnsavedRig(t, rig.st)
	decide(restarted)
	for i, token := range recovered {
		if i < 2 {
			rig.says(token, unsavedPod, 8, nil)
			continue
		}
		restarted.agents.Ordered(token, unsavedRun)
		restarted.says(token, unsavedPod, 8, nil)
	}
	testwait.Eventually(t, "the recovered conversations to leave the group count", func() bool {
		var starts int
		if err := rig.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source = $1`,
			unsavedBeganSource).Scan(&starts); err != nil {
			t.Fatal(err)
		}
		return starts == 0
	})

	const sixth = "LEGION-985"
	restarted.since = restarted.since.Add(time.Minute)
	restarted.says(restarted.agent(sixth, claim.RoleTester), unsavedPod, 8, restarted.unsaved())
	restarted.heard(sixth, 1)
	if got := controllerNoticesOf(t, rig.st.Pool(), sixth); got != 0 {
		t.Fatalf("the sixth failure queued %d controller notices, want none", got)
	}
}

type marksThatMeet struct {
	record.Store
	first   sync.Once
	begin   func()
	reached chan struct{}
}

func (m *marksThatMeet) MarkProcessed(ctx context.Context, tx pgx.Tx, source, event string) (bool, error) {
	first := false
	m.first.Do(func() { first = true })
	if first {
		m.begin()
		select {
		case <-m.reached:
		case <-time.After(500 * time.Millisecond):
		}
	} else {
		select {
		case m.reached <- struct{}{}:
		default:
		}
	}
	return m.Store.MarkProcessed(ctx, tx, source, event)
}

func TestFailuresThatTheStoreTakesAtOnceCauseOneNotice(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger()}).unsavedConversations(st)
	rig := newUnsavedRig(t, st)
	token := rig.agent(custodyTestIssue, claim.RoleImplementer)
	keep := func(since time.Time) error {
		_, err := notices.keep(t.Context(), custodyTestIssue, token, unsavedRun, shimwire.LauncherUnsaved{Since: since, Error: "the store is away"})
		return err
	}
	second := make(chan error, 1)
	notices.records = &marksThatMeet{Store: notices.records, reached: make(chan struct{}, 1), begin: func() {
		go func() { second <- keep(rig.since.Add(time.Minute)) }()
	}}
	if err := keep(rig.since); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second failure to be held back", second); err != nil {
		t.Fatal(err)
	}
	rig.heard(custodyTestIssue, 1)
}

func TestAConversationSavedWhileTheKeptStatesAreToldIsNotToldAsUnsaved(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	agents := []claim.Token{rig.agent(custodyTestIssue, claim.RoleImplementer), rig.agent(custodyTestIssue, claim.RoleTester)}
	for _, token := range agents {
		rig.says(token, unsavedPod, 8, rig.unsaved())
	}
	var told []claim.Token
	rig.runs.tellsUnsaved(func(token claim.Token, _ taskway.Run, _ shimwire.LauncherUnsaved) {
		told = append(told, token)
		for _, other := range agents {
			if other != token {
				rig.says(other, unsavedPod, 8, nil)
			}
		}
	}, nil)
	if len(told) != 1 {
		t.Errorf("the launch told of %v, want only the agent whose conversation was still unsaved", told)
	}
}

func TestAFailureHeldBackByTheHourIsLookedAtAgainAtALaterState(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	rig.decide()
	token := rig.agent(custodyTestIssue, claim.RoleImplementer)
	rig.says(token, unsavedPod, 8, rig.unsaved())
	rig.heard(custodyTestIssue, 1)
	rig.ages("59 minutes")
	rig.since = rig.since.Add(time.Hour)
	rig.says(token, unsavedPod, 8, rig.unsaved())
	rig.ages("2 minutes")
	testwait.Eventually(t, "the second notice at a later state", func() bool {
		rig.says(token, unsavedPod, 8, rig.unsaved())
		return len(noticesOfKind(t, rig.st.Pool(), custodyTestIssue, record.MessageRefusedNotice)) == 2
	})
}

func TestOnlyTheRunOfNowIsToldAsUnsavedAndAStateBeforeTheStartIsKept(t *testing.T) {
	t.Parallel()
	const saved, early = "LEGION-977", "LEGION-978"
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	token := rig.agent(custodyTestIssue, claim.RoleImplementer)
	recovered := rig.agent(saved, claim.RoleTester)
	rig.says(recovered, unsavedPod, 8, rig.unsaved())
	rig.says(recovered, unsavedPod, 8, nil)
	rig.says(rig.agent(early, claim.RoleTester), unsavedPod, 8, rig.unsaved())
	rig.decide()
	rig.says(token, "pod-7", 8, rig.unsaved())
	rig.says(token, unsavedPod, 7, rig.unsaved())
	rig.says(mustClaimToken(t, custodyTestIssue, claim.RoleReviewer), unsavedPod, 8, rig.unsaved())
	rig.heard(early, 1)
	rig.heard(custodyTestIssue, 0)
	rig.heard(saved, 0)
	if marks := rig.marks(); marks != 1 {
		t.Errorf("the store keeps %d told failures, want the one of the run of now", marks)
	}
}

func TestAnUnsavedConversationOfTheControllerRaisesOneAlertAnHour(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	var notices *unsavedConversations
	var alerts []alertline.Alert
	refuse := errors.New("the topic is away")
	boot := func() {
		notices = (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(rig.st)
		notices.alert = func(_ context.Context, alert alertline.Alert) error {
			if notices.raising.TryLock() {
				t.Error("an alert is raised while another one can be decided, want one after the other")
				notices.raising.Unlock()
			}
			alerts = append(alerts, alert)
			return refuse
		}
	}
	boot()
	token, run := claim.ControllerToken("legion"), taskway.Run{Generation: 3, PodUID: "controller-pod"}
	since := time.Date(2026, 12, 31, 19, 29, 0, 0, time.UTC)
	next := since.Add(time.Minute)
	raise := func(when string, since time.Time, wantHeld bool, want int) {
		t.Helper()
		held, err := notices.raise(t.Context(), token, unsavedEvent(unsavedRunPrefix(token, run), since), shimwire.LauncherUnsaved{Since: since, Error: "the store is away"})
		if !errors.Is(err, refuse) {
			t.Fatalf("%s the alert ends with %v, want %v", when, err, refuse)
		}
		if held != wantHeld || len(alerts) != want {
			t.Errorf("%s the alert is held back = %t and %d were raised, want %t and %d", when, held, len(alerts), wantHeld, want)
		}
	}
	raise("while the topic is away", since, false, 1)
	refuse = nil
	raise("when the topic is back", since, false, 2)
	raise("at the next failure within the hour", next, true, 2)
	boot()
	raise("at the same failure after a restart", since, false, 2)
	raise("at the next failure after a restart within the hour", next, true, 2)
	rig.ages("61 minutes")
	raise("an hour later", next, false, 3)
	alert := alerts[1]
	if alert.Project != "LEGION" || alert.Role != string(claim.RoleController) || alert.Key != alerts[0].Key || alert.Key == alerts[2].Key {
		t.Errorf("the alerts are %+v, want one key for each failure, the project and the role", alerts)
	}
	for _, part := range []string{"the controller", string(token), "2026-12-31T19:29:00Z", "the store is away"} {
		if !strings.Contains(alert.Text, part) {
			t.Errorf("the alert says %q, want it to name %q", alert.Text, part)
		}
	}
	refuse = alertline.ErrNoTopic
	rig.ages("61 minutes")
	for range 2 {
		if _, err := notices.raise(t.Context(), token, unsavedEvent(unsavedRunPrefix(token, run), next.Add(time.Minute)), shimwire.LauncherUnsaved{Since: next.Add(time.Minute), Error: "x"}); err != nil {
			t.Errorf("a daemon without an alert topic tries the alert again: %v", err)
		}
	}
	if len(alerts) != 4 {
		t.Errorf("a daemon without an alert topic wrote the alert %d times, want once", len(alerts)-3)
	}
}

func TestTheDaemonRaisesTheAlertOfTheControllersUnsavedConversation(t *testing.T) {
	t.Parallel()
	raised := make(chan alertline.Alert, 2)
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger()}).unsavedConversations(gatedUnsavedStore(t, taskCustodyTestStore(t)))
	notices.alert = func(_ context.Context, alert alertline.Alert) error {
		raised <- alert
		return nil
	}
	token := claim.ControllerToken("legion")
	unsaved := shimwire.LauncherUnsaved{Since: time.Now(), Error: "the store is away"}
	notices.tell(token, taskway.Run{Generation: 3, PodUID: "controller-pod"}, unsaved)
	select {
	case alert := <-raised:
		if alert.Kind != unsavedNoticeSource || !strings.Contains(alert.Text, string(token)) {
			t.Errorf("the alert is %+v, want the kind %s and the agent %s", alert, unsavedNoticeSource, token)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no alert was raised for the controller's conversation")
	}
}

type unsavedWait struct {
	lasts time.Duration
	pass  chan time.Time
}

func (r *unsavedRig) stopsInTheWait(failures int, report func()) {
	r.t.Helper()
	life, stop := context.WithCancel(r.t.Context())
	defer stop()
	notices := (&workflowRuntime{life: life, log: quietLogger()}).unsavedConversations(r.st)
	waits := make(chan time.Duration, failures)
	notices.after = func(wait time.Duration) <-chan time.Time {
		waits <- wait
		return nil
	}
	r.runs.tellsUnsaved(notices.tell, notices.recovered)
	report()
	for range failures {
		testwait.Receive(r.t, "a failure to be counted", waits)
	}
}

func (r *unsavedRig) starts(p plan) chan unsavedWait {
	r.t.Helper()
	waits := make(chan unsavedWait, 64)
	w := &workflowRuntime{life: r.t.Context(), log: quietLogger(), pool: r.st.Pool(), bootStore: r.st, dispatchProject: "LEGION", projectID: "legion",
		dispatch: &taskConfirmationTestClient{}, releaseMark: &projectRelease{}, now: func() time.Time { return r.since.Add(time.Hour) },
		recheckAfter: func(lasts time.Duration) <-chan time.Time {
			wait := unsavedWait{lasts: lasts, pass: make(chan time.Time)}
			waits <- wait
			return wait.pass
		}}
	if err := decideAgentRuns(r.t.Context(), p, newIssueRig(r.t).sup, w, r.st); err != nil {
		r.t.Fatal(err)
	}
	return waits
}

func (r *unsavedRig) boots(early func()) chan unsavedWait {
	r.t.Helper()
	r.runs, r.agents = newTaskwayRuns(), taskway.NewRegistry()
	r.runs.serve(taskway.NewAgents(), r.agents, func(claim.Token, supervise.Event) bool { return true }, recordsRuns{}, time.Now, quietLogger())
	if early != nil {
		early()
	}
	return r.starts(plan{agentRuns: r.runs})
}

func (r *unsavedRig) decidesAfterTheWait(waits chan unsavedWait, failures int, meanwhile func()) {
	r.t.Helper()
	var taken []unsavedWait
	for range failures {
		wait := testwait.Receive(r.t, "the next daemon to take up a failure", waits)
		if wait.lasts != 35*time.Second {
			r.t.Errorf("a failure that the last daemon counted waits %s, want 35s for its launcher to connect again", wait.lasts)
		}
		taken = append(taken, wait)
	}
	if meanwhile != nil {
		meanwhile()
	}
	for _, wait := range taken {
		close(wait.pass)
	}
}

func (r *unsavedRig) nextStartTakesUpOnlyANewFailure() {
	r.t.Helper()
	const fresh = "LEGION-999"
	next := newUnsavedRig(r.t, r.st)
	next.since = r.since.Add(2 * time.Hour)
	next.stopsInTheWait(1, func() { next.says(next.agent(fresh, claim.RoleTester), unsavedPod, 8, next.unsaved()) })
	waits := next.boots(nil)
	next.decidesAfterTheWait(waits, 1, nil)
	next.heard(fresh, 1)
	if more := len(waits); more != 0 {
		r.t.Errorf("the next start took up %d failures that were decided, want none", more)
	}
}

func (r *unsavedRig) controllerReason() string {
	r.t.Helper()
	var reason string
	if err := r.st.Pool().QueryRow(context.Background(), `select payload->>'reason' from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&reason); err != nil {
		r.t.Fatal(err)
	}
	return reason
}

func TestTheNextDaemonTellsOnceOfAFailureThatNoLauncherReportsAgain(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]struct{ withoutAgents, closed bool }{
		"whose agent ended":                       {},
		"when it runs no agent programs":          {withoutAgents: true},
		"whose issue closed while it was stopped": {closed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newUnsavedRig(t, taskCustodyTestStore(t))
			token := rig.agent(custodyTestIssue, claim.RoleImplementer)
			foreign, err := claim.NewToken("other", "OTHER-5", claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			rig.agents.Ordered(foreign, unsavedRun)
			rig.stopsInTheWait(2, func() {
				rig.says(foreign, unsavedPod, 8, rig.unsaved())
				rig.says(token, unsavedPod, 8, rig.unsaved())
			})
			if start.closed {
				if _, err := rig.st.Pool().Exec(t.Context(), `update issues set phase = 'done', status = 'done' where key = $1`, custodyTestIssue); err != nil {
					t.Fatal(err)
				}
			}
			var waits chan unsavedWait
			if start.withoutAgents {
				waits = rig.starts(plan{})
			} else {
				waits = rig.boots(nil)
			}
			rig.decidesAfterTheWait(waits, 1, func() { rig.heard(custodyTestIssue, 0) })
			reason := rig.heard(custodyTestIssue, 1)[0].Reason
			for _, part := range []string{"implementer", string(token), "2026-12-31T19:00:00Z", "SQLSTATE 42501"} {
				if !strings.Contains(reason, part) {
					t.Errorf("the architect hears %q, want it to name %q", reason, part)
				}
			}
			for _, unknown := range []string{"The agent works on", "is not saved"} {
				if strings.Contains(reason, unknown) {
					t.Errorf("the architect hears %q, and no launcher has said %q since the start", reason, unknown)
				}
			}
			rig.nextStartTakesUpOnlyANewFailure()
			rig.heard(custodyTestIssue, 1)
			rig.heard("OTHER-5", 0)
		})
	}
}

func TestAFailureThatItsLauncherReportsAgainAfterTheStartIsTheSameFailure(t *testing.T) {
	t.Parallel()
	const other, pod, failed = "LEGION-977", "node/1 pod%2F8", "dial tcp 10.0.0.1:5432: open /run/pg: refused\nhint: try a b/c"
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	rig.since = rig.since.Add(456_789 * time.Nanosecond)
	early, late := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer), mustClaimToken(t, other, claim.RoleTester)
	reports := func(token claim.Token) {
		rig.agents.Ordered(token, taskway.Run{Generation: 8, PodUID: pod})
		rig.says(token, pod, 8, &shimwire.LauncherUnsaved{Since: rig.since, Error: failed})
	}
	rig.stopsInTheWait(2, func() {
		reports(early)
		reports(late)
	})
	waits := rig.boots(func() { reports(early) })
	rig.decidesAfterTheWait(waits, 2, func() { reports(late) })
	for _, issue := range []string{custodyTestIssue, other} {
		reason := rig.heard(issue, 1)[0].Reason
		for _, part := range []string{failed, "The agent works on"} {
			if !strings.Contains(reason, part) {
				t.Errorf("the architect of %s hears %q, want %q", issue, reason, part)
			}
		}
	}
	if more := len(waits); more != 0 {
		t.Errorf("%d reports of a failure that the daemon took up wait again, want one wait for each failure", more)
	}
}

func TestNobodyHearsOfAConversationThatIsSavedBeforeTheNextDaemonDecides(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	issue := func(n int) string { return fmt.Sprintf("LEGION-%d", 980+n) }
	rig.stopsInTheWait(7, func() {
		for n := range 7 {
			rig.says(rig.agent(issue(n), claim.RoleTester), unsavedPod, 8, rig.unsaved())
		}
	})
	saves := func(n int) { rig.says(rig.agent(issue(n), claim.RoleTester), unsavedPod, 8, nil) }
	waits := rig.boots(func() { saves(0) })
	rig.decidesAfterTheWait(waits, 7, func() { saves(1) })
	for n := 2; n < 7; n++ {
		rig.heard(issue(n), 1)
	}
	rig.heard(issue(0), 0)
	rig.heard(issue(1), 0)
	rig.controllerHeard("after five failures and two saves", 0)
}

func TestALaterFailureOfTheSameRunEndsTheOneThatTheLastDaemonCounted(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	rig.stopsInTheWait(1, func() { rig.says(rig.agent(custodyTestIssue, claim.RoleImplementer), unsavedPod, 8, rig.unsaved()) })
	waits := rig.boots(nil)
	earlier := testwait.Receive(t, "the next daemon to take up the failure", waits)
	rig.says(rig.agent(custodyTestIssue, claim.RoleImplementer), unsavedPod, 8,
		&shimwire.LauncherUnsaved{Since: rig.since.Add(10 * time.Minute), Error: "the store is away"})
	later := testwait.Receive(t, "the later failure to be counted", waits)
	close(earlier.pass)
	close(later.pass)
	if reason := rig.heard(custodyTestIssue, 1)[0].Reason; !strings.Contains(reason, "2026-12-31T19:10:00Z") || strings.Contains(reason, "2026-12-31T19:00:00Z") {
		t.Errorf("the architect hears %q, want the failure that began after the save at 19:10", reason)
	}
}

func TestTheControllerHearsOnceOfSixFailuresThatTheNextDaemonTakesUp(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	issue := func(n int) string { return fmt.Sprintf("LEGION-%d", 980+n) }
	reports := func(n int) { rig.says(rig.agent(issue(n), claim.RoleTester), unsavedPod, 8, rig.unsaved()) }
	rig.stopsInTheWait(6, func() {
		for n := range 6 {
			reports(n)
		}
	})
	rig.decidesAfterTheWait(rig.boots(nil), 6, func() { reports(0) })
	testwait.Eventually(t, "the controller to hear of the six failures", func() bool {
		heard := 0
		for n := range 6 {
			heard += controllerNoticesOf(t, rig.st.Pool(), issue(n))
		}
		return heard > 0
	})
	settled := unsavedAtOnce(t, rig.st)
	reason := rig.controllerReason()
	for n := range 6 {
		token := mustClaimToken(t, issue(n), claim.RoleTester)
		if held, err := settled.keep(t.Context(), issue(n), token, unsavedRun, *rig.unsaved()); err != nil || held {
			t.Errorf("the failure of %s is held = %t, %v; want it to belong to the notice that the controller has", token, held, err)
		}
		rig.heard(issue(n), 0)
		if !strings.Contains(reason, string(token)) {
			t.Errorf("the controller hears %q, want it to name %s", reason, token)
		}
	}
	if strings.Contains(reason, "The agents work on") {
		t.Errorf("the controller hears %q, and five of the launchers have said nothing since the start", reason)
	}
	rig.nextStartTakesUpOnlyANewFailure()
	rig.controllerHeard("after another start", 1)
}

func TestTheNextStartTakesUpNoFailureThatWasDecided(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	notices := unsavedAtOnce(t, rig.st)
	issue := func(n int) string { return fmt.Sprintf("LEGION-%d", 980+n) }
	token := func(n int) claim.Token { return mustClaimToken(t, issue(n), claim.RoleTester) }
	const alone, saved, together = 0, 1, 2
	failure := func(n int) shimwire.LauncherUnsaved {
		return shimwire.LauncherUnsaved{Since: rig.since.Add(time.Duration(min(n, together)) * 20 * time.Minute), Error: "the store is away"}
	}
	for n := range 8 {
		if err := notices.count(t.Context(), token(n), unsavedRun, failure(n)); err != nil {
			t.Fatal(err)
		}
	}
	ended := failure(saved)
	notices.recovered(token(saved), unsavedRun, &ended)
	for n := range 8 {
		if held, err := notices.keep(t.Context(), issue(n), token(n), unsavedRun, failure(n)); err != nil || held {
			t.Fatalf("the failure of agent %d is held = %t, %v; want it decided", n, held, err)
		}
	}
	rig.nextStartTakesUpOnlyANewFailure()
	rig.heard(issue(alone), 1)
	rig.heard(issue(saved), 0)
	for n := together; n < 8; n++ {
		rig.heard(issue(n), 0)
	}
	rig.controllerHeard("after another start", 1)
}

func TestAFailureHeldBackByTheHourStaysHeldBackOverARestart(t *testing.T) {
	t.Parallel()
	for name, reported := range map[string]bool{"and is told at a later report": true, "and is told at a start after the hour": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newUnsavedRig(t, taskCustodyTestStore(t))
			notices := unsavedAtOnce(t, rig.st)
			token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			next := shimwire.LauncherUnsaved{Since: rig.since.Add(10 * time.Minute), Error: "the store is away again"}
			for _, one := range []struct {
				failure shimwire.LauncherUnsaved
				held    bool
			}{{failure: *rig.unsaved()}, {failure: next, held: true}} {
				if err := notices.count(t.Context(), token, unsavedRun, one.failure); err != nil {
					t.Fatal(err)
				}
				if held, err := notices.keep(t.Context(), custodyTestIssue, token, unsavedRun, one.failure); err != nil || held != one.held {
					t.Fatalf("the failure since %s is held = %t, %v; want %t", one.failure.Since, held, err, one.held)
				}
			}
			if reported {
				waits := rig.boots(nil)
				rig.decidesAfterTheWait(waits, 1, nil)
				rig.agents.Ordered(token, unsavedRun)
				again := testwait.Until(t, "the next daemon to hold the failure back and hear of it again", func() (unsavedWait, bool) {
					rig.says(token, unsavedPod, 8, &next)
					select {
					case wait := <-waits:
						return wait, true
					default:
						return unsavedWait{}, false
					}
				})
				rig.heard(custodyTestIssue, 1)
				rig.ages("61 minutes")
				close(again.pass)
			} else {
				rig.ages("61 minutes")
				rig.decidesAfterTheWait(rig.boots(nil), 1, nil)
			}
			if reason := rig.heard(custodyTestIssue, 2)[1].Reason; !strings.Contains(reason, "the store is away again") {
				t.Errorf("the architect hears %q, want the failure that the hour held back", reason)
			}
		})
	}
}

func TestTheNextDaemonTellsTheNewestErrorOfAFailureWithoutItsPassword(t *testing.T) {
	t.Parallel()
	rig := newUnsavedRig(t, taskCustodyTestStore(t))
	notices := unsavedAtOnce(t, rig.st)
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	var long strings.Builder
	long.WriteString("the newest: postgres://legion:hunter2@db/sessions refused\x00")
	for n := range 3000 {
		long.WriteRune(rune(0x20000 + n*7))
	}
	for _, failed := range []string{"an older error", long.String()} {
		if err := notices.count(t.Context(), token, unsavedRun, shimwire.LauncherUnsaved{Since: rig.since, Error: failed}); err != nil {
			t.Fatal(err)
		}
	}
	waits := rig.boots(nil)
	rig.decidesAfterTheWait(waits, 1, nil)
	reason := rig.heard(custodyTestIssue, 1)[0].Reason
	if !strings.Contains(reason, "the newest: postgres://") || strings.Contains(reason, "an older error") || strings.Contains(reason, "hunter2") {
		t.Errorf("the architect hears %q, want the newest error without its password", reason)
	}
	rig.nextStartTakesUpOnlyANewFailure()
}
