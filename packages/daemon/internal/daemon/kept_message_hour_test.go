package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const pastTheHour = 70 * time.Minute

var (
	answeredLimited = listenerAnswer{name: "429", status: http.StatusTooManyRequests, body: `{"error":"too many requests"}`}

	undecidedAnswers = []listenerAnswer{answeredUnsent, answeredUnconfirmed, answeredNot, answeredBusDown, answeredMaybe, answeredClaimUnread,
		answeredUnauthorized, answeredWrongHost, answeredLimited, answeredUnread}
)

func (r *servedRow) sentToTheListener(first listenerAnswer) *roleService {
	service := r.listener.answersAsRoleService(first)
	r.listener.holds(r.role, r.target)
	r.runner.notices = r.listener.publisher
	return service
}

func TestAKeptMessageEndsPastItsHourOnlyWithARefusal(t *testing.T) {
	t.Parallel()
	for _, name := range keptMessages {
		for _, answer := range undecidedAnswers {
			t.Run(name+", the listener's "+answer.name, func(t *testing.T) {
				t.Parallel()
				r := rowNamed(t, name).served(t, serviceSilent)
				service := r.sentToTheListener(answer)
				r.run(t, pastTheHour)
				if !r.waits(t) {
					t.Fatal("the message ended, want it to wait: the answer decides nothing")
				}
				service.holderTakes()
				r.run(t, 10*time.Minute)
				if taken := service.takenKeys(); len(taken) != 1 || r.waits(t) {
					t.Fatalf("the holder took the message under %v and it waits: %t; want one delivery and the row finished", taken, r.waits(t))
				}
				if comments := heldMessages(t, r.runner.pool); len(comments) != 0 {
					t.Fatalf("the issue has the comments %+v, want none for a message that arrived", comments)
				}
			})
		}

		const gone, refused = "no live session holds the role", "its last send was refused"
		for _, tc := range []struct {
			answer  listenerAnswer
			line    string
			refusal string
		}{
			{refusedUnclaimed, gone, ""},
			{refusedLapsed, gone, ""},
			{refusedGone, gone, ""},
			{refusedStopped, refused, "session_stopped"},
			{refusedLost, refused, "the record of this send ended"},
			{refusedCapability, refused, "does not advertise steer"},
			{refusedDenied, refused, "NATS denied the publish"},
			{refusedNoJSON404, refused, "404 page not found"},
			{refusedBare400, refused, "400 Bad Request"},
			{refusedBare413, refused, "413 Request Entity Too Large"},
		} {
			t.Run(name+", the listener's "+tc.answer.name, func(t *testing.T) {
				t.Parallel()
				r := rowNamed(t, name).served(t, serviceSilent)
				seen, service := watched(r), r.sentToTheListener(tc.answer)
				r.run(t, 50*time.Minute)
				if !r.waits(t) {
					t.Fatal("the message ended within its hour, want it to wait")
				}
				r.run(t, 20*time.Minute)
				r.wantEndedAtItsHour(t, seen, tc.line, tc.refusal)
				if taken, keys := service.takenKeys(), publishedKeys(r.listener); len(taken) != 0 || len(keys) != 2 || keys[0] == keys[1] {
					t.Fatalf("the message went out under %v and was taken under %v, want two refused sends under two keys", keys, taken)
				}
			})
		}
		for _, tc := range []struct {
			reply   rolestandin.Reply
			line    string
			refusal string
		}{
			{serviceUnclaimed(), gone, ""},
			{serviceGone(), gone, ""},
			{serviceMode(), refused, "forbidden_mode"},
			{serviceKeyTaken(), refused, "key_taken"},
		} {
			t.Run(name+", the role service's "+tc.reply.Name, func(t *testing.T) {
				t.Parallel()
				r := rowNamed(t, name).served(t, tc.reply)
				seen := watched(r)
				r.run(t, 50*time.Minute)
				if !r.waits(t) {
					t.Fatal("the message ended within its hour, want it to wait")
				}
				r.run(t, 20*time.Minute)
				r.wantEndedAtItsHour(t, seen, tc.line, tc.refusal)
			})
		}
	}
}

