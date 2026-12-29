package leakguard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

type aPush struct {
	t   *testing.T
	req PushRequest
}

func (p aPush) through(guard *Guard) error {
	return guard.Push(bound(p.t), p.req)
}

func aPushOf(t *testing.T, files map[string]string) aPush {
	t.Helper()
	dir := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	fixture.Run(dir, fixturegit.InitWorkTree("", "main")...)
	noAutoMaintenance(fixture, "git", dir)
	head := commitFiles(t, fixture, dir, files, "a commit of the test's files")
	return aPush{t: t, req: PushRequest{
		Dir:     dir,
		Remote:  "origin",
		URL:     destinationAt(t, fixture, dir),
		Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
	}}
}

func gitFirst(t *testing.T, script string) *Guard {
	t.Helper()
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public,
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestTheRulePassScansARecordAsItArrives(t *testing.T) {
	t.Parallel()
	pass := fixtureRules(t).newPass(bound(t))
	const text = "the runner answers at " + leakguardtest.RulesHost
	if err := pass.add(Record{Label: "notes.md", Text: text}); err != nil {
		t.Fatal(err)
	}
	want := []string{leakguardtest.ReportLine("notes.md", leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, text)}
	if !slices.Equal(pass.report.shown, want) {
		t.Fatalf("after the record was added the report is %q, want %q", pass.report.shown, want)
	}
	if err := pass.add(Record{Label: "notes.md", Text: "a line of nothing in particular"}); err != nil {
		t.Fatal(err)
	}
	if got := refusal(t, pass.end("the push")).Lines; !slices.Equal(got, want) {
		t.Fatalf("the refusal is %q, want %q", got, want)
	}
}

func TestTheRulePassReadsTheListingAsGitWritesIt(t *testing.T) {
	t.Parallel()
	repo, files := t.TempDir(), t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	fixture.Run(repo, fixturegit.InitWorkTree("", "main")...)
	noAutoMaintenance(fixture, "git", repo)
	entry := func(path, content string) string {
		t.Helper()
		file := filepath.Join(files, path)
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		blob := fixture.Run(repo, "git", "hash-object", "-w", file)
		return "printf ':000000 100644 " + strings.Repeat("0", len(blob)) + " " + blob + " A\\000" + path + "\\000'\n"
	}
	seen := filepath.Join(t.TempDir(), "the first line was scanned")
	guard := gitFirst(t, "case \" $* \" in\n*\" --raw \"*)\n  "+
		entry("f.md", "the runner answers at "+leakguardtest.RulesHost+"\n")+
		"  "+awaitFile(seen)+"\n  "+
		entry("g.md", "a second line of nothing\n")+
		"  exit ;;\nesac\nexec "+shQuote(fixturegit.CompiledGit(t))+" \"$@\"\n")
	ctx := testwait.Context(t)
	pass := fixtureRules(t).newPass(ctx)
	made := false
	emit := func(record Record) error {
		if err := pass.add(record); err != nil {
			return err
		}
		if len(pass.report.shown) > 0 && !made {
			made = true
			return os.WriteFile(seen, nil, 0o600)
		}
		return nil
	}
	if err := guard.fileLines(ctx, repo, "commit", "HEAD", 1, emit); err != nil {
		t.Fatalf("the read of the commit's files: %v", err)
	}
	want := []string{leakguardtest.ReportLine("f.md", leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, "the runner answers at "+leakguardtest.RulesHost)}
	if got := refusal(t, pass.end("the push")).Lines; !slices.Equal(got, want) {
		t.Fatalf("the refusal is %q, want %q", got, want)
	}
}

func TestEveryAddedLineIsReadWholeAsGitWritesIt(t *testing.T) {
	t.Parallel()
	var many strings.Builder
	for i := range 2000 {
		if i%500 == 7 {
			fmt.Fprintf(&many, "line %d names %s\n", i, leakguardtest.RulesHost)
			continue
		}
		fmt.Fprintf(&many, "line %d of a file of many lines\n", i)
	}
	long := strings.Repeat("a long line of nothing ", 192<<10/23) + leakguardtest.RulesHost
	push := aPushOf(t, map[string]string{"many.md": many.String(), "long.md": "before\n" + long + "\nafter\n"})
	err := push.through(guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public))
	want := append([]string{"long.md: " + leakguardtest.RulesHostClass}, slices.Repeat([]string{"many.md: " + leakguardtest.RulesHostClass}, 4)...)
	reports(t, refusal(t, err).Lines, want...)
}

