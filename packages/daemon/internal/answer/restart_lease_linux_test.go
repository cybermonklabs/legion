package answer

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func holdLease(t *testing.T, home, session string) {
	t.Helper()
	dir := filepath.Join(home, ".omp", "run", "session-owners")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, session+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err := unix.FcntlFlock(file.Fd(), unix.F_OFD_SETLK, &lock); err != nil {
		t.Fatalf("hold the session's lease: %v", err)
	}
}

// leaseBoundWithin bounds each wait of the case below on its own, rather than
// leaving them to Oh My Pi. It is longer than a cold Oh My Pi start, measured
// at 8.3 s and 9.5 s on a loaded pod, and shorter than Oh My Pi's own 35 s wait
// for a held lease, so a seam that never engages fails here instead of reading
// as Oh My Pi's own stop.
const leaseBoundWithin = 20 * time.Second

type leaseAnswer struct {
	reply Reply
	err   error
}

func TestAnswerStopsWhereAnotherProcessHoldsTheSessionsLease(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages)
	if r.engine.leaseWait != 0 {
		t.Fatalf("New bounds the wait for a held lease at %s, want 0, which leaves it to Oh My Pi", r.engine.leaseWait)
	}
	// Oh My Pi waits 35 s for the lease before it stops; the subtest below
	// holds the engine's reading of that stop with no bound set.
	engaged := make(chan struct{}, 1)
	r.engine.leaseEngaged = engaged
	r.engine.leaseWait = 2 * time.Second
	holdLease(t, filepath.Join(r.dir, "engine", "home"), r.session)
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	ctx, stop := context.WithCancel(testwait.Context(t))
	answered, finished := make(chan leaseAnswer, 1), make(chan struct{})
	go func() {
		defer close(finished)
		reply, err := r.engine.Answer(ctx, r.request())
		answered <- leaseAnswer{reply: reply, err: err}
	}()
	defer func() { stop(); <-finished }()
	// The engine's bound has to engage while the answer runs, and this wait
	// ends on its own if it does not. Reading the bound in the reply alone
	// says nothing until the answer returns, and where SessionWaiting misses
	// Oh My Pi's words the answer first pays Oh My Pi's own 35 s wait.
	testwait.ReceiveWithin(t, leaseBoundWithin, "the engine's bound on the wait for the session's lease",
		"Oh My Pi says it waits for that lease and SessionWaiting reads those words", engaged)
	done := testwait.ReceiveWithin(t, leaseBoundWithin, "the answer's reply",
		"the engine's bound has already ended Oh My Pi's wait for the lease", answered)
	if done.err != nil {
		t.Fatal(done.err)
	}
	reply := done.reply
	if reply.Fault != Lease || reply.Kind != NotAnswered || reply.Text != "" || !strings.Contains(reply.Detail, r.session) {
		t.Errorf("reply = %+v; want the lease fault naming the session, and nothing to post", reply)
	}
	// The bound ends the wait only when Oh My Pi's words match SessionWaiting's.
	// If this Oh My Pi says them differently, it stops on its own after 35 s
	// with another detail, and the case fails above rather than reading slow.
	if engagedAt := "waited " + r.engine.leaseWait.String() + " at start"; !strings.Contains(reply.Detail, engagedAt) {
		t.Errorf("reply detail = %q; want %q: the engine's bound did not end Oh My Pi's wait for the lease", reply.Detail, engagedAt)
	}
	if got := len(r.stand.requests()) - before; got != 0 {
		t.Errorf("the stand-in got %d model requests for the answer; want none", got)
	}
	if calls := r.gh.made(); len(calls) != 0 {
		t.Errorf("gh calls = %+v; want none", calls)
	}
	if files := testbin.SessionFiles(t, r.sessions); len(files) != 1 || !strings.Contains(files[0], r.session) {
		t.Errorf("session files = %v; want the agent's one session, %s, and no session with a new id", files, r.session)
	}
	if running := processesResuming(t, r.session); len(running) > 0 {
		t.Errorf("Oh My Pi processes still resume the session after the answer: %v", running)
	}

	t.Run("with no bound set, Oh My Pi's own stop after its wait", func(t *testing.T) {
		t.Parallel()
		e := peerEngine(t, "waits", 2*time.Minute, filepath.Join(t.TempDir(), "report"))
		reply := testwait.ReceiveWithin(t, 30*time.Second, "the answer's reply", "the answer waits on a process that stopped at start", startPeerAnswer(t, e))
		if reply.Fault != Lease || reply.Text != "" || !strings.Contains(reply.Detail, "at start") || !strings.Contains(reply.Detail, peerSession) {
			t.Fatalf("reply = %+v; want the lease fault at start, naming the session, and nothing to post", reply)
		}
	})
}

func TestAnswerWhoseSessionIsReplacedMeanwhileIsALease(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages)
	files := testbin.SessionFiles(t, r.sessions)
	if len(files) != 1 {
		t.Fatalf("session files = %v; want the agent's one session", files)
	}
	replace := func() {
		body, err := os.ReadFile(files[0])
		if err != nil {
			t.Error(err)
			return
		}
		header, _, _ := strings.Cut(string(body), "\n")
		other := strings.ReplaceAll(header, r.session, "01a1f5de-4835-7667-b005-e99e3e17ee99") + "\n"
		if err := os.WriteFile(files[0], []byte(other), 0o600); err != nil {
			t.Error(err)
		}
	}
	r.stand.then(step{during: replace, body: anthropicMessages.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
	if reply.Fault != Lease || reply.Kind != NotAnswered || reply.Text != "" || !strings.Contains(reply.Detail, r.session) {
		t.Errorf("reply = %+v; want the lease fault naming the session, and nothing to post", reply)
	}
}