func TestAKeptMessageThatIsRefusedForWhatItHoldsIsDroppedAtAnyAge(t *testing.T) {
	t.Parallel()
	for _, name := range keptMessages {
		for _, after := range []time.Duration{5 * time.Minute, pastTheHour} {
			dropped := func(t *testing.T, r *servedRow, refuse func()) {
				t.Helper()
				seen := watched(r)
				r.run(t, 0)
				if !r.waits(t) {
					t.Fatal("the message ended, want it to wait: the answer decides nothing")
				}
				refuse()
				r.run(t, after)
				lines := loggedLines(t, seen.logs.String(), messageRefusedLine)
				if len(lines) != 1 || lines[0]["level"] != "ERROR" || r.waits(t) || strings.Contains(seen.logs.String(), "the hour after") {
					t.Fatalf("the message waits: %t, and the log is %s; want it dropped with one ERROR line and no word of its hour", r.waits(t), seen.logs.String())
				}
				if comments := heldMessages(t, r.runner.pool); len(comments) != 0 {
					t.Fatalf("the issue has the comments %+v, want none", comments)
				}
			}
			for _, answer := range []listenerAnswer{refusedMessage, refusedTooLarge} {
				t.Run(fmt.Sprintf("%s, after %s, the listener's %s", name, after, answer.name), func(t *testing.T) {
					t.Parallel()
					r := rowNamed(t, name).served(t, serviceSilent)
					service := r.sentToTheListener(answeredUnsent)
					dropped(t, r, func() { service.answer(answer) })
				})
			}
			t.Run(fmt.Sprintf("%s, after %s, the role service's %s", name, after, serviceTooLarge().Name), func(t *testing.T) {
				t.Parallel()
				r := rowNamed(t, name).served(t, serviceUnavailable())
				dropped(t, r, func() { r.service.Answers(serviceTooLarge()) })
			})
		}
	}
}

func (r *servedRow) wantEndedAtItsHour(t *testing.T, seen *watchedRecords, line, refusal string) {
	t.Helper()
	said, comments := seen.logs.String(), heldMessages(t, r.runner.pool)
	if r.waits(t) || !strings.Contains(said, " passed and no session of ") || !strings.Contains(said, refusal) {
		t.Fatalf("the message waits: %t, and the log is %s; want it ended with the line of its hour and %q", r.waits(t), said, refusal)
	}
	if r.kind == record.OutboxKindHookPrompt {
		if len(comments) != 1 {
			t.Fatalf("the issue has the comments %+v, want one", comments)
		}
		why := "the hour after the hook fired passed and no session of the implementer took it"
		if refusal != "" {
			why += "; its last send was refused"
		}
		requireSays(t, comments[0].body, why+". No session of the implementer received its words.")
		return
	}
	if len(comments) != 0 || !strings.Contains(said, "finished undelivered: "+line) {
		t.Fatalf("the issue has the comments %+v and the log is %s; want no comment and the line %q", comments, said, line)
	}
}