func holdUntilEnd(t *testing.T) string {
	t.Helper()
	held := filepath.Join(t.TempDir(), "held")
	if err := os.WriteFile(held, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(held) })
	return "while [ -e " + shQuote(held) + " ] && kill -0 " + strconv.Itoa(os.Getpid()) + " 2>/dev/null; do sleep 0.1; done"
}

func awaitFile(path string) string {
	return "while [ ! -e " + shQuote(path) + " ]; do kill -0 " + strconv.Itoa(os.Getpid()) + " 2>/dev/null || exit 1; sleep 0.1; done"
}

type waits struct {
	listing error
	saw     bool
}

func (w *waits) record(argv []string, err error) {
	if slices.Contains(argv, "--raw") {
		w.listing, w.saw = err, true
	}
}

func TestTheReadEndsAtOnceAfterAnErrorOfWait(t *testing.T) {
	t.Parallel()
	const exitDelay = 7 * time.Second
	failed := exec.Command("sh", "-c", "exit 3").Run()
	var exitErr *exec.ExitError
	if !errors.As(failed, &exitErr) {
		t.Fatalf("the failing command answered %v, want an *exec.ExitError", failed)
	}
	for _, tc := range []struct {
		name    string
		waitErr error
		want    time.Duration
	}{
		{name: "git exited 0", waitErr: nil, want: exitDelay},
		{name: "exec's wait for the standard error ran out", waitErr: exec.ErrWaitDelay, want: 0},
		{name: "git failed", waitErr: exitErr, want: 0},
	} {
		if got := readEndDelay(tc.waitErr, exitDelay); got != tc.want {
			t.Errorf("%s: the read ends %s after Wait, want %s", tc.name, got, tc.want)
		}
	}
}

func TestAReadEndsAfterGitExitsThoughAProcessHoldsItsOutput(t *testing.T) {
	t.Parallel()
	push := aPushOf(t, map[string]string{"notes.md": "a line of nothing\nthe runner answers at " + leakguardtest.RulesHost + "\n"})
	want := refusal(t, push.through(guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public))).Lines
	git := fixturegit.CompiledGit(t)
	guard := gitFirst(t, "case \" $* \" in\n"+
		"*\" --raw \"*) ("+holdUntilEnd(t)+") 2>/dev/null &\n  exec "+shQuote(git)+" \"$@\" ;;\n"+
		"*) exec "+shQuote(git)+" \"$@\" ;;\nesac\n")
	var seen waits
	guard.onWait = seen.record
	var err error
	answered(t, "the push whose listing a process that outlived git holds", func() { err = guard.Push(context.Background(), push.req) })
	if got := refusal(t, err).Lines; !slices.Equal(got, want) {
		t.Fatalf("the report is %q, want the one with no holding process, %q", got, want)
	}
	if !seen.saw || seen.listing != nil {
		t.Errorf("the listing's Wait answered %v (ran: %t), want nil", seen.listing, seen.saw)
	}
}

