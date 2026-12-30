package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/record"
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
				if taken := service.takenKeys(); len(taken) != 0 || len(r.listener.publishes()) != 2 {
					t.Fatalf("the message went out %d times and was taken under %v, want two refused sends", len(r.listener.publishes()), taken)
				}
			})
		}
		for _, tc := range []struct {
			reply   rolestandin.Reply
			line    string
			refusal string
		}{
			{serviceUnclaimed, gone, ""},
			{serviceGone, gone, ""},
			{serviceMode, refused, "forbidden_mode"},
			{serviceKeyTaken, refused, "key_taken"},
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

func TestAMessagePastItsHourThatTheListenerDecidesNothingAboutOpensOneAlert(t *testing.T) {
	t.Parallel()
	onTheListener := func(t *testing.T, r *servedRow) *alertRig {
		t.Helper()
		a := r.alerting(t)
		a.runner.notices = r.runner.notices
		return a
	}
	stored := func(t *testing.T, a *alertRig) {
		t.Helper()
		if err := a.alerts.Load(t.Context(), fleetAlertLines{st: outboxTreeStore(t, a.runner.pool), project: "LEGION"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range keptMessages {
		for _, tc := range []struct {
			answer listenerAnswer
			word   string
		}{{answeredUnsent, "delivery_failed"}, {answeredNot, "no_answer"}, {answeredBusDown, "error_503"}} {
			t.Run(name+", "+tc.answer.name, func(t *testing.T) {
				t.Parallel()
				r := rowNamed(t, name).served(t, serviceSilent)
				service := r.sentToTheListener(tc.answer)
				a := onTheListener(t, r)
				stored(t, a)
				a.at(time.Minute)
				a.at(50 * time.Minute)
				a.wantOpened("within the hour", 0)
				a.at(62 * time.Minute)
				a.at(2 * time.Hour)
				a.wantOpened("past the hour", 1)
				line := a.opened()[0]
				if line["case"] != "role_send_overdue" || line["roles"] != 1.0 || line["oldestRole"] != r.role || line["lastAnswer"] != tc.word || strings.Contains(line["msg"].(string), "role service") {
					t.Fatalf("the alert is %v, want one of the listener's for %s with the answer %s", line, r.role, tc.word)
				}
				a.alerts.Wait()

				again := onTheListener(t, r)
				again.start = a.start
				stored(t, again)
				again.at(150 * time.Minute)
				again.at(200 * time.Minute)
				again.wantOpened("after a restart", 0)
				service.holderTakes()
				again.at(260 * time.Minute)
				if r.waits(t) || len(service.takenKeys()) != 1 {
					t.Fatalf("the message waits: %t, taken under %v; want one delivery", r.waits(t), service.takenKeys())
				}
				again.wantClosed("once the message is through", record.FaultOverdue)
			})
		}
	}

	t.Run("an attempt that fails in the daemon", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, keptHookPrompt).served(t, serviceSilent)
		r.sentToTheListener(answeredUnsent)
		a := onTheListener(t, r)
		a.at(time.Minute)
		a.at(62 * time.Minute)
		a.wantOpened("past the hour", 1)
		records, asked := a.runner.records, len(r.listener.publishes())
		a.runner.records = unreadRetros{records}
		a.at(70 * time.Minute)
		if sent := len(r.listener.publishes()); sent != asked || !strings.Contains(r.lastError(t), "the store did not answer") {
			t.Fatalf("UNKNOWN: the message went out %d times after %d, and its last error is %q; want an attempt that asks nobody", sent, asked, r.lastError(t))
		}
		a.runner.records = records
		a.at(80 * time.Minute)
		if a.wantOpened("after an attempt that got no answer", 1); !r.waits(t) {
			t.Fatal("the message ended, want it to wait")
		}
	})

	t.Run("a restart with the role service", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, keptHookPrompt).served(t, serviceSilent)
		service := r.service.Client()
		r.sentToTheListener(answeredUnsent)
		a := onTheListener(t, r)
		stored(t, a)
		a.at(time.Minute)
		a.at(62 * time.Minute)
		a.wantOpened("past the hour", 1)
		a.alerts.Wait()

		again := r.alerting(t)
		again.start, again.runner.notices = a.start, service
		stored(t, again)
		again.at(65 * time.Minute)
		again.wantClosed("once the message goes to the role service", record.FaultOverdue)
	})

	t.Run("messages of the other kinds", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"a role message", "a controller's notice"} {
			r := rowNamed(t, name).served(t, serviceSilent)
			r.sentToTheListener(answeredUnsent)
			a := onTheListener(t, r)
			a.at(time.Minute)
			a.at(2 * time.Hour)
			a.at(5 * time.Hour)
			if a.wantOpened(name, 0); !r.waits(t) {
				t.Fatalf("UNKNOWN: %s ended, so it raises no alert for another reason", name)
			}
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
