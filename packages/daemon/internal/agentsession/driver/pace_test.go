package driver

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPacingAcrossDrivers(t *testing.T) {
	r := newRig(t, rigOptions{})
	ctx := testwait.Context(t)
	other, err := sessionlog.Open(ctx, r.dsn, sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	key := modelcall.PaceKey{Host: "127.0.0.1:9", Model: "m1"}
	var pacers [2]*modelcall.Pacer
	for i, store := range []*sessionlog.PG{r.log, other} {
		pacers[i], err = modelcall.NewPacer(store, []modelcall.Quota{{Host: key.Host, Model: key.Model, TokensPerMinute: 8000}})
		if err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	var slots [16]modelcall.Reservation
	start := make(chan struct{})
	for i := range slots {
		wg.Go(func() {
			<-start
			r, err := pacers[i%2].Reserve(ctx, key, 550)
			if err != nil {
				t.Error(err)
			}
			slots[i] = r
		})
	}
	now := time.Now()
	close(start)
	wg.Wait()
	// Sixteen reservations spend 8,800 tokens, six seconds beyond the initial burst.
	var delayed int
	var last time.Time
	for _, slot := range slots {
		if slot.Until.After(now.Add(time.Second)) {
			delayed++
		}
		if slot.Until.After(last) {
			last = slot.Until
		}
	}
	if delayed != 2 || last.Before(now.Add(5900*time.Millisecond)) {
		t.Fatalf("shared quota delayed %d reservations, last delay %s; want two delayed, last about six seconds out", delayed, last.Sub(now))
	}
	for _, slot := range slots {
		if err := slot.Settle(ctx, 0); err != nil {
			t.Fatal(err)
		}
	}
	next, err := pacers[1].Reserve(ctx, key, 550)
	if err != nil || time.Until(next.Until) > 0 {
		t.Fatalf("cancelled reservations should leave no debt: next=%v, error=%v", next.Until, err)
	}
}

func TestPacingWaitDoesNotSendAfterTakeover(t *testing.T) {
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	ctx := testwait.Context(t)
	key := modelcall.PaceKey{Host: "127.0.0.1:9", Model: "m1"}
	p, err := modelcall.NewPacer(r.log, []modelcall.Quota{{Host: key.Host, Model: key.Model, TokensPerMinute: 8000}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Reserve(ctx, key, 8300); err != nil {
		t.Fatal(err)
	}
	noticed := make(chan struct{}, 1)
	first := &paceWaitRecorder{noticed: noticed}
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) { return say("answered"), nil }
	_, stop := r.start("old-driver", func(c *Config) {
		c.Pacer, c.OutputTokens = p, 80
	}, WithLiveSink(first))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "pace", "work")
	select {
	case <-noticed:
	case <-ctx.Done():
		t.Fatal("old driver did not report a pacing wait")
	}
	old := r.head(sid).Epoch
	if err := r.log.Release(ctx, sid, old); err != nil {
		t.Fatal(err)
	}
	r.start("takeover", func(c *Config) { c.Pacer, c.OutputTokens = p, 80 })
	end := r.await(sid, "the replacement driver to finish the turn", turnEnded(1))
	if end.Epoch <= old || len(r.model.seen()) != 1 {
		t.Fatalf("old epoch %d, end epoch %d, provider requests %d: want one send from takeover", old, end.Epoch, len(r.model.seen()))
	}
	stop()
}

type paceWaitRecorder struct {
	liveRecord
	noticed chan struct{}
}

func (l *paceWaitRecorder) Wait(_ uuid.UUID, _ int, until time.Time, reason string) {
	if reason == "pacer" && time.Until(until) > 0 {
		select {
		case l.noticed <- struct{}{}:
		default:
		}
	}
}
