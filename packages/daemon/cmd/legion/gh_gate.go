package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
)

const ghGateUsage = `usage: legion gh-gate --real <gh> -- <gh argument>…
       legion gh-gate --after <directory> -- <gh argument>…

A gh wrapper runs this command, never a person. It reads each call with legion gh's own read
of gh's help, and refuses it, exit 2, without running gh, where legion gh refuses what the call
is: gh run watch and gh pr checks --watch, each of which reads GitHub again and again until a
run or a head's checks finish (the refusal names the Envoy topic that announces that end); a
call of a gh alias, gh's default co included, and gh alias set and import, since gh expands an
alias to a command no reader of its arguments sees; gh auth login, logout, refresh, switch and
setup-git, gh config set, gh gist edit and gh agent-task; gh copilot and gh extension exec; an
--editor, --attach or --recurse-submodules option; gh repo clone, gh repo fork or gh gist clone
with a git flag after -- outside legion gh's allow-list; an option before the command's name
other than -R/--repo and --help, and gh help given an option; and a call it cannot read. It
runs the gh with every other call's arguments unchanged, an
extension's call included, with gh's own and its extensions' update notices off. It chooses
no repository.

  --real <gh>          run <gh>, the real gh (the pod's form: /usr/local/libexec/gh-real)
  --after <directory>  run the next gh on PATH after <directory>, the wrapper's own directory
                       (the form of the gh first on a tmux pane's PATH)
`

const wrappedGhAt = "WRAPPED_GH_AT"

// wrappedGhRead names the arguments a gate read and let pass, so a gate that gh runs behind it
// (a pod's shim gate runs /usr/local/bin/gh, gh-stock.sh, a gate of its own) runs those exact
// arguments without reading them again, as WRAPPED_JJ_STEPPED does for legion jj.
const wrappedGhRead = "WRAPPED_GH_READ"

func ghRead(words []string) string {
	sum := sha256.Sum256([]byte(strings.Join(words, "\x00")))
	return hex.EncodeToString(sum[:])
}

func runGhGate(ctx context.Context, args []string, _, stderr io.Writer) int {
	if status, runs := startWrapper(ctx, "gh-gate", ghGateUsage, args, stderr); !runs {
		return status
	}
	ghArgs := args[3:]
	next, chain := args[1], wrapperChain{ran: []string{args[1]}}
	if args[0] == "--after" {
		pick, err := pickAfter("gh", args[1], os.Getenv("PATH"), os.Getenv(wrappedGhAt))
		if err != nil {
			fmt.Fprintf(stderr, "legion gh-gate: %v\n", err)
			return 127
		}
		next, chain = pick.run, pick.chain
	}
	env := withVariable(os.Environ(), wrappedGhAt, chain.String())
	// gh asks GitHub for a newer release of itself, and of each extension, once a day: a timed
	// GitHub call that serves no task.
	env = withVariable(withVariable(env, "GH_NO_UPDATE_NOTIFIER", "1"), "GH_NO_EXTENSION_UPDATE_NOTIFIER", "1")
	read := ghRead(ghArgs)
	if os.Getenv(wrappedGhRead) != read {
		if err := ghGateRefusal(ctx, next, env, ghArgs); err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
	}
	return execWrapped("legion gh-gate", next, ghArgs, withVariable(env, wrappedGhRead, read), nil, stderr)
}

// ghGateRefusal reads the call with ghroute.TargetOf, the read legion gh makes, without
// choosing a repository (Unrouted), and returns why it is refused: legion gh's refusal of what
// the call is, or the watch refusal.
func ghGateRefusal(ctx context.Context, gh string, env, argv []string) error {
	vars := make(map[string]string, len(env))
	for _, pair := range env {
		name, value, _ := strings.Cut(pair, "=")
		vars[name] = value
	}
	// The gate sends no token of its own: a caller's token or host changes whom gh asks, not
	// what the call is.
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_HOST"} {
		delete(vars, name)
	}
	help := func(path []string) (string, error) {
		return ghroute.ReadHelp(ctx, gh, withVariable(env, wrappedGhRead, ghRead(append(slices.Clone(path), "--help"))), path)
	}
	target, err := ghroute.TargetOf(argv, vars, help, nil, nil, ghroute.TargetOptions{Unrouted: true})
	switch {
	case err != nil:
		return err
	case target.Watches:
		return ghroute.WatchRefusal(target.Command)
	}
	return nil
}
