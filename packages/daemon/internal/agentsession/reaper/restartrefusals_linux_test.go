package reaper

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A restarted reaper whose generation record names a cgroup it cannot pin again holds no
// instance, so callLeaf would make no leaf and the tool would be cloned into the reaper's own
// cgroup, where no kill or drain of the calls reaches it. The launch is refused before the
// generation is marked as started, as a refusal that precedes the fork.
//
// Control, in the same test: a standalone generation, whose record names no path, passes the
// same guard and reaches the clone, where the test aborts it. Remove the ErrInstanceUnpinned case
// in startWithEnv and the first case reaches the clone too, failing at "the launch reached the
// clone".
func TestARestartThatCannotPinItsInstanceClonesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		path string
		want error
	}{
		{name: "a_recorded_instance_that_cannot_be_pinned", path: "gone", want: ErrInstanceUnpinned},
		{name: "control_a_standalone_generation", want: ErrAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			socket := filepath.Join(dir, "reap.sock")
			record := generationRecord{Generation: 7, InstanceID: 41}
			if tc.path != "" {
				record.Path = filepath.Join(dir, tc.path)
			}
			if err := writeGeneration(generationPath(socket), record); err != nil {
				t.Fatal(err)
			}
			s := listenUnbound(t, dir, 7)
			id := uuid.New()
			if err := s.Claim(id); err != nil {
				t.Fatal(err)
			}
			reached := false
			s.beforeClone = func(at uuid.UUID) {
				reached = true
				_ = s.Abort(at)
			}
			mark := filepath.Join(dir, "ran")
			_, err := s.startWith(id, []string{"/bin/touch", mark}, dir, nullStdio(t), false)
			if !errors.Is(err, tc.want) {
				t.Fatalf("the launch answered %v; want %v", err, tc.want)
			}
			if !RefusedBeforeFork(err) {
				t.Fatalf("%v is not classified as a refusal that precedes the fork", err)
			}
			if _, statErr := os.Stat(mark); statErr == nil {
				t.Fatal("the program ran")
			}
			if got := attemptOf(s, id); got == nil || got.Cloned {
				t.Fatalf("the attempt is recorded as %+v; want never cloned", got)
			}
			kept, err := readGeneration(generationPath(socket))
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == ErrInstanceUnpinned {
				if reached {
					t.Fatal("the launch reached the clone with no pinned instance to make its leaf under")
				}
				if kept.Started {
					t.Fatal("the refused launch marked the generation as started")
				}
				return
			}
			if !reached || !kept.Started {
				t.Fatalf("the standalone launch reached the clone: %v, marked started: %v; want both", reached, kept.Started)
			}
		})
	}
}

// A restarted reaper whose generation record says it forked, and whose attempts journal is gone,
// does not know which calls that generation cloned. readAttempts reads a missing journal as no
// attempts, and that is true only of a generation that never forked. So the drain answers
// errCallUnobservable rather than ended, no right is granted again, and no tombstone is written
// that NoFork would read as a proof that nothing was cloned.
//
// Controls, in the same test: the same started generation with its journal present and empty,
// and a generation that never forked with no journal, both drain as ended and take a claim and a
// tombstone. Remove the journalLost check in callsEnded and the first case answers ended,
// failing at "the drain answered".
func TestAStartedGenerationWithoutItsJournalIsNotReadAsEmpty(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		started bool
		journal bool
		lost    bool
	}{
		{name: "a_started_generation_without_its_journal", started: true, lost: true},
		{name: "control_a_started_generation_with_an_empty_journal", started: true, journal: true},
		{name: "control_a_generation_that_never_forked", started: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			socket := filepath.Join(dir, "reap.sock")
			if err := writeGeneration(generationPath(socket), generationRecord{Generation: 7, InstanceID: 41, Started: tc.started}); err != nil {
				t.Fatal(err)
			}
			if tc.journal {
				if err := os.WriteFile(attemptsPath(socket), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := listenUnbound(t, dir, 7)
			tombstone, claimed := uuid.New(), uuid.New()
			abortErr := s.Abort(tombstone)
			claimErr := s.Claim(claimed)
			if err := s.Seal(); err != nil {
				t.Fatal(err)
			}
			ended, err := s.callsEnded()
			if !tc.lost {
				if abortErr != nil || claimErr != nil {
					t.Fatalf("the tombstone answered %v and the claim %v; want both taken", abortErr, claimErr)
				}
				if proof, err := s.NoFork(tombstone); err != nil || !proof {
					t.Fatalf("NoFork answered %v, %v for the tombstone; want the proof", proof, err)
				}
				if err != nil || !ended {
					t.Fatalf("the drain answered %v, %v; want ended", ended, err)
				}
				return
			}
			if !errors.Is(err, errCallUnobservable) || ended {
				t.Fatalf("the drain answered %v, %v; want errCallUnobservable", ended, err)
			}
			if !errors.Is(abortErr, ErrJournalLost) || !errors.Is(claimErr, ErrJournalLost) {
				t.Fatalf("the tombstone answered %v and the claim %v; want ErrJournalLost for both", abortErr, claimErr)
			}
			if proof, err := s.NoFork(tombstone); err == nil || proof {
				t.Fatalf("NoFork answered %v, %v for an attempt the lost journal may have held; want a refusal", proof, err)
			}
			if _, err := os.Stat(attemptsPath(socket)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the refusals wrote a journal (%v); a restart would then read it as the whole record", err)
			}
		})
	}
}

