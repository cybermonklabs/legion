package answer

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// INFRA-9347 diag (logging only, not for merge): phase stamps for the held-lease case.
type phaseStderr struct {
	t     *testing.T
	began time.Time
	next  io.Writer
}

func (w phaseStderr) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	if len(line) > 160 {
		line = line[:160]
	}
	w.t.Logf("PHASE omp-stderr %.6f %q", time.Since(w.began).Seconds(), line)
	return w.next.Write(p)
}

func phaseStart(t *testing.T, began time.Time, next procgroup.Starter) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		cmd.Stderr = phaseStderr{t: t, began: began, next: cmd.Stderr}
		t.Logf("PHASE omp-start-call %.6f", time.Since(began).Seconds())
		done, err := next(cmd)
		t.Logf("PHASE omp-started %.6f err=%v", time.Since(began).Seconds(), err)
		if err != nil || done == nil {
			return done, err
		}
		return func() {
			t.Logf("PHASE omp-reaped %.6f", time.Since(began).Seconds())
			done()
		}, nil
	}
}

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

func TestAnswerStopsWhereAnotherProcessHoldsTheSessionsLease(t *testing.T) {
	t.Parallel()
	began := time.Now()
	stamp := func(what string) { t.Logf("PHASE %s %.6f", what, time.Since(began).Seconds()) }
	t.Cleanup(func() { stamp("cleanup-end") })
	r := newRig(t, anthropicMessages)
	stamp("rig-ready")
	r.engine.start = phaseStart(t, began, r.engine.start)
	holdLease(t, filepath.Join(r.dir, "engine", "home"), r.session)
	stamp("lease-held")
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	stamp("answer-begin")
	reply := r.answer(r.request())
	stamp("answer-end")
	if reply.Fault != Lease || reply.Kind != NotAnswered || reply.Text != "" || !strings.Contains(reply.Detail, r.session) {
		t.Errorf("reply = %+v; want the lease fault naming the session, and nothing to post", reply)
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
	stamp("checks-end")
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
