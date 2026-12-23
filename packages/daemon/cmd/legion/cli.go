package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/cli"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func newRoot(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	own := redact.Writer(stderr)
	root := cli.Group(&cobra.Command{
		Use:           "legion",
		Short:         "Run the Legion daemon, and reach it as its operator",
		SilenceUsage:  true,
		SilenceErrors: true,
	},
		newVersionCommand(stdout),
		cli.Group(&cobra.Command{Use: "config", Short: "read legion.yaml: check it as a start would, or print its key table"},
			newConfigCheckCommand(stdout, own),
			newConfigReferenceCommand(stdout, own),
		),
		newStartCommand(own),
		newStopCommand(stdout, own),
		newStateCommand(stdout, own),
		newRankReadersCommand(stdout),
		newLegionsCommand(stdout, own),
		newStatusCommand(stdout, own),
		cli.Group(&cobra.Command{Use: "issue", Short: "the operator's hand on an issue: its Dispatch status, and the release of its pod"},
			newIssueStatusCommand(stdout, own),
			newIssueConfirmPodReleaseCommand(stdout, own),
			newIssuePodReleaseRecordsCommand(stdout, own),
		),
		newRestartCommand(own),
		newClaimsCommand(stdout, own),
		newIntakeCommand(stdout, own),
		newMergeHistoryReportCommand(stdout, own),
		newReopenedReportCommand(stdout, own),
		newTreeWaitsCommand(stdout),
		newProjectCommand(stdout, own),
		cli.Group(&cobra.Command{Use: "sessions", Short: "copy recorded session files into Oh My Pi's session database (runtime.kubernetes.session_store postgres)"},
			newSessionsImportCommand(stdout, own),
		),
		newProbeBootCommand(stdout, own),
		cli.Group(&cobra.Command{Use: "controller", Short: "start the operator's controller, the interactive Oh My Pi session an operator talks to"},
			newControllerStartCommand(own, stderr),
		),
		newWorkerShimCommand(stdout, own),
		newLauncherCommand(stdout, stderr),
		newClaudeBridgeCommand(stdout, stderr),
		newModelTokenCommand(stdout, own),
		newProbeImageCommand(stdout, own),
		newWorkspaceInitCommand(stdout, own, ws),
		newReviewReadCommand(stdout, ws),
		newHarnessProxy(),
		newWorkingCopyCommand(stdout, ws),
		passThrough("git-credential", "git's credential helper in every shared clone: answers git with the token of the owner the repository's path names, or of a fork's parent's or source's owner where the path's owner has no gh directory (git runs it, never a person)", runGitCredential, stdout, own),
		passThrough("git", "the commit half of a pod's git and the git first on a tmux pane's PATH: adds a git commit's Omp-Session and Legion-Role trailers and runs the real git (a git wrapper runs it, never a person)", runGit, stdout, own),
		passThrough("jj", "the jj first on a tmux pane's PATH and the push half of a pod's jj: sets the author of a commit a push sends from its Legion-Role trailer, where its rules let it (docs/deployment.md), then runs the real jj (a jj wrapper runs it, never a person)", runJJ, stdout, own),
		passThrough("gh", "the gh first on a pane's or pod's PATH: runs the real gh with the gh directory of the owner the command names (a pane runs it, never a person)", runGh, stdout, own),
		newLeakCheckCommand(own),
	)
	root.SetOut(stdout)
	root.SetErr(own)
	root.InitDefaultCompletionCmd()
	for _, command := range root.Commands() {
		if command.Name() == "completion" {
			cli.Group(command)
			for _, shell := range command.Commands() {
				shell.Args = cli.NoArguments
			}
		}
	}
	root.SetHelpCommand(cli.NewHelpCommand())
	return root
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
	return cli.Execute(ctx, root, args)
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
	case "status":
		if len(args) >= 3 && !strings.HasPrefix(args[1], "-") && !strings.HasPrefix(args[2], "-") {
			return fmt.Sprintf(`legion status: setting an issue's status is now "legion issue status %s %s --sequence <n>", where <n> is the last_seq of your newest reading of %s`, args[1], args[2], args[1]), true
		}
	}
	return "", false
}

func passThrough(name, short string, do func(ctx context.Context, args []string, stdout, stderr io.Writer) int, stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:                name + " [argument]...",
		Short:              short,
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: cli.Runs(func(ctx context.Context, args []string) int {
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
