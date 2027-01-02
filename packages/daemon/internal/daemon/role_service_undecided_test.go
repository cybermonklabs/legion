package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/phase"
=======
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (a *alertRig) wantUndecided(when string, roles int, oldest, answer string, since time.Duration) {
	a.t.Helper()
	a.wantOpened(when, 1)
	line, want := a.opened()[0], map[string]any{"case": "role_send_undecided", "roles": float64(roles), "oldestRole": oldest, "lastAnswer": answer,
		"waitingSince": a.start.Add(since).UTC().Format(time.RFC3339)}
	for name, value := range want {
		if line[name] != value {
			a.t.Fatalf("%s the alert has %s %v, want %v: %v", when, name, line[name], value, line)
		}
	}
}

type lineForgottenLate struct {
	open  []fleetalert.Line
	tried int
}

func (l *lineForgottenLate) OpenLines(context.Context) ([]fleetalert.Line, error) {
	return slices.Clone(l.open), nil
}

func (l *lineForgottenLate) PutLine(context.Context, fleetalert.Line) error { return nil }

func (l *lineForgottenLate) DeleteLine(_ context.Context, line fleetalert.Line) error {
	l.tried++
	if l.tried == 1 {
		return errors.New("the store does not answer")
	}
	l.open = slices.DeleteFunc(l.open, func(open fleetalert.Line) bool { return open == line })
	return nil
}

