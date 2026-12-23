// Package omplaunch is how a Legion process launches a local Oh My Pi: the OMP invocation resolved
// from omp_invocation or LEGION_OMP_PATH, the operator's launch prefix before it, and the one
// --append-system-prompt word, the path of the file the prompt is written to. A tmux pane, the
// daemon's boot gate on the plugin every pane loads, and `legion controller start` on the
// operator's machine each launch it this way, so none of them depends on the tmux runtime to do it.
package omplaunch

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

var miseInvocation = regexp.MustCompile(`^mise x (\S+) -- omp$`)

const keepPathHead = `/bin/sh -c 'PATH=$1:$PATH && shift && exec "$@"' sh "${PATH%%:*}"`

// ResolveInvocation is the OMP launch fragment every pane and boot probe runs, resolved from
// the configured invocation and the daemon's own environment (resolveOmpInvocation, environment.ts).
// `LEGION_OMP_PATH` names a binary directly — the worker image, a build under test — and is used
// as its resolved real path: nothing runs between the launch and OMP, so OMP holds the launch's
// PATH as it is. Otherwise the invocation must be `mise x <tool> -- omp`: mise resolves the
// configured tool's own `bin/omp`, and the fragment still runs it through `mise x` so the tool's
// declared environment is activated, with the launch's first PATH entry put back ahead of what
// mise prepends (keepPathHead). The result is a shell fragment for a POSIX shell: each path is
// quoted for the pane's shell.
//
// An empty invocation — the file set no omp_invocation — is refused by name unless LEGION_OMP_PATH
// is set. The daemon holds no copy of the OMP fork pin, whose one home is the repository's
// .omp-pin.
func ResolveInvocation(invocation string, env func(string) string) (string, error) {
	configured, err := configuredPath(env, "LEGION_OMP_PATH")
	if err != nil {
		return "", err
	}
	if configured != "" {
		resolved, ok := resolveExecutable(configured)
		if !ok {
			return "", fmt.Errorf("LEGION_OMP_PATH is not an executable: %s", configured)
		}
		return shellprefix.Word(resolved), nil
	}
	if invocation == "" {
		return "", errors.New("omp_invocation is not set: set it to 'mise x <tool> -- omp', or set LEGION_OMP_PATH to an absolute executable path")
	}
	match := miseInvocation.FindStringSubmatch(invocation)
	if match == nil {
		return "", errors.New("OMP invocation must be 'mise x <tool> -- omp'. Set LEGION_OMP_PATH to an absolute executable path.")
	}
	mise, err := resolveMise(env)
	if err != nil {
		return "", err
	}
	omp, err := resolveMiseOmp(mise, match[1])
	if err != nil {
		return "", err
	}
	return shellprefix.Word(mise) + " x " + match[1] + " -- " + keepPathHead + " " + shellprefix.Word(omp), nil
}

func resolveMiseOmp(mise, tool string) (string, error) {
	where := exec.Command(mise, "where", tool)
	where.Env = runtime.WithoutNATSSeeds(os.Environ())
	output, err := where.Output()
	if err != nil {
		return "", fmt.Errorf("mise could not resolve OMP tool %s: %w", tool, err)
	}
	install := strings.TrimSpace(string(output))
	omp, ok := resolveExecutable(filepath.Join(install, "bin", "omp"))
	if !ok {
		return "", fmt.Errorf("mise tool %s has no executable bin/omp under %s", tool, install)
	}
	return omp, nil
}

func configuredPath(env func(string) string, variable string) (string, error) {
	configured := env(variable)
	if configured == "" {
		return "", nil
	}
	if !filepath.IsAbs(configured) {
		return "", fmt.Errorf("%s must be an absolute executable path", variable)
	}
	return configured, nil
}

func resolveMise(env func(string) string) (string, error) {
	missing := errors.New("Missing required daemon tool: mise (set LEGION_MISE_PATH to an absolute executable path)")
	configured, err := configuredPath(env, "LEGION_MISE_PATH")
	if err != nil {
		return "", err
	}
	if configured != "" {
		if resolved, ok := resolveExecutable(configured); ok {
			return resolved, nil
		}
		return "", missing
	}
	for _, dir := range filepath.SplitList(env("PATH")) {
		if dir == "" {
			continue
		}
		if resolved, ok := resolveExecutable(filepath.Join(dir, "mise")); ok {
			return resolved, nil
		}
	}
	return "", missing
}

func resolveExecutable(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return "", false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	return real, true
}

// SystemPromptArgument is the one `--append-system-prompt` word every pane's OMP receives, and
// the operator-launched controller's (`legion controller start`): the path of the file the
// launch's composed system prompt was written to (runtime.WriteSystemPrompt, which says why it is
// a file and why it is written first), quoted for the pane's shell. OMP's flag is last-wins, so
// the whole prompt rides that one file.
func SystemPromptArgument(promptFile string) string {
	return "--append-system-prompt " + shellprefix.Word(promptFile)
}

