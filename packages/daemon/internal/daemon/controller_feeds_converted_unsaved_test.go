package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var _ = convertedStep{order: 60, name: "unsaved_conversations", run: (*convertedFeeds).unsavedConversations}.inOwnProjectTest()

const feedsUnsavedRefusal = "read the database URL file: it does not exist"

const feedsUnsavedPod = "pod-unsaved"

var feedsUnsavedGroup = []claim.Agent{"planner", "tester", "reviewer", "merger", "retro", "writer"}

type feedsUnsaved struct {
	t     *testing.T
	s     *convertedFeeds
	base  time.Time
	conns uint64
	fence int
}

func (s *convertedFeeds) unsavedConversations(t *testing.T) {
	u := &feedsUnsaved{t: t, s: s, base: time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)}
	u.ages(s.a)

	t.Run("one_notice_to_the_architect_for_each_hour_of_failing_saves", func(t *testing.T) {
		u.t = t
		worker := u.agent(s.a, "implementer")
		first := u.launched(s.a, worker, 1)
		began := u.base
		u.tells(s.a, worker, first, u.failing(began))
		u.kept(s.a, worker, first, began)
		u.delivered(s.a)
		u.architectTold("after the launcher said that the saves fail", s.a, worker, 1, began)

		u.tells(s.a, worker, first, u.failing(began))
		s.a.restart(t)
		first = u.launched(s.a, worker, 1)
		u.tells(s.a, worker, first, u.failing(began))
		u.settles(s.a)
		u.architectTold("after the restarted daemon heard the same failure", s.a, worker, 1, began)

		second := u.launched(s.a, worker, 2)
		again := began.Add(2 * time.Minute)
		u.tells(s.a, worker, second, u.failing(again))
		u.kept(s.a, worker, second, again)
		u.delivered(s.a)
		u.architectTold("after the next run of the agent said that its saves still fail", s.a, worker, 1, began)

		u.tells(s.a, worker, second, nil)
		u.recovered(s.a, worker, second, again)
		later := began.Add(30 * time.Minute)
		u.tells(s.a, worker, second, u.failing(later))
		u.kept(s.a, worker, second, later)
		u.delivered(s.a)
		u.architectTold("after a save succeeded and the saves failed again within the hour", s.a, worker, 1, began)

		u.ages(s.a)
		u.tells(s.a, worker, second, u.failing(later))
		u.told(s.a, worker, second, later)
		u.delivered(s.a)
		u.architectTold("after the hour", s.a, worker, 2, began, later)
		u.controllerTold("after the failures of one agent", s.a)
	})

	t.Run("six_agents_failing_together_are_told_to_the_controller_and_five_are_not", func(t *testing.T) {
		u.t = t
		start := u.base.Add(90 * time.Minute)
		agents := make([]claim.Token, len(feedsUnsavedGroup))
		runs := make([]taskway.Run, len(feedsUnsavedGroup))
		for i, name := range feedsUnsavedGroup {
			agents[i] = u.agent(s.a, name)
			runs[i] = u.launched(s.a, agents[i], 1)
		}
		at := func(i int) time.Time { return start.Add(time.Duration(i) * 50 * time.Second) }
		for i := range 5 {
			u.tells(s.a, agents[i], runs[i], u.failing(at(i)))
			u.kept(s.a, agents[i], runs[i], at(i))
		}
		fifthAgain := at(4).Add(20 * time.Second)
		u.tells(s.a, agents[4], runs[4], u.failing(fifthAgain))
		u.kept(s.a, agents[4], runs[4], fifthAgain)
		u.delivered(s.a)
		const five = "after the fifth agent failed a second time"
		u.controllerTold(five, s.a)
		for i := range 5 {
			u.architectTold(five, s.a, agents[i], 1, at(i))
		}

		u.tells(s.a, agents[5], runs[5], u.failing(at(5)))
		u.kept(s.a, agents[5], runs[5], at(5))
		u.delivered(s.a)
		const six = "after a sixth agent failed within five minutes of the first"
		u.controllerTold(six, s.a, agents...)
		for i := range 5 {
			u.architectTold(six, s.a, agents[i], 1, at(i))
		}
		u.architectTold(six, s.a, agents[5], 0)
		u.controllerTold(six, s.b)
	})
}

