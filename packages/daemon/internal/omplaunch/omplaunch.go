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

// Invocation starts Oh My Pi: Words are the words of a shell that do it, and File is the absolute path of the program
// that they start.
type Invocation struct{ Words, File string }

func ResolveInvocation(invocation string, env func(string) string) (string, error) {
	resolved, err := Resolve(invocation, env)
	return resolved.Words, err
}

func Resolve(invocation string, env func(string) string) (Invocation, error) {
	configured, err := configuredPath(env, "LEGION_OMP_PATH")
	if err != nil {
		return Invocation{}, err
	}
	if configured != "" {
		resolved, ok := resolveExecutable(configured)
		if !ok {
			return Invocation{}, fmt.Errorf("LEGION_OMP_PATH is not an executable: %s", configured)
		}
		return Invocation{Words: shellprefix.Word(resolved), File: resolved}, nil
	}
	if invocation == "" {
		return Invocation{}, errors.New("omp_invocation is not set: set it to 'mise x <tool> -- omp', or set LEGION_OMP_PATH to an absolute executable path")
	}
	match := miseInvocation.FindStringSubmatch(invocation)
	if match == nil {
		return Invocation{}, errors.New("OMP invocation must be 'mise x <tool> -- omp'. Set LEGION_OMP_PATH to an absolute executable path.")
	}
	mise, err := resolveMise(env)
	if err != nil {
		return Invocation{}, err
	}
	omp, err := resolveMiseOmp(mise, match[1])
	if err != nil {
		return Invocation{}, err
	}
	return Invocation{Words: shellprefix.Word(mise) + " x " + match[1] + " -- " + keepPathHead + " " + shellprefix.Word(omp), File: omp}, nil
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

func SystemPromptArgument(promptFile string) string {
	return "--append-system-prompt " + shellprefix.Word(promptFile)
}

func WithPrefix(prefix []string, invocation string) string {
	if len(prefix) == 0 {
		return invocation
	}
	return shellprefix.Command(prefix) + " " + invocation
}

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

func WithPrefixShown(prefix []string, invocation string) string {
	if len(prefix) == 0 {
		return invocation
	}
	return strings.Join(PrefixShown(prefix), " ") + " " + invocation
}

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

const MaskedPrefixWord = 8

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
