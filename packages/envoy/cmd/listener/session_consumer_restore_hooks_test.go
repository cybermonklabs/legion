//go:build testhooks

package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type sessionUnderARestart struct {
	id          string
	restarting  *relayRig
	other       *sessionConsumerRig
	asked, held uint64
}

func newSessionUnderARestart(t *testing.T, sessionID string) sessionUnderARestart {
	t.Helper()
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	restarting := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	restarting.relays.clock = clocktest.WithNow(clocktest.New(time.Unix(0, 0)), time.Now)
	other := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)

	agent := contracts.LegacyAgentSubject(sessionID)
	restarting.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	restarting.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	confirmed := restarting.store(t, agent)
	restarting.settle(t, sessionID, 1)
	held := restarting.store(t, agent)
	pullAsAnEndedListener(t, restarting, sessionID, held)
	leavePullRequest(t, restarting, sessionID)
	awaitAckState(t, restarting.consumers, sessionID, 1, confirmed)
	s := sessionUnderARestart{id: sessionID, restarting: restarting, other: other, asked: confirmed, held: held}
	s.awaitStored(t)
	return s
}

func (s sessionUnderARestart) awaitStored(t *testing.T) {
	t.Helper()
	awaitSessionConsumerStored(t, s.other.harness.client.Conn, s.id)
}

func (s sessionUnderARestart) restart(ctx context.Context) {
	if _, pull, _ := s.restarting.relays.restart(ctx, &relayRun{sessionID: s.id, resume: make(chan uint64, 1)}); pull != nil {
		pull.Stop()
	}
}

func (s sessionUnderARestart) returnsAt(t *testing.T, start uint64) string {
	t.Helper()
	return consumerResumeRegistration(s.id, "epoch-2", s.other.streamID(t), start-1)
}

func (s sessionUnderARestart) requireRestartedLater(t *testing.T) {
	t.Helper()
	if start := s.other.startSeq(t, s.id); start != s.held {
		t.Fatalf("control: the restart made the consumer of %s at %d, want %d, the message that awaits an ack", s.id, start, s.held)
	}
	s.awaitStored(t)
}

func (s sessionUnderARestart) requireAsked(t *testing.T) {
	t.Helper()
	if start := s.other.startSeq(t, s.id); start != s.asked {
		t.Fatalf("the consumer of %s starts at %d, want %d, the start that the session asked for when it returned", s.id, start, s.asked)
	}
	s.other.awaitHeld(t, s.id, 2)
}

func TestARestartWhoseDeleteTakesAReturnedSessionsConsumerMakesItAtTheStartAsked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		unnamed         bool
	}{
		{name: "the session's record names the consumer that the delete takes", sessionID: "ses_returned_under_a_delete"},
		{name: "the session's record names no consumer yet", sessionID: "ses_returned_unnamed", unnamed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSessionUnderARestart(t, row.sessionID)
			ctx := testwait.Context(t)
			returned := false
			s.restarting.deps.consumers.consumers.SetDeleteSendFault(func(string) error {
				if returned {
					return nil
				}
				returned = true
				s.other.deregister(t, s.id, "")
				s.other.subscribe(t, s.returnsAt(t, s.asked))
				if row.unnamed {
					entry, err := s.other.harness.sessions.RefreshFromLeader(ctx, s.id)
					if err != nil {
						t.Fatalf("read the record of %s: %v", s.id, err)
					}
					entry.ConsumerCreatedAt = time.Time{}
					if err := s.other.harness.sessions.Put(s.id, entry); err != nil {
						t.Fatalf("write the record of %s without its consumer: %v", s.id, err)
					}
				}
				s.awaitStored(t)
				return nil
			})
			s.restart(ctx)
			if !returned {
				t.Fatalf("control: the restart of %s sent no delete", s.id)
			}
			s.requireAsked(t)
		})
	}
}

