package main

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/stockgit"
	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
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

const workspaceProvisionUsage = "legion workspace-init provision --issue <KEY> --repo <owner>/<repo> --default-branch <name> [--root /legion] --credential-helper <git helper> [--virtual [--listing whole|lazy]]"

// provisionTokenFileEnv points `workspace-init provision` at the mounted provisioning token.
const provisionTokenFileEnv = "LEGION_PROVISION_TOKEN_FILE"

// cacheURLEnv names the ready cache that provision reads before fetching its issue delta from
// GitHub: the repository cache, whose stream fills the clone, or, for --virtual, a git cache
// where the address is one (stockgit.IsGitServer).
const cacheURLEnv = "LEGION_REPOSITORY_CACHE_URL"

// commandBudget is the slow-command budget of the runners workspace-init's provision and cache
// run their commands under: workspace.CommandTimeout, 5 min. It is a variable so that this
// package's tests can give it their own deadline (programbound): a stand-in jj that a loaded machine
// made slower than the budget would be killed, and the row would read the kill.
var commandBudget = workspace.CommandTimeout

func init() {
	programbound.Register(&commandBudget)
}

// secretFile is the secret file the environment variable name points at, once it reads
// (config.ReadSecretPointer); an error when name is not set or its file does not read.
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

// newWorkspaceInitCommand is `legion workspace-init`, the Kubernetes runtime's init container and
// repository cache process. An issue pod runs one `provision` init container, which fills its clone
// and makes its Jujutsu workspace while it holds the provisioning Secret. A repository cache pod
// runs `cache` as its one container, on its own volume, until it is stopped. Each one's log lines
// go to stdout and its refusals and failures to stderr — together the init log the runtime quotes —
// both through the URL rule (redact.Writer here for stdout, newRoot's for stderr), as Go's
// standard logger is for the run of each when it runs as `legion` (workspaceProcess.standardLog):
// a failure that quotes the repository cache's address (LEGION_REPOSITORY_CACHE_URL) loses its
// query and its userinfo. No child process is handed either writer. A usage error exits 2
// (workspace.InitExitUsage); `provision` exits 3 (workspace.InitExitOutsideVolume) for a failure
// whose cause is outside the issue volume, and 1 for every other failure. `cache` exits 1 for every
// failure (workspaceInitExit).
func newWorkspaceInitCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	stdout = redact.Writer(stdout)
	return group(&cobra.Command{
		Use:    "workspace-init",
		Short:  "an issue pod's init container and a repository cache pod's process",
		Hidden: true,
	},
		newWorkspaceProvisionCommand(stdout, stderr, ws),
		newWorkspaceCacheCommand(stdout, stderr, ws),
	)
}

func newWorkspaceProvisionCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	cmd := &cobra.Command{Use: strings.TrimPrefix(workspaceProvisionUsage, "legion workspace-init "), Short: "fill the issue clone and provision its jj workspace on the pod's disk", Hidden: true, Args: noArguments}
	issue := cmd.Flags().String("issue", "", "Dispatch issue key, e.g. LEGION-1 (required)")
	repo := cmd.Flags().String("repo", "", "repository as <owner>/<name> (required)")
	defaultBranch := cmd.Flags().String("default-branch", "", "the repository's default branch as GitHub names it, where an issue with no branch starts (required)")
	root := cmd.Flags().String("root", "/legion", "issue volume root directory")
	credentialHelper := cmd.Flags().String("credential-helper", "", "git credential helper written into the clone's config (required)")
	virtual := cmd.Flags().Bool("virtual", false, "have vwsd mount the issue's workspace as a virtual working copy, checking it out instead where vwsd cannot")
	listing := cmd.Flags().String("listing", "", "how vwsd lists the mounted commit's tree with --virtual: whole (the default) or lazy")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		defer ws.logs(stderr)()
		mode := provisionMode{virtual: *virtual, listing: *listing}
		return issuePodInitExit(cmd, workspaceInit(ctx, ws, *issue, *repo, *defaultBranch, *root, *credentialHelper, mode, stdout), stderr)
	})
	return cmd
}