func TestWaitAnswersAnErrorWhereAProcessHoldsBothOfGitsOutputs(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	for _, tc := range []struct {
		name  string
		then  string
		check func(t *testing.T, push aPush, err error, waitErr error)
	}{
		{
			name: "git exits 0",
			then: "exit 0",
			check: func(t *testing.T, push aPush, err error, waitErr error) {
				want := refusal(t, push.through(guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public))).Lines
				if got := refusal(t, err).Lines; !slices.Equal(got, want) {
					t.Errorf("the report is %q, want the one with no holding process, %q", got, want)
				}
				if !errors.Is(waitErr, exec.ErrWaitDelay) {
					t.Errorf("the listing's Wait answered %v, want exec.ErrWaitDelay", waitErr)
				}
			},
		},
		{
			name: "git exits 3",
			then: "exit 3",
			check: func(t *testing.T, _ aPush, err error, waitErr error) {
				says(t, setupFailure(t, err), "what the push adds could not be read: git diff-tree exited 3")
				var exitErr *exec.ExitError
				if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 3 {
					t.Errorf("the listing's Wait answered %v, want git's *exec.ExitError of status 3", waitErr)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			push := aPushOf(t, map[string]string{"notes.md": "a line of nothing\nthe runner answers at " + leakguardtest.RulesHost + "\n"})
			guard := gitFirst(t, "case \" $* \" in\n"+
				"*\" --raw \"*) ("+holdUntilEnd(t)+") &\n  "+shQuote(git)+" \"$@\" || exit\n  "+tc.then+" ;;\n"+
				"*) exec "+shQuote(git)+" \"$@\" ;;\nesac\n")
			var seen waits
			guard.onWait = seen.record
			var err error
			answered(t, "the push whose listing a process that outlived git holds", func() { err = guard.Push(context.Background(), push.req) })
			if !seen.saw {
				t.Fatal("the listing's git was not run")
			}
			tc.check(t, push, err, seen.listing)
		})
	}
}

func TestAReadEndsAtThePipesEndOnceTheChildExits(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.waitDelay = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	var read []byte
	status, err := guard.readOutput(ctx, child{argv: []string{"sh", "-c", "printf 'a line\\n'"}}, func(r io.Reader) error {
		var err error
		read, err = io.ReadAll(r)
		return err
	})
	if err != nil || status != 0 || string(read) != "a line\n" {
		t.Fatalf("the read answered status %d, %v, and %q, want 0, no error and the child's line", status, err, read)
	}
}

func TestAReadAfterTheChildExitedTakesWhatThePipeHeldAndNoMore(t *testing.T) {
	t.Parallel()
	out, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer in.Close()
	if _, err := in.Write(bytes.Repeat([]byte("A"), 1000)); err != nil {
		t.Fatal(err)
	}
	reader := &pipeReader{ctx: context.Background(), file: out}
	reader.exited.Store(true)
	first := make([]byte, 100)
	n, err := reader.Read(first)
	if err != nil {
		t.Fatalf("the first read: %v", err)
	}
	if _, err := in.Write(bytes.Repeat([]byte("B"), 1000)); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("the rest of the read: %v", err)
	}
	got := string(append(first[:n], rest...))
	if got != strings.Repeat("A", 1000) {
		t.Fatalf("read %d bytes (%d of them B), want the 1000 of A alone", len(got), strings.Count(got, "B"))
	}
}

func TestAReadEndsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	out, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer in.Close()
	ctx, cancel := context.WithCancel(context.Background())
	reader, stop := newPipeReader(ctx, out)
	defer stop()
	read := make(chan error, 1)
	go func() {
		_, err := reader.Read(make([]byte, 16))
		read <- err
	}()
	cancel()
	if err := testwait.Receive(t, "the read to end when its context ended (the pipe's read deadline)", read); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the read answered %v, want os.ErrDeadlineExceeded", err)
	}
}

func TestReadOutputEndsAtOnceAfterAFailedChildThoughAProcessHoldsItsOutput(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.waitDelay = time.Hour
	argv := []string{"sh", "-c", "(" + holdUntilEnd(t) + ") 2>/dev/null &\nprintf 'a line\\n'\nexit 3"}
	var read []byte
	var status int
	var err error
	answered(t, "the read whose output a process that outlived the child holds", func() {
		status, err = guard.readOutput(context.Background(), child{argv: argv}, func(r io.Reader) error {
			var err error
			read, err = io.ReadAll(r)
			return err
		})
	})
	if err != nil || status != 3 || string(read) != "a line\n" {
		t.Fatalf("the read answered status %d, %v, and %q, want 3, no error and the child's line", status, err, read)
	}
}