func TestASessionThatReturnsAfterARestartMadeItsConsumerStartsWhereItAsks(t *testing.T) {
	t.Parallel()
	s := newSessionUnderARestart(t, "ses_returned_after_a_create")
	stopped := false
	s.restarting.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
		if !stopped {
			stopped = true
			s.other.deregister(t, s.id, "")
		}
		return nil
	})
	s.restart(testwait.Context(t))
	if !stopped {
		t.Fatalf("control: the restart of %s sent no delete", s.id)
	}
	s.requireRestartedLater(t)
	s.other.subscribe(t, s.returnsAt(t, s.asked))
	s.requireAsked(t)
}

func TestASessionWhoseCreateMeetsTheConsumerOfARestartStartsWhereItAsks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		unconfirmed     bool
	}{
		{name: "its registration confirms the consumer", sessionID: "ses_returned_beside_a_create"},
		{name: "its registration cannot confirm the consumer, and its next one asks for a later start", sessionID: "ses_returned_unconfirmed", unconfirmed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSessionUnderARestart(t, row.sessionID)
			ctx := testwait.Context(t)
			remade := holdCreates(t, s.restarting.sessionConsumerRig, s.id, nil)
			restarted := make(chan struct{})
			go func() {
				defer close(restarted)
				s.restart(ctx)
			}()
			testwait.Receive(t, "the restart to send its create", remade.entered)
			s.other.deregister(t, s.id, "")
			returning := holdCreates(t, s.other, s.id, nil)
			answered := postAsync(s.other, "/v1/interests/subscribe", s.returnsAt(t, s.asked))
			testwait.Receive(t, "the returning session's registration to send its create", returning.entered)
			remade.let()
			testwait.Receive(t, "the restart to end", restarted)
			s.requireRestartedLater(t)

			delivery := s.other.deps.consumers
			if row.unconfirmed {
				delivery.beforeRepairPlan = func() {
					delivery.consumers.SetInfoFault(func(string) error { return errors.New("the consumer read faulted") })
				}
			}
			returning.let()
			if status := testwait.Receive(t, "the returning session's registration to answer", answered); status != http.StatusOK {
				t.Fatalf("the returning session's registration answered %d, want 200", status)
			}
			if row.unconfirmed {
				delivery.beforeRepairPlan = nil
				delivery.consumers.SetInfoFault(nil)
				next := s.other.subscribe(t, s.returnsAt(t, s.held))
				if slices.ContainsFunc(next.Warnings, func(warning string) bool { return strings.Contains(warning, "consumer create for") }) {
					t.Errorf("the next registration of %s warns %q, and no create failed", s.id, next.Warnings)
				}
			}
			if start := s.other.entry(t, s.id).ConsumerStart; start != s.asked {
				t.Errorf("the record of %s names the start %d, want %d", s.id, start, s.asked)
			}
			s.requireAsked(t)
		})
	}
}

func (rig *sessionConsumerRig) subscribeUnconfirmed(t *testing.T, body string) subscribeAnswer {
	t.Helper()
	delivery := rig.deps.consumers
	delivery.beforeRepairPlan = func() {
		delivery.consumers.SetInfoFault(func(string) error { return errors.New("the consumer read faulted") })
	}
	answer := rig.subscribe(t, body)
	delivery.beforeRepairPlan = nil
	delivery.consumers.SetInfoFault(nil)
	return answer
}

func (rig *sessionConsumerRig) subscribeRefusedACreate(t *testing.T, sessionID string) {
	t.Helper()
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error { return errors.New("the hub refused the create in this test") })
	rig.refusedSubscribe(t, consumerRegistration(sessionID, "epoch-1"))
	consumers.SetCreateFault(nil)
}

