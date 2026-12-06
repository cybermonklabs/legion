// Package answerchains reads the model fallback chains of an agent that asks a question while it
// is stopped: Oh My Pi's own `retry.fallbackChains`, as the pinned Oh My Pi reads it under the
// whole PI_CONFIG_FILES value the daemon's launch gives that agent (Overlays), so the answer to the
// question can fall back along the chains the agent itself runs with. Resolver is the read for one
// question, and UnreadableRoles is the boot's report of each overlay the daemon's own process
// cannot read, for whose role every such question will carry no chain.
//
// The read runs through the starter the answer engine runs Oh My Pi with (on Kubernetes, the
// answer runner), with the daemon's PATH, TMPDIR and LANG alone and a HOME of the engine's own
// (Read): Oh My Pi run with the daemon's whole environment, or under the daemon's HOME, reads the
// daemon's own overlays and profile (`$HOME/.omp/agent/config.yml`), which are not the asking
// agent's.
package answerchains

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// key is the Oh My Pi setting the read answers.
const key = "retry.fallbackChains"

// readArgs is the Oh My Pi command line the read runs after the launch fragment. `config get`
// starts no model: it reads the settings the overlays compose and prints the one asked for as
// `{"key":…,"value":…,"type":…,"description":…}`.
const readArgs = "config get " + key + " --json"

// readTimeout bounds one read, as the engine's host check bounds its one `--version` run
// (answer.ReadHostOMP).
const readTimeout = 30 * time.Second

// readDir is the working directory of the read. Oh My Pi reads the settings of the project its
// working directory holds (`.omp/config.yml` there), and the daemon's own working directory is no
// asking agent's, so the read runs in the root directory, where no project's settings are, and which
// exists in the answer runner's container as in the daemon's.
const readDir = "/"

// passed are the daemon's variables the read hands Oh My Pi, as answer.ReadHostOMP hands its
// `--version` run, less HOME, which is the read's own (Read). Oh My Pi reads its settings from more
// of them (PI_CONFIG_FILES, OMP_PROFILE, PI_CODING_AGENT_DIR, and the default profile under HOME),
// and the daemon's values of those are its own, not the asking agent's.
var passed = []string{"PATH", "TMPDIR", "LANG"}

// Overlays is the PI_CONFIG_FILES list a launch gives a role, in the launch's own order: operator,
// the operator's overlays (runtime.tmux.pi_config_files, or the PI_CONFIG_FILES of
// runtime.kubernetes.pod.env), then own, the role's role_config_files, then the overlays of
// variants, the arms the claim's unit was drawn into (runtime.VariantOverlays), each file
// outranking those before it. Both runtimes compose a launch's value so (tmux's panePairs, and the
// sandbox's roleOperatorEnv over withVariantOverlays), so a read under it reads what the agent
// started on.
func Overlays(operator, own []string, variants []runtime.Variant) []string {
	return slices.Concat(operator, own, runtime.VariantOverlays(variants))
}

