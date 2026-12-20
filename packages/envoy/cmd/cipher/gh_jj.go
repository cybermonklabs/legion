// packages/envoy/cmd/cipher/gh_jj.go
//
// The jj step of agent-secrets gh, carried from knives gh (src/commands/gh.rs at knives
// 2e8b005a5705: pr_subcommand, has_head_flag, has_positional_target, inject_positional,
// before_terminator, current_bookmark, GIT_WRAPPER). jj leaves git's HEAD detached, so in a jj
// workspace gh finds no current branch: a `gh pr` call that names no pull request would name none,
// and `gh pr create` would have no head. In a jj workspace, a `gh pr` call that needs one names the
// bookmark on @, and the git gh starts answers gh's reads of the current branch with it. It depends
// on the checkout, not on the machine, so it is the thin step's, for every machine's gh.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// ghGitWrapper is the git gh runs in a jj workspace, first on its PATH: it answers gh's reads of the
// current branch (`symbolic-ref HEAD` and its --short form, `rev-parse --abbrev-ref HEAD`, `branch
// --show-current`) with the bookmark in _JJ_BOOKMARK, and runs every other call with the git past
// its own directory on PATH. knives' GIT_WRAPPER, byte for byte.
const ghGitWrapper = `#!/bin/bash
case "$1" in
    symbolic-ref)
        # Only intercept reads (HEAD is last arg), not writes (HEAD followed by ref).
        if [[ "${!#}" == "HEAD" ]]; then
            if [[ " $* " == *" --short "* ]]; then
                printf '%s\n' "$_JJ_BOOKMARK"
            else
                printf 'refs/heads/%s\n' "$_JJ_BOOKMARK"
            fi
            exit 0
        fi
        ;;
    rev-parse)
        if [[ "${!#}" == "HEAD" && " $* " == *" --abbrev-ref "* ]]; then
            printf '%s\n' "$_JJ_BOOKMARK"
            exit 0
        fi
        ;;
    branch)
        if [[ " $* " == *" --show-current "* ]]; then
            printf '%s\n' "$_JJ_BOOKMARK"
            exit 0
        fi
        ;;
esac
# Pass through every other invocation so gh's writes use the real git unchanged.
# The next git gets the PATH tail past this directory, not the full PATH: a shim
# below that finds "the real git" by scanning the whole PATH for content would
# otherwise pick this wrapper and exec back here forever. This directory comes
# from $0, not an inherited wrapper-dir variable: stacked gh shims overwrite
# that, and the wrappers then select each other forever.
_self_dir="${0%/*}"
_path=":$PATH:"
_tail="${_path#*:"$_self_dir":}"
# Not on PATH, or last on it: an empty PATH would send bash's search to the cwd.
if [[ "$_tail" == "$_path" || -z "$_tail" ]]; then
    echo "error: no git past $_self_dir on PATH" >&2
    exit 127
fi
PATH="${_tail%:}" exec git "$@"
`

// ghGitWrapperDir is the directory under the key dir (keyDir) that holds ghGitWrapper as git. It is
// one fixed directory, not one per call, since a call at a terminal execs gh and leaves no process
// to remove it.
const ghGitWrapperDir = "gh-jj"

// jjDetachedBookmark is what the wrapper answers where @ holds no bookmark, for a `gh pr` call that
// needs none (knives' DETACHED_BOOKMARK).
const jjDetachedBookmark = "__jj_detached__"

// jjNoBookmark is knives' refusal of a `gh pr` call that needs a bookmark where @ holds none.
const jjNoBookmark = "Error: No jj bookmark at current change (@)\n\nCreate one with:\n  jj bookmark create <name>\n\nOr push and create in one step:\n  jj git push --named=<name>=@\n"