// WithPrefix prepends the configured launch prefix, each element quoted on its own
// (shellprefix.Command), to the OMP invocation — a fragment already fit for the shell
// (withOmpLaunchPrefix, runtime-tmux.ts). Every pane runs it, and so does the daemon's boot gate,
// which must launch Oh My Pi exactly as a pane will.
func WithPrefix(prefix []string, invocation string) string {
	if len(prefix) == 0 {
		return invocation
	}
	return shellprefix.Command(prefix) + " " + invocation
}

// PrefixShown is prefix as a line, a refusal or the state's settings show it: its program
// (programShown) and how many arguments follow, never an argument, since a prefix such as
// `env NAME=<token> …` or a proxy wrapper handed a URL with a password carries a credential in its
// arguments. An empty prefix shows as nothing.
func PrefixShown(prefix []string) []string {
	if len(prefix) == 0 {
		return nil
	}
	program := programShown(prefix[0])
	switch rest := len(prefix) - 1; rest {
	case 0:
		return []string{program}
	case 1:
		return []string{program, "(1 argument, not shown)"}
	default:
		return []string{program, fmt.Sprintf("(%d arguments, not shown)", rest)}
	}
}

// WithPrefixShown is WithPrefix as a line or a refusal shows it: PrefixShown's words before the
// invocation, which holds no credential (the loader's omp_invocation, or the binary's path). What
// runs is WithPrefix's; this is only ever printed.
func WithPrefixShown(prefix []string, invocation string) string {
	if len(prefix) == 0 {
		return invocation
	}
	return strings.Join(PrefixShown(prefix), " ") + " " + invocation
}

// ProgramNotShown stands for a launch prefix's first word that has no command's shape.
const ProgramNotShown = "(a first word that is not shown)"

func programShown(word string) string {
	if _, ok := assignment(word); ok {
		return "(a NAME=value word)"
	}
	if base := filepath.Base(word); commandShaped(base) {
		return base
	}
	return ProgramNotShown
}

var commandName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

func commandShaped(name string) bool {
	if !commandName.MatchString(name) || redact.TokenShaped(name) {
		return false
	}
	segments := strings.Split(name, "-")
	return len(segments) < 3 || slices.ContainsFunc(segments, func(segment string) bool { return !strings.ContainsAny(segment, "0123456789") })
}

// MaskedPrefixWord is the shortest text of the launch prefix PrefixMasked takes out of a launch's
// output: a shorter one (a flag, `--`, a short name) is too common to replace without rewriting
// what Oh My Pi said, and holds no credential worth the name.
const MaskedPrefixWord = 8

// PrefixMasked is text, the output of a launch that ran with prefix, a line at a time by
// redact.Withheld's rule, the rule the `secrets` and private_key_command outputs are printed by:
// every copy of each of the prefix's words, and of the value of each NAME=value word
// (assignment), of MaskedPrefixWord characters or more, is replaced by `<prefix word N>`, N the
// word's place in prefix (0 the program), wherever it stands; and a line that still holds
// redact.HeldRun characters in a row of an argument, or of such a value, compared without case, is
// not printed, its length printed instead. A NAME=value word whole is taken out only as an exact
// copy, so a line that names the variable is kept. The program is taken out as an exact copy and
// by its base name, which a shell's refusal names (`sh: 1: <name>: not found`); a line that shares
// a directory with it (`/usr/local/lib/…` beside `/usr/local/bin/<wrapper>`, a check's JSON naming
// one) is kept. Its base name's runs are held to as an argument's are only when that base name has
// no command's shape (commandShaped): a credential pasted where the program goes, whose cut or
// case-changed copy is then not printed, where a command's name is a word the output may name
// freely. A prefix such as `env NAME=<token>`, a proxy wrapper handed a URL with a password, or a
// credential pasted where the program goes carries a credential in its words, and a launch that
// refuses or fails can echo it, whole, as the value alone, folded or cut, in the output a refusal
// quotes.
func PrefixMasked(text string, prefix []string) string {
	var words []redact.Word
	for place, word := range prefix {
		shown := fmt.Sprintf("<prefix word %d>", place)
		value, assigns := assignment(word)
		switch {
		case place == 0 && !assigns:
			base := filepath.Base(word)
			if len(word) >= MaskedPrefixWord {
				words = append(words, redact.Word{Text: word, Shown: shown, Exact: true})
			}
			if len(base) >= MaskedPrefixWord {
				words = append(words, redact.Word{Text: base, Shown: shown, Exact: commandShaped(base)})
			}
		case len(word) >= MaskedPrefixWord:
			words = append(words, redact.Word{Text: word, Shown: shown, Exact: assigns})
		}
		if assigns && len(value) >= MaskedPrefixWord {
			words = append(words, redact.Word{Text: value, Shown: shown})
		}
	}
	if len(words) == 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if shown, ok := redact.Withheld(line, words); ok {
			lines[i] = shown
		} else {
			lines[i] = fmt.Sprintf("(a line of %d bytes that holds part of the launch prefix, not printed)", len(line))
		}
	}
	return strings.Join(lines, "\n")
}

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func assignment(word string) (value string, ok bool) {
	name, value, found := strings.Cut(word, "=")
	return value, found && variableName.MatchString(name) && strings.Trim(value, "=") != ""
}
