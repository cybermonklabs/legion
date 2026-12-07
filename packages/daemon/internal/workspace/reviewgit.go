package workspace

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// Review evidence comes from the verified `legion review-read` commands. This configuration
// constrains the reviewer's other Git commands. It does not make them a source of review evidence.
// ReviewGitEnv disables global and system configuration (GIT_CONFIG_GLOBAL=/dev/null,
// GIT_CONFIG_NOSYSTEM=1). GIT_CONFIG_COUNT sets core.fsmonitor and core.hooksPath after the files.
// The wrapper also sets them with `-c` before the subcommand, after
// the caller's own: git takes the last `-c` of a name. /dev/null is the hooks directory the rest of
// the daemon pins (pinnedGitConfig): no hook is ever found under it, and no role can put one
// there. A diff, a log, a show, a format-patch, a whatchanged, a blame, an annotate and a reflog's
// show run with --no-ext-diff and --no-textconv, which no configuration can take back: every one
// but format-patch runs a driver's command or its text conversion by default (measured with git
// 2.43: diff runs the command, and log, show, whatchanged, blame and annotate the text conversion,
// and with git 2.47.3 `reflog -p` the text conversion), and format-patch takes both flags too. A
// reflog's show takes them after its own word show, where its options are, and a bare reflog,
// which is a show, after reflog; its list, exists, expire and delete take none, which they would
// read as their own words and fail on. A git that deprecates whatchanged (git 2.56.1 does) runs it
// only with --i-still-use-this, which git reads wherever it stands, so a reviewer that passes it
// keeps both flags in front of it; the reviewer's git adds no such option itself, and a bare
// whatchanged gets git's own refusal. A command of any subcommand that names --ext-diff or
// --textconv itself before a `--` is refused: after the reviewer's flags it would take them back,
// and a grep, a cat-file or a diff-tree that names --textconv runs the conversion, which none of
// them does by default (measured with git 2.47.3). A range-diff is refused too, and so is a
// format-patch that names --range-diff: the inner log of each takes no flag of its caller's (git
// 2.47.3 runs the conversion with both flags given). On the tmux runtime this is the shim
// InstallReviewGit writes, first on the reviewer's PATH; in a pod the image's git wrapper
// (packages/daemon/docker/git), first on every role's PATH, applies the settings to the reviewer.
//
// What this leaves open: a git alias, which only a configuration defines and which neither the
// shim nor the wrapper reads, and a program git runs for some other setting (a filter, a pager,
// a credential helper, a difftool) that a repository the head commits names. On the tmux runtime
// every pane runs as the daemon's own user, so any role can rewrite the shim; there this is
// defence, not a boundary (config.go).

// reviewDiffCommands are the subcommands the reviewer's git runs with --no-ext-diff and
// --no-textconv right after the subcommand: every one that runs a diff driver's command or text
// conversion by default, and format-patch. A reflog's show takes them too, after its own word
// (reviewerGitRules).
var reviewDiffCommands = []string{"diff", "log", "show", "format-patch", "whatchanged", "blame", "annotate"}

// reviewGitGlobalOptions identifies global options that consume the next word or end option parsing.
const reviewGitGlobalOptions = `      -C | -c | --git-dir | --work-tree | --namespace | --config-env | --attr-source | --shallow-file) value=1 ;;
      --help | -h | --version | -v | --html-path | --man-path | --info-path) break ;;
      --exec-path=*) ;;
      --exec-path*) break ;;
`

// reviewerGitRules applies the reviewer's Git policy after the wrapper finds the subcommand.
// It quotes only the words before the subcommand and passes later words unchanged. Diff reads
// disable external diff and text conversion, and requests for them or for range-diff are refused.
// The tmux shim runs these rules at the top level. The image wrapper applies them to reviewer commands.
func reviewerGitRules() string {
	return `front=
while [ "$ahead" -gt 0 ]; do
  word=$1
  shift
  ahead=$((ahead - 1))
  quoted=
  while :; do
    case $word in
      *\'*)
        quoted=$quoted${word%%\'*}\'\\\'\'
        word=${word#*\'}
        ;;
      *) break ;;
    esac
  done
  front="$front '$quoted$word'"
done
shift
flags=
verb=
case $sub in
  ` + strings.Join(reviewDiffCommands, " | ") + `)
    flags='--no-ext-diff --no-textconv'
    ;;
  reflog)
    case ${1-} in
      show)
        verb=show
        shift
        flags='--no-ext-diff --no-textconv'
        ;;
      list | exists | expire | delete) ;;
      *) flags='--no-ext-diff --no-textconv' ;;
    esac
    ;;
  range-diff)
    echo "legion: a reviewer's git runs no range-diff: its inner log runs a text conversion no flag stops" >&2
    exit 2
    ;;
esac
for arg; do
  case $arg in
    --) break ;;
    --ext-diff | --textconv)
      echo "legion: a reviewer's git runs no diff driver or text conversion: refusing $sub $arg" >&2
      exit 2
      ;;
    --range-diff | --range-diff=*)
      if [ "$sub" = format-patch ]; then
        echo "legion: a reviewer's git runs no range-diff: its inner log runs a text conversion no flag stops" >&2
        exit 2
      fi
      ;;
  esac
done
eval "set -- $front"' -c core.fsmonitor=false -c core.hooksPath=/dev/null "$sub" '"$verb $flags"' "$@"'
exec "$real" "$@"
`
}

