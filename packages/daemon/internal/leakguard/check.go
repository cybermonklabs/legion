package leakguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// The exit statuses the shared public leak check documents. Anything else is a setup failure: a
// status this package does not know is a check it does not understand, and a write it has not
// cleared.
//
// The first three are exported because they are the vocabulary a command that stands in for the
// check exits with as well — `legion leak-check`, which a pre-push hook runs — and a second copy
// of the three numbers is one an edit here would silently part from. checkWantsStdin stays
// unexported: it is a step of the gh shape's own handshake (Guard.askAgain), never a status this
// package answers a caller with. `legion leak-check` also exits StatusSetupFailure for a
// destination GitHub answers 404 for (a *NotFound), a write it has not cleared either.
const (
	StatusClean        = 0
	StatusSetupFailure = 2
	StatusRefused      = 3
	checkWantsStdin    = 4
)

// WhyNoCheck is the setup failure of a call that found no shared check at all. It is exported
// so that a caller that resolves the machine's check itself, and finds none, refuses the call
// with the same words before the guard is handed any check.
const WhyNoCheck = "the shared public leak check could not be found"

const whyOtherCheck = "the shared public leak check found is not the one the deployment names"

// CheckVar is the environment variable that names the shared check, the first place Resolve
// looks. It is exported because the daemon tells a pane the check it resolved under this name
// (runtime/tmux's panePairs), the Kubernetes runtime tells every role's container the copy the
// pod's launcher installed under it (runtime/sandbox's mainEnvironment, which owns the name
// against an operator's own value), the shim names that install under it for everything it
// starts where the environment names none (internal/shim's spawnOnce, through Installed), and a
// second copy of the string in any of them is one an edit here would silently part from.
const CheckVar = "PUBLIC_LEAK_CHECK"

const checkName = "public-leak-check.sh"

const pointerFile = "public-leak-check/path"

// Resolve is the shared public leak check's path, found the way the check itself says to find
// it: CheckVar, then public-leak-check.sh on PATH, then the pointer file under the
// configuration home, whose content is the path of the script. The guard's own Check option
// stands in front of all three: a caller that resolves the check itself hands it there, and a
// test hands the guard a stand-in. Where none of the three names a check at all — CheckVar unset,
// nothing of the check's name on any PATH entry, and no pointer file — the error is a noneNamed,
// which sharedCheck reads apart from a broken setup (brokenCheck): a check that is named and is
// no executable file, a file of the check's name on PATH that is no executable, and a pointer file
// that cannot be read or names nothing.
//
// A file of the check's name on PATH that does not run hides nothing behind it: the pointer file
// is still read, and a check it names is the answer. For a dangling link or a directory there,
// that is the check's own pre-push hook's order too, since its `command -v` finds nothing. For a
// file with no execute bit, the hook's `command -v` finds it and the hook refuses, where the guard
// runs the pointer's check: each either runs a check or refuses. The unusable PATH file is the
// answer only where nothing else names a check.
//
// Every call resolves again, and no answer is kept. The check is published often, and a guard
// that resolved one copy at start would keep running it: a text the current check refuses would
// pass, which is the one failure this package exists to prevent.
func (g *Guard) Resolve() (string, error) {
	if g.opts.Check != "" {
		return found(g.opts.Check, "the guard's own Check option")
	}
	env := g.base()
	if named := value(env, CheckVar); named != "" {
		return found(named, CheckVar)
	}
	searchPath := value(env, "PATH")
	if onPath, ok := lookpath.On(searchPath, checkName); ok {
		return onPath, nil
	}
	nothingElse := func(none error) error {
		if there := unusableOnPath(searchPath); there != "" {
			return brokenCheck{path: there, error: fmt.Errorf("%s names none, %s on PATH is no executable file, and no pointer file names a check", CheckVar, shownText(there))}
		}
		return noneNamed{none}
	}
	config := value(env, "XDG_CONFIG_HOME")
	if config == "" {
		if home := value(env, "HOME"); home != "" {
			config = filepath.Join(home, ".config")
		}
	}
	if config == "" {
		return "", nothingElse(errors.New(CheckVar + " names none, " + checkName + " is on no PATH entry, and there is no configuration home to read a pointer file from"))
	}
	pointer := filepath.Join(config, pointerFile)
	content, err := os.ReadFile(pointer)
	if err != nil {
		err = fmt.Errorf("%s names none, %s is on no PATH entry, and the pointer file %s could not be read: %w", CheckVar, checkName, shownText(pointer), withoutPath(err))
		if _, statErr := os.Lstat(pointer); errors.Is(statErr, fs.ErrNotExist) {
			return "", nothingElse(err)
		}
		return "", brokenCheck{path: pointer, error: err}
	}
	named := strings.TrimSpace(string(content))
	if named == "" {
		return "", brokenCheck{path: pointer, error: fmt.Errorf("the pointer file %s names no check", shownText(pointer))}
	}
	return found(named, "the pointer file "+shownText(pointer))
}

