package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const unsavedPod = "pod-8"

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

func (r *unsavedRig) decide() {
	r.runs.tellsUnsaved((&workflowRuntime{life: r.t.Context(), log: quietLogger()}).unsavedConversations(r.st).tell)
}

func (r *unsavedRig) agent(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	r.agents.Ordered(token, taskway.Run{Generation: 8, PodUID: unsavedPod})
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
	if _, err := r.st.Pool().Exec(context.Background(), `update processed_events set processed_at = processed_at - $2::text::interval where source = $1`,
		unsavedNoticeSource, by); err != nil {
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
		held, err := notices.keep(t.Context(), custodyTestIssue, token, shimwire.LauncherUnsaved{Since: since, Error: "the store is away"})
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
		_, err := notices.keep(t.Context(), custodyTestIssue, token, shimwire.LauncherUnsaved{Since: since, Error: "the store is away"})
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
	rig.runs.tellsUnsaved(func(token claim.Token, _ shimwire.LauncherUnsaved) {
		told = append(told, token)
		for _, other := range agents {
			if other != token {
				rig.says(other, unsavedPod, 8, nil)
			}
		}
	})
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
	token := claim.ControllerToken("legion")
	since := time.Date(2026, 12, 31, 19, 29, 0, 0, time.UTC)
	next := since.Add(time.Minute)
	raise := func(when string, since time.Time, wantHeld bool, want int) {
		t.Helper()
		held, err := notices.raise(t.Context(), token, shimwire.LauncherUnsaved{Since: since, Error: "the store is away"})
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
		if _, err := notices.raise(t.Context(), token, shimwire.LauncherUnsaved{Since: next.Add(time.Minute), Error: "x"}); err != nil {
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
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger()}).unsavedConversations(taskCustodyTestStore(t))
	notices.alert = func(_ context.Context, alert alertline.Alert) error {
		raised <- alert
		return nil
	}
	token := claim.ControllerToken("legion")
	unsaved := shimwire.LauncherUnsaved{Since: time.Now(), Error: "the store is away"}
	notices.tell(token, unsaved)
	select {
	case alert := <-raised:
		if alert.Kind != unsavedNoticeSource || !strings.Contains(alert.Text, string(token)) {
			t.Errorf("the alert is %+v, want the kind %s and the agent %s", alert, unsavedNoticeSource, token)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no alert was raised for the controller's conversation")
	}
}