// Every refusal the reaper answers is read back by the client as its sentinel, bare or with what
// was wrong with it, and RefusedBeforeFork answers for it as it would in the reaper. Matched by
// the whole text alone, a missing program's refusal, which names the program, came back as an
// unknown failure, and the executor read a launch that cloned nothing as one that may have.
//
// Controls, in the same test: a start that failed inside the child, a refusal's text inside
// another error, and a sentinel's text run on into other words are named as nothing. The last
// check makes the prefix match safe: no sentinel's text and ": " begins another's.
func TestEveryRefusalIsNamedAcrossTheSocket(t *testing.T) {
	t.Parallel()
	for _, sentinel := range namedRefusals {
		for _, sent := range []error{sentinel, fmt.Errorf("%w: what was wrong: %w", sentinel, os.ErrNotExist)} {
			got := named(sent.Error())
			if !errors.Is(got, sentinel) || got.Error() != sent.Error() {
				t.Errorf("%q was read back as %v; want %v with the same text", sent.Error(), got, sentinel)
			}
			if want := slices.Contains(refusalsBeforeFork, sentinel); RefusedBeforeFork(got) != want {
				t.Errorf("%q read back answers RefusedBeforeFork %v; want %v", sent.Error(), !want, want)
			}
		}
		for _, other := range namedRefusals {
			if other != sentinel && strings.HasPrefix(other.Error(), sentinel.Error()+": ") {
				t.Errorf("%q begins %q", other.Error(), sentinel.Error()+": ")
			}
		}
	}
	for _, text := range []string{
		"reaper: start: fork/exec /bin/x: resource temporarily unavailable",
		"transport: " + ErrNoProgram.Error() + ": /x",
		ErrNoProgram.Error() + " and more",
	} {
		if got := named(text); RefusedBeforeFork(got) || got.Error() != text {
			t.Errorf("%q was read back as %v (refused before the fork: %v); want an unnamed error", text, got, RefusedBeforeFork(got))
		}
	}

	// The same over a real socket: the launch of a program that is not there.
	dir := t.TempDir()
	_, c := dial(t)
	id := uuid.New()
	if err := c.Claim(id); err != nil {
		t.Fatal(err)
	}
	_, err := c.Launch(id, []string{filepath.Join(dir, "no-such-helper")}, dir, nullStdio(t), false)
	if !errors.Is(err, ErrNoProgram) || !RefusedBeforeFork(err) {
		t.Fatalf("a launch of a missing program answered %v over the socket; want ErrNoProgram, refused before the fork", err)
	}
}

// A tool that ended before Start returned is a zombie when the reaper reads its identity, and
// the kernel has already dropped its namespaces, so /proc/<pid>/ns/cgroup reads nothing. The
// identity still names the namespaces the child was placed in: no launch gives a child a cgroup
// namespace of its own, and a child left in the reaper's pid namespace shares that too. A child
// cloned into a new pid namespace is not given the reaper's.
//
// The premise is checked first, as the control: the zombie's own cgroup namespace cannot be
// read. Remove the fallback in consumeIdentity and the zombie's identity names cgroup namespace
// 0, which a handoff close refuses, failing at "the exited child's identity".
func TestAnExitedChildKeepsTheNamespacesItWasPlacedIn(t *testing.T) {
	t.Parallel()
	self := consumeIdentity(os.Getpid(), false)
	if self.PIDNS == 0 || self.CgroupNS == 0 {
		t.Fatalf("this process's own namespaces read %+v", self)
	}

	cmd := exec.Command("/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	testwait.Eventually(t, "the child to exit and wait to be reaped", func() bool { return processState(pid) == "Z" })
	if raw := namespaceInode(pid, "cgroup"); raw != 0 {
		t.Fatalf("the zombie's own cgroup namespace read %d; this test's premise is that an exited process has none to read", raw)
	}
	got := consumeIdentity(pid, false)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if got.PIDNS != self.PIDNS || got.CgroupNS != self.CgroupNS || got.Start == 0 {
		t.Fatalf("the exited child's identity is %+v; want the pid and cgroup namespaces %d and %d, and a start time", got, self.PIDNS, self.CgroupNS)
	}

	// A pid no process can have: pid_max is at most 2^22.
	const nobody = 1 << 30
	if gone := consumeIdentity(nobody, false); gone.PIDNS != self.PIDNS || gone.CgroupNS != self.CgroupNS {
		t.Fatalf("an unreadable child left in this pid namespace reads %+v; want this process's namespaces", gone)
	}
	if gone := consumeIdentity(nobody, true); gone.PIDNS != 0 || gone.CgroupNS != self.CgroupNS {
		t.Fatalf("an unreadable child in a pid namespace of its own reads %+v; want pid namespace 0 and this cgroup namespace", gone)
	}
}

// processState is the state letter /proc gives pid, or "" when it cannot be read.
func processState(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return ""
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
