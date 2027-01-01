package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestTheSameMessageGoesOutAgain holds the three cases in which the daemon publishes the message of a launch again. Its key
// stays, so Envoy gives it only to an agent that it did not reach.
func TestTheSameMessageGoesOutAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before func(*taskNoticeRig)
		again  func(*testing.T, *taskNoticeRig) *taskNoticeRig
	}{
		"the publish failed": {before: func(r *taskNoticeRig) {
			send := r.notices.send
			r.notices.send = func(ctx context.Context, m notify.Message) error {
				return errors.Join(send(ctx, m), errors.New("the listener did not answer"))
			}
		}, again: func(_ *testing.T, r *taskNoticeRig) *taskNoticeRig {
			r.passes(taskNoticeRetry - taskNoticePace)
			r.notices.send = func(_ context.Context, m notify.Message) error {
				r.sent = append(r.sent, m)
				return nil
			}
			return r
		}},
		"the daemon starts": {again: func(t *testing.T, r *taskNoticeRig) *taskNoticeRig {
			t.Helper()
			next := newNoticeRigOf(t)
			next.at, next.sent, next.authority = r.at.Add(time.Second), r.sent, r.authority
			next.notices.authority = r.authority
			return next
		}},
		"a pause of the project ends": {again: func(t *testing.T, r *taskNoticeRig) *taskNoticeRig {
			t.Helper()
			r.takes(t, intake.ProjectResumed{Pause: 1})
			return r
		}},
	} {
		for _, read := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", and the agent has read its task"}[read], func(t *testing.T) {
				t.Parallel()
				rig := newNoticeRigOf(t)
				if c.before != nil {
					c.before(rig)
				}
				rig.pass()
				if len(rig.sent) != 1 {
					t.Fatalf("UNKNOWN: the daemon sent %d notices before this case, want one", len(rig.sent))
				}
				rig.at = rig.at.Add(taskNoticePace)
				rig = c.again(t, rig)
				rig.authority.textRead = read
				rig.passes(6 * time.Hour)
				want := 2
				if read {
					want = 1
				}
				if len(rig.sent) != want || rig.sent[0].IdempotencyKey != rig.sent[len(rig.sent)-1].IdempotencyKey {
					t.Fatalf("the daemon sent %+v, want %d, each with the same key", rig.sent, want)
				}
			})
		}
	}
}

// unknownToEnvoy is an Envoy that refuses a message to a session it does not know, before it keeps the message's key, and
// that gives a message whose key it keeps to nobody a second time.
type unknownToEnvoy struct {
	knows     bool
	kept      map[string]bool
	sends     int
	took      int
	delivered int
	// during runs once, while a send is out: Envoy has decided on it, and the daemon has no answer yet.
	during func()
}

func (e *unknownToEnvoy) send(_ context.Context, m notify.Message) error {
	e.sends++
	knows := e.knows
	if during := e.during; during != nil {
		e.during = nil
		during()
	}
	if !knows {
		return errors.New("listener returned 404 Not Found: no live session " + m.Target)
	}
	e.took++
	if !e.kept[m.IdempotencyKey] {
		e.kept[m.IdempotencyKey] = true
		e.delivered++
	}
	return nil
}