func TestReadOutputEndsWhenItsContextEndsAfterTheChildExited(t *testing.T) {
	t.Parallel()
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	guard.waitDelay = time.Hour
	argv := []string{"sh", "-c", "(" + holdUntilEnd(t) + ") 2>/dev/null &\necho $$"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reap := max(min(time.Minute, testwait.Remaining(t)-5*time.Second), 2*time.Second)
	var err error
	answered(t, "the read whose child has exited and whose context then ended", func() {
		_, err = guard.readOutput(ctx, child{argv: argv}, func(r io.Reader) error {
			line, err := bufio.NewReader(r).ReadString('\n')
			if err != nil {
				return fmt.Errorf("the child's process id: %w", err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil {
				return fmt.Errorf("the child's process id %q: %w", line, err)
			}
			if !testwait.Holds(reap, testwait.Poll, func() bool { return syscall.Kill(pid, 0) != nil }) {
				return fmt.Errorf("the child, process %d, was not reaped within %s", pid, reap)
			}
			cancel()
			_, err = io.ReadAll(r)
			return err
		})
	})
	var stop *stoppedError
	if !errors.As(err, &stop) {
		t.Fatalf("readOutput answered %v, want the stop of its context's end", err)
	}
}

func TestAReadThatFindsFewerBytesThanItCountedFails(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("the write end closed: %t", closed), func(t *testing.T) {
			out, in, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			defer in.Close()
			if _, err := in.Write(bytes.Repeat([]byte("A"), 1000)); err != nil {
				t.Fatal(err)
			}
			if closed {
				_ = in.Close()
			}
			reader := &pipeReader{ctx: context.Background(), file: out}
			reader.exited.Store(true)
			if _, err := reader.Read(make([]byte, 100)); err != nil {
				t.Fatalf("the first read: %v", err)
			}
			if n, err := io.ReadFull(out, make([]byte, 500)); err != nil {
				t.Fatalf("the test's own read of %d bytes: %v", n, err)
			}
			if _, err := io.ReadAll(reader); !errors.Is(err, errShortPipe) {
				t.Fatalf("the read of the rest answered %v, want errShortPipe", err)
			}
		})
	}
}

func TestAListingReadEndsWithItsBoundThoughAnEscapedProcessHoldsThePipe(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid on this machine")
	}
	push := aPushOf(t, map[string]string{"notes.md": "a line of nothing in particular\n"})
	git := fixturegit.CompiledGit(t)
	files := t.TempDir()
	entered, pids, ready := filepath.Join(files, "listing"), filepath.Join(files, "holder"), filepath.Join(files, "ready")
	hold := holdUntilEnd(t)
	holder := "echo $$ > " + shQuote(pids) + "\n: > " + shQuote(ready) + "\n" + hold
	holderPID := 0
	holderIsOurs := func() bool {
		if holderPID < 2 {
			return false
		}
		cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", holderPID))
		return err == nil && bytes.Contains(cmdline, []byte("\x00"+holder+"\x00"))
	}
	pidIn := func(path string) (int, error) {
		text, err := os.ReadFile(path)
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimSpace(string(text)))
	}
	stopHolder := func() {
		if holderPID == 0 {
			holderPID, _ = pidIn(pids)
		}
		if !holderIsOurs() {
			return
		}
		group, err := syscall.Getpgid(holderPID)
		if err != nil || group != holderPID {
			t.Errorf("the escaped holder %d has process group %d: %v", holderPID, group, err)
			return
		}
		if err := syscall.Kill(-holderPID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("stop the escaped holder's process group %d: %v", holderPID, err)
		}
		teardown, stopTeardown := testwait.TeardownContext(t)
		defer stopTeardown()
		ticker := time.NewTicker(testwait.Poll)
		defer ticker.Stop()
		for holderIsOurs() {
			select {
			case <-teardown.Done():
				t.Errorf("the escaped holder %d did not end during cleanup: %v", holderPID, teardown.Err())
				return
			case <-ticker.C:
			}
		}
	}
	guard := gitFirst(t, "case \" $* \" in\n"+
		"*\" --raw \"*) echo $$ > "+shQuote(entered)+"\n  setsid sh -c "+shQuote(holder)+" 2>/dev/null &\n"+
		"  "+awaitFile(ready)+"\n"+
		"  "+shQuote(git)+" \"$@\"\n  "+hold+" ;;\n"+
		"*) exec "+shQuote(git)+" \"$@\" ;;\nesac\n")
	var seen waits
	guard.onWait = seen.record
	hang := testwait.Context(t)
	ctx, pass, cancel := testwait.StandInDeadline(hang)
	var pushErr error
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		stopHolder()
		testwait.Receive(t, "the push whose listing an escaped process holds to end during cleanup", done)
	})
	go func() {
		pushErr = guard.Push(ctx, push.req)
		close(done)
	}()
	testwait.Until(t, "the --raw listing and its escaped holder's readiness", func() ([2]error, bool) {
		select {
		case <-done:
			t.Fatalf("the push answered %v before the --raw listing and its escaped holder were ready", pushErr)
		default:
		}
		_, listingErr := os.Stat(entered)
		_, holderErr := os.Stat(ready)
		return [2]error{listingErr, holderErr}, listingErr == nil && holderErr == nil
	})
	readPID := func(path string) int {
		t.Helper()
		pid, err := pidIn(path)
		if err != nil || pid < 2 {
			t.Fatalf("the process id in %s is %d: %v", path, pid, err)
		}
		return pid
	}
	listingPID := readPID(entered)
	holderPID = readPID(pids)
	if !holderIsOurs() {
		t.Fatalf("process %d is not the escaped holder this test started", holderPID)
	}
	group, err := syscall.Getpgid(holderPID)
	if err != nil || group != holderPID || group == listingPID {
		t.Fatalf("the escaped holder %d has process group %d, want its own, outside listing process %d: %v", holderPID, group, listingPID, err)
	}
	pipe, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/1", listingPID))
	if err != nil || !strings.HasPrefix(pipe, "pipe:[") {
		t.Fatalf("the listing's standard output is %q, want its pipe: %v", pipe, err)
	}
	if hang.Err() != nil {
		t.Fatalf("the hang guard ended before the listing's deadline event: %v", hang.Err())
	}
	pass(nil)
	testwait.Receive(t, "the push whose listing an escaped process holds", done)
	if !seen.saw {
		t.Fatalf("the push answered %v without waiting for the --raw listing", pushErr)
	}
	failed := setupFailure(t, pushErr)
	if failed.Why != "what the push adds could not be read" {
		t.Fatalf("the setup failure names %q, want the push-record read: %v", failed.Why, failed)
	}
	var stop *stoppedError
	if !errors.As(failed.Err, &stop) || stop.program != "git" || stop.cancelled ||
		!errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the push-record read answered %v under context %v, want git stopped by its deadline, not a cancel", failed.Err, ctx.Err())
	}
	says(t, failed, "was stopped by its bound")
	if !holderIsOurs() {
		t.Fatalf("the escaped holder %d ended before the guarded listing read", holderPID)
	}
	if got, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/1", holderPID)); err != nil || got != pipe {
		t.Fatalf("the escaped holder's standard output is %q, want the listing's pipe %q after the read ended: %v", got, pipe, err)
	}
}