func unusableOnPath(searchPath string) string {
	for _, dir := range filepath.SplitList(searchPath) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, checkName)
		if _, err := os.Lstat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

type noneNamed struct{ error }

func (n noneNamed) Unwrap() error { return n.error }

// NoneNamed is whether err, an answer of Resolve, is that no place names a check at all: the one
// answer under which a deployment that names no checker runs a write with no shared check
// (sharedCheck). The tmux runtime reads it to say nothing at a launch where that is so.
func NoneNamed(err error) bool {
	var none noneNamed
	return errors.As(err, &none)
}

type brokenCheck struct {
	path string
	error
}

func (b brokenCheck) Unwrap() error { return b.error }

// BrokenAt is the path err, an answer of Resolve, names where the setup is broken (brokenCheck).
// The tmux runtime tells a pane that path as CheckVar, so the pane's `legion gh` refuses its
// writes as the daemon's own guard would, though the pane cannot read the place that named it: the
// path is not there, or it is no executable file (found), and either refuses every write the
// pane's guard runs over. A pane's git and jj run no leak guard at all (docs/deployment.md).
func BrokenAt(err error) (string, bool) {
	var broken brokenCheck
	if errors.As(err, &broken) {
		return broken.path, true
	}
	return "", false
}

type sharedRun struct {
	path    string
	program []byte
	dir     string
}

func (r sharedRun) remove() {
	if r.dir != "" {
		_ = rolefile.RemoveTree(r.dir)
	}
}

func (g *Guard) sharedCheck(what string) (sharedRun, error) {
	base := g.base()
	checker := value(base, CheckerVar)
	check, err := g.Resolve()
	if err != nil {
		if NoneNamed(err) && checker == "" {
			return sharedRun{}, nil
		}
		return sharedRun{}, &SetupFailure{What: what, Why: WhyNoCheck, Err: err}
	}
	if checker == "" {
		return sharedRun{path: check}, nil
	}
	held, err := readHeldCheck(check)
	switch {
	case err != nil:
		return sharedRun{}, &SetupFailure{What: what, Why: whyOtherCheck,
			Err: fmt.Errorf("%s=%s, and the manifest of the check at %s could not be read: %w", CheckerVar, checker, shownText(check), err)}
	case !strings.EqualFold(held.digest, checker):
		return sharedRun{}, &SetupFailure{What: what, Why: whyOtherCheck,
			Err: fmt.Errorf("%s=%s, and the check at %s has the manifest digest %s", CheckerVar, checker, shownText(check), held.digest)}
	}
	if bytecode := value(base, BytecodeCheckerVar); bytecode != "" {
		pair, err := readHeldBytecode(held.dir, bytecode, held.files[checkProgram])
		if err != nil {
			return sharedRun{}, &SetupFailure{What: what, Why: whyOtherCheck,
				Err: fmt.Errorf("%s=%s, and the bytecode pair of the check at %s could not be verified: %w", BytecodeCheckerVar, shownText(bytecode), shownText(check), err)}
		}
		held.bytecode = pair
	}
	dir, err := held.privateCopy(g.privateBase, g.privateFallback)
	if err != nil {
		return sharedRun{}, &SetupFailure{What: what, Why: "the shared public leak check could not be copied where only this role can reach it",
			Err: fmt.Errorf("the check at %s, of the manifest digest %s=%s: %w", shownText(check), CheckerVar, checker, err)}
	}
	return sharedRun{path: filepath.Join(dir, checkName), program: held.files[checkProgram], dir: dir}, nil
}

// PrivateCopyBase is where a guard under a deployment's digest makes the copy of the check it runs
// (privateCopy): in an issue pod, a role's own memory-backed private directory, which
// `legion launcher role-init` binds back at this path inside that role's own mount namespace alone
// (internal/launcher's FixedRoot and RolePrivateDir), so no other role of the pod reaches it,
// though every role runs as one user; the controller's pod mounts its one role's there. It is
// spelled here because internal/launcher imports this package, and internal/launcher's layout test
// holds it to the layout's names.
const PrivateCopyBase = "/var/run/legion/private"

