package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workspaceProvisionUsage = "legion workspace-init provision --issue <KEY> --repo <owner>/<repo> --default-branch <name> [--root /legion] --credential-helper <git helper>"
const provisionTokenFileEnv = "LEGION_PROVISION_TOKEN_FILE"

// Tests can substitute their own deadline so a busy runner doesn't expire a stand-in command.
var commandBudget = workspace.CommandTimeout

func init() {
	programbound.Register(&commandBudget)
}

func newWorkspaceInitCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	stdout = redact.Writer(stdout)
	return group(&cobra.Command{
		Use:    "workspace-init",
		Short:  "an issue pod's init container",
		Hidden: true,
	},
		newWorkspaceProvisionCommand(stdout, stderr, ws),
	)
}

func newWorkspaceProvisionCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	cmd := &cobra.Command{Use: strings.TrimPrefix(workspaceProvisionUsage, "legion workspace-init "), Short: "fill the issue clone and provision its jj workspace on the pod's disk", Hidden: true, Args: noArguments}
	issue := cmd.Flags().String("issue", "", "Dispatch issue key, e.g. LEGION-1 (required)")
	repo := cmd.Flags().String("repo", "", "repository as <owner>/<name> (required)")
	defaultBranch := cmd.Flags().String("default-branch", "", "the repository's default branch as GitHub names it, where an issue with no branch starts (required)")
	root := cmd.Flags().String("root", "/legion", "issue volume root directory")
	credentialHelper := cmd.Flags().String("credential-helper", "", "git credential helper written into the clone's config (required)")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		defer ws.logs(stderr)()
		return issuePodInitExit(cmd, workspaceInit(ctx, ws, *issue, *repo, *defaultBranch, *root, *credentialHelper, stdout), stderr)
	})
	return cmd
}

// A replacement volume would not repair a failure that happened outside it.
func issuePodInitExit(cmd *cobra.Command, err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "%s: %v\n", cmd.CommandPath(), err)
	if errors.Is(err, workspace.ErrOutsideVolume) {
		return workspace.InitExitOutsideVolume
	}
	return 1
}

func workspaceInit(ctx context.Context, ws workspaceProcess, issue, repo, defaultBranch, root, credentialHelper string, stdout io.Writer) error {
	log := func(line string) { fmt.Fprintln(stdout, "workspace-init: "+line) }
	steps := workspace.NewSteps(ws.clock, log)
	inputs, err := provisionInputs(ws, issue, repo, defaultBranch, root, credentialHelper)
	if err != nil {
		// No input check writes to the volume.
		return workspace.OutsideVolume(err)
	}

	steps.Begin("stale-locks")
	if err := workspace.RemoveStaleGitLocks(inputs.located, time.Now(), log); err != nil {
		steps.Fail()
		return err
	}
	run := ws.runner(programbound.Of(&commandBudget), inputs.tools)
	provisioned, err := workspace.Provision(ctx, run, workspace.Request{
		StateDir: root, Repo: inputs.repository, Issue: issue, DefaultBranch: defaultBranch, CredentialHelper: credentialHelper,
		Source: workspace.ForIssuePod(inputs.token, ws.tempDir(), ws.clock, ws.fetchBound, log), Log: log,
		Origin: inputs.origin,
		Steps:  steps,
	})
	if err != nil {
		steps.Fail()
		return err
	}
	// The launcher starts watchman after init exits, so provisioning cannot depend on it.
	steps.Begin("jj-fsmonitor")
	if err := workspace.UseWatchman(ctx, run, provisioned.Clone); err != nil {
		log("jj-fsmonitor did not make watchman jj's file monitor (" + strings.Join(workspace.OutputLines(err.Error()), "; ") + "); jj in the workspace walks the whole tree, as it does with no watchman")
	}
	steps.End()
	fmt.Fprintf(stdout, "workspace-init: %s on %s from %s\n", provisioned.Dir, provisioned.Bookmark, provisioned.DefaultBranch)
	return nil
}

type provisionInput struct {
	repository ghrepo.Repository
	tools      map[string]string
	located    workspace.Workspace
	token      func() (string, error)
	origin     workspace.GitOrigin
}

func provisionInputs(ws workspaceProcess, issue, repo, defaultBranch, root, credentialHelper string) (provisionInput, error) {
	repository, err := ghrepo.Parse("--repo", repo)
	if err != nil {
		return provisionInput{}, err
	}
	if !legionclaim.IsIssueKey(issue) {
		return provisionInput{}, fmt.Errorf("--issue must be a Dispatch issue key like LEGION-1 (got %q)", issue)
	}
	if !filepath.IsAbs(root) {
		return provisionInput{}, fmt.Errorf("--root must be an absolute path (got %q)", root)
	}
	if credentialHelper == "" {
		return provisionInput{}, fmt.Errorf("--credential-helper is required: %s", workspaceProvisionUsage)
	}
	if defaultBranch == "" {
		return provisionInput{}, fmt.Errorf("--default-branch is required: %s", workspaceProvisionUsage)
	}
	inputs := provisionInput{repository: repository}
	if inputs.origin, err = workspace.GitOriginFrom(ws.lookup); err != nil {
		return provisionInput{}, err
	}
	if inputs.origin.CAFile != "" {
		if _, err := config.ReadSecretPointer(workspace.GitOriginCAFileVariable, inputs.origin.CAFile); err != nil {
			return provisionInput{}, err
		}
	}
	tokenFile, set := ws.lookup(provisionTokenFileEnv)
	if !set {
		return provisionInput{}, errors.New(provisionTokenFileEnv + " is not set")
	}
	// Refuse an unreadable token before writing to disk, but reread it on each Git attempt.
	inputs.token = func() (string, error) { return config.ReadSecretPointer(provisionTokenFileEnv, tokenFile) }
	if _, err := inputs.token(); err != nil {
		return provisionInput{}, err
	}
	inputs.tools = make(map[string]string, 2)
	path := ws.getenv("PATH")
	for _, tool := range [...]string{"git", "jj"} {
		executable, ok := lookpath.On(path, tool)
		if !ok {
			return provisionInput{}, fmt.Errorf("%s is not on PATH", tool)
		}
		inputs.tools[tool] = executable
	}
	located, err := workspace.Location(root, repository, issue)
	if err != nil {
		return provisionInput{}, err
	}
	inputs.located = located
	return inputs, nil
}
