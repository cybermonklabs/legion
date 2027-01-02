package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

func freshBuildingCheck(t *testing.T) (body []byte, pair string) {
	t.Helper()
	const cacheTag = "cpython-313"
	pycName, sumsName := bytecodeNames(cacheTag)
	pyc := []byte("synthetic checked hash-based bytecode\n")
	sums := hashFileOf([]byte(leakguardtest.Program), pyc, pycName)
	digest, ofProgram := bytecodePair(cacheTag, []byte(leakguardtest.Program), pyc, sums)
	if !ofProgram {
		t.Fatal("the test's bytecode pair is not of the check's module")
	}
	fixtures := t.TempDir()
	pycFile, sumsFile := filepath.Join(fixtures, pycName), filepath.Join(fixtures, sumsName)
	for path, written := range map[string][]byte{pycFile: pyc, sumsFile: sums} {
		if err := os.WriteFile(path, written, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	build := `mkdir "$here/__pycache__"; cp ` + shQuote(pycFile) + ` "$here/__pycache__/` + pycName + `"; cp ` + shQuote(sumsFile) + ` "$here/__pycache__/` + sumsName + `"; exit 0`
	return served(t, wholeCheck(t, buildBytecodeLauncher(build))), cacheTag + ":" + digest
}

type freshInstall struct {
	dir, build string
	pair       string
	logged     []string
	err        error
}

func installFresh(ctx context.Context, t *testing.T, body []byte, start procgroup.Starter, fresh bool) freshInstall {
	t.Helper()
	in := freshInstall{dir: filepath.Join(t.TempDir(), "leak-check"), build: t.TempDir()}
	in.pair, in.err = InstallServed(ctx, ServedInstall{Dir: in.dir, BuildDir: in.build, Tag: theTag, Body: body, Start: start, FreshOnGroupRefusal: fresh,
		Log: func(format string, args ...any) { in.logged = append(in.logged, fmt.Sprintf(format, args...)) }})
	return in
}

func (in freshInstall) requireNothingPublished(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(in.dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the failed install left %s (%v), want nothing there", in.dir, err)
	}
	if left := leftovers(t, in.dir); len(left) != 0 {
		t.Errorf("the failed install left %v beside %s, want nothing", left, in.dir)
	}
	if left := entriesOf(t, in.build); len(left) != 0 {
		t.Errorf("the failed install left %v under its build directory %s, want nothing", left, in.build)
	}
}

const (
	freshAttempts       = 3
	groupRefusalWords   = "EPERM starting a child"
	freshRetryWords     = "; starting a fresh child"
	freshExhaustedWords = "each from a fresh child"
)

func freshRetry(line, arg string) bool {
	return strings.Contains(line, arg) && strings.Contains(line, syscall.EPERM.Error()) &&
		strings.Contains(line, groupRefusalWords) && strings.Contains(line, freshRetryWords)
}

func TestAnOptedInInstallStartsEachRunOfTheCheckAgainFromAFreshChildAfterAGroupRefusal(t *testing.T) {
	t.Parallel()
	body, pair := freshBuildingCheck(t)
	start, starts := leakguardtest.RefusingStarts(t, procgroup.NoReaper, 1, syscall.EPERM)
	in := installFresh(bound(t), t, body, start, true)
	if in.err != nil || in.pair != pair {
		t.Fatalf("an install whose first start of --help and of --build-bytecode were each refused = %q, %v, want the pair %q that the fresh --build-bytecode built; it logged %q", in.pair, in.err, pair, in.logged)
	}
	if tag := recordedTag(t, in.dir); tag != theTag+"\n" {
		t.Errorf("the install records %q, want %q", tag, theTag+"\n")
	}
	if len(in.logged) != 2 || !freshRetry(in.logged[0], "--help") || !freshRetry(in.logged[1], "--build-bytecode") {
		t.Errorf("the install logged %q, want one retry line for --help and then one for --build-bytecode, each naming the group refusal", in.logged)
	}
	if got := starts.Attempts(); got != 4 {
		t.Errorf("the starter was given %d starts, want 4: each run refused once and then started", got)
	}
	if runs, beforeExit := starts.Dones(); !slices.Equal(runs, []int{1, 1}) || beforeExit != 0 {
		t.Errorf("the dones of the started runs ran %v times, %d of them before the run's exit was read, want each once after its exit was read", runs, beforeExit)
	}
}

func TestAnOptedInInstallWhoseRunIsRefusedOnEveryAttemptFailsNamingTheRefusal(t *testing.T) {
	t.Parallel()
	body, _ := freshBuildingCheck(t)
	start, starts := leakguardtest.RefusingStarts(t, procgroup.NoReaper, freshAttempts, syscall.EPERM)
	in := installFresh(bound(t), t, body, start, true)
	if in.err == nil || in.pair != "" || !errors.Is(in.err, syscall.EPERM) ||
		!strings.Contains(in.err.Error(), groupRefusalWords) || !strings.Contains(in.err.Error(), freshExhaustedWords) {
		t.Fatalf("an install whose --help start was refused on every attempt = %q, %v, want it refused naming the group refusal", in.pair, in.err)
	}
	if len(in.logged) != freshAttempts-1 || slices.ContainsFunc(in.logged, func(line string) bool { return !freshRetry(line, "--help") }) {
		t.Errorf("the install logged %q, want %d retry lines for --help, one before each fresh attempt", in.logged, freshAttempts-1)
	}
	if got := starts.Attempts(); got != freshAttempts {
		t.Errorf("the starter was given %d starts, want %d", got, freshAttempts)
	}
	if runs, _ := starts.Dones(); len(runs) != 0 {
		t.Errorf("the starter started %d runs, want none", len(runs))
	}
	in.requireNothingPublished(t)
}

func TestAnInstallThatDidNotOptInFailsAtTheFirstGroupRefusal(t *testing.T) {
	t.Parallel()
	body, _ := freshBuildingCheck(t)
	start, starts := leakguardtest.RefusingStarts(t, procgroup.NoReaper, 1, syscall.EPERM)
	in := installFresh(bound(t), t, body, start, false)
	if in.err == nil || !errors.Is(in.err, syscall.EPERM) || strings.Contains(in.err.Error(), groupRefusalWords) {
		t.Fatalf("an install that did not opt in, whose first --help start was refused = %v, want the refusal itself", in.err)
	}
	if len(in.logged) != 0 {
		t.Errorf("the install logged %q, want no retry", in.logged)
	}
	if got := starts.Attempts(); got != 1 {
		t.Errorf("the starter was given %d starts, want the one refused", got)
	}
	in.requireNothingPublished(t)
}

func TestAnOptedInInstallStartsNoFreshChildForAStartThatFailedOtherwise(t *testing.T) {
	t.Parallel()
	body, _ := freshBuildingCheck(t)
	start, starts := leakguardtest.RefusingStarts(t, procgroup.NoReaper, 1, syscall.EACCES)
	in := installFresh(bound(t), t, body, start, true)
	if in.err == nil || !errors.Is(in.err, syscall.EACCES) || strings.Contains(in.err.Error(), groupRefusalWords) {
		t.Fatalf("an install whose first --help start failed with EACCES = %v, want that failure itself", in.err)
	}
	if len(in.logged) != 0 {
		t.Errorf("the install logged %q, want no retry", in.logged)
	}
	if got := starts.Attempts(); got != 1 {
		t.Errorf("the starter was given %d starts, want the one that failed", got)
	}
	in.requireNothingPublished(t)
}

func TestAnOptedInInstallWhoseContextEndsAtAGroupRefusalStartsNoFreshChild(t *testing.T) {
	t.Parallel()
	body, _ := freshBuildingCheck(t)
	ctx, cancel := context.WithCancel(bound(t))
	t.Cleanup(cancel)
	refusing, starts := leakguardtest.RefusingStarts(t, procgroup.NoReaper, 1, syscall.EPERM)
	start := func(cmd *exec.Cmd) (func(), error) {
		done, err := refusing(cmd)
		if err != nil {
			cancel()
		}
		return done, err
	}
	in := installFresh(ctx, t, body, start, true)
	if in.err == nil || !errors.Is(in.err, context.Canceled) || errors.Is(in.err, syscall.EPERM) {
		t.Fatalf("an install whose context ended at its first --help start's refusal = %v, want the context's end and not the refusal", in.err)
	}
	if runs, _ := starts.Dones(); len(runs) != 0 {
		t.Errorf("the starter started %d runs after the install's context ended, want none: each attempt runs under the install's one context", len(runs))
	}
	in.requireNothingPublished(t)
}