// Read is the read of the chains a Resolver runs: the Oh My Pi a pane's launch runs, found as
// answer.ReadHostOMP finds it (omplaunch.ResolveInvocation over invocation, the configured
// omp_invocation, and getenv, the daemon's environment), runs `config get retry.fallbackChains
// --json` through start, under a bound of its own, with PATH, TMPDIR and LANG from getenv, HOME set
// to home, PI_CONFIG_FILES set to overlays, nothing else, and the root directory as its working
// directory (readDir). It answers the printed `value` as Oh My Pi wrote it, compacted, never
// through a Go map, so its members keep Oh My Pi's own order.
//
// home is a directory of the engine's own, never getenv's HOME: Oh My Pi reads the default
// profile's settings under its HOME (`.omp/agent/config.yml`), and the daemon user's are not the
// asking agent's. On Kubernetes it must sit where the answer runner's container sees it too (the
// runner's shared volume). Each read makes it (0700) where it is missing, before the start, and Oh
// My Pi keeps its natives and its agent database under it. An empty or relative home is refused
// here, when Read is built: every call of the func it answers then refuses it, and starts nothing.
//
// The invocation and the variables are read once, here, so a read starts one process and starts
// it through start alone: a mise invocation's resolution runs mise itself.
//
// It refuses, with the reason: a home that is not absolute; a start that is nil; an invocation that
// resolves to no Oh My Pi; a home it cannot make; a run that never reached an exit of its own (its
// bound or ctx ended it, or it did not start); a non-zero exit, with Oh My Pi's last `error:` line;
// and output that is not the expected JSON object, or a `value` that is no JSON object.
func Read(invocation string, getenv func(string) string, home string, start procgroup.Starter) func(ctx context.Context, overlays []string) (json.RawMessage, error) {
	if !filepath.IsAbs(home) {
		refused := fmt.Errorf("answerchains: the read's home %q is no absolute directory", home)
		return func(context.Context, []string) (json.RawMessage, error) { return nil, refused }
	}
	fragment, resolveErr := omplaunch.ResolveInvocation(invocation, getenv)
	environ := []string{"HOME=" + home}
	for _, name := range passed {
		if value := getenv(name); value != "" {
			environ = append(environ, name+"="+value)
		}
	}
	return func(ctx context.Context, overlays []string) (json.RawMessage, error) {
		switch {
		case start == nil:
			return nil, errors.New("answerchains: the read names no start")
		case resolveErr != nil:
			return nil, fmt.Errorf("answerchains: the daemon's host has no Oh My Pi to read fallback chains with: %w", resolveErr)
		}
		if err := os.MkdirAll(home, 0o700); err != nil {
			return nil, fmt.Errorf("answerchains: make the read's home: %w", err)
		}
		list := strings.Join(overlays, ":")
		ctx, cancel := context.WithTimeout(ctx, readTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exec "+fragment+" "+readArgs)
		cmd.Dir = readDir
		cmd.Env = append(slices.Clip(environ), "PI_CONFIG_FILES="+list)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		killed := procgroup.Configure(cmd)
		ran := procgroup.Run(cmd, start)
		if killed() {
			return nil, fmt.Errorf("answerchains: %s under PI_CONFIG_FILES %s ended before it answered: %w", readArgs, list, ctx.Err())
		}
		if err := procgroup.Err(ran); err != nil {
			return nil, fmt.Errorf("answerchains: %s under PI_CONFIG_FILES %s: %w", readArgs, list, procgroup.Said(err, stderr.String()))
		}
		if ended := procgroup.Ended(ran); ended.Exited != nil {
			return nil, fmt.Errorf("answerchains: Oh My Pi refuses PI_CONFIG_FILES %s: %s", list, errorLine(stderr.String()+"\n"+stdout.String(), ended))
		}
		return printedValue(stdout.Bytes())
	}
}

// errorLine is Oh My Pi's own reason for a failed run: the last line of its output beginning
// `error:` (Oh My Pi prints a source excerpt before it, and a stack after it), else how the run
// ended with the last line it printed, as capabilities' reading of a refused overlay takes it.
func errorLine(output string, ended procgroup.Ending) string {
	last := ""
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "error:") {
			return line
		}
		if last == "" {
			last = line
		}
	}
	if last == "" {
		return ended.String()
	}
	return ended.String() + ": " + last
}

// printedValue is the `value` of what `config get --json` printed, compacted, where the output is
// the one JSON object Oh My Pi prints for the key the read asked for and its value is a JSON object.
func printedValue(output []byte) (json.RawMessage, error) {
	var printed struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(output, &printed); err != nil {
		return nil, fmt.Errorf("answerchains: %s printed no JSON object: %w", readArgs, err)
	}
	if printed.Key != key {
		return nil, fmt.Errorf("answerchains: %s printed the key %q", readArgs, printed.Key)
	}
	var value bytes.Buffer
	if err := json.Compact(&value, printed.Value); err != nil || value.Len() == 0 || value.Bytes()[0] != '{' {
		return nil, fmt.Errorf("answerchains: %s printed a value that is no JSON object: %.80s", readArgs, printed.Value)
	}
	return value.Bytes(), nil
}

// Resolver reads the fallback chains of the agent that asks a question: Operator, the operator's
// overlays (Overlays); RoleFiles, each role's own (role_config_files); Arms, the reader a launch's
// arms come from (internal/daemon's launchVariants), nil for a daemon that reads none, whose
// launches run in no experiment; Read, the read of one list (Read's answer); and Log, which takes
// the line of each question that carries no chain for a reason other than the agent having none.
// Read and Log may not be nil.
type Resolver struct {
	Operator  []string
	RoleFiles map[claim.Role][]string
	Arms      func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error)
	Read      func(ctx context.Context, overlays []string) (json.RawMessage, error)
	Log       *slog.Logger
}