func (u *feedsUnsaved) agent(p *convertedProject, name claim.Agent) claim.Token {
	u.t.Helper()
	project, err := claim.ProjectToken(p.name)
	if err != nil {
		u.t.Fatal(err)
	}
	token, err := claim.AgentToken(project, p.key, name)
	if err != nil {
		u.t.Fatal(err)
	}
	return token
}

func (u *feedsUnsaved) runs(p *convertedProject) *taskwayRuns {
	u.t.Helper()
	runs := p.live()
	if runs == nil {
		u.t.Fatalf("the daemon of %s holds no agent runs", p.name)
	}
	return runs
}

func (u *feedsUnsaved) launched(p *convertedProject, token claim.Token, generation uint64) taskway.Run {
	u.t.Helper()
	run := taskway.Run{Generation: generation, PodUID: feedsUnsavedPod}
	_, registry, _ := u.runs(p).held()
	if registry == nil {
		u.t.Fatalf("the daemon of %s orders no agent runs", p.name)
	}
	registry.Ordered(token, run)
	return run
}

func (u *feedsUnsaved) failing(since time.Time) *shimwire.LauncherUnsaved {
	return &shimwire.LauncherUnsaved{Since: since, Error: feedsUnsavedRefusal}
}

func (u *feedsUnsaved) tells(p *convertedProject, token claim.Token, run taskway.Run, unsaved *shimwire.LauncherUnsaved) {
	u.t.Helper()
	u.conns++
	conversation := "ses-" + string(token)
	u.runs(p).AgentStateTold(token, run.PodUID, u.conns, shimwire.LauncherChild{Generation: run.Generation,
		Agent: &shimwire.LauncherAgent{Session: conversation, Conversation: conversation, Unsaved: unsaved}})
}

func (u *feedsUnsaved) marked(p *convertedProject, what, source, event string) {
	u.t.Helper()
	testwait.Eventually(u.t, what, func() bool {
		var found bool
		err := p.rig.pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
			source, event).Scan(&found)
		return err == nil && found
	})
}

func (u *feedsUnsaved) kept(p *convertedProject, token claim.Token, run taskway.Run, since time.Time) {
	u.t.Helper()
	u.marked(p, fmt.Sprintf("the daemon to take the failure of %s since %s", token, since.Format(time.RFC3339)),
		unsavedBeganSource, unsavedEvent(unsavedRunPrefix(token, run), since))
}

func (u *feedsUnsaved) told(p *convertedProject, token claim.Token, run taskway.Run, since time.Time) {
	u.t.Helper()
	u.marked(p, fmt.Sprintf("the daemon to tell the failure of %s since %s", token, since.Format(time.RFC3339)),
		unsavedNoticeSource, unsavedEvent(unsavedRunPrefix(token, run), since))
}

func (u *feedsUnsaved) recovered(p *convertedProject, token claim.Token, run taskway.Run, since time.Time) {
	u.t.Helper()
	u.marked(p, fmt.Sprintf("the daemon to take that %s saves again", token),
		unsavedRecoveredSource, unsavedEvent(unsavedRunPrefix(token, run), since))
}

func (u *feedsUnsaved) settles(p *convertedProject) {
	u.t.Helper()
	testwait.Holds(time.Second, testwait.Poll, func() bool { return u.due(p) != 0 })
	u.delivered(p)
}

func (u *feedsUnsaved) due(p *convertedProject) int {
	u.t.Helper()
	var due int
	if err := p.rig.pool.QueryRow(context.Background(), `select count(*) from outbox where project = $1 and kind in ($2, $3)`,
		p.name, string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice)).Scan(&due); err != nil {
		u.t.Fatal(err)
	}
	return due
}

func (u *feedsUnsaved) delivered(p *convertedProject) {
	u.t.Helper()
	testwait.Eventually(u.t, "the outbox of "+p.name+" to send its notices", func() bool { return u.due(p) == 0 })
	sessions := []*convertedSession{p.architect}
	if p.controllerRun == nil {
		sessions = append(sessions, p.controller)
	}
	for _, session := range sessions {
		u.fence++
		marker := fmt.Sprintf("unsaved conversations: fence %d", u.fence)
		if status, body := u.s.listener.send(map[string]any{"target_session": session.session, "message": marker,
			"source": "agent", "source_session": idleRigSender, "idempotency_key": fmt.Sprintf("feeds-unsaved-fence-%d-%s", u.fence, session.session)}); status/100 != 2 {
			u.t.Fatalf("send %s the %s = %d %s", session.session, marker, status, body)
		}
		testwait.Eventually(u.t, session.session+" to be given the "+marker, func() bool { return len(session.eventsOf(marker)) == 1 })
	}
}