func TestARenamedPathIsReadAsItsNewPath(t *testing.T) {
	t.Parallel()
	push := aPushOf(t, map[string]string{"old.md": "a line of nothing in particular\n"})
	fixture := fixturegit.Isolated(t, t.TempDir())
	base := push.req.Updates[0].LocalSHA
	path := "docs/" + leakguardtest.Word + "/notes.md"
	if err := os.MkdirAll(filepath.Join(push.req.Dir, filepath.Dir(path)), 0o700); err != nil {
		t.Fatal(err)
	}
	fixture.Run(push.req.Dir, "git", "mv", "old.md", path)
	fixture.Run(push.req.Dir, "git", "commit", "--quiet", "-m", "a rename")
	push.req.Updates = []Update{{LocalRef: "refs/heads/main", LocalSHA: fixture.Run(push.req.Dir, "git", "rev-parse", "HEAD"), RemoteRef: "refs/heads/main", RemoteSHA: base}}
	reports(t, refusal(t, push.through(guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public))).Lines,
		path+": "+leakguardtest.WordPathClass, path+": "+leakguardtest.WordClass)
}

func TestAPathWithASpaceIsReportedAsItself(t *testing.T) {
	t.Parallel()
	push := aPushOf(t, map[string]string{
		"a named file.md":     "the runner answers at " + leakguardtest.RulesHost + "\n",
		"a named\tand tab.md": "the runner answers at " + leakguardtest.RulesHost + "\n",
	})
	err := push.through(guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public))
	reports(t, refusal(t, err).Lines, `a named\tand tab.md: `+leakguardtest.RulesHostClass, "a named file.md: "+leakguardtest.RulesHostClass)
}

