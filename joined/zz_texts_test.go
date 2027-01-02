package rolescenarios

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type stop struct{ reached, on chan struct{} }

func newStop() *stop { return &stop{make(chan struct{}), make(chan struct{})} }

// stops holds the next call that reads an outcome after its read, and the next one that writes an outcome before
// its write, each once.
type stops struct {
	mu          sync.Mutex
	read, write *stop
}

func (s *stops) take(of **stop) *stop {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := *of
	*of = nil
	return taken
}

func (s *stop) hold() {
	if s != nil {
		close(s.reached)
		<-s.on
	}
}

type stopped struct {
	roleservice.Bucket
	at *stops
}

func (b stopped) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := b.Bucket.Read(ctx, key)
	b.at.take(&b.at.read).hold()
	return record, err
}

func (b stopped) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	b.at.take(&b.at.write).hold()
	return b.Bucket.Write(ctx, key, value, read)
}

func (r *rig) zzSendOnce(by *caller, ask native.RoleSendRequest) native.RoleSendAnswer {
	request, err := native.EncodeRoleSendRequest(ask)
	if err != nil {
		r.t.Error(err)
	}
	subject, err := native.RoleSendSubject(by.kind, by.identity, by.context)
	if err != nil {
		r.t.Error(err)
	}
	ctx, done := context.WithTimeout(testwait.Context(r.t), 25*time.Second)
	defer done()
	answer, err := by.conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: subject, Data: request})
	if err != nil {
		r.t.Errorf("the second text hears nothing: %v", err)
		return native.RoleSendAnswer{}
	}
	got, err := native.DecodeRoleSendAnswer(answer.Data)
	if err != nil {
		r.t.Errorf("the second text hears %q: %v", answer.Data, err)
	}
	return got
}

// The second text has read that nobody used the id. Then the first text comes and ends. The second one goes on, and
// its copy lies in the mailbox until it learns that the id is taken.
func TestZZTwoTextsUnderOneID(t *testing.T) {
	for _, end := range []string{"receipt", "refusal"} {
		t.Run("the first one ends by its "+end, func(t *testing.T) {
			at := &stops{}
			r := newRig(t, func(stores roleservice.Stores) roleservice.Stores {
				stores.Outcomes = stopped{stores.Outcomes, at}
				return stores
			})
			sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
			pushed := r.pushesTo(a)
			second := r.request(sender, reviewer, "one", "the second text")
			afterRead, beforeWrite := newStop(), newStop()
			at.mu.Lock()
			at.read = afterRead
			at.mu.Unlock()
			heard := make(chan native.RoleSendAnswer, 1)
			go func() { heard <- r.zzSendOnce(sender, second) }()
			testwait.Receive(t, "the second text to have read the outcome", afterRead.reached)

			if got := r.send(sender, reviewer, "one", "the first text"); got.Outcome != rolelease.SendDelivered {
				t.Fatalf("the first text hears %+v", got)
			}
			copies := a.reads()
			if len(copies) != 1 || textOf(t, copies[0].Body) != "the first text" {
				t.Fatalf("the holder reads %+v", copies)
			}
			ends := a.receipt
			if end == "refusal" {
				ends = a.refuses
			}
			if got := ends(copies[0]); got != native.RoleEndResultDone {
				t.Fatalf("the %s hears %s", end, got)
			}
			if n := r.inMailbox(); n != 0 {
				t.Fatalf("%d copies wait after the %s", n, end)
			}
			before := a.takes(pushed)

			at.mu.Lock()
			at.write = beforeWrite
			at.mu.Unlock()
			close(afterRead.on)
			testwait.Receive(t, "the second text to write its outcome", beforeWrite.reached)
			t.Logf("before the second text writes its outcome %d copies lie in the mailbox", r.inMailbox())
			if r.inMailbox() != 1 {
				t.Error("the second text has no copy there, so the scene does not show what it should")
			}
			if got := a.reads(); len(got) != 0 {
				t.Errorf("the holder reads the second text: %+v", got)
			}
			r.replicas[1].engine.Pass(t.Context())
			if n := a.takes(pushed); n != 0 {
				t.Errorf("the holder gets %d pushes of the second text", n)
			}
			close(beforeWrite.on)
			if got := testwait.Receive(t, "the answer to the second text", heard); got.Outcome != rolelease.SendRefused || got.Reason != rolelease.SendKeyTaken || got.EventID != "" {
				t.Errorf("the second text hears %+v", got)
			}
			r.pass()
			if got := a.reads(); len(got) != 0 || r.inMailbox() != 0 {
				t.Errorf("afterwards the holder reads %+v, and %d copies wait", got, r.inMailbox())
			}
			if n := a.takes(pushed); n != 0 {
				t.Errorf("afterwards the holder gets %d pushes", n)
			}
			notices, want := r.noticesFor("ses_sender", ""), 0
			again := r.send(sender, reviewer, "one", "the first text")
			if end == "refusal" {
				want = 1
				if again.Outcome != rolelease.SendEnded || again.Reason != rolelease.EndRefused {
					t.Errorf("the first text again hears %+v", again)
				}
			} else if again.Outcome != rolelease.SendDelivered {
				t.Errorf("the first text again hears %+v", again)
			}
			if len(notices) != want || strings.Contains(strings.Join(notices, " "), "the second text") {
				t.Errorf("the sender reads %q, want %d notices, of the first text", notices, want)
			}
			if got := r.send(sender, reviewer, "one", "the second text"); got.Reason != rolelease.SendKeyTaken {
				t.Errorf("the second text again hears %+v", got)
			}
			t.Logf("the first text got %d pushes", before)
		})
	}
}
