package bus

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session whose consumer the server removed while its listener was down (an outside delete, the
// inactivity removal of a listener gone past the threshold, a hub move) is handed nothing at or
// below its resume point once the listener has started again and the session has registered with
// that point: the restarted listener's relay restart (RestartAtFloor) comes first, then the
// session's registration (Ensure with the sequence after its resume point), and the first message
// the session's consumer delivers is the one after that point. In the fixed mode the relay restart
// finds no consumer and creates none (ErrSessionConsumerNotFound), so the registration creates it
// at the sequence after the resume point. The fresh mode must give the session the same: a
// consumer the relay restart created at the record's safe start, below the resume point, hands the
// session again the messages it had taken.
//
// Every call is made under the shared wait's context (testwait.Context), so no call ends at a bound
// the code under it arms for a caller with no deadline, the fresh mode's five-second selection
// store read among them, and a call that sent nothing because the session consumers' client read
// its connection down, which a loaded runner can read for a connection that is up
// (connForRequest), is made again once the connection is back (madeAgainOnceBack). A call the
// server answered is the row's verdict, whatever it took.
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
			// The session takes and acknowledges the first three messages: its resume point is the
			// third.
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
			// The listener is gone; the server removes the consumer with no call of the listener's,
			// so no resume record is written, and two more messages are stored.
			if err := owner.JS().DeleteConsumer(Stream, first.Name); err != nil {
				t.Fatalf("the server's removal of %s: %v", first.Name, err)
			}
			seqs = append(seqs, publishStored(t, owner, agent, "six"), publishStored(t, owner, agent, "seven"))
			// The restarted listener restarts the session's relay before the session registers: it
			// finds no consumer and creates none, in either mode.
			var start SessionConsumerStart
			if err := madeAgainOnceBack(ctx, func() (err error) {
				start, err = consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
				return err
			}); !errors.Is(err, ErrSessionConsumerNotFound) {
				t.Fatalf("the relay restart = %+v, %v; want ErrSessionConsumerNotFound and no consumer created", start, err)
			}
			// The session registers with its resume point on the stream's identity.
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
