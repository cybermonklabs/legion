//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A stop tries the closes it still keeps before it reads the stop, and those tries share one
// budget taken from the request: a log that holds every close until its context ends cannot
// spend the request before the stop is read. The closes not taken stay kept for the next try.
//
// The closes here are kept by hand, each for a right the log would hold open, and the log cannot
// list the open rights, so every close is tried rather than dropped. Without the budget each
// close was detached from the request and waited closeTimeout (10 s), three of them 30 s, and
// the stop was read after the request had ended: the test fails at "EndProcesses answered".
func TestAStopReadsItsStatusWithinTheRequestWhileClosesStall(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	log := &stalledCloses{Log: r.log}
	r.reopenWith(log)
	const kept = 3
	for i := 0; i < kept; i++ {
		r.e.closes.keep(ticketClose{session: r.sid, attempt: uuid.New(), launcher: uuid.New(),
			what:  fmt.Sprintf("call stalled-%d", i),
			child: &reaper.Child{PID: 4242 + i, Start: 77, BootID: "boot", PIDNS: 1, CgroupNS: 1}})
	}
	request := r.requestStop(t)
	const within = 6 * time.Second
	ctx, cancel := context.WithTimeout(testwait.Context(t), within)
	defer cancel()
	began := time.Now()
	_, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request})
	took := time.Since(began)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || took >= within {
		t.Fatalf("EndProcesses answered %v after %v; want the stop read and answered within the request's %v", err, took, within)
	}
	if log.statuses.Load() == 0 {
		t.Fatal("EndProcesses never read the stop")
	}
	if log.handoffs.Load() == 0 {
		t.Fatal("EndProcesses tried none of the kept closes; this case shows nothing about their budget")
	}
	if n := keptCloses(r); n != kept {
		t.Fatalf("%d closes are kept after the stalled tries; want all %d kept for the next try", n, kept)
	}
}

// stalledCloses holds every handoff close until its context ends, and cannot list the open
// rights, so every kept close is tried. It counts the handoffs asked for and the stop reads.
type stalledCloses struct {
	Log
	handoffs atomic.Int32
	statuses atomic.Int32
}

func (l *stalledCloses) HandoffLaunchTicket(ctx context.Context, _ uuid.UUID, _ sessionlog.ExecutorCredential, _, _ uuid.UUID, _ string, _ sessionlog.Forker) error {
	l.handoffs.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

func (l *stalledCloses) OpenLaunchTickets(context.Context, uuid.UUID, string, uuid.UUID) ([]sessionlog.OpenTicket, error) {
	return nil, errors.New("injected: the log cannot list the open rights")
}

func (l *stalledCloses) StopStatus(ctx context.Context, sid uuid.UUID) (sessionlog.StopStatus, error) {
	l.statuses.Add(1)
	return l.Log.StopStatus(ctx, sid)
}