// RoleStateBase is where a guard keeps a repository's private or internal visibility answer for
// PrivateVisibilityBound (keepVisibility): in an issue pod, the role's own memory-backed state
// directory, which `legion launcher role-init` binds back at this path inside that role's own
// mount namespace alone (internal/launcher's FixedRoot and RoleStateDir), so no other role of the
// pod reaches it, though every role runs as one user; the controller's pod mounts its one role's
// there. It lasts the pod's life and is not cleared per generation. It is spelled here because
// internal/launcher imports this package, and internal/launcher's layout test holds it to the
// layout's names.
const RoleStateBase = "/var/run/legion/state"

const privateCopyFallback = "/tmp"

func copyBase(base, fallback string) (string, error) {
	info, err := os.Stat(base)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fallback, nil
	case err != nil:
		return "", err
	case !info.IsDir():
		return "", fmt.Errorf("%s is no directory (%s)", base, info.Mode())
	}
	return base, nil
}

func (h heldCheck) privateCopy(base, fallback string) (string, error) {
	under, err := copyBase(base, fallback)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(under, "leak-check-")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = rolefile.RemoveTree(dir)
		return "", err
	}
	write := func(rel string, mode os.FileMode, body []byte) error {
		if err := programfile.Write(filepath.Join(dir, rel), os.O_EXCL|syscall.O_NOFOLLOW, mode, bytes.NewReader(body)); err != nil {
			_ = rolefile.RemoveTree(dir)
			return fmt.Errorf("%s: %w", rel, err)
		}
		return nil
	}
	for _, name := range ManifestFiles {
		mode := os.FileMode(0o400)
		if name == checkName {
			mode = 0o500
		}
		if err := write(name, mode, h.files[name]); err != nil {
			return "", err
		}
	}
	if h.bytecode != nil {
		bytecodePath := filepath.Join(dir, bytecodeDir)
		if err := os.Mkdir(bytecodePath, 0o700); err != nil {
			_ = rolefile.RemoveTree(dir)
			return "", err
		}
		if err := os.Chmod(bytecodePath, 0o700); err != nil {
			_ = rolefile.RemoveTree(dir)
			return "", err
		}
		pycName, sumsName := bytecodeNames(h.bytecode.cacheTag)
		for _, file := range []struct {
			name string
			body []byte
		}{{pycName, h.bytecode.pyc}, {sumsName, h.bytecode.sums}} {
			if err := write(bytecodeDir+"/"+file.name, 0o400, file.body); err != nil {
				return "", err
			}
		}
	}
	return dir, nil
}

func found(path, source string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", brokenCheck{path: path, error: fmt.Errorf("%s names %s, which is no absolute path", source, shownText(path))}
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return "", brokenCheck{path: path, error: fmt.Errorf("%s names %s, which is not there: %w", source, shownText(path), withoutPath(err))}
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		return "", brokenCheck{path: path, error: fmt.Errorf("%s names %s, which is no executable file (%s)", source, shownText(path), info.Mode())}
	}
	return path, nil
}

func promptsNothing(noAnswer string) []string {
	return []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=" + noAnswer,
		"SSH_ASKPASS=" + noAnswer,
		"SSH_ASKPASS_REQUIRE=force",
	}
}

func noAnswer(env []string) string {
	if path, ok := lookpath.On(value(env, "PATH"), "false"); ok {
		return path
	}
	return "/bin/false"
}

func modeArgv(path, mode string, args ...string) []string {
	if len(args) == 0 {
		return []string{path, mode}
	}
	return slices.Concat([]string{path, mode, "--"}, args)
}

type child struct {
	argv    []string
	dir     string
	env     []string
	environ []string
	inherit func(base []string) func(name, value string) bool
	stdin   io.Reader
	files   []*os.File
	stderr  io.Writer
	stdout  io.Writer
	output  func(stderr io.Writer) (io.Writer, func(status int))
}

func program(base []string, name string) string {
	if strings.ContainsRune(name, filepath.Separator) {
		return name
	}
	if path, ok := lookpath.On(value(base, "PATH"), name); ok {
		return path
	}
	return name
}

func (g *Guard) run(ctx context.Context, c child) (int, string, error) {
	cmd, killed := g.command(ctx, c)
	var printed bytes.Buffer
	cmd.Stdout, cmd.Stderr = &printed, &printed
	if c.stderr != nil {
		cmd.Stderr = c.stderr
	}
	if c.stdout != nil {
		cmd.Stdout = c.stdout
	}
	end := func(int) {}
	if c.output != nil {
		var through io.Writer
		through, end = c.output(cmd.Stderr)
		if c.stderr == nil && c.stdout == nil {
			cmd.Stdout = through
		}
		cmd.Stderr = through
	}
	if w := watchOf(ctx); w != nil {
		stdout := w.writer(cmd.Stdout)
		if c.stderr == nil && c.stdout == nil {
			cmd.Stderr = stdout
		}
		cmd.Stdout = stdout
	}
	started := time.Now()
	err := cmd.Start()
	if err == nil {
		left := joined(ctx, cmd.Process.Pid)
		err = cmd.Wait()
		left()
	}
	err = procgroup.Err(err)
	progressed(ctx)
	end(procgroup.ExitStatus(cmd.ProcessState))
	switch {
	case killed():
		return 0, printed.String(), stopped(ctx, c, started)
	case err != nil:
		return 0, printed.String(), err
	}
	return cmd.ProcessState.ExitCode(), printed.String(), nil
}