// Chains is the fallback chains of role's agent on issue in tree, as Oh My Pi reads them under the
// list the launch gives that agent (Overlays, over the arms Arms answers), or nil for none: a
// value of `{}`, which is no chain, and every failure, each logged at Warn on one line that names
// the role and the reason — the first overlay of the list this process cannot read
// (podsafety.CheckOverlay, as the boot gate checks it), with its error, before any read; a read
// that refused, with the list and the error; an arms read that failed, with its error.
//
// An arms read that fails answers nil, never the chain of the role's own files alone: a launch
// whose arms read fails starts no agent (internal/daemon's specs refuse the spawn, "the experiment
// variants of …"), so no launch of this claim ever ran on the role's files without its arms, and a
// chain read without them may name a configuration the asking agent never had.
func (r Resolver) Chains(ctx context.Context, tree, issue string, role claim.Role) json.RawMessage {
	var arms experiment.Arms
	if r.Arms != nil {
		var err error
		if arms, err = r.Arms(ctx, tree, issue, role); err != nil {
			r.Log.Warn("answer chains: the asking role's experiment arms could not be read, so its question carries no fallback chains",
				"role", role, "issue", issue, "error", err)
			return nil
		}
	}
	overlays := Overlays(r.Operator, r.RoleFiles[role], arms.Variants)
	for _, file := range overlays {
		if err := podsafety.CheckOverlay(file); err != nil {
			r.Log.Warn("answer chains: the daemon cannot read an overlay of the asking role, so its question carries no fallback chains",
				"role", role, "issue", issue, "file", file, "error", err)
			return nil
		}
	}
	value, err := r.Read(ctx, overlays)
	if err != nil {
		r.Log.Warn("answer chains: Oh My Pi did not read the asking role's fallback chains, so its question carries none",
			"role", role, "issue", issue, "overlays", strings.Join(overlays, ":"), "error", err)
		return nil
	}
	var compact bytes.Buffer
	if len(value) == 0 || (json.Compact(&compact, value) == nil && compact.String() == "{}") {
		return nil
	}
	return value
}

// Unreadable is one overlay a role may start on that the daemon's process cannot read: File, with
// podsafety.CheckOverlay's refusal, Err.
type Unreadable struct {
	Role claim.Role
	File string
	Err  error
}

// UnreadableRoles is, for each of roles in order, every file of operator and of each whole value
// runtime.RoleOverlayValues answers for the role (its roleFiles, alone and with each of declared,
// the arms the project declares, that reaches it) that podsafety.CheckOverlay refuses, each file
// once per role, in the order the role's values name them. A question from such a role's agent
// carries no chain (Resolver.Chains) whenever its list holds the file; the boot logs each entry
// (BootLine) so an operator learns that once rather than at each question.
func UnreadableRoles(operator []string, roleFiles map[claim.Role][]string, roles []claim.Role, declared []runtime.Variant) []Unreadable {
	checked := map[string]error{}
	seen := map[string]bool{}
	var unreadable []Unreadable
	for _, role := range roles {
		clear(seen)
		check := func(files []string) {
			for _, file := range files {
				if seen[file] {
					continue
				}
				seen[file] = true
				err, done := checked[file]
				if !done {
					err = podsafety.CheckOverlay(file)
					checked[file] = err
				}
				if err != nil {
					unreadable = append(unreadable, Unreadable{Role: role, File: file, Err: err})
				}
			}
		}
		check(operator)
		for _, value := range runtime.RoleOverlayValues(role, roleFiles[role], declared) {
			check(value.Files)
		}
	}
	return unreadable
}

// BootLine is the line the daemon's boot logs for u, so its text is fixed in one place.
func BootLine(u Unreadable) string {
	return fmt.Sprintf("answer chains: the daemon cannot read %s, an overlay of the %s, so a question a stopped %s asks will carry no fallback chains: %v",
		u.File, u.Role, u.Role, u.Err)
}
