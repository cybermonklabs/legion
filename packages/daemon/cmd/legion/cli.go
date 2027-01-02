package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

func newRoot(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	own := redact.Writer(stderr)
	root := clicmd.Group(&cobra.Command{
		Use:           "legion",
		Short:         "Run the Legion daemon, and reach it as its operator",
		SilenceUsage:  true,
		SilenceErrors: true,
	},
		newVersionCommand(stdout),
		clicmd.Group(&cobra.Command{Use: "config", Short: "read legion.yaml: check it as a start would, or print its key table"},
			newConfigReferenceCommand(stdout, own),
		),
		newStopCommand(stdout, own),
		newStateCommand(stdout, own),
		newRankReadersCommand(stdout),
		newLegionsCommand(stdout, own),
		newStatusCommand(stdout, own),
		clicmd.Group(&cobra.Command{
			Use:   "issue",
			Short: "change issue status with dispatch issue-update",
			Long:  "Change issue status with dispatch issue-update. An authorized move to backlog stops the local team and keeps its plan tasks.",
		}),
		newRestartCommand(own),
		newClaimsCommand(stdout, own),
		newIntakeCommand(stdout, own),
		newReopenedReportCommand(stdout, own),
		newTreeWaitsCommand(stdout),
		newProjectCommand(stdout, own),
		newActorCommand(stdout, own),
		clicmd.Group(&cobra.Command{Use: "sessions", Short: "copy recorded session files into Oh My Pi's session database (runtime.kubernetes.session_store postgres)"},
			newSessionsImportCommand(stdout, own),
		),
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		clicmd.Group(&cobra.Command{Use: "controller", Short: "start the controller, give an agent its orders, or run a command in an issue pod"},
			append(controllerOrders(stdout, own), newControllerExecCommand(stderr))...,
=======
		clicmd.Group(&cobra.Command{Use: "controller", Short: "start the controller, print its role prompt, or run a command in an issue pod"},
			newControllerExecCommand(stderr),
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		),
		newWorkerShimCommand(stdout, own),
		newLauncherCommand(stdout, stderr),
		newClaudeBridgeCommand(stdout, stderr),
		newCodexBridgeCommand(stdout, stderr),
		newModelTokenCommand(stdout, own),
		newProbeImageCommand(stdout, own, sandbox.VWSDBinary),
		newWorkspaceInitCommand(stdout, own, ws),
		newReviewReadCommand(stdout, ws),
		newCIHistoryCommand(stdout, own),
		newWorkingCopyCommand(stdout, ws),
		newCodexWorkspaceJjCommand(stdout, ws),
		passThrough("git-credential", "git's credential helper in every shared clone: answers git with the token of the owner the repository's path names, or of a fork's parent's or source's owner where the path's owner has no gh directory (git runs it, never a person)", runGitCredential, stdout, own),
		passThrough("git", "the commit half of a pod's git and the git first on a tmux pane's PATH: adds a git commit's Omp-Session and Legion-Role trailers and runs the real git (a git wrapper runs it, never a person)", runGit, stdout, own),
		passThrough("jj", "the jj first on a tmux pane's PATH and the push half of a pod's jj: sets the author of a commit a push sends from its Legion-Role trailer, where its rules let it, then runs the real jj (a jj wrapper runs it, never a person)", runJJ, stdout, own),
		passThrough("gh", "the gh first on a pane's or pod's PATH: runs the real gh with the gh directory of the owner the command names (a pane runs it, never a person)", runGh, stdout, own),
		passThrough("ci-file", "copy a completed job log or artifact ZIP to standard output, keeping one download per requested repository spelling in the issue pod", func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			if os.Getenv("POD_UID") == "" || os.Getenv("LEGION_ISSUE") == "" {
				fmt.Fprintln(stderr, "legion ci-file requires an issue pod")
				return 2
			}
			root := filepath.Join(os.TempDir(), "gh-"+strconv.Itoa(os.Getuid()))
			return readCIFile(ctx, root, args, stdout, stderr, func(ctx context.Context, args []string, stdout, stderr io.Writer) ciFileResult {
				var result ciFileResult
				policy := ghCallPolicy{
					checkOwner: func(owner string) error {
						err := checkCIFileBudget(root, owner, stderr)
						if errors.Is(err, errCIFileBudgetHold) {
							result.budgetHold = err
						}
						return err
					},
				}
				result.status = runGhWithPolicy(ctx, args, stdout, stderr, &policy)
				return result
			})
		}, stdout, own),
		newLeakCheckCommand(own),
	)
	addDaemonForwards(root)
	root.SetOut(stdout)
	root.SetErr(own)
	root.InitDefaultCompletionCmd()
	for _, command := range root.Commands() {
		if command.Name() == "completion" {
			clicmd.Group(command)
			for _, shell := range command.Commands() {
				shell.Args = clicmd.NoArguments
			}
		}
	}
	root.SetHelpCommand(newHelpCommand())
	return root
}

func newHelpCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "help [command]",
		Short: "Help about any command",
		Long:  "Help provides help for any command in the application.\nSimply type legion help [path to command] for full details.",
		Args: func(cmd *cobra.Command, args []string) error {
			if target, rest, err := cmd.Root().Find(args); err != nil || target == nil || len(rest) > 0 {
				return clicmd.UsageError{Err: fmt.Errorf("unknown help topic %q", strings.Join(args, " "))}
			}
			return nil
		},
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
			target, _, err := cmd.Root().Find(args)
			if err != nil || target == nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			var names []cobra.Completion
			for _, child := range target.Commands() {
				if child.IsAvailableCommand() && strings.HasPrefix(child.Name(), toComplete) {
					names = append(names, cobra.CompletionWithDesc(child.Name(), child.Short))
				}
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			target, _, _ := cmd.Root().Find(args)
			target.InitDefaultHelpFlag()
			return target.Help()
		},
	}
}

func run(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	return runIn(ctx, argv, stdout, stderr, processWorkspace())
}

func runIn(ctx context.Context, argv []string, stdout, stderr io.Writer, ws workspaceProcess) int {
	args := argv[1:]
	if err := api.ContractRegistryError(); err != nil {
		fmt.Fprintf(redact.Writer(stderr), "legion: %v\n", err)
		return 1
	}
	root := newRoot(stdout, stderr, ws)
	if message, moved := movedForm(args); moved {
		fmt.Fprintln(root.ErrOrStderr(), message)
		return 2
	}
	return clicmd.Execute(ctx, root, args)
}

func movedForm(args []string) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	switch args[0] {
	case "start":
		for _, arg := range args[1:] {
			if arg == "--" {
				break
			}
			if name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "="); strings.HasPrefix(arg, "-") && name == "check-config" {
				return `legion start: --check-config is now "legion config check"`, true
			}
		}
	case "config-reference":
		return `legion config-reference: config-reference is now "legion config reference"`, true
	}
	return "", false
}

func passThrough(name, short string, do func(ctx context.Context, args []string, stdout, stderr io.Writer) int, stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:                name + " [argument]...",
		Short:              short,
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: clicmd.Runs(func(ctx context.Context, args []string) int {
			return do(ctx, args, stdout, stderr)
		}),
	}
}

func afterDash(cmd *cobra.Command, args []string) ([]string, error) {
	dash := cmd.ArgsLenAtDash()
	switch {
	case dash < 0 && len(args) == 0:
		return nil, nil
	case dash < 0:
		return nil, fmt.Errorf("unexpected argument %q: the command to run follows --", args[0])
	case dash > 0:
		return nil, fmt.Errorf("unexpected argument %q before --", args[0])
	}
	return args, nil
}
