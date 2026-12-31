package bus

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARemovedSessionConsumerAfterARestartHandsNothingAtOrBelowTheResumePoint(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fixed", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var owner *Client
			var consumers *SessionConsumers
			if mode == "fresh" {
				owner, consumers, _ = freshSessionConsumersOnStream(t)
			} else {
				owner, consumers = sessionConsumersOnStream(t)
			}
			ctx := testwait.Context(t)
			session := "ses_resume_restart_" + mode
			agent := contracts.LegacyAgentSubject(session)
			filters := []string{agent}
			var seqs []uint64
			for _, body := range []string{"one", "two", "three", "four", "five"} {
				seqs = append(seqs, publishStored(t, owner, agent, body))
			}
			var first SessionConsumerStart
			if err := madeAgainOnceBack(ctx, func() (err error) {
				first, err = consumers.Ensure(ctx, session, filters, 0)
				return err
			}); err != nil || !first.Created {
				t.Fatalf("Ensure = %+v, %v; want the session's consumer created", first, err)
			}
			pull := pullSessionNamed(t, consumers, session, first.Name)
			for _, want := range seqs[:3] {
				msg := next(t, pull)
				if msg.StreamSeq != want {
					t.Fatalf("the session's consumer delivered %d, want %d", msg.StreamSeq, want)
				}
				if err := msg.Ack(); err != nil {
					t.Fatal(err)
				}
			}
			pull.Stop()
			waitForAckFloor(t, consumers, session, seqs[2])
			resume := seqs[2]
			if err := owner.JS().DeleteConsumer(Stream, first.Name); err != nil {
				t.Fatalf("the server's removal of %s: %v", first.Name, err)
			}
			seqs = append(seqs, publishStored(t, owner, agent, "six"), publishStored(t, owner, agent, "seven"))
			var start SessionConsumerStart
			if err := madeAgainOnceBack(ctx, func() (err error) {
				start, err = consumers.RestartAtFloor(ctx, session, filters)
				return err
			}); !errors.Is(err, ErrSessionConsumerNotFound) {
				t.Fatalf("the relay restart = %+v, %v; want ErrSessionConsumerNotFound and no consumer created", start, err)
			}
			var back SessionConsumerStart
			if err := madeAgainOnceBack(ctx, func() (err error) {
				back, err = consumers.Ensure(ctx, session, filters, resume+1)
				return err
			}); err != nil {
				t.Fatalf("the registration with the resume point %d: %v", resume, err)
			}
			again := pullSessionNamed(t, consumers, session, back.Name)
			if msg := next(t, again); msg.StreamSeq != seqs[3] {
				t.Fatalf("after the relay restart and the registration with the resume point %d, the session's consumer %s (start %d, created by the registration %t) first delivered %d, want %d: it hands the session again a message at or below its resume point",
					resume, back.Name, back.StartSeq, back.Created, msg.StreamSeq, seqs[3])
			}
		})
	}
}