func TestTheAlertForAMessageWithoutADecisionFollowsTheMessage(t *testing.T) {
	t.Parallel()
	const undecided = record.FaultUndecided
	t.Run("messages to two roles", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, keptHookPrompt).served(t, serviceSilent)
		a := r.alerting(t)
		toTheTester := firedHook
		toTheTester.Role, toTheTester.Hook, toTheTester.Prompt = claim.RoleTester, "tester-loop", "Run the failing case first."
		hookRowMadeAt(t, r.runner, r.runner.pool, toTheTester, a.start.Add(-10*time.Minute))
		a.at(time.Minute)
		r.service.Answers(serviceBroken)
		a.at(10 * time.Minute)
		a.wantOpened("within 15 minutes of both", 0)
		a.at(17 * time.Minute)
		a.at(2 * time.Hour)
		a.wantUndecided("past 15 minutes of both", 2, r.role, "error_500", time.Minute)
		failedClaim(t, r.runner.supervisor, claim.RoleTester)
		a.at(3 * time.Hour)
		if left := rowsOf(t, r.runner.pool, record.OutboxKindHookPrompt); left != 1 || !r.waits(t) {
			t.Fatalf("UNKNOWN: %d prompts are left and the implementer's waits: %t; want the implementer's alone", left, r.waits(t))
		}
		a.wantStillOpen("while one of the two still waits", undecided)
		r.service.Answers(rolestandin.Delivers("ses_live", 0))
		a.at(5 * time.Hour)
		a.wantClosed("once neither waits", undecided)
		a.wantOpened("from the first message to the last", 1)
	})

	started := func(t *testing.T) (*servedRow, *alertRig, *heldClock, *supervise.Machine) {
		t.Helper()
		r := rowNamed(t, keptHookPrompt).served(t, serviceUnavailable())
		clock := &heldClock{at: time.Now().UTC()}
		r.runner.supervisor.deps.Clock, r.runner.supervisor.deps.WakePace = clock, parkedFor(clock, 66*time.Minute)
		machine := recordedQueuedClaim(t, r.runner, claim.RoleImplementer)
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(62 * time.Minute)
		a.wantOpened("past 15 minutes", 1)
		clock.advance(65 * time.Minute)
		if err := machine.Handle(t.Context(), supervise.RequestSpawn{Claim: machine.Claim().Token}); err != nil && !wait.OnlyRoutine(err) {
			t.Fatalf("start the implementer: %v", err)
		}
		if _, parked := parkedLaunch(machine.View()); !parked {
			t.Fatalf("UNKNOWN: the implementer is %+v, want its start held by the wake pacing", machine.View())
		}
		return r, a, clock, machine
	}

	t.Run("while the start of the role is held", func(t *testing.T) {
		t.Parallel()
		r, a, _, _ := started(t)
		before := len(r.service.Keys())
		a.at(100 * time.Minute)
		if now := len(r.service.Keys()); now != before || !strings.Contains(r.lastError(t), "which the wake pacing holds") {
			t.Fatalf("UNKNOWN: %d sends after %d, and the row says %q; want an attempt that waits for the start and asks nobody", now, before, r.lastError(t))
		}
		a.wantClosed("while the message waits for the start of its role and for no answer", undecided)
		a.at(3 * time.Hour)
		a.wantOpened("long after the start was held", 1)
	})

	t.Run("after the role is started again", func(t *testing.T) {
		t.Parallel()
		r, a, clock, machine := started(t)
		turn := machine.View().WakeWaiting.At
		clock.advance(turn.Sub(clock.Now()))
		if fired := clock.fireAt(turn); fired != 1 {
			t.Fatalf("UNKNOWN: %d timers fired at the turn of the start, want one", fired)
		}
		registeredLaunchOn(t, r.runner, machine, machine.Claim().Session)
		before := len(r.service.Keys())
		a.at(100 * time.Minute)
		if now := len(r.service.Keys()); now != before+1 || !r.waits(t) {
			t.Fatalf("UNKNOWN: %d sends after %d, and the message waits: %t; want one more send without a decision", now, before, r.waits(t))
		}
		a.wantStillOpen("within the hour of the new start", undecided)
		a.at(3 * time.Hour)
		a.at(4 * time.Hour)
		a.wantOpened("past the hour of the new start", 1)
		r.service.Answers(rolestandin.Delivers("ses_live", 0))
		a.at(6 * time.Hour)
		if r.waits(t) {
			t.Fatal("the message waits, want it delivered")
		}
		a.wantClosed("once the message is through", undecided)
		a.wantOpened("from the first attempt to the delivery", 1)
	})

	t.Run("an attempt that fails in the daemon", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, keptHookPrompt).served(t, serviceSilent)
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(62 * time.Minute)
		a.wantOpened("past 15 minutes", 1)
		records, asked := a.runner.records, len(r.service.Keys())
		a.runner.records = unreadRetros{records}
		a.at(70 * time.Minute)
		if sent := len(r.service.Keys()); sent != asked || !strings.Contains(r.lastError(t), "the store did not answer") {
			t.Fatalf("UNKNOWN: the message went out %d times after %d, and its last error is %q; want an attempt that asks nobody", sent, asked, r.lastError(t))
		}
		a.wantStillOpen("after an attempt that asks nobody", undecided)
		a.runner.records = records
		a.at(80 * time.Minute)
		if a.wantOpened("after an attempt that got no answer", 1); !r.waits(t) {
			t.Fatal("the message ended, want it to wait")
		}
	})
}