// workspaceInitExit is a subcommand's exit status once it has run: 0, or its failure on stderr
// with 1.
func workspaceInitExit(cmd *cobra.Command, err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "%s: %v\n", cmd.CommandPath(), err)
	return 1
}

// issuePodInitExit is the exit status of an issue pod's init container, `provision`,
// once it has run: workspaceInitExit's, except workspace.InitExitOutsideVolume for a failure whose
// cause is outside the issue's volume (workspace.ErrOutsideVolume). A new volume does not cure such
// a cause, so the runtime keeps a kept volume for this exit.
func issuePodInitExit(cmd *cobra.Command, err error, stderr io.Writer) int {
	code := workspaceInitExit(cmd, err, stderr)
	if code != 0 && errors.Is(err, workspace.ErrOutsideVolume) {
		return workspace.InitExitOutsideVolume
	}
	return code
}

// workspaceInit validates everything before it touches the disk (provisionInputs), then removes
// stale locks and fills the issue clone and workspace. The one init container has the provisioning
// Secret mounted and creates its one-shot credential under TMPDIR, which it removes before the
// launcher starts. A kept volume reuses its clone and workspace; every provision updates the clone
// from GitHub under its narrow refspecs. What it reads of its process — each variable, the PATH,
// TMPDIR, the clock and the bound of its fill, and the runner — it reads from ws.
//
// It logs each step of the run as the step ends, `workspace-init: step <name> took <seconds>s`, on
// one step clock (workspace.Steps) that opens as it starts, so the first step, inputs, counts
// provisionInputs: a refusal there ends no step and leaves stdout empty. A later failure logs
// `workspace-init: step <name> failed after <seconds>s` for the step it ended, ahead of the error
// its caller writes last; a run that succeeds logs `workspace-init: steps took <seconds>s` and then
// its last line, `workspace-init: <dir> on <bookmark> from <default branch>`. mode picks the
// checkout or, with --virtual, vwsd's mount (provisionMode).
func workspaceInit(ctx context.Context, ws workspaceProcess, issue, repo, defaultBranch, root, credentialHelper string, mode provisionMode, stdout io.Writer) error {
	log := func(line string) { fmt.Fprintln(stdout, "workspace-init: "+line) }
	steps := workspace.NewSteps(ws.clock, log)
	inputs, err := provisionInputs(ws, issue, repo, defaultBranch, root, credentialHelper, mode.virtual)
	if err == nil {
		err = mode.check(inputs)
	}
	if err != nil {
		// Every check before the first write to the volume is provisionInputs', so this one mark
		// covers each of them, and a check added there later too (issuePodInitExit).
		return workspace.OutsideVolume(err)
	}

	steps.Begin("stale-locks")
	if err := workspace.RemoveStaleGitLocks(inputs.located, time.Now(), log); err != nil {
		steps.Fail()
		return err
	}
	// commandBudget is the slow-command budget of every command carrying no bound of its own, the
	// commands that carry one being the exceptions workspace.CommandTimeout names, the issue's
	// checkout among them (workspace.Provision, Request.CheckoutBound).
	run := ws.runner(programbound.Of(&commandBudget), inputs.tools)
	// The fill's downloads from the cache's bucket start the curl of their record of a TLS
	// handshake timeout through procgroup.NoReaper: workspace-init reaps no child it did not start.
	source := workspace.ForIssuePod(inputs.token, ws.tempDir(), inputs.cacheURL, inputs.cacheToken, inputs.cacheCA, ws.clock, ws.fetchBound, procgroup.NoReaper, log)
	if inputs.gitCache.URL != "" {
		source = workspace.ForIssuePodFromGitCache(inputs.token, ws.tempDir(), inputs.gitCache, ws.clock, ws.fetchBound, log)
	}
	provisioned, err := mode.provisioner(ws)(ctx, run, workspace.Request{
		StateDir: root, Repo: inputs.repository, Issue: issue, DefaultBranch: defaultBranch, CredentialHelper: credentialHelper,
		Source: source, Log: log,
		Origin: inputs.origin,
		Steps:  steps,
	})
	if err != nil {
		steps.Fail()
		return err
	}
	// The pod's watchman, which its launcher runs once this container has ended, becomes jj's file
	// monitor for the issue's clone, after every jj command of the provision has run without it. A
	// failure here fails no start: jj without the setting walks the tree, as it did before watchman.
	// A --virtual provision, its fallback checkout included, sets none: a virtual workspace's working
	// copy runs no file monitor, and the launcher of a virtual-mode pod serves no watchman.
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

// provisionMode is how `provision` makes the issue's workspace: a checkout (workspace.Provision),
// or with --virtual vwsd's mount of it (workspace.ProvisionVirtual), whose tree vwsd lists as
// --listing says.
type provisionMode struct {
	virtual bool
	listing string
}

// check refuses a --listing that is neither whole nor lazy, a --listing without --virtual, and a
// --virtual with no repository cache, which provisioning and vwsd read from.
func (m provisionMode) check(inputs provisionInput) error {
	switch {
	case m.listing != "" && m.listing != "whole" && m.listing != "lazy":
		return fmt.Errorf("--listing must be whole or lazy (got %q)", m.listing)
	case m.listing != "" && !m.virtual:
		return errors.New("--listing is --virtual's alone")
	case m.virtual && inputs.cacheURL == "":
		return errors.New("--virtual needs a repository cache: " + cacheURLEnv + " is not set")
	}
	return nil
}

// provisioner is workspace.Provision, or for --virtual workspace.ProvisionVirtual through vwsd's
// client in ws's vwsd run directory, mounting under ws's virtual root with the mode's listing.
func (m provisionMode) provisioner(ws workspaceProcess) func(context.Context, workspace.Runner, workspace.Request) (workspace.Workspace, error) {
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

// provisionInput is what `provision` reads before it touches the volume: the repository, the
// credentials, the repository cache's address, token and CA or the git cache's address and CA,
// the tools it runs, the issue's workspace on the volume and the git origin the clone reaches
// (workspace.GitOriginFrom over its environment).
type provisionInput struct {
	repository ghrepo.Repository
	tools      map[string]string
	located    workspace.Workspace
	token      func() (string, error)
	cacheURL   string
	cacheToken string
	cacheCA    *x509.CertPool
	gitCache   workspace.GitCache
	origin     workspace.GitOrigin
}

// provisionInputs is every check `provision` makes before it touches the volume, --repo first,
// then the cache inputs (cacheInputs), the git origin (workspace.GitBaseURLVariable and the CA
// bundle's file, workspace.GitOriginCAFileVariable, which must read and not be blank, as the token
// must: config.ReadSecretPointer), the readable provisioning token and the provisioner's tools. It
// writes nothing, so no refusal of it has a cause on the volume.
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

// cacheInputs reads the cache cacheURLEnv names, where it names one. With --virtual the address
// is one of the two forms the cluster admits a virtual pod with: a git cache's git+https:// address
// (stockgit.IsGitServer, the rule the vws sidecar's token follows: internal/runtime/sandbox's
// vwsTokenKey), which gitCacheInputs reads, or the repository cache's https://HOST[:PORT], with no
// path; every other address is refused, an https:// URL with a path among them. Without --virtual
// the address is the repository cache's, any https:// URL, as it always was, so a git+https://
// address is refused as no https:// URL; an https:// URL with a path is read as the repository
// cache's and fails on its bearer file, and the daemon writes no such address for any pod
// (internal/runtime/sandbox's cacheStoreRefusal, which refuses it at the launch). The checkout's
// clone from a git cache is INFRA-4651's design step 6.
// The repository cache's address needs its bearer's file
// (repocache.CacheTokenFileEnv) and its CA's file; the git cache checks the provisioning token, so
// no bearer is read for it. A refusal quotes the address with its user information, which can be
// a credential, withheld (redact.URLCredentials).
func (inputs *provisionInput) cacheInputs(ws workspaceProcess, virtual bool) error {
	if inputs.cacheURL == "" {
		return nil
	}
	shown := redact.URLCredentials(inputs.cacheURL)
	if virtual && stockgit.IsGitServer(inputs.cacheURL) {
		return inputs.gitCacheInputs(ws)
	}
	parsed, err := url.Parse(inputs.cacheURL)
	if virtual && (err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Path != "" && parsed.Path != "/") {
		return fmt.Errorf("%s %q is neither the repository cache's https://HOST[:PORT] nor a git cache's git+https://HOST/%s", cacheURLEnv, shown, inputs.repository)
	}
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("%s must be an https:// URL (got %q)", cacheURLEnv, shown)
	}
	tokenFile, set := ws.lookup(repocache.CacheTokenFileEnv)
	if !set {
		return errors.New(repocache.CacheTokenFileEnv + " is not set: a repository cache needs its token")
	}
	if inputs.cacheToken, err = config.ReadSecretPointer(repocache.CacheTokenFileEnv, tokenFile); err != nil {
		return err
	}
	caFile, set := ws.lookup(repocache.CacheCAFileEnv)
	if !set {
		return errors.New(repocache.CacheCAFileEnv + " is not set: a repository cache needs the CA its certificate chains to")
	}
	ca, err := config.ReadSecretPointer(repocache.CacheCAFileEnv, caFile)
	if err != nil {
		return err
	}
	if inputs.cacheCA, err = repocache.CAPool([]byte(ca)); err != nil {
		return fmt.Errorf("%s names %s: %w", repocache.CacheCAFileEnv, caFile, err)
	}
	return nil
}

// gitCacheInputs reads a git cache's address and CA (cacheInputs). The address is the one form
// the cluster admits for a git cache, git+https://HOST/<owner>/<name> with the repository exactly
// as --repo names it: no user information, no .git, no trailing "/", no query. The host is left
// free, so a test's git cache on a loopback address serves the same check; the daemon writes the
// cluster's own (internal/runtime/sandbox's GitCacheStore), which the admission holds the pod to.
func (inputs *provisionInput) gitCacheInputs(ws workspaceProcess) error {
	address := stockgit.RepositoryURL(inputs.cacheURL)
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Path != "/"+inputs.repository.String() ||
		parsed.RawPath != "" || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("%s %q is not the address of %s on a git cache: git+https://HOST/%s, with no user information, .git, trailing / or query",
			cacheURLEnv, redact.URLCredentials(inputs.cacheURL), inputs.repository, inputs.repository)
	}
	caFile, set := ws.lookup(repocache.CacheCAFileEnv)
	if !set {
		return errors.New(repocache.CacheCAFileEnv + " is not set: a git cache needs the CA its certificate chains to")
	}
	if !filepath.IsAbs(caFile) {
		return fmt.Errorf("%s must be an absolute path (got %q)", repocache.CacheCAFileEnv, caFile)
	}
	ca, err := config.ReadSecretPointer(repocache.CacheCAFileEnv, caFile)
	if err != nil {
		return err
	}
	if _, err := repocache.CAPool([]byte(ca)); err != nil {
		return fmt.Errorf("%s names %s: %w", repocache.CacheCAFileEnv, caFile, err)
	}
	inputs.gitCache = workspace.GitCache{URL: address, CAFile: caFile}
	return nil
}

// tools resolves the named tools a provisioning step runs on the environment's PATH — in an init
// container the image's, with no operator rc ahead of them — where the TypeScript runner found
// them (processEnvRunner, workspace-init.ts).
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
