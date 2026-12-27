package ghroute

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAHelpReadThatTimesOutStopsWhatGhStarted(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads from it whether gh's helper is still running", err)
	}
	read := func(t *testing.T, parent context.Context, gh string, run func(context.Context, string, []string, []string) (string, error)) (<-chan error, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		answered, ended := make(chan error, 1), make(chan struct{})
		go func() {
			defer close(ended)
			_, err := run(ctx, gh, os.Environ(), []string{"pr"})
			answered <- err
		}()
		t.Cleanup(func() {
			cancel()
			testwait.Receive(t, "the help read to end after its cancel", ended)
		})
		return answered, cancel
	}
	t.Run("a gh that never answers is stopped at the timeout", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		gh, ghPid := filepath.Join(dir, "gh"), filepath.Join(dir, "gh.pid")
		const ghSeconds = "86398"
		if err := execfile.Write(gh, []byte("#!/bin/sh\n"+ghroutetest.HoldsStandIn(ghPid, ghSeconds)), 0o700); err != nil {
			t.Fatal(err)
		}
		ghroutetest.KillRecordedHelper(t, ghPid, ghSeconds)
		deadline := testwait.NewPassedDeadline()
		answered, _ := read(t, deadline, gh, func(ctx context.Context, gh string, env, path []string) (string, error) {
			return readHelp(ctx, gh, env, path, 48*time.Hour)
		})
		testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll, "gh to start", func() bool {
			_, running := ghroutetest.RecordedHelper(ghPid, ghSeconds)
			return running
		})
		deadline.Pass()
		err := testwait.Receive(t, "the help read of a gh that never answers to end once its deadline passed", answered)
		if err == nil || !helpTimedOutStopped.MatchString(err.Error()) {
			t.Fatalf("ReadHelp of a gh that never answers, its deadline passed = %v; want it to match %q", err, helpTimedOutStopped)
		}
	})
	t.Run("a timeout that passed before gh started is said as the timeout", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		gh, ran := filepath.Join(dir, "gh"), filepath.Join(dir, "ran")
		if err := execfile.Write(gh, []byte("#!/bin/sh\n: >"+shellprefix.Literal(ran)+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		answered, _ := read(t, context.Background(), gh, func(ctx context.Context, gh string, env, path []string) (string, error) {
			return readHelp(ctx, gh, env, path, 0)
		})
		err := testwait.Receive(t, "the help read whose timeout has passed to end", answered)
		if want := "gh did not answer its help within 0s: the time passed before gh started"; err == nil || err.Error() != want {
			t.Fatalf("ReadHelp under a timeout that passed before gh started = %v; want %q", err, want)
		}
		if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("gh ran (%v) under a timeout that had passed", err)
		}
	})
	t.Run("the stop reaches the helper gh started", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		gh, ghPid, helperPid := filepath.Join(dir, "gh"), filepath.Join(dir, "gh.pid"), filepath.Join(dir, "helper.pid")
		const ghSeconds, helperSeconds = "86400", "86399"
		script := "#!/bin/sh\nsleep " + helperSeconds + " </dev/null >/dev/null 2>&1 &\necho $! >" + shellprefix.Literal(helperPid) + "\n" + ghroutetest.HoldsStandIn(ghPid, ghSeconds)
		if err := execfile.Write(gh, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		ghroutetest.KillRecordedHelper(t, helperPid, helperSeconds)
		ghroutetest.KillRecordedHelper(t, ghPid, ghSeconds)
		answered, stop := read(t, context.Background(), gh, ReadHelp)
		var pid int
		testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll, "gh to record the helper it starts", func() bool {
			var running bool
			pid, running = ghroutetest.RecordedHelper(helperPid, helperSeconds)
			return running
		})
		stop()
		err := testwait.Receive(t, "the help read to end once its context ended", answered)
		if want := "gh's help read was stopped, with its process group: context canceled"; err == nil || err.Error() != want {
			t.Fatalf("ReadHelp of a gh that never answers, its context ended = %v; want %q", err, want)
		}
		testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll,
			fmt.Sprintf("gh's helper (pid %d) to end once the help read was stopped: want the stop to reach gh's whole process group", pid),
			func() bool { return !ghroutetest.HelperRunning(pid, helperSeconds) })
	})
}

var helpTimedOutStopped = regexp.MustCompile(`^gh did not answer its help within \S+, and its process group was stopped$`)

func TestRoutingPreservesAReadThatCouldNotStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read func(*NotStarted) error
	}{
		{"the working directory's remotes", func(refusal *NotStarted) error {
			sel := &selectors{}
			return sel.fromWorkingDirectory(func() ([]Remote, error) { return nil, refusal }, false)
		}},
		{"gh's help", func(refusal *NotStarted) error {
			_, err := readGhCommand([]string{"api"}, "gh api", func([]string) (string, error) { return "", refusal })
			return err
		}},
		{"the private-name branch placeholder", func(refusal *NotStarted) error {
			parsed := ghArgs{positionals: []string{"repos/acme/widgets/contents/{branch}"}, values: map[string][]string{"method": {"PUT"}}}
			_, err := privateNamesBranchEndpoint(parsed, func() (string, error) { return "", refusal })
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refusal := &NotStarted{What: tc.name, Cause: context.DeadlineExceeded}
			err := tc.read(refusal)
			var got *NotStarted
			if !errors.As(err, &got) || got != refusal || err.Error() != refusal.Error() {
				t.Fatalf("routing refusal = %v, want the unchanged not-started refusal %v", err, refusal)
			}
		})
	}
}