func TestAMessageWhoseAttemptGotNoDecisionEndsWithNoWordOfItsDelivery(t *testing.T) {
	t.Parallel()
	const known, notKnown = "received its words", "does not know whether its words reached a session"
	for _, tc := range []struct {
		name string
		to   []string
		then func(*testing.T, *servedRow, *roleService)
	}{
		{name: "then a refusal past the hour", to: keptMessages, then: func(t *testing.T, r *servedRow, listener *roleService) {
			listener.answer(refusedCapability)
			r.run(t, pastTheHour)
		}},
		{name: "then two refusals", to: keptMessages, then: func(t *testing.T, r *servedRow, listener *roleService) {
			listener.answer(refusedCapability)
			r.run(t, 5*time.Minute)
			r.run(t, pastTheHour)
		}},
		{name: "then the issue leaves the workflow", to: keptMessages, then: func(t *testing.T, r *servedRow, _ *roleService) {
			r.issueBecomes(t, func(issue *record.Issue) { issue.Status, issue.DispatchStatus = "backlog", "backlog" })
			r.run(t, 5*time.Minute)
		}},
		{name: "then its role finishes a new run", to: []string{keptHookPrompt}, then: func(t *testing.T, r *servedRow, _ *roleService) {
			finishesANewRun(t, r)
			r.run(t, 5*time.Minute)
		}},
		{name: "then its role's claim fails", to: []string{keptHookPrompt}, then: func(t *testing.T, r *servedRow, _ *roleService) {
			failedClaim(t, r.runner.supervisor, claim.RoleImplementer)
			r.run(t, 5*time.Minute)
		}},
		{name: "after it a restart that forgets nothing, then two refusals", to: keptMessages, then: func(t *testing.T, r *servedRow, listener *roleService) {
			listener.answer(refusedCapability)
			r.run(t, 5*time.Minute)
			r.runner = restarted(r.runner)
			r.runner.sendAlerts = r.alerting(t).alerts
			r.runner.watchSendFaults(t.Context())
			r.run(t, pastTheHour)
		}},
		{name: "after it a fault of an older daemon, which the restart drops, then a refusal", to: keptMessages, then: func(t *testing.T, r *servedRow, listener *roleService) {
			listener.answer(refusedCapability)
			r.run(t, 5*time.Minute)
			if _, err := r.runner.pool.Exec(t.Context(), `update outbox set send_fault = send_fault || jsonb_build_object('fault', 'overdue', 'role', $2::text, 'answer', 'no_answer', 'since', now()) where id = $1`, r.id, r.role); err != nil {
				t.Fatal(err)
			}
			r.runner = restarted(r.runner)
			r.runner.sendAlerts = r.alerting(t).alerts
			r.runner.watchSendFaults(t.Context())
			var fault string
			if err := r.runner.pool.QueryRow(t.Context(), `select coalesce(send_fault->>'fault', '') from outbox where id = $1`, r.id).Scan(&fault); err != nil || fault != "" {
				t.Fatalf("UNKNOWN: the row still waits for %q (%v), want the fault of the older daemon dropped", fault, err)
			}
			r.run(t, pastTheHour)
		}},
	} {
		for _, name := range tc.to {
			t.Run(name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				r := rowNamed(t, name).served(t, serviceSilent)
				seen, listener := watched(r), r.sentToTheListener(answeredNot)
				r.run(t, 0)
				tc.then(t, r, listener)
				said, comments := seen.logs.String(), heldMessages(t, r.runner.pool)
				if r.waits(t) || !strings.Contains(said, "finished with no word whether it was delivered") || strings.Contains(said, "finished undelivered") {
					t.Fatalf("the message waits: %t, and the log is %s; want it ended with no word whether it was delivered", r.waits(t), said)
				}
				if name != keptHookPrompt {
					return
				}
				if len(comments) != 1 || strings.Contains(comments[0].body, known) || strings.Contains(comments[0].body, "not delivered") {
					t.Fatalf("the issue has the comments %+v, want one that does not say that nobody received the words", comments)
				}
				requireSays(t, comments[0].body, notKnown, firedHook.Prompt)
				var notice string
				if err := r.runner.pool.QueryRow(t.Context(), `select payload->>'reason' from outbox where issue = 'LEGION-208' and kind = $1 and payload->>'kind' = $2`,
					string(record.OutboxKindNotice), record.HookPromptUndeliveredNotice).Scan(&notice); err != nil {
					t.Fatalf("read the architect's notice: %v", err)
				}
				if !strings.Contains(notice, notKnown) || strings.Contains(notice, "not delivered") {
					t.Fatalf("the architect's notice says %q, want it to say that the outcome is not known", notice)
				}
			})
		}
	}

	t.Run("a delivered message whose row is not finished when its work ends", func(t *testing.T) {
		t.Parallel()
		for _, name := range keptMessages {
			r := rowNamed(t, name).served(t, serviceSilent)
			seen, listener := watched(r), r.sentToTheListener(answeredTaken)
			listener.holderTakes()
			r.runner.failFinish = func(record.OutboxRow) error { return errors.New("the store did not answer") }
			r.run(t, 0)
			if taken := listener.takenKeys(); len(taken) != 1 || !r.waits(t) {
				t.Fatalf("UNKNOWN: %s was taken under %v and waits: %t; want one delivery and the row still there", name, taken, r.waits(t))
			}
			r.runner = restarted(r.runner)
			r.issueBecomes(t, func(issue *record.Issue) { issue.Status, issue.DispatchStatus = "backlog", "backlog" })
			r.run(t, pastTheHour)
			if said, comments := seen.logs.String(), heldMessages(t, r.runner.pool); r.waits(t) || len(listener.takenKeys()) != 1 || len(comments) != 0 || strings.Contains(said, "finished undelivered") {
				t.Fatalf("%s was taken under %v and waits: %t, with the comments %+v and the log %s; want one delivery and no word of an end without it",
					name, listener.takenKeys(), r.waits(t), comments, said)
			}
		}
	})
}

type unreadRetros struct{ record.Store }

func (unreadRetros) NewestRunRetro(context.Context, pgx.Tx, string) (*record.RunRetro, error) {
	return nil, errors.New("the store did not answer")
}
