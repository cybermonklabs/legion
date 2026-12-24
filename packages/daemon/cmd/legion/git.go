package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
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
	sub := gitSubcommand(gitArgs)
	commit := sub >= 0 && gitArgs[sub] == "commit"
	env := os.Environ()
	if os.Getenv(ghconfig.GitPushCredentialEnv) != "" {
		env = withVariable(env, ghconfig.GitPushCredentialEnv, "")
	}
	if args[0] == "--real" {
		if sub >= 0 && (gitArgs[sub] == "push" || gitArgs[sub] == "send-pack") {
			if gitArgs[sub] == "push" {
				env = gitBranchPushEnvironment(ctx, args[1], gitArgs, sub, env)
			}
			var err error
			env, err = workspace.GitPushEnvironment(env)
			if err != nil {
				fmt.Fprintf(stderr, "legion git: %v\n", err)
				return 2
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
	if sub >= 0 && gitArgs[sub] == "push" {
		env = gitBranchPushEnvironment(ctx, pick.run, gitArgs, sub, env)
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

func gitBranchPushEnvironment(ctx context.Context, git string, args []string, sub int, env []string) []string {
	credential := ghconfig.BranchCredentialIn(ghRoutedDir(env))
	if credential.Branch == "" || credential.Token == "" {
		return env
	}
	var remote, branch string
	for i := sub + 1; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--all" || arg == "--branches" || arg == "--tags" || arg == "--mirror" || arg == "--delete" || arg == "-d" || arg == "--dry-run" || arg == "-n":
			return env
		case arg == "--repo" && i+1 < len(args):
			i++
			remote = args[i]
		case strings.HasPrefix(arg, "--repo="):
			remote = strings.TrimPrefix(arg, "--repo=")
		case (arg == "--receive-pack" || arg == "--exec" || arg == "--push-option" || arg == "-o") && i+1 < len(args):
			i++
		case strings.HasPrefix(arg, "-"):
		case remote == "":
			remote = arg
		case branch != "":
			return env
		default:
			arg = strings.TrimPrefix(arg, "+")
			src, to, explicit := strings.Cut(arg, ":")
			if !explicit && (src == "HEAD" || src == "@") {
				branch = "HEAD"
				continue
			}
			if explicit {
				arg = to
			}
			if arg != credential.Branch && arg != "refs/heads/"+credential.Branch {
				return env
			}
			branch = credential.Branch
		}
	}
	if branch == "" || branch == "HEAD" {
		cmd := exec.CommandContext(ctx, git, append(slices.Clone(args[:sub]), "symbolic-ref", "--short", "HEAD")...)
		cmd.Env = env
		if out, err := cmd.Output(); err == nil {
			branch = strings.TrimSpace(string(out))
		}
	}
	if branch != credential.Branch {
		return env
	}
	return withVariable(env, ghconfig.GitPushCredentialEnv, branch)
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

func gitSubcommand(args []string) int {
	value := false
	for i, arg := range args {
		switch {
		case value:
			value = false
		case slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source", "--shallow-file"}, arg):
			value = true
		case slices.Contains([]string{"--help", "-h", "--version", "-v", "--html-path", "--man-path", "--info-path"}, arg),
			strings.HasPrefix(arg, "--exec-path") && !strings.HasPrefix(arg, "--exec-path="):
			return -1
		case !strings.HasPrefix(arg, "-"):
			return i
		}
	}
	return -1
}
