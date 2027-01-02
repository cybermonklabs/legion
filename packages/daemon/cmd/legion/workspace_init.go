package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workspaceProvisionUsage = "legion workspace-init provision --issue <KEY> --repo <owner>/<repo> --default-branch <name> [--root /legion] --credential-helper <git helper>"

const provisionTokenFileEnv = "LEGION_PROVISION_TOKEN_FILE"

const cacheURLEnv = "LEGION_REPOSITORY_CACHE_URL"

var commandBudget = workspace.CommandTimeout

func init() {
	programbound.Register(&commandBudget)
}

func (p workspaceProcess) secretFile(name string) (string, error) {
	file, set := p.lookup(name)
	if !set {
		return "", errors.New(name + " is not set")
	}
	if _, err := config.ReadSecretPointer(name, file); err != nil {
		return "", err
	}
	return file, nil
}

func newWorkspaceInitCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	stdout = redact.Writer(stdout)
	return clicmd.Group(&cobra.Command{
		Use:    "workspace-init",
		Short:  "an issue pod's init container and a repository cache pod's process",
		Hidden: true,
	},
		newWorkspaceProvisionCommand(stdout, stderr, ws),
		newWorkspaceCacheCommand(stdout, stderr, ws),
	)
}

func newWorkspaceProvisionCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	cmd := &cobra.Command{Use: strings.TrimPrefix(workspaceProvisionUsage, "legion workspace-init "), Short: "fill the issue clone and provision its jj workspace on the pod's disk", Hidden: true, Args: clicmd.NoArguments}
	issue := cmd.Flags().String("issue", "", "Dispatch issue key, e.g. LEGION-1 (required)")
	repo := cmd.Flags().String("repo", "", "repository as <owner>/<name> (required)")
	defaultBranch := cmd.Flags().String("default-branch", "", "the repository's default branch as GitHub names it, where an issue with no branch starts (required)")
	root := cmd.Flags().String("root", "/legion", "issue volume root directory")
	credentialHelper := cmd.Flags().String("credential-helper", "", "git credential helper written into the clone's config (required)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		defer ws.logs(stderr)()
		return issuePodInitExit(cmd, workspaceInit(ctx, ws, *issue, *repo, *defaultBranch, *root, *credentialHelper, stdout), stderr)
	})
	return cmd
}

func workspaceInitExit(cmd *cobra.Command, err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "%s: %v\n", cmd.CommandPath(), err)
	return 1
}

func issuePodInitExit(cmd *cobra.Command, err error, stderr io.Writer) int {
	code := workspaceInitExit(cmd, err, stderr)
	if errors.Is(err, workspace.ErrOutsideVolume) || errors.Is(err, workspace.ErrTaskRestoreRefused) ||
		errors.Is(err, workspace.ErrAgentMaintenanceMigration) || errors.Is(err, workspace.ErrCreationRecordRead) {
		return workspace.InitExitOutsideVolume
	}
	return code
}

func workspaceInit(ctx context.Context, ws workspaceProcess, issue, repo, defaultBranch, root, credentialHelper string, stdout io.Writer) error {
	log := func(line string) { fmt.Fprintln(stdout, "workspace-init: "+line) }
	steps := workspace.NewSteps(ws.clock, log)
	inputs, err := provisionInputs(ws, issue, repo, defaultBranch, root, credentialHelper)
	if err != nil {
		return workspace.OutsideVolume(err)
	}

	steps.Begin("stale-locks")
	if err := workspace.RemoveStaleGitLocks(inputs.located, time.Now(), log); err != nil {
		steps.Fail()
		return err
	}
	run := ws.runner(programbound.Of(&commandBudget), inputs.tools)
	source := workspace.ForIssuePod(inputs.token, ws.tempDir(), inputs.cacheURL, inputs.cacheToken, ws.clock, ws.fetchBound, procgroup.NoReaper, log)
	request := workspace.Request{
		StateDir: root, Repo: inputs.repository, Issue: issue, DefaultBranch: defaultBranch, CredentialHelper: credentialHelper,
		Source: source, Log: log,
		Origin: inputs.origin,
		Steps:  steps,
	}
	provisioned, err := workspace.Provision(ctx, run, request)
	if err != nil {
		steps.Fail()
		return err
	}
	if branches := ws.getenv(workspace.TaskBranchesEnv); branches != "" {
		steps.Begin("task-working-copies")
		if err := workspace.RestoreTaskCopies(ctx, run, request, provisioned, strings.Split(branches, "\n")); err != nil {
			steps.Fail()
			return err
		}
	}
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
	cacheURL   string
	cacheToken string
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
	inputs := provisionInput{repository: repository, cacheURL: ws.getenv(cacheURLEnv)}
	if err := inputs.cacheInputs(ws); err != nil {
		return provisionInput{}, err
	}
	if inputs.origin, err = workspace.GitOriginFrom(ws.lookup); err != nil {
		return provisionInput{}, err
	}
	if inputs.origin.CAFile != "" {
		if _, err := config.ReadSecretPointer(workspace.GitOriginCAFileVariable, inputs.origin.CAFile); err != nil {
			return provisionInput{}, err
		}
	}
	tokenFile, err := ws.secretFile(provisionTokenFileEnv)
	if err != nil {
		return provisionInput{}, err
	}
	inputs.token = func() (string, error) { return config.ReadSecretPointer(provisionTokenFileEnv, tokenFile) }
	if inputs.tools, err = ws.tools("git", "jj"); err != nil {
		return provisionInput{}, err
	}
	located, err := workspace.Location(root, repository, issue)
	if err != nil {
		return provisionInput{}, err
	}
	inputs.located = located
	return inputs, nil
}

func (inputs *provisionInput) cacheInputs(ws workspaceProcess) error {
	if inputs.cacheURL == "" {
		return nil
	}
	if parsed, err := url.Parse(inputs.cacheURL); err != nil || parsed.Scheme != "http" || parsed.Host == "" {
		return fmt.Errorf("%s must be an http:// URL (got %q)", cacheURLEnv, redact.URLCredentials(inputs.cacheURL))
	}
	tokenFile, set := ws.lookup(repocache.CacheTokenFileEnv)
	if !set {
		return errors.New(repocache.CacheTokenFileEnv + " is not set: a repository cache needs its token")
	}
	var err error
	inputs.cacheToken, err = config.ReadSecretPointer(repocache.CacheTokenFileEnv, tokenFile)
	return err
}

func (p workspaceProcess) tools(names ...string) (map[string]string, error) {
	tools := map[string]string{}
	for _, tool := range names {
		path, ok := lookpath.On(p.getenv("PATH"), tool)
		if !ok {
			return nil, fmt.Errorf("%s is not on PATH", tool)
		}
		tools[tool] = path
	}
	return tools, nil
}