func TestAStartToldAtOneListenerEndsWhenTheSessionStopsAtAnother(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		name, sessionID string
		registers       func(t *testing.T, here *sessionConsumerRig, sessionID string)
	}{
		{"control: a registration that confirmed its consumer", "ses_told_confirmed", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		}},
		{"a registration that could not confirm its consumer", "ses_told_unconfirmed", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribeUnconfirmed(t, consumerRegistration(sessionID, "epoch-1"))
		}},
		{"a registration whose create failed after its answer", "ses_told_create_failed", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribeBeforeItsCreateFails(t, sessionID, consumerRegistration(sessionID, "epoch-1"))
		}},
		{"a refused registration after one whose create failed", "ses_told_refused", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribeBeforeItsCreateFails(t, sessionID, consumerRegistration(sessionID, "epoch-1"))
			here.subscribeRefusedACreate(t, sessionID)
		}},
	} {
		for _, returned := range []bool{true, false} {
			name, sessionID := first.name+", and the session stopped elsewhere", first.sessionID+"_stopped"
			if returned {
				name, sessionID = first.name+", and the session returned elsewhere", first.sessionID+"_returned"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				url := testnats.URL(t)
				client := relayRigClient(t, url)
				here := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
				there := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
				agent := contracts.LegacyAgentSubject(sessionID)
				here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
				first.registers(t, here, sessionID)

				there.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
				const confirmed = 3
				var last uint64
				for range confirmed {
					last = there.store(t, agent)
				}
				there.settle(t, sessionID, confirmed)
				awaitAckState(t, there.consumers, sessionID, 0, last)
				awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
				there.deregister(t, sessionID, "")

				back := consumerRegistration(sessionID, "epoch-3")
				if returned {
					back = consumerResumeRegistration(sessionID, "epoch-3", here.streamID(t), last)
					there.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", there.streamID(t), last))
					if start := there.startSeq(t, sessionID); start != last+1 {
						t.Fatalf("control: the consumer of %s starts at %d at the other listener, want %d", sessionID, start, last+1)
					}
					awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
				}
				here.subscribe(t, back)
				if start := here.startSeq(t, sessionID); start != last+1 {
					t.Errorf("the consumer of %s starts at %d, want %d, after the last message that the session confirmed at the other listener", sessionID, start, last+1)
				}
			})
		}
	}
}

func TestAStartToldAtOneListenerSkipsNoMessageThatTheSessionAskedForAtAnother(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_told_later"
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	here := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
	there := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
	agent, streamID := contracts.LegacyAgentSubject(sessionID), here.streamID(t)
	before := here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	first, second, third := here.store(t, agent), here.store(t, agent), here.store(t, agent)
	here.subscribeUnconfirmed(t, consumerResumeRegistration(sessionID, "epoch-1", streamID, second))
	if start := here.startSeq(t, sessionID); start != third {
		t.Fatalf("control: the consumer of %s starts at %d, want %d", sessionID, start, third)
	}
	awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
	there.deregister(t, sessionID, "")

	there.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, before))
	there.settle(t, sessionID, 1)
	awaitAckState(t, there.consumers, sessionID, 0, first)
	awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
	there.deregister(t, sessionID, "")

	here.subscribe(t, consumerRegistration(sessionID, "epoch-3"))
	if start := here.startSeq(t, sessionID); start != second {
		t.Errorf("the consumer of %s starts at %d, want %d, after the one message that the session confirmed at the other listener", sessionID, start, second)
	}
}

func TestAStartThatWasToldOutlivesARefusedRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		elsewhere       bool
	}{
		{name: "the session comes back to the listener that told it", sessionID: "ses_told_then_refused"},
		{name: "the session comes back to the listener that refused it", sessionID: "ses_told_then_refused_elsewhere", elsewhere: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sessionID, url := row.sessionID, testnats.URL(t)
			client := relayRigClient(t, url)
			here := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
			there := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
			before := here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
			told := here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
			own := here.store(t, contracts.LegacyAgentSubject(sessionID))
			answer := here.subscribeBeforeItsCreateFails(t, sessionID, consumerResumeRegistration(sessionID, "epoch-1", here.streamID(t), before))
			if start := answer.Delivery.ConsumerStart; start != told || told >= own {
				t.Fatalf("control: the registration of %s was told the start %d, want %d, before the session's own first message at %d", sessionID, start, told, own)
			}
			there.subscribeRefusedACreate(t, sessionID)

			back := here
			if row.elsewhere {
				back = there
			}
			back.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			if start := back.startSeq(t, sessionID); start != told {
				t.Errorf("the consumer of %s starts at %d, want %d, the start that the session was told", sessionID, start, told)
			}
		})
	}
}