func (u *feedsUnsaved) ages(p *convertedProject) {
	u.t.Helper()
	if _, err := p.rig.pool.Exec(context.Background(), `update processed_events set processed_at = processed_at - interval '61 minutes'
		where source in ($1, $2)`, unsavedNoticeSource, unsavedControllerSource); err != nil {
		u.t.Fatal(err)
	}
}

func feedsUnsavedGiven(session *convertedSession, kind record.NoticeKind) []record.Notice {
	seen := map[string]bool{}
	var notices []record.Notice
	for _, frame := range session.frames() {
		var notice record.Notice
		if json.Unmarshal([]byte(frame.Payload), &notice) != nil || notice.Kind != kind || seen[frame.EventID] {
			continue
		}
		seen[frame.EventID] = true
		notices = append(notices, notice)
	}
	return notices
}

func (u *feedsUnsaved) architectGiven(p *convertedProject, token claim.Token) []string {
	var reasons []string
	for _, notice := range feedsUnsavedGiven(p.architect, record.MessageRefusedNotice) {
		if strings.Contains(notice.Reason, "(agent "+string(token)+")") {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}

func (u *feedsUnsaved) architectTold(when string, p *convertedProject, token claim.Token, want int, since ...time.Time) {
	u.t.Helper()
	reasons := u.architectGiven(p, token)
	if len(reasons) != want {
		u.t.Errorf("%s the architect of %s was given %d notices of the unsaved conversation of %s, want %d: %q", when, p.key, len(reasons), token, want, reasons)
		return
	}
	for i, reason := range reasons {
		for _, part := range []string{string(token), p.key, feedsUnsavedRefusal, since[i].Format(time.RFC3339)} {
			if !strings.Contains(reason, part) {
				u.t.Errorf("%s the architect of %s was given %q, want it to name %q", when, p.key, reason, part)
			}
		}
	}
}

func (u *feedsUnsaved) controllerTold(when string, p *convertedProject, agents ...claim.Token) {
	u.t.Helper()
	given := func() []record.Notice { return feedsUnsavedGiven(p.controller, record.ConversationsUnsavedNotice) }
	want := min(len(agents), 1)
	wait := 700 * time.Millisecond
	if want != 0 {
		wait = 10 * time.Second
	}
	testwait.Holds(wait, testwait.Poll, func() bool { return len(given()) > want || want != 0 && len(given()) == want })
	notices := given()
	if len(notices) != want {
		u.t.Errorf("%s the controller of %s was given %d notices of agents whose saves fail together, want %d: %+v", when, p.name, len(notices), want, notices)
		return
	}
	if want == 0 {
		return
	}
	reason := notices[0].Reason
	named := feedsUnsavedNamed(reason)
	for _, agent := range agents {
		if !slices.Contains(named, agent) {
			u.t.Errorf("%s the controller of %s was told %q, want it to name %q", when, p.name, reason, agent)
		}
	}
	for _, agent := range named {
		if !slices.Contains(agents, agent) {
			u.t.Errorf("%s the controller of %s was told %q, want it not to name %q", when, p.name, reason, agent)
		}
	}
	for _, part := range []string{fmt.Sprintf("The conversations of %d agents", len(agents)), feedsUnsavedRefusal} {
		if !strings.Contains(reason, part) {
			u.t.Errorf("%s the controller of %s was told %q, want it to say %q", when, p.name, reason, part)
		}
	}
}

func feedsUnsavedNamed(reason string) []claim.Token {
	_, list, _ := strings.Cut(reason, "since when its saves fail: ")
	list, _, _ = strings.Cut(list, ". The error of the last save")
	named := map[claim.Token]bool{}
	for item := range strings.SplitSeq(list, ", ") {
		if agent, _, ok := strings.Cut(item, "/"); ok {
			named[claim.Token(agent)] = true
		}
	}
	return slices.Sorted(maps.Keys(named))
}
