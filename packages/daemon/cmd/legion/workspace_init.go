package main

import (
	"cmp"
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
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workspaceProvisionUsage = "legion workspace-init provision --issue <KEY> --repo <owner>/<repo> --default-branch <name> [--root /legion] --credential-helper <git helper> [--virtual [--listing whole|lazy]] [--task-branch <name> [--task-revision <commit>] [--task-checkout-id <id> [--task-checkout-base <commit>]]]"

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
	virtual := cmd.Flags().Bool("virtual", false, "have vwsd mount the issue's workspace as a virtual working copy, checking it out instead where vwsd cannot")
	listing := cmd.Flags().String("listing", "", "how vwsd lists the mounted commit's tree with --virtual: whole (the default) or lazy")
	taskBranch := cmd.Flags().String("task-branch", "", "branch of the task to provision")
	taskRevision := cmd.Flags().String("task-revision", "", "revision at which to make the task's copy")
	taskCheckoutID := cmd.Flags().String("task-checkout-id", "", "confirmed launch request that identifies the task checkout's pins")
	taskCheckoutBase := cmd.Flags().String("task-checkout-base", "", "base commit of the confirmed task checkout")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		defer ws.logs(stderr)()
		mode := provisionMode{virtual: *virtual, listing: *listing, task: workspace.Checkout{
			TaskBranch: *taskBranch, Commit: *taskRevision, RequestID: *taskCheckoutID, Base: *taskCheckoutBase,
		}}
		return issuePodInitExit(cmd, workspaceInit(ctx, ws, *issue, *repo, *defaultBranch, *root, *credentialHelper, mode, stdout), stderr)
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
	if errors.Is(err, workspace.ErrOutsideVolume) || errors.Is(err, workspace.ErrTaskRestoreRefused) {
		return workspace.InitExitOutsideVolume
	}
	if errors.Is(err, workspace.ErrWorkspaceUnopenable) {
		return workspace.InitExitWorkspaceUnopenable
	}
	var missing *workspace.MissingReviewHead
	if errors.As(err, &missing) {
		return workspace.InitExitCheckoutMismatch
	}
	return code
}

func workspaceInit(ctx context.Context, ws workspaceProcess, issue, repo, defaultBranch, root, credentialHelper string, mode provisionMode, stdout io.Writer) error {
	log := func(line string) { fmt.Fprintln(stdout, "workspace-init: "+line) }
	steps := workspace.NewSteps(ws.clock, log)
	inputs, err := provisionInputs(ws, issue, repo, defaultBranch, root, credentialHelper, mode.virtual)
	if err == nil {
		err = mode.check()
	}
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
	if inputs.gitCache.URL != "" {
		source = workspace.ForIssuePodFromGitCache(inputs.token, ws.tempDir(), inputs.gitCache, ws.clock, ws.fetchBound, log)
	}
	request := workspace.Request{
		StateDir: root, Repo: inputs.repository, Issue: issue, DefaultBranch: defaultBranch, CredentialHelper: credentialHelper,
		Source: source, Log: log,
		Origin: inputs.origin,
		Steps:  steps,
	}
	provisioned, err := mode.provisioner(ws)(ctx, run, request)
	if err != nil {
		steps.Fail()
		return err
	}
	if mode.task.TaskBranch != "" && mode.task.RequestID == "" {
		if _, err := workspace.ProvisionTaskAtWithSource(ctx, ctx, run, provisioned.Dir, mode.task.TaskBranch, mode.task.Commit, log, nil,
			workspace.FromGitHub(inputs.token, ws.tempDir())); err != nil {
			return fmt.Errorf("provision the task's working copy: %w", err)
		}
	}
	if branches := ws.getenv(workspace.TaskBranchesEnv); branches != "" {
		steps.Begin("task-working-copies")
		if err := workspace.RestoreTaskCopies(ctx, run, request, provisioned, strings.Split(branches, "\n")); err != nil {
			steps.Fail()
			return err
		}
	}
	if !mode.virtual {
		steps.Begin("jj-fsmonitor")
		if err := workspace.UseWatchman(ctx, run, provisioned.Clone); err != nil {
			log("jj-fsmonitor did not make watchman jj's file monitor (" + strings.Join(workspace.OutputLines(err.Error()), "; ") + "); jj in the workspace walks the whole tree, as it does with no watchman")
		}
	}
	steps.End()
	fmt.Fprintf(stdout, "workspace-init: %s on %s from %s\n", provisioned.Dir, provisioned.Bookmark, provisioned.DefaultBranch)
	return nil
}