// ReviewGitConfig is the configuration a reviewer's git reads after every file: the fsmonitor
// off, the hooks at /dev/null, and no automatic maintenance (noAutoMaintenance). The reviewer's git
// runs in the issue's shared clone, whose own configuration it still reads, and a tmux shared clone
// holds no maintenance setting (configureIssueCloneMaintenance runs in an issue pod alone), so
// without these a git command the reviewer runs could start `git maintenance run --auto`, whose
// `git gc --auto` repacks the shared clone and takes its ref locks while another role's jj exports
// refs. `legion gh` keeps a caller's GIT_CONFIG pair that is one of these, whatever the caller's
// role (cmd/legion's ghChildGitConfig), so an entry added here reaches the git gh runs.
func ReviewGitConfig() [][2]string {
	return slices.Concat([][2]string{{"core.fsmonitor", "false"}, {"core.hooksPath", "/dev/null"}}, noAutoMaintenance)
}

// ReviewGitEnv is a reviewer's git environment, as NAME=value entries: no global and no system
// configuration (isolatedGitConfig), and pairs as GIT_CONFIG_COUNT, GIT_CONFIG_KEY_<n> and
// GIT_CONFIG_VALUE_<n>, which git reads after every configuration file, as it reads `-c`. A
// runtime that sets pairs of its own for every process passes them first and ReviewGitConfig
// last, so the reviewer's win.
func ReviewGitEnv(pairs [][2]string) []string {
	env := append(slices.Clone(isolatedGitConfig), "GIT_CONFIG_COUNT="+strconv.Itoa(len(pairs)))
	for i, pair := range pairs {
		index := strconv.Itoa(i)
		env = append(env, "GIT_CONFIG_KEY_"+index+"="+pair[0], "GIT_CONFIG_VALUE_"+index+"="+pair[1])
	}
	return env
}

// ReviewGitDir is where a tmux daemon installs its reviewers' git (InstallReviewGit), under its
// state directory.
func ReviewGitDir(stateDir string) string { return filepath.Join(stateDir, "review-git") }

// ReviewGit is a tmux reviewer's git: Bin, the directory whose git is the shim InstallReviewGit
// wrote.
type ReviewGit struct {
	Bin string
}

// InstallReviewGit writes the reviewer's git shim at dir/bin/git and answers it. Every reviewer
// launch of the daemon runs it, so a shim a reviewer edited is gone at the next launch. The shim
// is written to a new temporary name and renamed over the old one, so a launch beside a running
// reviewer never leaves that reviewer half a script, and it is written under the fork lock
// (programfile.Write), so no child the daemon starts meanwhile holds it open when a pane runs it.
func InstallReviewGit(dir string) (ReviewGit, error) {
	git := ReviewGit{Bin: filepath.Join(dir, "bin")}
	if err := os.MkdirAll(git.Bin, 0o700); err != nil {
		return ReviewGit{}, fmt.Errorf("make the reviewer's git directory: %w", err)
	}
	staged := filepath.Join(git.Bin, ".git-"+rand.Text())
	defer func() { _ = os.Remove(staged) }()
	err := programfile.Write(staged, os.O_EXCL, 0o700, strings.NewReader(reviewGitScript(git.Bin)))
	if err == nil {
		err = os.Rename(staged, filepath.Join(git.Bin, "git"))
	}
	if err != nil {
		return ReviewGit{}, fmt.Errorf("write the reviewer's git: %w", err)
	}
	return git, nil
}

// Env is a tmux reviewer's environment for its git: PATH, which is path with the shim's directory
// first, exactly once, and ReviewGitEnv of base and then ReviewGitConfig.
func (g ReviewGit) Env(path string, base [][2]string) map[string]string {
	kept := slices.DeleteFunc(filepath.SplitList(path), func(dir string) bool { return dir == g.Bin })
	env := map[string]string{"PATH": strings.Join(append([]string{g.Bin}, kept...), string(filepath.ListSeparator))}
	for _, entry := range ReviewGitEnv(slices.Concat(base, ReviewGitConfig())) {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

// reviewGitScript is the shim: it runs the first git on PATH after bin, the directory it is in,
// under the reviewer's rule (reviewerGitRules), finding the subcommand as the image's git wrapper
// does (reviewGitGlobalOptions). Only an absolute entry of PATH is read, so a git in the directory
// a command runs in — the head's checkout — is never the one it runs.
func reviewGitScript(bin string) string {
	return `#!/bin/sh
# A reviewer's git on the tmux runtime, written by the Legion daemon
# (packages/daemon/internal/workspace/reviewgit.go, which says what it is for).
set -u
bin=` + shellprefix.Literal(bin) + `

real=
after=0
IFS=:
set -f
for dir in $PATH; do
  case $dir in
    "$bin") after=1; continue ;;
    /*) ;;
    *) continue ;;
  esac
  if [ "$after" -eq 1 ] && [ -f "$dir/git" ] && [ -x "$dir/git" ]; then
    real=$dir/git
    break
  fi
done
set +f
unset IFS
if [ -z "$real" ]; then
  echo "legion: no git on PATH after $bin, the reviewer's git that runs it" >&2
  exit 127
fi

value=0
ahead=0
sub=
for arg; do
  if [ "$value" -eq 1 ]; then
    value=0
  else
    case $arg in
` + reviewGitGlobalOptions + `      -*) ;;
      *) sub=$arg; break ;;
    esac
  fi
  ahead=$((ahead + 1))
done
if [ -z "$sub" ]; then
  exec "$real" "$@"
fi

` + reviewerGitRules()
}
