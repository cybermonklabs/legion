// Package answerchains reads the model fallback chains of an agent that asks a question while it
// is stopped: Oh My Pi's own `retry.fallbackChains`, with the agent's `modelRoles`, through which
// Oh My Pi resolves a chain key that names a model role (such as `vision`), as the pinned Oh My Pi
// reads both in one run under the whole PI_CONFIG_FILES value the daemon's launch gives that agent
// (Overlays), so the answer to the question can fall back along the chains the agent itself runs
// with. Resolver is the read for one question, and UnreadableRoles is the boot's report of each
// overlay the daemon's own process cannot read, for whose role every such question will carry no
// chain.
//
// The read runs through the starter the answer engine runs Oh My Pi with (on Kubernetes, the
// answer runner), with the daemon's PATH and LANG alone, a HOME of the engine's own, and a
// working directory of its own under the engine's work directory, which holds its TMPDIR and is
// removed when the read ends (Read): Oh My Pi run with the daemon's whole environment, or under
// the daemon's HOME, reads the daemon's own overlays and profile (`$HOME/.omp/agent/config.yml`),
// which are not the asking agent's.
package answerchains

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// chainsKey and rolesKey are the Oh My Pi settings the read answers, by their exact ids: the
// fallback chains, and the model-role assignments through which Oh My Pi resolves a chain key that
// names a role.
const (
	chainsKey = "retry.fallbackChains"
	rolesKey  = "modelRoles"
)

// readArgs is the Oh My Pi command line the read runs after the launch fragment. `config list`
// starts no model: it composes the settings of the overlays once and prints every setting it
// registers as one JSON object, each setting's id to `{"value":…,"type":…,"description":…}`, so
// one run answers both keys from one composition. `config get` prints one key alone, and a list
// given `--scope` reads no overlay.
const readArgs = "config list --json"

// Settings holds the configured retry.fallbackChains and the complete raw merged modelRoles from
// one settings snapshot. Both JSON objects retain their raw bytes and Oh My Pi's key order without
// a Go map round trip. No role value is normalized or filtered, and no chain is expanded: the
// answering Oh My Pi does both. The zero value carries neither object: it is the answer to a read
// that failed or never ran.
type Settings struct {
	FallbackChains json.RawMessage
	ModelRoles     json.RawMessage
}

// readTimeout bounds one read, as the engine's host check bounds its one `--version` run
// (answer.ReadHostOMP).
const readTimeout = 30 * time.Second