type provisionMode struct {
	virtual bool
	listing string
	task    workspace.Checkout
}

func (m provisionMode) check() error {
	switch {
	case m.listing != "" && m.listing != "whole" && m.listing != "lazy":
		return fmt.Errorf("--listing must be whole or lazy (got %q)", m.listing)
	case m.listing != "" && !m.virtual:
		return errors.New("--listing is --virtual's alone")
	case m.task.Base != "" && m.task.RequestID == "":
		return errors.New("--task-checkout-base requires --task-checkout-id")
	case m.task.RequestID != "" && m.task.TaskBranch != "" && m.task.Commit == "":
		return errors.New("a confirmed task checkout with --task-branch requires --task-revision")
	case m.task.RequestID != "" && m.virtual:
		return errors.New("--task-checkout-id is for a task pod without --virtual")
	}
	return nil
}

func (m provisionMode) provisioner(ws workspaceProcess) func(context.Context, workspace.Runner, workspace.Request) (workspace.Workspace, error) {
	if m.task.RequestID != "" {
		return func(ctx context.Context, run workspace.Runner, req workspace.Request) (workspace.Workspace, error) {
			copy, err := workspace.ProvisionCheckout(ctx, run, req, m.task)
			if err != nil {
				return workspace.Workspace{}, fmt.Errorf("provision the task's working copy: %w", err)
			}
			copy.DefaultBranch = req.DefaultBranch
			return copy.Workspace, nil
		}
	}
	if !m.virtual {
		return workspace.Provision
	}
	return func(ctx context.Context, run workspace.Runner, request workspace.Request) (workspace.Workspace, error) {
		request.WorkspaceRoot = cmp.Or(ws.virtualRoot, workspace.VirtualRoot)
		request.Listing = vwsv1.Listing_WHOLE
		if m.listing == "lazy" {
			request.Listing = vwsv1.Listing_LAZY
		}
		return workspace.ProvisionVirtual(ctx, run, request, vwsclient.New(cmp.Or(ws.vwsRun, vwsclient.RunDir)))
	}
}

type provisionInput struct {
	repository ghrepo.Repository
	tools      map[string]string
	located    workspace.Workspace
	token      func() (string, error)
	cacheURL   string
	cacheToken string
	gitCache   workspace.GitCache
	origin     workspace.GitOrigin
}

func provisionInputs(ws workspaceProcess, issue, repo, defaultBranch, root, credentialHelper string, virtual bool) (provisionInput, error) {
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
	if err := inputs.cacheInputs(ws, virtual); err != nil {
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

func (inputs *provisionInput) cacheInputs(ws workspaceProcess, virtual bool) error {
	if virtual {
		if inputs.cacheURL != "" {
			return fmt.Errorf("%s is set: a virtual workspace reads the git cache (%s), and no repository cache", cacheURLEnv, workspace.GitCacheURLVariable)
		}
		return inputs.gitCacheInputs(ws)
	}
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

func (inputs *provisionInput) gitCacheInputs(ws workspaceProcess) error {
	address := ws.getenv(workspace.GitCacheURLVariable)
	if address == "" {
		return errors.New(workspace.GitCacheURLVariable + " is not set: a virtual workspace reads the git cache")
	}
	if path, ok := config.GitCacheAddress(address); !ok || !strings.HasSuffix(path, "/"+inputs.repository.String()) {
		return fmt.Errorf("%s %q is not the address of %s on a git cache: https://HOST[/PATH]/%s, https:// in lowercase, a host of letters, digits, . and - with an optional :port, and path segments of A-Z a-z 0-9 - . _ ~ alone",
			workspace.GitCacheURLVariable, redact.URLCredentials(address), inputs.repository, inputs.repository)
	}
	caFile, set := ws.lookup(workspace.GitCacheCAFileVariable)
	if !set {
		return errors.New(workspace.GitCacheCAFileVariable + " is not set: a git cache needs the CA its certificate chains to")
	}
	if !filepath.IsAbs(caFile) {
		return fmt.Errorf("%s must be an absolute path (got %q)", workspace.GitCacheCAFileVariable, caFile)
	}
	ca, err := config.ReadSecretPointer(workspace.GitCacheCAFileVariable, caFile)
	if err != nil {
		return err
	}
	if err := workspace.CheckGitCacheCA([]byte(ca)); err != nil {
		return fmt.Errorf("%s names %s: %w", workspace.GitCacheCAFileVariable, caFile, err)
	}
	inputs.gitCache = workspace.GitCache{URL: address, CAFile: caFile}
	return nil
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
