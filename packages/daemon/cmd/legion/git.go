package main

import (
	"context"
	"errors"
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
			var err error
			env, err = workspace.GitPushEnvironment(env)
			if err != nil {
				fmt.Fprintf(stderr, "legion git: %v\n", err)
				return 2
			}
			if gitArgs[sub] == "push" {
				env = gitBranchPushEnvironment(ctx, args[1], gitArgs, sub, env)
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
	if credential.Branch == "" || credential.Token == "" || !gitBranchPushGlobals(args[:sub]) {
		return env
	}
	push, ok := parseBranchPush(args[sub+1:])
	if !ok {
		return env
	}
	refspec := push.refspec
	if refspec == "" {
		refspec = "HEAD"
	}
	src, dst, explicit := strings.Cut(strings.TrimPrefix(refspec, "+"), ":")
	if src == "" {
		return env
	}
	if !explicit {
		dst = src
		if src == "HEAD" || src == "@" {
			cmd := exec.CommandContext(ctx, git, slices.Concat(args[:sub], []string{"symbolic-ref", "--short", "HEAD"})...)
			cmd.Env = env
			out, err := cmd.Output()
			if err != nil {
				return env
			}
			dst = strings.TrimSpace(string(out))
		}
	}
	if dst != credential.Branch && dst != "refs/heads/"+credential.Branch {
		return env
	}
	if !gitPushConfigAllowsPreparation(ctx, git, args[:sub], env, push, explicit) {
		return env
	}
	return withVariable(env, ghconfig.GitPushCredentialEnv, credential.Branch)
}

func gitPushConfigAllowsPreparation(ctx context.Context, git string, globals, env []string, push branchPush, explicit bool) bool {
	if i := slices.IndexFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_CONFIG=") }); i >= 0 {
		env = slices.Concat(env[:i], env[i+1:])
	}
	config := func(args ...string) (string, bool) {
		cmd := exec.CommandContext(ctx, git, slices.Concat(globals, []string{"config", "--null"}, args)...)
		cmd.Env = env
		out, err := cmd.Output()
		if err == nil {
			return string(out), true
		}
		var exit *exec.ExitError
		return "", errors.As(err, &exit) && exit.ExitCode() == 1
	}
	if !push.noFollowTags {
		if value, ok := config("--type=bool", "--get", "push.followTags"); !ok || value != "" && value != "false\x00" {
			return false
		}
	}
	if mappings, ok := config("--get-regexp", `^remote\..*\.push$`); !ok || mappings != "" {
		return false
	}
	mirrors, ok := config("--type=bool", "--get-regexp", `^remote\..*\.mirror$`)
	if !ok {
		return false
	}
	var enabled map[string]struct{}
	for item := range strings.SplitSeq(strings.TrimSuffix(mirrors, "\x00"), "\x00") {
		if item == "" {
			continue
		}
		split := strings.LastIndexByte(item, '\n')
		if split < 0 {
			return false
		}
		key := item[:split]
		switch item[split+1:] {
		case "true":
			if enabled == nil {
				enabled = make(map[string]struct{})
			}
			enabled[key] = struct{}{}
		case "false":
			delete(enabled, key)
		default:
			return false
		}
	}
	if len(enabled) != 0 {
		return false
	}
	if !push.noSubmodules {
		value, ok := config("--get", "push.recurseSubmodules")
		if !ok {
			return false
		}
		switch value {
		case "":
			if value, ok := config("--type=bool", "--get", "submodule.recurse"); !ok || value != "" && value != "false\x00" {
				return false
			}
		case "no\x00", "check\x00":
		default:
			return false
		}
	}
	if !explicit {
		value, ok := config("--get", "push.default")
		return ok && (value == "" || value == "simple\x00" || value == "current\x00")
	}
	return true
}

func gitBranchPushGlobals(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-C" || arg == "--git-dir":
			i++
			if i == len(args) {
				return false
			}
		case strings.HasPrefix(arg, "--git-dir="):
		case arg == "-c":
			i++
			if i == len(args) {
				return false
			}
			key, val, set := strings.Cut(args[i], "=")
			switch {
			case set && strings.EqualFold(key, "core.hooksPath"):
			case val == "false" && (strings.EqualFold(key, "core.fsmonitor") || strings.EqualFold(key, "submodule.recurse")):
			case set && strings.HasPrefix(key, "remote.") && strings.HasSuffix(key, ".fetch"):
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}

type branchPush struct {
	refspec      string
	noFollowTags bool
	noSubmodules bool
}

func parseBranchPush(args []string) (branchPush, bool) {
	options, hasRepoOption := true, false
	var remote string
	var push branchPush
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if options && strings.HasPrefix(arg, "-") {
			if arg == "--" {
				options = false
				continue
			}
			key, value, attached := arg, "", false
			if strings.HasPrefix(arg, "--") {
				key, value, attached = strings.Cut(arg, "=")
			}
			switch key {
			case "-u", "--set-upstream", "-f", "--force", "--force-if-includes",
				"-q", "--quiet", "-v", "--verbose", "--progress", "--no-progress", "--porcelain", "--atomic",
				"--verify", "--no-verify", "--no-signed", "-4", "-6", "--ipv4", "--ipv6":
				if attached {
					return branchPush{}, false
				}
			case "--no-follow-tags":
				if attached {
					return branchPush{}, false
				}
				push.noFollowTags = true
			case "--force-with-lease", "--signed":
			case "--recurse-submodules":
				if !attached || value != "no" {
					return branchPush{}, false
				}
				push.noSubmodules = true
			case "-o", "--push-option", "--repo", "--receive-pack", "--exec":
				hasRepoOption = hasRepoOption || key == "--repo"
				if !attached {
					i++
					if i == len(args) {
						return branchPush{}, false
					}
				}
			default:
				return branchPush{}, false
			}
			continue
		}
		if arg == "" || push.refspec != "" {
			return branchPush{}, false
		}
		if remote == "" {
			remote = arg
		} else {
			push.refspec = arg
		}
	}
	if hasRepoOption && remote != "" && push.refspec == "" {
		return branchPush{}, false
	}
	return push, true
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