// passed are the daemon's variables the read hands Oh My Pi, as answer.ReadHostOMP hands its
// `--version` run, less HOME, which is the read's own, and TMPDIR, which lies in the read's own
// working directory (Read). Oh My Pi reads its settings from more of them (PI_CONFIG_FILES,
// OMP_PROFILE, PI_CODING_AGENT_DIR, and the default profile under HOME), and the daemon's values
// of those are its own, not the asking agent's.
var passed = []string{"PATH", "LANG"}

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
// omp_invocation, and getenv, the daemon's environment), runs `config list --json` (readArgs)
// through start, under a bound of its own, in a working directory of its own under work, with
// PATH and LANG from getenv, HOME set to home, PI_CONFIG_FILES set to overlays, TMPDIR set to the
// `tmp` directory of its working directory, and nothing else. It answers the two settings of what
// that one run printed (printedSettings): the chains as Oh My Pi wrote them, never through a Go
// map, so their members keep Oh My Pi's own order, and the model roles of the same composition.
//
// home is a directory of the engine's own, never getenv's HOME: Oh My Pi reads the default
// profile's settings under its HOME (`.omp/agent/config.yml`), and the daemon user's are not the
// asking agent's. On Kubernetes it must sit where the answer runner's container sees it too (the
// runner's shared volume). Each read makes it (0700) where it is missing, before the start, and Oh
// My Pi keeps its natives and its agent database under it. An empty or relative home is refused
// here, when Read is built: every call of the func it answers then refuses it, and starts nothing.
//
// work is the engine's work directory (answer.WorkDirectory), in which each read makes its working
// directory as the engine makes an answer's, and which on Kubernetes therefore sits on the
// runner's shared volume too. Each read makes it (0700) where it is missing, before the start. The
// read removes its working directory once its run has ended, as the engine removes an answer's.
// An empty or relative work is refused here, as home is.
//
// The invocation and the variables are read once, here, so a read starts one process and starts
// it through start alone: a mise invocation's resolution runs mise itself.
//
// It refuses, with the reason: a home or work that is not absolute; a start that is nil; an
// invocation that resolves to no Oh My Pi; a home, work, working directory or TMPDIR it cannot
// make; a run that never reached an exit of its own (its bound or ctx ended it, or it did not
// start); a non-zero exit, with Oh My Pi's last `error:` line; output that is not the listing
// printedSettings reads; and a working directory it cannot remove, which it names, answering no
// settings even where the run answered them.
func Read(invocation string, getenv func(string) string, home, work string, start procgroup.Starter) func(ctx context.Context, overlays []string) (Settings, error) {
	var refused error
	switch {
	case !filepath.IsAbs(home):
		refused = fmt.Errorf("answerchains: the read's home %q is no absolute directory", home)
	case !filepath.IsAbs(work):
		refused = fmt.Errorf("answerchains: the engine's work directory %q is no absolute directory", work)
	}
	if refused != nil {
		return func(context.Context, []string) (Settings, error) { return Settings{}, refused }
	}
	fragment, resolveErr := omplaunch.ResolveInvocation(invocation, getenv)
	environ := []string{"HOME=" + home}
	for _, name := range passed {
		if value := getenv(name); value != "" {
			environ = append(environ, name+"="+value)
		}
	}
	return func(ctx context.Context, overlays []string) (settings Settings, err error) {
		switch {
		case start == nil:
			return Settings{}, errors.New("answerchains: the read names no start")
		case resolveErr != nil:
			return Settings{}, fmt.Errorf("answerchains: the daemon's host has no Oh My Pi to read fallback chains with: %w", resolveErr)
		}
		if err := os.MkdirAll(home, 0o700); err != nil {
			return Settings{}, fmt.Errorf("answerchains: make the read's home: %w", err)
		}
		if err := os.MkdirAll(work, 0o700); err != nil {
			return Settings{}, fmt.Errorf("answerchains: make the engine's work directory: %w", err)
		}
		// dir is the read's working directory, made as the engine makes an answer's
		// (answer's Engine.workDir): a new empty directory named answer-* directly under work. Oh
		// My Pi reads the settings of the project its working directory holds (`.omp/config.yml`
		// there), and the daemon's own working directory is no asking agent's; dir is empty and
		// outside the engine's home, so, as for an answer's, no such settings lie in it or above
		// it. The answer runner takes such a directory for an answer's: it hands the command
		// `<dir>/tmp` as TMPDIR and removes dir when the command ends. A daemon that runs no
		// runner (tmux, or the memory scope) does neither, so the read makes `<dir>/tmp` itself
		// and hands it as TMPDIR, the path the runner sets too, and removes dir once the run has
		// ended, where the runner has most often removed it already.
		dir, err := os.MkdirTemp(work, "answer-")
		if err != nil {
			return Settings{}, fmt.Errorf("answerchains: make the read's working directory: %w", err)
		}
		defer func() {
			if removeErr := os.RemoveAll(dir); removeErr != nil {
				settings, err = Settings{}, errors.Join(err, fmt.Errorf("answerchains: remove the read's working directory %s: %w", dir, removeErr))
			}
		}()
		tmp := filepath.Join(dir, "tmp")
		if err := os.Mkdir(tmp, 0o700); err != nil {
			return Settings{}, fmt.Errorf("answerchains: make the read's TMPDIR: %w", err)
		}
		list := strings.Join(overlays, ":")
		ctx, cancel := context.WithTimeout(ctx, readTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exec "+fragment+" "+readArgs)
		cmd.Dir = dir
		cmd.Env = append(slices.Clip(environ), "PI_CONFIG_FILES="+list, "TMPDIR="+tmp)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		killed := procgroup.Configure(cmd)
		ran := procgroup.Run(cmd, start)
		if killed() {
			return Settings{}, fmt.Errorf("answerchains: %s under PI_CONFIG_FILES %s ended before it answered: %w", readArgs, list, ctx.Err())
		}
		if err := procgroup.Err(ran); err != nil {
			return Settings{}, fmt.Errorf("answerchains: %s under PI_CONFIG_FILES %s: %w", readArgs, list, procgroup.Said(err, stderr.String()))
		}
		if ended := procgroup.Ended(ran); ended.Exited != nil {
			return Settings{}, fmt.Errorf("answerchains: Oh My Pi refuses PI_CONFIG_FILES %s: %s", list, errorLine(stderr.String()+"\n"+stdout.String(), ended))
		}
		return printedSettings(stdout.Bytes())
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

// entry is the part of one setting's entry in the listing the read keeps: its value.
type entry struct {
	Value json.RawMessage `json:"value"`
}

// discardedJSON drops a value already validated by json.Decoder without copying its bytes.
type discardedJSON struct{}

func (discardedJSON) UnmarshalJSON([]byte) error { return nil }

// printedSettings is the two settings of what `config list --json` printed, where the output is
// the one JSON object Oh My Pi prints, each setting's id to its entry. The entries of chainsKey and
// rolesKey, matched by their exact ids, must each be there once, with a value that is a JSON
// object. Both retain their raw bytes, with every member, value and key order unchanged. Each other
// entry is validated by the decoder and discarded without a separate value copy, and no refusal
// quotes the listing, whose other settings carry their whole values.
func printedSettings(output []byte) (Settings, error) {
	decoder := json.NewDecoder(bytes.NewReader(output))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return Settings{}, fmt.Errorf("answerchains: %s printed no JSON object", readArgs)
	}
	var chains, roles *entry
	var dropped discardedJSON
	for decoder.More() {
		id, err := decoder.Token()
		if err != nil {
			return Settings{}, fmt.Errorf("answerchains: %s printed no JSON object: %w", readArgs, err)
		}
		var kept **entry
		switch id {
		case chainsKey:
			kept = &chains
		case rolesKey:
			kept = &roles
		default:
			if err := decoder.Decode(&dropped); err != nil {
				return Settings{}, fmt.Errorf("answerchains: %s printed no JSON object: %w", readArgs, err)
			}
			continue
		}
		if *kept != nil {
			return Settings{}, fmt.Errorf("answerchains: %s printed %s twice", readArgs, id)
		}
		*kept = &entry{}
		if err := decoder.Decode(*kept); err != nil {
			return Settings{}, fmt.Errorf("answerchains: %s printed an entry of %s that is no JSON object: %w", readArgs, id, err)
		}
	}
	if _, err := decoder.Token(); err != nil { // The object's closing brace.
		return Settings{}, fmt.Errorf("answerchains: %s printed no JSON object: %w", readArgs, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Settings{}, fmt.Errorf("answerchains: %s printed more than one JSON object", readArgs)
	}
	switch {
	case chains == nil:
		return Settings{}, fmt.Errorf("answerchains: %s printed no %s", readArgs, chainsKey)
	case roles == nil:
		return Settings{}, fmt.Errorf("answerchains: %s printed no %s", readArgs, rolesKey)
	}
	if len(chains.Value) == 0 || chains.Value[0] != '{' {
		return Settings{}, fmt.Errorf("answerchains: %s printed a %s value that is no JSON object: %.80s", readArgs, chainsKey, chains.Value)
	}
	if len(roles.Value) == 0 || roles.Value[0] != '{' {
		return Settings{}, fmt.Errorf("answerchains: %s printed a %s value that is no JSON object: %.80s", readArgs, rolesKey, roles.Value)
	}
	return Settings{FallbackChains: chains.Value, ModelRoles: roles.Value}, nil
}

// Resolver reads the fallback chains of the agent that asks a question, with its model roles:
// Operator, the operator's overlays (Overlays); RoleFiles, each role's own (role_config_files);
// Arms, the reader a launch's arms come from (internal/daemon's launchVariants), nil for a daemon
// that reads none, whose launches run in no experiment; Launch, an optional reader of the effective
// launch list, which replaces the configured composition; Read, the read of one list (Read's
// answer); and Log, which takes each warning. Read and Log may not be nil.
type Resolver struct {
	Operator  []string
	RoleFiles map[claim.Role][]string
	Arms      func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error)
	Launch    runtime.LaunchOverlayReader
	Read      func(ctx context.Context, overlays []string) (Settings, error)
	Log       *slog.Logger
}

// Chains reads the fallback chains and complete raw model roles of token's role on issue in tree.
// Launch supplies the complete overlay list when present, after Arms resolves the launch variants.
// Otherwise Overlays composes the configured operator, role and arm files. A successful read keeps
// both objects even where the chains are `{}`: its roles, nulls included, still reach Oh My Pi.
// Every failure answers zero Settings and logs a warning naming the role and reason. Failed arms
// or launch-list reads start no native read. No independent configured-list fallback follows them.
// An overlay this process cannot read also stops the read (podsafety.CheckOverlay).
//
// An arms read that fails answers none, never the chain of the role's own files alone: a launch
// whose arms read fails starts no agent (internal/daemon's specs refuse the spawn, "the experiment
// variants of …"), so no launch of this claim ever ran on the role's files without its arms, and a
// chain read without them may name a configuration the asking agent never had.
func (r Resolver) Chains(ctx context.Context, tree, issue string, token claim.Token, role claim.Role) Settings {
	var arms experiment.Arms
	if r.Arms != nil {
		var err error
		if arms, err = r.Arms(ctx, tree, issue, role); err != nil {
			r.Log.Warn("answer chains: the asking role's experiment arms could not be read, so its question carries no fallback chains",
				"role", role, "issue", issue, "error", err)
			return Settings{}
		}
	}
	var overlays []string
	if r.Launch != nil {
		var err error
		overlays, err = r.Launch.LaunchOverlays(ctx, token, role, arms.Variants)
		if err != nil {
			r.Log.Warn("answer chains: the launch overlay list could not be read, so the question carries no fallback chains",
				"role", role, "issue", issue, "token", token, "error", err)
			return Settings{}
		}
	} else {
		overlays = Overlays(r.Operator, r.RoleFiles[role], arms.Variants)
	}
	for _, file := range overlays {
		if err := podsafety.CheckOverlay(file); err != nil {
			r.Log.Warn("answer chains: the daemon cannot read an overlay of the asking role, so its question carries no fallback chains",
				"role", role, "issue", issue, "file", file, "error", err)
			return Settings{}
		}
	}
	settings, err := r.Read(ctx, overlays)
	if err != nil {
		r.Log.Warn("answer chains: Oh My Pi did not read the asking role's fallback chains, so its question carries none",
			"role", role, "issue", issue, "overlays", strings.Join(overlays, ":"), "error", err)
		return Settings{}
	}
	return settings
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