// TestAnAgentWhoseSessionEnvoyDidNotKnowHearsOfItsTaskOnce: the daemon knows the session of a launch before the agent
// registers it, so the first message can go out too early.
func TestAnAgentWhoseSessionEnvoyDidNotKnowHearsOfItsTaskOnce(t *testing.T) {
	t.Parallel()
	restarted := func(t *testing.T, r *taskNoticeRig, send func(context.Context, notify.Message) error) *taskNoticeRig {
		t.Helper()
		next := newNoticeRigOf(t)
		next.at, next.notices.send, next.notices.log = r.at.Add(time.Second), send, r.notices.log
		return next
	}
	for name, c := range map[string]struct {
		// first sets what comes before the first send and while it is out.
		first  func(*taskNoticeRig, *unknownToEnvoy)
		then   func(*testing.T, *taskNoticeRig, *unknownToEnvoy) *taskNoticeRig
		within time.Duration
		cause  string
	}{
		"the session registers": {then: func(_ *testing.T, r *taskNoticeRig, e *unknownToEnvoy) *taskNoticeRig {
			e.knows = true
			r.notices.registered(r.token)
			return r
		}, within: taskNoticePace, cause: "the session registered"},
		"the daemon starts again, and then the session registers": {then: func(t *testing.T, r *taskNoticeRig, e *unknownToEnvoy) *taskNoticeRig {
			r = restarted(t, r, e.send)
			r.pass()
			e.knows = true
			r.notices.registered(r.token)
			return r
		}, within: taskNoticePace, cause: "the session registered"},
		"the session registers, and then the daemon starts again": {then: func(t *testing.T, r *taskNoticeRig, e *unknownToEnvoy) *taskNoticeRig {
			e.knows = true
			r.notices.registered(r.token)
			return restarted(t, r, e.send)
		}, cause: "the daemon has not sent it since it started"},
		"the session registers, and Envoy does not know it for a minute more": {then: func(_ *testing.T, r *taskNoticeRig, e *unknownToEnvoy) *taskNoticeRig {
			r.notices.registered(r.token)
			r.passes(time.Minute)
			e.knows = true
			return r
		}, within: taskNoticeRetry, cause: "the send before it failed"},
		"the session registers while a send is out that Envoy refuses": {first: func(r *taskNoticeRig, e *unknownToEnvoy) {
			e.during = func() {
				e.knows = true
				r.notices.registered(r.token)
			}
		}, within: taskNoticePace, cause: "the session registered"},
		"the session registers while a send is out that Envoy takes": {first: func(r *taskNoticeRig, e *unknownToEnvoy) {
			e.knows, e.during = true, func() { r.notices.registered(r.token) }
		}, within: taskNoticeRetry, cause: "the daemon has not sent it since it started"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, envoy, logs := newNoticeRigOf(t), &unknownToEnvoy{kept: map[string]bool{}}, &syncBuffer{}
			rig.notices.send, rig.notices.log = envoy.send, slog.New(slog.NewTextHandler(logs, nil))
			if c.first != nil {
				c.first(rig, envoy)
			}
			rig.pass()
			rig.at = rig.at.Add(1400 * time.Millisecond)
			if c.then != nil {
				rig = c.then(t, rig, envoy)
			}
			rig.passes(c.within + 1)
			if envoy.delivered != 1 {
				t.Fatalf("the agent heard of its task %d times within %s, want once", envoy.delivered, c.within)
			}
			if line := `launch=1 cause="` + c.cause + `"`; !strings.Contains(logs.String(), line) || !strings.Contains(logs.String(), "session="+startTaskSession) {
				t.Errorf("the log does not say what told the agent, want %s of session %s:\n%s", line, startTaskSession, logs)
			}
			if lines := strings.Count(logs.String(), "told an agent that its task waits"); envoy.took != 1 || lines != 1 {
				t.Errorf("Envoy took %d sends, and the log has %d lines for them, want one and one:\n%s", envoy.took, lines, logs)
			}
			sends := envoy.sends
			rig.notices.registered(rig.token)
			rig.passes(6 * time.Hour)
			if envoy.sends != sends {
				t.Errorf("a registration after Envoy took the message, and six hours, brought %d more sends, want none", envoy.sends-sends)
			}
		})
	}
}

// The read of Dispatch before a send puts the time of a try behind the tick of its pass, so the tick one pace later comes
// before the notice is due again.
func TestTheLoopLooksWhenARefusedNoticeIsDueAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, envoy := newNoticeRigOf(t), &unknownToEnvoy{kept: map[string]bool{}}
		rig.notices.now, rig.notices.send = time.Now, envoy.send
		rig.notices.hold = func(context.Context, string) (taskWorkHold, error) {
			time.Sleep(200 * time.Millisecond)
			return taskWorkFree, nil
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go rig.notices.run(ctx)
		time.Sleep(taskNoticePace + time.Second)
		synctest.Wait()
		if envoy.sends != 1 {
			t.Fatalf("UNKNOWN: %d sends before the registration, want one", envoy.sends)
		}
		envoy.knows = true
		rig.notices.registered(rig.token)
		time.Sleep(taskNoticePace)
		synctest.Wait()
		if envoy.delivered != 1 {
			t.Fatalf("the agent heard of its task %d times within %s of its registration, after %d sends, want once", envoy.delivered, taskNoticePace, envoy.sends)
		}
	})
}

func TestARefusedTaskNoticeWaitsAndLetsTheOtherLaunchHaveItsTurn(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	second := first
	second.Launch, second.BindingID = 2, "binding-2"
	rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{first, second})
	rig.authority.current = []store.SavedTaskLaunch{first, second}
	var sent []notify.Message
	refused := true
	rig.notices.send = func(_ context.Context, message notify.Message) error {
		sent = append(sent, message)
		if refused {
			return errors.New("the target session is not live")
		}
		return nil
	}
	rig.pass()
	if len(sent) != 2 {
		t.Fatalf("one refused notice allowed %d launches their turn, want both", len(sent))
	}
	rig.at = rig.at.Add(taskNoticePace)
	rig.pass()
	if len(sent) != 2 || rig.authority.asked != 2 {
		t.Fatalf("the sender was asked %d times and Dispatch %d before the next notice was due", len(sent), rig.authority.asked)
	}
	refused = false
	rig.at = rig.at.Add(taskNoticeRetry)
	rig.pass()
	if len(sent) != 4 {
		t.Fatalf("the refused notices were never tried again: %d sends", len(sent))
	}
}