// ghValueFlags are the flags that take their value as the next argument when written without
// `=`, in every gh command that has them (knives' VALUE_FLAGS). gh (pflag) reads that next argument
// as the value even when it is `--`. Only flags that take a value in every gh command that has them
// are listed: a flag that is boolean somewhere (`-c`, `-r`, `-m`, `-p`, `-i`, `-l`, `-t`, `--json`,
// `--template`, `--status`, `--user`, `--comment`) would swallow a real terminator there.
// ghHasPositionalTarget adds the pr subcommands' own readings of those.
var ghValueFlags = []string{
	"-R", "--repo", "--owner", "-q", "--jq", "-b", "--body", "-F", "--body-file", "--branch",
	"--reason", "--color", "--interval", "--subject", "--match-head-commit", "--author-email", "-A",
	"--label", "--milestone", "--project", "--reviewer", "--assignee", "-T", "--title", "--recover",
	"--notes", "--notes-file", "--head", "-H", "--base", "-B", "--limit", "-L", "--search", "-S",
	"--author", "--method", "-X", "--hostname", "--field", "--raw-field", "--header", "--input",
	"--cache", "--ref", "--workflow", "--event", "--team", "--commenter",
}

// ghPositionalSubcommands are the `gh pr` subcommands that take a pull request as their first
// positional and, given none, read the current branch's.
var ghPositionalSubcommands = []string{"view", "checks", "diff", "merge", "checkout", "edit", "comment", "ready", "review", "update-branch"}

func ghTakesValue(flag string) bool { return slices.Contains(ghValueFlags, flag) }

// ghBeforeTerminator is the arguments gh parses as flags: everything before the first `--` gh takes
// as a terminator. After it gh reads every word as a positional. A `--` right after a value-taking
// flag written without `=` is that flag's value, not a terminator.
func ghBeforeTerminator(args []string) []string {
	for i := 0; i < len(args); {
		if args[i] == "--" {
			return args[:i]
		}
		if ghTakesValue(args[i]) {
			i += 2
		} else {
			i++
		}
	}
	return args
}

// ghPRSubcommand is the `gh pr <subcommand>` a call is, the first word after `pr` that is no flag;
// false for a call that is no `gh pr` call.
func ghPRSubcommand(args []string) (string, bool) {
	foundPR := false
	for _, argument := range ghBeforeTerminator(args) {
		switch {
		case foundPR && !strings.HasPrefix(argument, "-"):
			return argument, true
		case argument == "pr":
			foundPR = true
		}
	}
	return "", false
}

// ghHasPositionalTarget reports whether a positional follows subcommand, past flags and the values
// of the flags that take one, or as the first word after `--`.
func ghHasPositionalTarget(subcommand string, args []string) bool {
	at := slices.Index(ghBeforeTerminator(args), subcommand)
	if at < 0 {
		return false
	}
	_, found := ghPositionalAfter(args, at)
	return found
}

// ghPositionalAfter is the first positional after the subcommand at index at, skipping flags and
// the values of the flags that take one, or the first word after `--`.
func ghPositionalAfter(args []string, at int) (string, bool) {
	flags := ghBeforeTerminator(args)
	subcommand := flags[at]
	previousWasValueFlag := false
	for _, argument := range flags[at+1:] {
		if previousWasValueFlag {
			previousWasValueFlag = false
			continue
		}
		if !strings.HasPrefix(argument, "-") {
			return argument, true
		}
		previousWasValueFlag = ghTakesValue(argument) ||
			(subcommand == "checks" && argument == "-i") ||
			(subcommand == "edit" && (argument == "-m" || argument == "-p")) ||
			argument == "--json" || argument == "-t" || argument == "--template"
	}
	if len(args) > len(flags)+1 {
		return args[len(flags)+1], true
	}
	return "", false
}

// ghHasHeadFlag reports whether the caller already gave --head, before a terminator.
func ghHasHeadFlag(args []string) bool {
	return slices.ContainsFunc(ghBeforeTerminator(args), func(argument string) bool {
		return argument == "--head" || strings.HasPrefix(argument, "--head=")
	})
}

// ghInjectPositional is args with bookmark directly after the first subcommand.
func ghInjectPositional(args []string, subcommand, bookmark string) []string {
	injected := make([]string, 0, len(args)+1)
	inserted := false
	for _, argument := range args {
		injected = append(injected, argument)
		if !inserted && argument == subcommand {
			injected = append(injected, bookmark)
			inserted = true
		}
	}
	return injected
}

// inJJWorkspace reports whether this process's directory is in a jj workspace. A jj that is not
// there, or that fails, is none. --ignore-working-copy: a snapshot would take the repository-wide
// jj lock.
func inJJWorkspace() bool {
	return exec.Command("jj", "root", "--ignore-working-copy").Run() == nil
}