func (g *Guard) command(ctx context.Context, c child) (*exec.Cmd, func() bool) {
	base := g.base()
	cmd := exec.CommandContext(ctx, program(base, c.argv[0]), c.argv[1:]...)
	cmd.Dir = c.dir
	cmd.Env = c.environ
	if cmd.Env == nil {
		cmd.Env = g.env(base, c.inherit, c.env...)
	}
	cmd.Stdin = c.stdin
	cmd.ExtraFiles = c.files
	killed := procgroup.Configure(cmd)
	cmd.WaitDelay = g.exitDelay()
	return cmd, killed
}

func (g *Guard) exitDelay() time.Duration {
	if g.waitDelay > 0 {
		return g.waitDelay
	}
	return procgroup.WaitDelay
}

func stopped(ctx context.Context, c child, started time.Time) *stoppedError {
	stop := &stoppedError{
		program:   filepath.Base(c.argv[0]),
		ran:       time.Since(started),
		cancelled: errors.Is(ctx.Err(), context.Canceled),
	}
	if deadline, ok := ctx.Deadline(); ok {
		stop.bound = deadline.Sub(started)
	}
	if stop.stalled = stalledBy(ctx); stop.stalled > 0 && stop.program == "git" {
		stop.program += " " + gitCommand(c.argv[1:])
		if last := c.argv[len(c.argv)-1]; commitid.Valid(last) {
			stop.program += " " + short(last)
		}
	}
	return stop
}

type stoppedError struct {
	program   string
	ran       time.Duration
	bound     time.Duration
	cancelled bool
	stalled   time.Duration
}

func (s *stoppedError) Error() string {
	return s.said(s.program)
}

func (s *stoppedError) said(name string) string {
	switch {
	case s.stalled > 0:
		return fmt.Sprintf("%s ran %s and was stopped after %s with no answer", name, spoken(s.ran), spoken(s.stalled))
	case s.cancelled || s.bound == 0:
		return fmt.Sprintf("%s ran %s and was stopped by a cancel", name, spoken(s.ran))
	}
	return fmt.Sprintf("%s ran %s and was stopped by its bound of %s", name, spoken(s.ran), spoken(s.bound))
}

func spoken(d time.Duration) string {
	if ms := d.Round(time.Millisecond); ms < time.Second {
		return fmt.Sprintf("%d ms", ms/time.Millisecond)
	}
	return fmt.Sprintf("%d s", wholeSeconds(d))
}

func wholeSeconds(d time.Duration) int64 {
	return int64(d.Round(time.Second) / time.Second)
}

func (g *Guard) shared(ctx context.Context, what string, c child) error {
	status, printed, err := g.run(ctx, c)
	if err != nil {
		return sharedNotRun(what, err, printed)
	}
	return readStatus(what, status, printed)
}

func sharedNotRun(what string, err error, printed string) error {
	var stopped *stoppedError
	if errors.As(err, &stopped) {
		return &SetupFailure{What: what, Why: stopped.said("the shared public leak check")}
	}
	return &SetupFailure{What: what, Why: "the shared public leak check could not be run", Err: procgroup.Said(err, printed)}
}

func readStatus(what string, status int, printed string) error {
	switch status {
	case StatusClean:
		return nil
	case StatusRefused:
		return &Refusal{What: what, By: bySharedCheck, Lines: reportLines(printed)}
	case StatusSetupFailure:
		return &SetupFailure{What: what, Why: "the shared public leak check could not finish (exit 2)", Err: printedError(printed)}
	default:
		return &SetupFailure{
			What: what,
			Why:  fmt.Sprintf("the shared public leak check exited %d, which it does not document", status),
			Err:  printedError(printed),
		}
	}
}

func reportLines(printed string) []string {
	var lines []string
	for line := range strings.Lines(printed) {
		if trimmed := strings.TrimRight(line, "\r\n"); strings.TrimSpace(trimmed) != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

func printedError(printed string) error {
	if trimmed := strings.TrimSpace(printed); trimmed != "" {
		return errors.New(trimmed)
	}
	return nil
}
