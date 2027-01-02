package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testnats"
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

func (r *unsavedRig) decide() {
	unsaved := (&workflowRuntime{life: r.t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(r.st)
	r.runs.tellsUnsaved(unsaved.tell, unsaved.recovered)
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
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(st)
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
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(st)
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

func TestASecondGroupOfUnsavedConversationsWaitsAnHourForTheController(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(st)
	rig := newUnsavedRig(t, st)
	group := func(after time.Duration) (held int) {
		t.Helper()
		for i := range 6 {
			issue := fmt.Sprintf("LEGION-%d", 980+i)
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
	told := func(when string, want int) {
		t.Helper()
		var got int
		if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s the controller has %d notices, want %d", when, got, want)
		}
	}
	group(0)
	told("after the first group", 1)
	if held := group(20 * time.Minute); held != 6 {
		t.Errorf("%d agents of a second group within the hour wait, want all 6", held)
	}
	told("after a second group within the hour", 1)
	rig.ages("61 minutes")
	if held := group(20 * time.Minute); held != 0 {
		t.Errorf("%d agents of the second group still wait after the hour, want none", held)
	}
	told("after the hour", 2)
}

type unsavedProject struct {
	t       *testing.T
	st      *store.Store
	key     string
	since   time.Time
	notices *unsavedConversations
}

func newUnsavedProject(t *testing.T, st *store.Store, key string) *unsavedProject {
	t.Helper()
	return &unsavedProject{t: t, st: st, key: key, since: time.Date(2026, 12, 31, 19, 0, 0, 123_000_000, time.UTC),
		notices: (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: key}).unsavedConversations(st)}
}

func (p *unsavedProject) restarted() *unsavedProject {
	p.t.Helper()
	return newUnsavedProject(p.t, p.st, p.key)
}

func (p *unsavedProject) agent(n int) (issue string, token claim.Token) {
	p.t.Helper()
	project, err := claim.ProjectToken(p.key)
	if err == nil {
		issue = fmt.Sprintf("%s-%d", p.key, 900+n)
		token, err = claim.NewToken(project, issue, claim.RoleTester)
	}
	if err != nil {
		p.t.Fatal(err)
	}
	return issue, token
}

func (p *unsavedProject) fails(n int, after time.Duration) (held bool) {
	p.t.Helper()
	issue, token := p.agent(n)
	held, err := p.notices.keep(p.t.Context(), issue, token, unsavedRun,
		shimwire.LauncherUnsaved{Since: p.since.Add(after), Error: "the store of " + p.key + " is away"})
	if err != nil {
		p.t.Fatal(err)
	}
	return held
}

func (p *unsavedProject) ages(by string) {
	p.t.Helper()
	(&unsavedRig{t: p.t, st: p.st}).ages(by)
}

func (p *unsavedProject) began(n int) bool {
	p.t.Helper()
	_, token := p.agent(n)
	var kept bool
	if err := p.st.Pool().QueryRow(p.t.Context(), `select exists (select 1 from processed_events where source = $1 and starts_with(event_id, $2))`,
		unsavedBeganSource, string(token)+"/").Scan(&kept); err != nil {
		p.t.Fatal(err)
	}
	return kept
}

func (p *unsavedProject) warned(when string, want map[int]int) {
	p.t.Helper()
	rows, err := p.st.Pool().Query(p.t.Context(), `select issue, count(*)::int from outbox where kind = $1 and payload->>'kind' = $2
		and starts_with(issue, $3) group by issue`, string(record.OutboxKindNotice), string(record.MessageRefusedNotice), p.key+"-")
	if err != nil {
		p.t.Fatal(err)
	}
	got := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			p.t.Fatal(err)
		}
		got[issue] = count
	}
	if err := rows.Err(); err != nil {
		p.t.Fatal(err)
	}
	wanted := map[string]int{}
	for n, count := range want {
		issue, _ := p.agent(n)
		wanted[issue] = count
	}
	if !maps.Equal(got, wanted) {
		p.t.Errorf("%s the architects of %s have these notices of unsaved conversations, by issue: %v, want %v", when, p.key, got, wanted)
	}
}

func (p *unsavedProject) grouped(when string, groups ...[]int) {
	p.t.Helper()
	rows, err := p.st.Pool().Query(p.t.Context(), `select payload->>'reason' from outbox where kind = $1 and starts_with(issue, $2) order by id`,
		string(record.OutboxKindControllerNotice), p.key+"-")
	if err != nil {
		p.t.Fatal(err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		p.t.Fatal(err)
	}
	p.named(when+" the controller of "+p.key+" has", reasons, groups)
}

func (p *unsavedProject) named(what string, reasons []string, groups [][]int) {
	p.t.Helper()
	if len(reasons) != len(groups) {
		p.t.Errorf("%s %d notices of agents whose saves fail together, want %d: %q", what, len(reasons), len(groups), reasons)
		return
	}
	for i, group := range groups {
		named := strings.Count(reasons[i], "-tester/") == len(group) && strings.Contains(reasons[i], fmt.Sprintf("The conversations of %d agents", len(group)))
		for _, n := range group {
			_, token := p.agent(n)
			named = named && strings.Contains(reasons[i], string(token)+"/")
		}
		if !named {
			p.t.Errorf("%s as notice %d %q, want it to name the agents %v of %s alone", what, i+1, reasons[i], group, p.key)
		}
	}
}

type unsavedControllers struct {
	t        *testing.T
	listener *idleRigListener
	fences   int
	projects map[string]*unsavedController
}

type unsavedController struct {
	runner   *outbox
	consumer *idleRigController
}

func newUnsavedControllers(t *testing.T, projects ...*unsavedProject) *unsavedControllers {
	t.Helper()
	_, natsURL := testnats.StartInProcess(t)
	c := &unsavedControllers{t: t, listener: startIdleRigListener(t, natsURL, "unsaved", idleRigControllerListenerEnv...),
		projects: map[string]*unsavedController{}}
	for _, p := range projects {
		token, err := claim.ProjectToken(p.key)
		if err != nil {
			t.Fatal(err)
		}
		session := "ses-unsaved-controller-" + token
		registerProjectControllerAs(t, p.st.Pool().Config().ConnString(), p.key, session)
		consumer := (&idleWakeRig{t: t, natsURL: natsURL, listener: c.listener, project: token}).startController(session, true)
		consumer.holdRole()
		envoy := notify.New(c.listener.url, "")
		idleRigEventually(t, session+" to hold the controller role of "+p.key+" live", func() bool {
			holder, err := envoy.RoleHolder(t.Context(), string(claim.ControllerToken(token)))
			return err == nil && holder.Session == session && holder.State == notify.StateLive
		})
		c.projects[p.key] = &unsavedController{consumer: consumer, runner: &outbox{log: quietLogger(), pool: p.st.Pool(),
			dispatchProject: p.key, records: record.NewStore(), notices: envoy, project: token,
			now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}}
	}
	return c
}

func (c *unsavedControllers) deliver() {
	c.t.Helper()
	for _, key := range slices.Sorted(maps.Keys(c.projects)) {
		controller := c.projects[key]
		due, err := controller.runner.listDue(c.t.Context(), "", []record.OutboxKind{record.OutboxKindControllerNotice}, time.Now().UTC())
		if err != nil {
			c.t.Fatal(err)
		}
		for _, row := range due {
			if err := controller.runner.runRow(c.t.Context(), row); err != nil {
				c.t.Fatal(err)
			}
		}
		var left int
		var lastError string
		if err := controller.runner.pool.QueryRow(c.t.Context(), `select count(*), coalesce(max(last_error), '') from outbox where kind = $1 and project = $2`,
			string(record.OutboxKindControllerNotice), key).Scan(&left, &lastError); err != nil {
			c.t.Fatal(err)
		}
		if left != 0 {
			c.t.Fatalf("the daemon of %s left %d controller notices unsent: %s", key, left, lastError)
		}
		c.fences++
		fence := fmt.Sprintf("fence %d after the controller notices of %s", c.fences, key)
		if status, body := c.listener.send(map[string]any{"target_session": controller.consumer.session, "message": fence,
			"source": "agent", "source_session": idleRigSender, "idempotency_key": fmt.Sprintf("unsaved-fence-%d", c.fences)}); status/100 != 2 {
			c.t.Fatalf("send the controller of %s the %s = %d %s", key, fence, status, body)
		}
		idleRigEventually(c.t, "the controller of "+key+" to take the "+fence, func() bool { return controller.consumer.given(fence) == 1 })
	}
}

func (c *unsavedControllers) told(when string, p *unsavedProject, groups ...[]int) {
	c.t.Helper()
	consumer := c.projects[p.key].consumer
	consumer.mu.Lock()
	seen := map[string]bool{}
	var reasons []string
	for _, frame := range consumer.frames {
		var notice record.Notice
		if json.Unmarshal([]byte(frame.Payload), &notice) != nil || notice.Kind != record.ConversationsUnsavedNotice || seen[frame.EventID] {
			continue
		}
		seen[frame.EventID] = true
		reasons = append(reasons, notice.Reason)
	}
	consumer.mu.Unlock()
	p.named(when+" the controller of "+p.key+" was given", reasons, groups)
}

func TestTheDaemonOfEachProjectCountsOnlyItsOwnUnsavedConversations(t *testing.T) {
	t.Parallel()
	projects := func(t *testing.T) (own, other *unsavedProject) {
		t.Helper()
		st := taskCustodyTestStore(t)
		return newUnsavedProject(t, st, "LEGION"), newUnsavedProject(t, st, "LEGION2")
	}
	minutes := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	sixAgents := []int{0, 1, 2, 3, 4, 5}
	fiveTold := map[int]int{0: 1, 1: 1, 2: 1, 3: 1, 4: 1}

	t.Run("three agents of each of two projects", func(t *testing.T) {
		t.Parallel()
		own, other := projects(t)
		controllers := newUnsavedControllers(t, own, other)
		for n := range 6 {
			project := own
			if n%2 == 1 {
				project = other
			}
			if project.fails(n, minutes(n)) {
				t.Errorf("the failure of agent %d of %s is held back, want it told", n, project.key)
			}
		}
		const when = "after the saves of three agents of each project began to fail within five minutes"
		controllers.deliver()
		controllers.told(when, own)
		controllers.told(when, other)
		own.warned(when, map[int]int{0: 1, 2: 1, 4: 1})
		other.warned(when, map[int]int{1: 1, 3: 1, 5: 1})
	})

	t.Run("six agents of one project", func(t *testing.T) {
		t.Parallel()
		own, other := projects(t)
		controllers := newUnsavedControllers(t, own, other)
		for round, when := range []string{"after the saves of six agents of the project began to fail within five minutes",
			"after each of the six told the same failure again", "after each of the six told the same failure again to a restarted daemon"} {
			if round == 2 {
				own = own.restarted()
			}
			for n := range 6 {
				if own.fails(n, minutes(n)) {
					t.Errorf("%s the failure of agent %d is held back, want it told or covered", when, n)
				}
			}
			controllers.deliver()
			controllers.told(when, own, sixAgents)
			own.warned(when, fiveTold)
		}
		controllers.told("after six agents of another project failed", other)
		other.warned("after six agents of another project failed", map[int]int{})
	})

	t.Run("five agents of one project", func(t *testing.T) {
		t.Parallel()
		own, _ := projects(t)
		for n := range 5 {
			if own.fails(n, minutes(n)) {
				t.Errorf("the failure of agent %d is held back, want it told", n)
			}
		}
		const when = "after the saves of five agents of the project began to fail within five minutes"
		own.grouped(when)
		own.warned(when, fiveTold)
	})

	t.Run("an hour of one agent", func(t *testing.T) {
		t.Parallel()
		own, other := projects(t)
		keep := func(when string, p *unsavedProject, after time.Duration, wantHeld bool, want int) {
			t.Helper()
			if held := p.fails(0, after); held != wantHeld {
				t.Errorf("%s the notice of %s is held back = %t, want %t", when, p.key, held, wantHeld)
			}
			p.warned(when, map[int]int{0: want})
		}
		keep("at the first failure", own, 0, false, 1)
		keep("at the same failure again", own, 0, false, 1)
		keep("at the next failure within the hour", own, minutes(10), true, 1)
		keep("at the failure of an agent of another project within that hour", other, minutes(10), false, 1)
		own.ages("61 minutes")
		keep("at the first failure after the hour", own, 0, false, 1)
		keep("at the next failure after the hour", own, minutes(10), false, 2)
		other.warned("after the hour", map[int]int{0: 1})
		own.grouped("after the hour")
		other.grouped("after the hour")
	})

	t.Run("an hour of each project's controller", func(t *testing.T) {
		t.Parallel()
		own, other := projects(t)
		group := func(p *unsavedProject, after time.Duration) (held int) {
			t.Helper()
			for n := range 6 {
				if p.fails(n, after+minutes(n)) {
					held++
				}
			}
			return held
		}
		if held := group(own, 0); held != 0 {
			t.Errorf("%d agents of the first group wait, want none", held)
		}
		own.grouped("after the first group of the project", sixAgents)
		if held := group(other, minutes(20)); held != 0 {
			t.Errorf("%d agents of another project wait within the hour of the project's controller notice, want none", held)
		}
		other.grouped("after a group of another project within the hour of the project's controller notice", sixAgents)
		if held := group(own, minutes(30)); held != 6 {
			t.Errorf("%d agents of a second group of the project within its hour wait, want all 6", held)
		}
		own.grouped("after a second group of the project within its hour", sixAgents)
		own.ages("61 minutes")
		for i := range 3 {
			own.fails(20+i, minutes(90+2*i))
			other.fails(20+i, minutes(91+2*i))
		}
		const mixed = "after the saves of three agents of each project began to fail within five minutes after the hour"
		own.grouped(mixed, sixAgents)
		other.grouped(mixed, sixAgents)
		for i := 3; i < 6; i++ {
			own.fails(20+i, minutes(95))
		}
		const after = "after the saves of six agents of the project began to fail within five minutes after the hour"
		own.grouped(after, sixAgents, []int{20, 21, 22, 23, 24, 25})
		other.grouped(after, sixAgents)
	})

	t.Run("the cleanup of one project", func(t *testing.T) {
		t.Parallel()
		own, other := projects(t)
		own.fails(0, -26*time.Hour)
		for n := range 5 {
			other.fails(n, -25*time.Hour+minutes(n))
		}
		own.fails(1, 0)
		if own.began(0) || !own.began(1) {
			t.Errorf("the project keeps the start of its failure of a day ago = %t and of now = %t, want only the one of now", own.began(0), own.began(1))
		}
		for n := range 5 {
			if !other.began(n) {
				t.Errorf("the cleanup of %s dropped the start of the failure of agent %d of %s, want it kept", own.key, n, other.key)
			}
		}
		other.fails(5, -25*time.Hour+minutes(5))
		other.grouped("after the sixth agent of the other project failed in its five minutes", sixAgents)
		own.grouped("after the sixth agent of the other project failed in its five minutes")
	})
}

func TestAnUnsavedConversationNoticeDoesNotConsumeLaterGroups(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(st)
	rig := newUnsavedRig(t, st)
	rig.runs.tellsUnsaved(notices.tell, notices.recovered)
	const retriedIssue = "LEGION-987"
	retried := rig.agent(retriedIssue, claim.RoleTester)
	retryState := &shimwire.LauncherUnsaved{Since: rig.since.Add(7 * time.Minute), Error: "the store is away"}
	fails := func(minute int) (issue string, held bool) {
		t.Helper()
		issue = fmt.Sprintf("LEGION-%d", 980+minute)
		held, err := notices.keep(t.Context(), issue, mustClaimToken(t, issue, claim.RoleTester), unsavedRun, shimwire.LauncherUnsaved{
			Since: rig.since.Add(time.Duration(minute) * time.Minute), Error: "the store is away",
		})
		if err != nil {
			t.Fatal(err)
		}
		return issue, held
	}
	for _, minute := range []int{0, 1, 2, 3, 4, 5, 6, 8, 9, 11} {
		if minute == 8 {
			rig.says(retried, unsavedPod, 8, retryState)
			testwait.Eventually(t, "the seventh minute's report to be recorded", func() bool { return rig.marks() == 8 })
		}
		issue, held := fails(minute)
		if held {
			t.Fatalf("the failure at minute %d was held, want it handled with the first group or by its architect", minute)
		}
		if minute == 5 {
			if got := controllerNoticesOf(t, st.Pool(), issue); got != 1 {
				t.Fatalf("the first group queued %d controller notices, want one", got)
			}
		}
	}

	if _, held := fails(10); !held {
		t.Error("the first group with no agent from the original notice was consumed instead of held until the hour")
	}
	rig.ages("61 minutes")
	rig.says(retried, unsavedPod, 8, retryState)
	testwait.Eventually(t, "the controller notice after another member reports again", func() bool {
		return controllerNoticesOf(t, st.Pool(), retriedIssue) == 1
	})
}

func TestRecoveredConversationsDoNotCountInTheNextUnsavedGroup(t *testing.T) {
	t.Parallel()
	plain := taskCustodyTestStore(t)
	gated, err := store.OpenGated(t.Context(), plain.Pool().Config().ConnString(), pg.Gate{Project: "LEGION"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	if _, err := gated.PG().TakeEpoch(t.Context()); err != nil {
		t.Fatal(err)
	}
	decide := func(rig *unsavedRig) {
		notices := (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(gated)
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
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(st)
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
	notices := (&workflowRuntime{life: t.Context(), log: quietLogger(), dispatchProject: "LEGION"}).unsavedConversations(taskCustodyTestStore(t))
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
