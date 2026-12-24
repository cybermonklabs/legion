package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
)

const ghGateUsage = `usage: legion gh-gate --real <gh> -- <gh argument>…
       legion gh-gate --after <directory> -- <gh argument>…

A gh wrapper runs this command, never a person. It refuses gh run watch and gh pr checks
--watch, exit 2, without running gh: each reads GitHub again and again until a run or a head's
checks finish, and Envoy's GitHub topics announce that end, which the refusal names. It runs
the gh with every other call's arguments unchanged.

  --real <gh>          run <gh>, the real gh (the pod's form: /usr/local/libexec/gh-real)
  --after <directory>  run the next gh on PATH after <directory>, the wrapper's own directory
                       (the form of the gh first on a tmux pane's PATH)
`

const wrappedGhAt = "WRAPPED_GH_AT"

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
	if command, watches := ghGateWatches(ctx, next, env, ghArgs); watches {
		ghroute.PrintRefusal(stderr, ghroute.WatchRefusal(command))
		return 2
	}
	return execWrapped("legion gh-gate", next, ghArgs, env, nil, stderr)
}

var errGhGateRoutesNothing = errors.New("the gh gate routes no repository")

// ghGateWatches reads the call as legion gh does (ghroute.TargetOf, with gh's own help) only
// where a word names a watch: every watch gh has is `run watch` or a --watch option.
func ghGateWatches(ctx context.Context, gh string, env, argv []string) ([]string, bool) {
	if !slices.ContainsFunc(argv, func(arg string) bool { return strings.Contains(arg, "watch") }) {
		return nil, false
	}
	vars := make(map[string]string, len(env))
	for _, pair := range env {
		name, value, _ := strings.Cut(pair, "=")
		vars[name] = value
	}
	// A token or another host changes whom gh asks, not whether it polls.
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_HOST"} {
		delete(vars, name)
	}
	help := func(path []string) (string, error) { return ghroute.ReadHelp(ctx, gh, env, path) }
	noRemotes := func() ([]ghroute.Remote, error) { return nil, errGhGateRoutesNothing }
	noDir := func(string, string) (string, error) { return "", errGhGateRoutesNothing }
	target, err := ghroute.TargetOf(argv, vars, help, noRemotes, noDir)
	if err != nil || !target.Watches {
		return nil, false
	}
	return target.Command, true
}