func TestARefusalNamesAtMostItsBoundOfLines(t *testing.T) {
	t.Parallel()
	path := "docs/" + leakguardtest.Word + "-notes.md"
	for _, tc := range []struct {
		name  string
		lines int
		left  int
	}{
		{name: "fewer lines than the bound", lines: 3},
		{name: "the bound's own number of lines", lines: maxLinesShown - 2},
		{name: "one line more than the bound", lines: maxLinesShown - 1, left: 1},
		{name: "more lines than the bound", lines: maxLinesShown + 5, left: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var content strings.Builder
			today := []string{
				path + ": " + leakguardtest.WordPathClass + ": matched the path",
				leakguardtest.ReportLine(path, leakguardtest.WordClass, "/"+leakguardtest.Word+"-", 1, path),
			}
			for i := range tc.lines {
				line := fmt.Sprintf("line %d names %s", i, leakguardtest.RulesHost)
				content.WriteString(line + "\n")
				today = append(today, leakguardtest.ReportLine(path, leakguardtest.RulesHostClass, leakguardtest.RulesHost, i+1, line))
			}
			want := today
			if tc.left > 0 {
				want = append(today[:maxLinesShown:maxLinesShown], fmt.Sprintf("… and %d more matches not shown", tc.left))
			}
			push := aPushOf(t, map[string]string{path: content.String()})
			got := refusal(t, push.through(guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public))).Lines
			if !slices.Equal(got, want) {
				t.Fatalf("the report is %d lines ending %q, want %d lines ending %q", len(got), got[max(0, len(got)-2):], len(want), want[max(0, len(want)-2):])
			}
		})
	}
}

func TestARefusalCountsEachMatchPastItsBoundAndKeepsNothingOfIt(t *testing.T) {
	t.Parallel()
	const lines, shownAgain, leftOutAgain = 300, 3, 200
	record := func(i int) Record {
		return Record{Label: "notes.md", Text: fmt.Sprintf("line %d names %s", i, leakguardtest.RulesHost), Path: "notes.md", FirstLine: i + 1}
	}
	pass := fixtureRules(t).newPass(bound(t))
	counted := 0
	add := func(i int) {
		t.Helper()
		if err := pass.add(record(i)); err != nil {
			t.Fatal(err)
		}
		if i >= maxLinesShown {
			counted++
		}
	}
	for i := range lines {
		add(i)
		if i >= maxLinesShown && i%10 == 0 {
			add(shownAgain)
			add(leftOutAgain)
		}
	}
	want := make([]string, maxLinesShown)
	for i := range want {
		r := record(i)
		want[i] = leakguardtest.ReportLine(r.Label, leakguardtest.RulesHostClass, leakguardtest.RulesHost, r.FirstLine, r.Text)
	}
	if !slices.Equal(pass.report.shown, want) {
		t.Errorf("the report shows %d lines, from %q, want the first %d lines, each once", len(pass.report.shown), pass.report.shown[:min(2, len(pass.report.shown))], maxLinesShown)
	}
	if pass.report.left != counted {
		t.Errorf("the report counts %d matches past its bound, want %d, each add past the bound that is not a line it shows", pass.report.left, counted)
	}
	report := reflect.ValueOf(pass.report)
	for i := range report.NumField() {
		name, field := report.Type().Field(i).Name, report.Field(i)
		switch {
		case field.CanInt():
		case field.Kind() == reflect.Map || field.Kind() == reflect.Slice:
			if field.Len() > maxLinesShown {
				t.Errorf("the report keeps %s, %d entries after %d matching lines, want at most its %d shown lines: nothing of a line past them", name, field.Len(), lines, maxLinesShown)
			}
		default:
			t.Errorf("the report keeps %s, a %s, want its shown lines and counts alone", name, field.Kind())
		}
	}
	got := refusal(t, pass.end("the push")).Lines
	if last := fmt.Sprintf("… and %d more matches not shown", counted); len(got) != maxLinesShown+1 || got[maxLinesShown] != last {
		t.Errorf("the refusal is %d lines ending %q, want %d lines ending %q", len(got), got[len(got)-1], maxLinesShown+1, last)
	}
}
