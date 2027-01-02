package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const gitUsage = `usage: legion git --real <git> -- <git argument>…
       legion git --after <directory> -- <git argument>…

A git wrapper runs this command, never a person. It runs a git with the arguments after --.
For a git commit, it first adds two trailers: Omp-Session, with the session id that the
dispatch command acts as, and Legion-Role, with LEGION_ROLE. It adds each line only when its
value is valid, and only when git alone would accept the commit's message. It adds none when
the caller asks git for an isolated configuration: GIT_CONFIG_NOSYSTEM set to a value git reads
as true, or GIT_CONFIG_GLOBAL=/dev/null.

For a git push or a git send-pack, it first asks git where the push goes, with the same arguments
and --dry-run, and asks Dispatch (dispatch api, GET /api/v2/push-locks) which of those branches a
running CI fix holds. It refuses the push when a CI fix that the caller's session does not run holds
one of them, and when Dispatch has not answered within 10 s.

  --real <git>         run <git>, the real git (the pod's form: /usr/bin/git)
  --after <directory>  run the next git on PATH after <directory>, the wrapper's own directory
                       (the form of the git first on a tmux pane's PATH)
`

const wrappedGitAt = "WRAPPED_GIT_AT"

func runGit(ctx context.Context, args []string, _, stderr io.Writer) int {
	if status, runs := startWrapper(ctx, "git", gitUsage, args, stderr); !runs {
		return status
	}
	gitArgs := args[3:]
	sub := workspace.GitSubcommand(gitArgs)
	commit := sub >= 0 && gitArgs[sub] == "commit"
	push := sub >= 0 && (gitArgs[sub] == "push" || gitArgs[sub] == "send-pack")
	env := os.Environ()
	if args[0] == "--real" {
		if push {
			var err error
			env, err = workspace.GitPushEnvironment(env)
			if err != nil {
				fmt.Fprintf(stderr, "legion git: %v\n", err)
				return 2
			}
			if status, runs := judgePush(args[1], gitArgs, sub, env, stderr); !runs {
				return status
			}
		}
		if !commit {
			return execWrapped("legion git", args[1], gitArgs, env, nil, stderr)
		}
		route := stashThroughDescriptor
		if isScript(args[1]) {
			route = stashNone
		}
		return runCommit(args[1], route, gitReader{path: args[1], globals: gitArgs[:sub]}, gitArgs[sub+1:], env, stderr)
	}
	pick, err := pickAfter("git", args[1], os.Getenv("PATH"), os.Getenv(wrappedGitAt))
	if err != nil {
		fmt.Fprintf(stderr, "legion git: %v\n", err)
		return 127
	}
	env = withVariable(env, wrappedGitAt, pick.chain.String())
	if push && !pick.reentry {
		if status, runs := judgePush(cmp.Or(pick.helper(), pick.run), gitArgs, sub, env, stderr); !runs {
			return status
		}
	}
	if !commit || pick.reentry {
		return execWrapped("legion git", pick.run, gitArgs, env, nil, stderr)
	}
	helper := pick.helper()
	if helper == "" {
		return execWrapped("legion git", pick.run, gitArgs, env, nil, stderr)
	}
	readChain := pick.chain
	if helper != pick.run {
		readChain.ran = append(slices.Clone(readChain.ran), helper)
	}
	reader := gitReader{path: helper, globals: gitArgs[:sub], env: withVariable(os.Environ(), wrappedGitAt, readChain.String())}
	return runCommit(pick.run, stashOnStandardInput, reader, gitArgs[sub+1:], env, stderr)
}

func runCommit(path string, route stashRoute, reader gitReader, args, env []string, stderr io.Writer) int {
	commit, err := commitWithTrailers(reader, route, args, clicmd.ProcessEnvironment())
	if err == nil && commit.stdin != nil {
		if err = ontoStandardInput(commit.stdin); err != nil {
			err = fmt.Errorf("hand git the standard input kept for it: %w", err)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "legion git: %v\n", err)
		return 1
	}
	return execWrapped("legion git", path, commit.args, env, commit.keep, stderr)
}
