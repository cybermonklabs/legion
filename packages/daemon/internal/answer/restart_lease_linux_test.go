package answer

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// holdLease takes session's lease in home as another Oh My Pi running there would on a files
// store: an OFD write lock on the whole of the session's lock file under home's
// .omp/run/session-owners, a directory only its owner may enter (sessionLeasePath in
// session/session-storage.ts at the pin; its lock file is the path `.lock` added). The lock is held
// until the test ends.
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

// TestAnswerStopsWhereAnotherProcessHoldsTheSessionsLease holds the session's lease as another Oh
// My Pi in the engine's home would (holdLease). The answer's Oh My Pi waits for that holder to let
// go, as Oh My Pi waits on a session its launcher named, and then stops, as OMP_SESSION_EXCLUSIVE=1
// makes it: the engine returns the lease fault, nothing is posted (no text, no model call, no gh
// call), the process has ended, and the store holds the agent's one session, under its id, and no
// session with a new id.
func TestAnswerStopsWhereAnotherProcessHoldsTheSessionsLease(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages)
	holdLease(t, filepath.Join(r.dir, "engine", "home"), r.session)
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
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
}

// TestAnswerWhoseSessionIsReplacedMeanwhileIsALease replaces the session's file while the answer's
// model call is open, as another process writing the session would: the file no longer reads as
// the session's journal. The answer's Oh My Pi finds that at its next write, the model call's
// message_end, and under OMP_SESSION_EXCLUSIVE=1 seals the session at once and exits a short while
// later, while the reply that call made can still reach the engine. The answer ends with the lease
// fault and posts nothing: the sealed session holds no reply.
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