func TestAMessageWithoutADecisionOpensOneAlert(t *testing.T) {
	t.Parallel()
	const undecided = record.FaultUndecided
	forOneSession := func(t *testing.T, reply rolestandin.Reply) *servedRow {
		t.Helper()
		return rowNamed(t, "a merge-conflict notice").served(t, reply)
	}
	// The controller gets no automatic notice, but a message someone sends to its role still
	// goes out, and it asks no question about the role's holder before its send.
	toTheController := func(t *testing.T, r *servedRow) {
		t.Helper()
		registerProjectControllerAs(t, r.runner.pool.Config().ConnString(), "legion", "ses_controller")
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		r.service.Holds(legionController, "ses_controller", notify.StateLive, 0)
		enqueueOutbox(t, r.runner.pool, r.runner.records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"}, time.Now()))
=======
		r.service.holds("legion-legion-controller", "ses_controller", 0)
		enqueueOutbox(t, r.runner.pool, r.runner.records, mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "legion-legion-controller", Body: "LEGION-2 waits for its planner"}, time.Now()))
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}

	for _, tc := range []struct {
		name   string
		reply  rolestandin.Reply
		asked  func(*rolestandin.Service)
		answer string
		roles  int
	}{
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		{name: "the question who holds the role gets unavailable", reply: serviceStored(), answer: "unavailable",
			asked: func(s *rolestandin.Service) { s.AnswersEachQuestion(leaseUnavailable) }},
		{name: "the question who holds the role gets no answer", reply: serviceStored(), answer: "no_answer",
			asked: func(s *rolestandin.Service) { s.Mute(true) }},
		{name: "the question who holds the role gets an answer that cannot be read", reply: serviceStored(), answer: "unreadable",
			asked: func(s *rolestandin.Service) { s.BreaksEachQuestion(rolestandin.Reply{Unheard: true}) }},
		{name: "the send gets no answer", reply: serviceSilent, answer: "no_answer"},
		{name: "the send gets unavailable", reply: serviceUnavailable(), answer: "unavailable"},
		{name: "the send gets the error 500", reply: serviceBroken, answer: "error_500"},
		{name: "the send gets an answer that cannot be read", reply: serviceGarbled(), answer: "unreadable"},
=======
		{name: "the question who holds the role gets unavailable", reply: serviceStored, answer: "unavailable",
			asked: "unavailable", roles: 1},
		{name: "the question who holds the role gets no answer", reply: serviceStored, answer: "no_answer",
			asked: notify.AnswerNone, roles: 1},
		{name: "the send gets no answer", reply: serviceSilent, answer: "no_answer", roles: 2},
		{name: "the send gets unavailable", reply: serviceUnavailable, answer: "unavailable", roles: 2},
		{name: "the send gets the error 500", reply: serviceBroken, answer: "error_500", roles: 2},
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := forOneSession(t, tc.reply)
			if tc.asked != nil {
				tc.asked(r.service)
			}
			a := r.alerting(t)
			a.at(time.Minute)
			toTheController(t, r)
			a.at(6 * time.Minute)
			a.at(15 * time.Minute)
			a.wantOpened("after 14 minutes", 0)
			a.at(17 * time.Minute)
			a.at(70 * time.Minute)
			a.wantUndecided("after 16 minutes", tc.roles, r.role, tc.answer, time.Minute)

			r.service.Mute(false)
			r.service.AnswersEachQuestion(nil)
			r.service.BreaksEachQuestion(rolestandin.Reply{})
			r.service.Answers(serviceUnclaimed())
			a.at(80 * time.Minute)
			a.wantClosed("once the service decides", undecided)
			a.at(5 * time.Hour)
			a.wantOpened("while the conflict notice waits for a holder", 1)
			if !r.waits(t) {
				t.Fatal("the message for one certain session ended, want it to wait for its holder")
			}
		})
	}

	t.Run("another answer that decides nothing", func(t *testing.T) {
		t.Parallel()
		r := forOneSession(t, serviceUnavailable())
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(6 * time.Minute)
		r.service.Answers(serviceSilent)
		a.at(12 * time.Minute)
		a.at(15 * time.Minute)
		a.wantOpened("14 minutes after the first answer", 0)
		a.at(17 * time.Minute)
		a.wantUndecided("16 minutes after the first answer", 1, r.role, "no_answer", time.Minute)
	})

	t.Run("a restart within the 15 minutes", func(t *testing.T) {
		t.Parallel()
		r := forOneSession(t, serviceSilent)
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(10 * time.Minute)
		again := r.alerting(t)
		again.start = a.start
		again.at(15 * time.Minute)
		again.wantOpened("14 minutes after the first send", 0)
		again.at(17 * time.Minute)
		again.wantUndecided("16 minutes after the first send", 1, r.role, "no_answer", time.Minute)
	})

	t.Run("a fault of the setup before it stays, and one after it takes its place", func(t *testing.T) {
		t.Parallel()
		r := forOneSession(t, serviceCaller())
		a := r.alerting(t)
		a.at(time.Minute)
		r.service.Answers(serviceSilent)
		a.at(20 * time.Minute)
		a.at(50 * time.Minute)
		a.wantOpened("while the setup fault stands", 0)
		a.at(62 * time.Minute)
		a.wantOpened("an hour after the setup fault", 1)
		if line := a.opened()[0]; line["fault"] != notify.FaultCaller {
			t.Fatalf("the alert is %v, want the one for %s", line, notify.FaultCaller)
		}

		r.service.Answers(serviceUnclaimed())
		a.at(70 * time.Minute)
		a.wantClosed("once the service decides", notify.FaultCaller)
		r.service.Answers(serviceSilent)
		a.at(80 * time.Minute)
		a.at(96 * time.Minute)
		a.wantOpened("16 minutes after the first send without an answer", 2)
		r.service.Answers(serviceCaller())
		a.at(110 * time.Minute)
		a.wantClosed("once the message waits for the setup", undecided)
		a.at(165 * time.Minute)
		a.wantOpened("55 minutes after the setup fault", 2)
		a.at(171 * time.Minute)
		a.wantOpened("61 minutes after the setup fault", 3)
	})

	t.Run("a project release that holds the message", func(t *testing.T) {
		t.Parallel()
		r := forOneSession(t, serviceUnavailable())
		a := r.alerting(t)
		a.at(time.Minute)
		sends := len(r.service.Sends())
		a.runner.release = releasedMark(t)
		a.at(6 * time.Minute)
		a.at(40 * time.Minute)
		if again := len(r.service.Sends()) - sends; again != 0 || sends != 1 || !r.waits(t) {
			t.Fatalf("UNKNOWN: %d sends, then %d while the release holds, and the row waits: %t; want one, none and the row waiting", sends, again, r.waits(t))
		}
		a.wantOpened("while the release holds the message", 0)
	})

	t.Run("an alert whose line the store does not forget at once, on the listener's side", func(t *testing.T) {
		t.Parallel()
		lines := &lineForgottenLate{open: []fleetalert.Line{{Word: fleetalert.SendUndecided.Word}}}
		alerts := fleetalert.New(quietLogger(), "LEGION")
		if err := alerts.Load(t.Context(), lines); err != nil {
			t.Fatal(err)
		}
		runner := &outbox{pool: isolatedOutboxPool(t), records: record.NewStore(), dispatchProject: "LEGION", notices: newListenerStandIn(t, 0, "").publisher,
			sendAlerts: alerts, log: quietLogger(), now: time.Now}
		for range 2 {
			runner.watchSendFaults(t.Context())
			alerts.Wait()
		}
		if lines.tried != 2 || len(lines.open) != 0 {
			t.Fatalf("after two sweeps the store was asked %d times to forget the line and holds %v, want it forgotten at the second", lines.tried, lines.open)
		}
	})

	t.Run("a start that sends to the listener", func(t *testing.T) {
		t.Parallel()
		r := forOneSession(t, serviceSilent)
		a := r.alerting(t)
		a.at(time.Minute)
		listener := newListenerStandIn(t, 0, "")
		listener.answersAsRoleService(refusedUnclaimed)
		listener.holds(r.role, r.target)
		back := r.alerting(t)
		back.start, back.runner.notices = a.start, listener.publisher
		back.runner.now = func() time.Time { return a.start.Add(20 * time.Minute) }
		back.runner.sweep(t.Context())
		back.at(40 * time.Minute)
		back.wantOpened(fmt.Sprintf("while the listener serves %s", r.role), 0)
		back.wantClosed("while the listener serves", undecided)
	})
}