// jjBookmark is the first local bookmark on @ and true, false where @ holds none or its name holds
// a character outside ASCII letters, digits and . _ / -. The names come as JSON: printed as text,
// jj quotes a name its revset grammar needs quoted, and renders a bookmark with its status marks.
// --ignore-working-copy: bookmarks ride on @ through a snapshot, so the answer is the same without
// one.
func jjBookmark() (string, bool) {
	out, err := exec.Command("jj", "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T",
		"json(local_bookmarks.map(|bookmark| bookmark.name()))").Output()
	if err != nil {
		return "", false
	}
	var names []string
	if json.Unmarshal(out, &names) != nil || len(names) == 0 {
		return "", false
	}
	for _, c := range names[0] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._/-", c)) {
			return "", false
		}
	}
	return names[0], true
}

// ghJJ is what the jj step makes of one gh call: the words gh runs with and, for a `gh pr` call in a
// jj workspace, the git wrapper's directory, first on gh's PATH, and what it answers.
type ghJJ struct {
	args       []string
	wrapperDir string
	bookmark   string
}

// jjStep is the jj step of a gh call of words. Outside a jj workspace, and for a call that is no
// `gh pr` call, the words are left as they are. In a jj workspace, `gh pr create` with no --head
// gets `--head <bookmark>` before a terminator, after which gh reads every word as a positional,
// and a subcommand of ghPositionalSubcommands given no pull request gets the bookmark right after
// it; where @ holds no bookmark either one exits 1 with knives' message, before gh runs. ok is
// false for a call that ends here, which exits 1.
func jjStep(words []string, stderr io.Writer) (ghJJ, bool) {
	subcommand, isPR := ghPRSubcommand(words)
	if !isPR || !inJJWorkspace() {
		return ghJJ{args: words}, true
	}
	bookmark, found := jjBookmark()
	args := words
	switch {
	case subcommand == "create" && !ghHasHeadFlag(words):
		if !found {
			fmt.Fprint(stderr, jjNoBookmark)
			return ghJJ{}, false
		}
		end := len(ghBeforeTerminator(words))
		args = slices.Concat(words[:end], []string{"--head", bookmark}, words[end:])
	case slices.Contains(ghPositionalSubcommands, subcommand) && !ghHasPositionalTarget(subcommand, words):
		if !found {
			fmt.Fprint(stderr, jjNoBookmark)
			return ghJJ{}, false
		}
		args = ghInjectPositional(words, subcommand, bookmark)
	}
	dir, err := writeGhGitWrapper()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets gh: %v; nothing ran\n", err)
		return ghJJ{}, false
	}
	if !found {
		bookmark = jjDetachedBookmark
	}
	return ghJJ{args: args, wrapperDir: dir, bookmark: bookmark}, true
}

// environ is env with the git wrapper first on PATH and its bookmark, where the step made one.
func (j ghJJ) environ(env []string) []string {
	if j.wrapperDir == "" {
		return env
	}
	return ghEnviron(env, map[string]string{"PATH": j.wrapperDir + ":" + envValue(env, "PATH"), "_JJ_BOOKMARK": j.bookmark})
}

// writeGhGitWrapper puts ghGitWrapper at git in the wrapper's directory (ghDir), unless it is
// there as it should be, and answers the directory, cleaned, which is how the wrapper finds itself
// on PATH (`${0%/*}`, which gh's exec of git spells cleaned). It is written under a name of its own
// and renamed into place, so a call never runs a wrapper half written.
func writeGhGitWrapper() (string, error) {
	dir, err := ghDir(ghGitWrapperDir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "git")
	if held, err := os.ReadFile(path); err == nil && bytes.Equal(held, []byte(ghGitWrapper)) {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm() == 0o700 {
			return dir, nil
		}
	}
	tmp, err := os.CreateTemp(dir, ".git.*")
	if err != nil {
		return "", fmt.Errorf("write the jj step's git wrapper: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(ghGitWrapper)
	err = errors.Join(err, tmp.Chmod(0o700), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return "", fmt.Errorf("write the jj step's git wrapper: %w", err)
	}
	return dir, nil
}
