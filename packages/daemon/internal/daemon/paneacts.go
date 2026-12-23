package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// workspaceActs is every act the outbox makes on a workspace of this daemon's host: a provision,
// the preparation of the commits a reviewer's launch reads in the issue's shared clone, the
// removal of a workspace, the read of why a workspace needs provisioning, and the warm-up of a
// provisioned workspace's codegraph index. The daemon's own are paneActs, built once at boot and
// handed to newOutbox; a test that builds the outbox by hand puts a stand-in of its own in their
// place.
//
// A provision logs lines as it goes, and so does a review preparation or a removal as the pane
// user (its wait for the shared clone's lock), which the act relays to log, the plain logger its
// caller hands it, within the bound every act's lines are held to (paneuser.Relay): the act keeps
// that bound itself, in the daemon's own process as in a helper of the pane user's. A provision's
// token, and a review preparation's (reviewOrigin), is minted under the context the act hands it,
// which under a pane user is the act's own bound (PaneAct), so a mint that waits holds no lock
// of the daemon's past the act.
//
// CloneLockAcross is the lock across processes of the shared clone at clone that the daemon takes
// itself, after its own store lock of that clone (cloneLocks), or nil where the daemon takes none.
// Which one it is belongs to the acts, as every other choice between the two modes does.
type workspaceActs interface {
	Provision(ctx context.Context, request workspace.Request, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Workspace, error)
	PrepareReview(ctx context.Context, stateDir string, review reviewObjects, origin reviewOrigin, log paneuser.Lines) error
	Remove(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error
	RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error
	Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error)
	WarmCodegraphIndex(ctx context.Context, stateDir, dir string) error
	CloneLockAcross(clone string) sync.Locker
}

// reviewObjects is what one preparation of a reviewer's launch commits works on
// (outbox.ensureReviewObjects): the issue's workspace on this host, whose shared clone's object
// store takes the commits (located), the compiled Git the reviewer reads with, which runs every
// command of the preparation (git), the two commits the launch reads (base and head), and the
// store lock of that shared clone, which the preparation holds while it runs (store).
type reviewObjects struct {
	located    workspace.Workspace
	git        string
	base, head string
	store      sync.Locker
}

// reviewOrigin is the way to the repository a review preparation is handed for the fetch of a
// commit the shared clone lacks: URL is the repository, Git is the deployment's configured origin
// whose CA bundle the fetch trusts for its base alone, and Token mints the token the fetch
// presents, called under the act's context when the fetch runs and not before. The act writes
// that token to a one-shot credential under the directory it makes a provision's in
// (credentialDir). The zero reviewOrigin names no way to origin, and a commit the shared clone
// lacks is then refused rather than fetched.
type reviewOrigin struct {
	URL   string
	Token func(context.Context) (string, error)
	Git   workspace.GitOrigin
}

// tokenOf is token as the workspace package asks for one, with no context of its own: each ask
// mints under ctx, the act's, so a mint that waits ends with the act. A nil token stays nil, which
// the workspace package refuses as no token at all.
func tokenOf(ctx context.Context, token func(context.Context) (string, error)) func() (string, error) {
	if token == nil {
		return nil
	}
	return func() (string, error) { return token(ctx) }
}

// paneActs is every act this daemon makes on a workspace of its own host: the outbox's
// (workspaceActs), the clone credential fix-up of each boot and the backfill's read of the shared
// clones. It has two implementations, and boot chooses one of them once (newPaneActs): ownActs,
// which makes each act in the daemon's own process, and paneUserActs, which makes each in the pane
// user's own helper. What each mode does where the clones hold what it cannot use is the
// implementation's to decide, so no caller asks again whether there is a pane user.
//
// The fix-up names each clone it rewrote to wrote, and, under a pane user, each entry below the
// shared clones it passed over without configuring it to passed, with why: each the plain logger
// of one step's entries, which the act names within that bound itself (paneuser.StepLog). With no
// pane user its failure is its error, which stops the boot; under a pane user it is one line on
// log, and the boot goes on. The read of the shared clones names each entry it passed over to
// passed in the same way.
type paneActs interface {
	workspaceActs
	ProvisionSession(context.Context, workspace.Request, workspace.Checkout, func(context.Context) (string, error), paneuser.Lines) (workspace.Copy, error)
	ConfigureCloneCredential(ctx context.Context, stateDir string, wrote, passed paneuser.Entries, log *slog.Logger) error
	SharedClones(stateDir string, passed paneuser.Entries) ([]workspace.Workspace, error)
}

// newPaneActs is the acts of a daemon whose panes run as the Unix user pane (paneUserActs), or of
// one with no pane user at all (a nil pane), which makes every act in its own process (ownActs).
// tools is the git and jj boot resolved, and path the PATH boot read for this daemon, which only
// an act made in this process runs its tools on: a helper is told the pane's own PATH by the
// switch (paneuser.Request.Path).
func newPaneActs(pane *paneuser.Deployment, tools map[string]string, path string) paneActs {
	if pane == nil {
		return ownActs{tools: tools, path: path}
	}
	return paneUserActs{pane: pane, tools: tools}
}

// ownActs is the acts of a deployment that names no pane user: each runs in the daemon's own
// process, exactly as it always has. Its zero value makes each over no tools, on this process's
// own PATH, as a daemon that provisions no workspace of its own does.
type ownActs struct {
	// tools is the git and jj boot resolved, each by its absolute path, which an act runs here.
	tools map[string]string
	// path is the PATH boot read for this daemon, which an act runs its tools on.
	path string
}

// runner is how an act made in this process runs git and jj: the tools boot resolved, on the PATH
// boot read (runnerOf).
func (a ownActs) runner() workspace.Runner {
	return a.runnerOf(a.tools)
}

// runnerOf runs tools, each by its absolute path, on the PATH boot read, so that a program one of
// them starts for itself — git's own git-remote-https — is found where boot looked and not
// wherever this process's PATH points at the moment. Acts that name no PATH, as the acts a test
// builds with newPaneActs may, run them on this process's own.
func (a ownActs) runnerOf(tools map[string]string) workspace.Runner {
	if a.path == "" {
		return workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, tools)
	}
	return workspace.NewRunnerIn(procgroup.NoReaper, append(os.Environ(), "PATH="+a.path), workspace.CommandTimeout, tools)
}

// credentialDir is where a provision's one-shot GitHub credential is made under stateDir: the
// state directory itself, which is where the daemon has always made it.
func (ownActs) credentialDir(stateDir string) string {
	return stateDir
}

// Provision makes or brings up to date the workspace request names (workspace.Provision), once
// it has made the directories above its clone and its workspace (ensureLayout). token mints the
// GitHub App token the provision presents to GitHub, called under ctx when the provision opens
// GitHub, under the store lock, and not before; the act writes it to a one-shot credential under
// the directory it decides (credentialDir), so request's Source is the act's to make, a source
// over the two (workspace.FromGitHub). So is request's Log: the provision's lines are relayed to
// log (paneuser.Relay).
func (a ownActs) Provision(ctx context.Context, request workspace.Request, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Workspace, error) {
	located, err := workspace.Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return workspace.Workspace{}, err
	}
	if err := ensureLayout(located, paneuser.Modes{}); err != nil {
		return workspace.Workspace{}, err
	}
	relay := paneuser.NewRelay(log)
	defer relay.End()
	request.Source, request.Log = workspace.FromGitHub(tokenOf(ctx, token), a.credentialDir(request.StateDir)), relay.Line
	return workspace.Provision(ctx, a.runner(), request)
}

func (a ownActs) ProvisionSession(ctx context.Context, req workspace.Request, target workspace.Checkout, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Copy, error) {
	located, err := workspace.Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		return workspace.Copy{}, err
	}
	if err := ensureLayout(located, paneuser.Modes{}); err != nil {
		return workspace.Copy{}, err
	}
	relay := paneuser.NewRelay(log)
	defer relay.End()
	req.Source, req.Log = workspace.FromGitHub(tokenOf(ctx, token), a.credentialDir(req.StateDir)), relay.Line
	return (workspace.Runtime{Runner: a.runner(), Request: req}).Provision(ctx, target)
}

// PrepareReview fills the shared object store of review's workspace with its base and head where
// it lacks them (workspace.PrepareReviewObjects), holding review's store lock while it runs and
// running every command through review's compiled Git. A commit the store lacks is fetched by way
// of origin, its token written to a one-shot credential under the directory a provision under
// stateDir makes its own in (credentialDir), an origin over the two (workspace.OriginWithToken).
// The preparation logs nothing of its own, so log hears nothing here.
func (a ownActs) PrepareReview(ctx context.Context, stateDir string, review reviewObjects, origin reviewOrigin, _ paneuser.Lines) error {
	review.store.Lock()
	defer review.store.Unlock()
	var fetch workspace.ReviewOrigin
	if origin.URL != "" {
		fetch = workspace.OriginWithToken(origin.URL, tokenOf(ctx, origin.Token), a.credentialDir(stateDir)).Trusting(origin.Git)
	}
	return workspace.PrepareReviewObjects(ctx, a.runnerOf(map[string]string{"git": review.git}), review.located.Dir, review.base, review.head, fetch)
}

// Remove takes the workspace off this host (workspace.Remove), holding store for every step on
// the shared clone. It logs nothing of its own, so log hears nothing here: the daemon takes the
// clone's lock across processes itself (CloneLockAcross).
func (a ownActs) Remove(ctx context.Context, working workspace.Workspace, store sync.Locker, _ paneuser.Lines) error {
	return workspace.Remove(ctx, a.runner(), working, store)
}

// RemoveIssue discovers and removes the issue's task copies as their owner before removing the
// issue's own working copy, so copies of every generation leave with the issue.
func (a ownActs) RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, _ paneuser.Lines) error {
	return workspace.RemoveIssue(ctx, a.runner(), working, store)
}

// CloneLockAcross is the clone's own lock across processes (workspace.CloneLock), which the
// daemon takes after its store lock of the clone: every clone is the daemon's own, and a pane's
// shim holds that lock while it adds a task's working copy to the clone.
func (ownActs) CloneLockAcross(clone string) sync.Locker {
	return workspace.CloneLock(clone)
}

// Unprovisioned is why the workspace needs a provision before a launch works in it, or "" where
// it needs none (workspace.Unprovisioned).
func (a ownActs) Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error) {
	return workspace.Unprovisioned(ctx, a.runner(), working)
}

// ConfigureCloneCredential brings every shared clone under stateDir to the credential helper every
// clone gets now (configureCloneCredentials), and names each clone it rewrote to wrote, within
// the bound of one step's entries (paneuser.StepLog). It passes nothing over, so passed names
// nothing: with no pane user every entry there is the daemon's own, and one it cannot configure
// is its error, which stops the boot, as it always did; log hears nothing of it.
func (a ownActs) ConfigureCloneCredential(ctx context.Context, stateDir string, wrote, _ paneuser.Entries, _ *slog.Logger) error {
	rewrote := paneuser.NewStepLog(wrote)
	defer rewrote.End()
	return configureCloneCredentials(ctx, a.runner(), stateDir, func(clone string) { rewrote.Line("clone", clone) })
}

// SharedClones is every shared clone under stateDir (sharedClones). With no pane user every entry
// there is the daemon's own, so it passes nothing over, and the first entry it cannot read is its
// error.
func (ownActs) SharedClones(stateDir string, _ paneuser.Entries) ([]workspace.Workspace, error) {
	return sharedClones(stateDir)
}

// WarmCodegraphIndex starts the warm-up of a freshly provisioned workspace's codegraph index and
// returns at once, so no launch waits on an index build: a goroutine of this process
// (workspace.WarmCodegraphIndexInBackground), which the daemon outlives. It reads neither ctx,
// since it asks no helper and so has no ask to bound, nor stateDir, under which only a helper
// keeps a build's log (paneUserActs.WarmCodegraphIndex).
func (ownActs) WarmCodegraphIndex(_ context.Context, _, dir string) error {
	workspace.WarmCodegraphIndexInBackground(procgroup.NoReaper, dir)
	return nil
}

// paneUserActs is the acts of a deployment that names a pane user. The clones and the workspaces
// belong to that user and the daemon may not write them, so each act on them runs in `legion
// worker-shim host` as that user and the daemon answers the helper's questions while it runs: the
// repository's store lock, the place it bounds checkouts by and the GitHub App token stay the
// daemon's, and the token travels on the one pipe between them, never in the helper's argv or
// its environment. The directories above a clone and a workspace stay the daemon's to make,
// which each provision makes before the helper runs (ensureLayout). A retired review clone is the
// daemon's own, and the outbox removes it in this process (outbox.removeWorkspace).
type paneUserActs struct {
	// pane is the Unix user the panes run as, whose switch every act runs through.
	pane *paneuser.Deployment
	// tools is the git and jj boot resolved, each by its absolute path: what the helper is told to
	// run, since the PATH a pane gets leads with the launcher directory, whose git and jj are the
	// agents' wrappers.
	tools map[string]string
}

// credentialDir is where a provision's one-shot GitHub credential is made under stateDir: the
// pane user's own `<state_dir>/panes/credentials`, where the helper makes a 0700 directory of its
// own per provision.
func (paneUserActs) credentialDir(stateDir string) string {
	return paneuser.CredentialsDir(stateDir)
}

// Provision makes or brings up to date the workspace request names, once it has made the
// directories above its clone and its workspace (ensureLayout), in the helper, which runs
// workspace.Provision as the pane user. The helper is told the directory the provision's
// one-shot credential is made under (credentialDir), and asks for the store lock, a checkout
// place and the token as it needs them: token mints the GitHub App token the provision presents
// to GitHub, called when the provision opens GitHub, under the store lock, and not before. What
// the provision logs reaches log, within the bound PaneAct holds every act's lines to.
//
// The workspace a provision makes stands where the request's own state directory, repository and
// issue put it (workspace.Location), which the daemon locates here and the helper locates there:
// the act answers that workspace or it is refused, so the directory the daemon hands its caller,
// and starts panes in, is one it named itself and never one a helper chose.
func (a paneUserActs) Provision(ctx context.Context, request workspace.Request, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Workspace, error) {
	located, err := workspace.Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return workspace.Workspace{}, err
	}
	if err := ensureLayout(located, a.pane.Modes()); err != nil {
		return workspace.Workspace{}, err
	}
	located.DefaultBranch = request.DefaultBranch
	ca, err := paneGitCA(request.Origin)
	if err != nil {
		return workspace.Workspace{}, err
	}
	asked := paneuser.WorkspaceRequest{
		Act: paneuser.ActProvision, Tools: a.tools,
		StateDir: request.StateDir, Repo: request.Repo.String(), Issue: request.Issue,
		DefaultBranch: request.DefaultBranch, CredentialHelper: request.CredentialHelper,
		CredentialDir: a.credentialDir(request.StateDir),
		GitBase:       request.Origin.Base, GitCA: ca,
	}
	answers := PaneAnswers{
		Store: request.StoreLock, Slot: request.CheckoutSlot, Token: token, Log: log,
		Step: workspace.StepsOf(request.Steps).Begin, Located: WorkspaceAt(located),
	}
	if _, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace, asked, answers); err != nil {
		return workspace.Workspace{}, err
	}
	return located, nil
}

func (a paneUserActs) ProvisionSession(ctx context.Context, req workspace.Request, target workspace.Checkout, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Copy, error) {
	located, err := workspace.Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		return workspace.Copy{}, err
	}
	if err := ensureLayout(located, a.pane.Modes()); err != nil {
		return workspace.Copy{}, err
	}
	located.DefaultBranch = req.DefaultBranch
	located = workspace.CopyLocation(located, target.CopyKey)
	ca, err := paneGitCA(req.Origin)
	if err != nil {
		return workspace.Copy{}, err
	}
	c := paneuser.SessionCheckout(target)
	asked := paneuser.WorkspaceRequest{
		Act: paneuser.ActProvision, Tools: a.tools,
		StateDir: req.StateDir, Repo: req.Repo.String(), Issue: req.Issue,
		DefaultBranch: req.DefaultBranch, CredentialHelper: req.CredentialHelper,
		CredentialDir: a.credentialDir(req.StateDir), GitBase: req.Origin.Base, GitCA: ca, Checkout: &c,
	}
	line, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace, asked, PaneAnswers{
		Store: req.StoreLock, Slot: req.CheckoutSlot, Token: token, Log: log, Located: WorkspaceAt(located),
	})
	if err != nil {
		if line.CheckoutMismatch {
			err = fmt.Errorf("%w: %v", runtime.ErrCheckoutMismatch, err)
		}
		return workspace.Copy{}, err
	}
	if line.Checkout == nil || line.Workspace != WorkspaceAt(located) {
		return workspace.Copy{}, errors.New("the workspace helper did not return the requested checkout")
	}
	return workspace.Copy{Workspace: located, Head: line.Checkout.Head, Base: line.Checkout.Base, TargetRef: target.TargetRef()}, nil
}

// PrepareReview fills the shared object store of review's workspace with its base and head where
// it lacks them. The shared clone is the pane user's, so the helper runs the preparation
// (workspace.PrepareReviewObjects) through review's compiled Git, the one tool it is told, and
// asks for the store lock, after which it takes the clone's own lock as its owner, and — for the
// fetch of a commit only origin holds — the token, as a provision does, written to a one-shot
// credential under the directory a provision under stateDir makes its own in (credentialDir).
// That fetch is told the configured origin's base and CA bundle (paneGitCA), which the helper
// trusts for that base alone. What it logs reaches log, within the bound PaneAct holds every
// act's lines to.
func (a paneUserActs) PrepareReview(ctx context.Context, stateDir string, review reviewObjects, origin reviewOrigin, log paneuser.Lines) error {
	asked := paneuser.WorkspaceRequest{
		Act: paneuser.ActPrepareReview, Tools: map[string]string{"git": review.git},
		Workspace: WorkspaceAt(review.located), Base: review.base, Head: review.head,
	}
	answers := PaneAnswers{Store: review.store, Log: log}
	if origin.URL != "" {
		ca, err := paneGitCA(origin.Git)
		if err != nil {
			return err
		}
		asked.OriginURL, asked.CredentialDir, answers.Token = origin.URL, a.credentialDir(stateDir), origin.Token
		asked.GitBase, asked.GitCA = origin.Git.Base, ca
	}
	_, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace, asked, answers)
	return err
}

// paneGitCA reads the configured origin's public certificate bundle in the daemon, bounded and
// checked as at boot. Its bytes travel on the helper's input, never its argv or environment: the
// pane user receives this bundle in every launch too, but may not read the operator's original
// file or the directories above it. The helper writes a private copy for this act alone.
func paneGitCA(origin workspace.GitOrigin) (string, error) {
	if origin.CAFile == "" {
		return "", nil
	}
	return readGitOriginCA(origin.CAFile)
}

// Remove takes the workspace off this host in the helper (workspace.Remove), holding store for
// every step on the shared clone: the helper takes and lets go of that same lock over the pipe,
// since it is the daemon's. What it logs — its wait for the shared clone's own lock, which a pane
// may hold — reaches log, within the bound PaneAct holds every act's lines to.
func (a paneUserActs) Remove(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error {
	_, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActRemove, Tools: a.tools, Workspace: WorkspaceAt(working)},
		PaneAnswers{Store: store, Log: log})
	return err
}

// RemoveIssue keeps discovery and removal in the owner's helper: the directory of task copies
// may be unreadable to the daemon, and no path a pane supplies becomes a daemon-side removal.
func (a paneUserActs) RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error {
	_, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActRemoveIssue, Tools: a.tools, Workspace: WorkspaceAt(working)},
		PaneAnswers{Store: store, Log: log})
	return err
}

// CloneLockAcross is nil: the daemon takes no lock across processes of a shared clone under a
// pane user. The clone's git directory, whose flock that lock is (workspace.CloneLock), is the
// pane user's, and a pane can hold that flock as long as it likes: a wait for it in this process
// parks one of the daemon's threads in flock(2), which has no deadline, past the end of the act
// that waited, one more thread at each act, until the daemon has no thread left. So the helper
// takes that lock as the clone's owner, after the daemon's store lock, and waits for it no longer
// than the act may run (cmd/legion's workspace act): the act then fails at its bound, naming the
// lock, and no thread of the daemon's waits on a file of the pane user's.
func (paneUserActs) CloneLockAcross(string) sync.Locker {
	return nil
}

// Unprovisioned is why the workspace needs a provision before a launch works in it, or "" where
// it needs none (workspace.Unprovisioned). It is one act, and so one helper, because its three
// reads are one question and every one of them belongs to whoever owns the workspace.
func (a paneUserActs) Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error) {
	line, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActState, Tools: a.tools, Workspace: WorkspaceAt(working)},
		PaneAnswers{})
	return line.Reason, err
}

// ConfigureCloneCredential brings every shared clone under stateDir to the credential helper every
// clone gets now, in the helper (credentialFixUp). The pane user writes every directory the
// clones stand in and owns the helper, so nothing of the fix-up stops a boot: an act that fails
// whole — its helper refused, ended at its bound, or a line of its refused as untrusted — is one
// warning on log with the reason, and it answers nil.
func (a paneUserActs) ConfigureCloneCredential(ctx context.Context, stateDir string, wrote, passed paneuser.Entries, log *slog.Logger) error {
	if err := a.credentialFixUp(ctx, stateDir, wrote, passed); err != nil {
		log.Warn("legion daemon: the boot's credential fix-up as the pane user did not finish, and the boot goes on; each clone it did not configure keeps the helper it had until its repository's next provision writes it again (docs/deployment.md, \"Running panes as their own user\")",
			"error", err.Error())
	}
	return nil
}

// credentialFixUp is the configure-credential act itself, in the helper
// (ConfigurePaneUsersCloneCredentials): it names each clone the helper rewrote to wrote and each
// entry it passed over to passed, within the bound PaneAct holds the fix-up's entries to, and
// answers the act's error. The whole of it runs in the helper: the clones are the pane user's,
// and a clone the daemon cannot enter answers no configuration key.
func (a paneUserActs) credentialFixUp(ctx context.Context, stateDir string, wrote, passed paneuser.Entries) error {
	_, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpConfigureCredential,
		paneuser.ConfigureCredentialRequest{StateDir: stateDir, Tools: a.tools},
		PaneAnswers{Wrote: wrote, Passed: passed, CloneRoot: workspace.CloneRoot(stateDir)})
	return err
}

// SharedClones is every shared clone under stateDir as the boot's credential fix-up reads them
// (paneUsersSharedClones), read in this process: the pane user writes `repos/github.com` and every
// directory below it, so the clones are read with no symlink followed and only under a
// repository's name, each other entry passed over with one line naming it and why, and no error
// at all. How many such entries there are is a pane's to choose, so the lines are one step's
// (paneuser.StepLog): the first paneuser.EntriesLogged named, each path and reason cut to
// paneuser.LineKept, and the rest counted in one line.
func (paneUserActs) SharedClones(stateDir string, passed paneuser.Entries) ([]workspace.Workspace, error) {
	named := paneuser.NewStepLog(passed)
	defer named.End()
	return paneUsersSharedClones(stateDir, func(path, why string) { named.Line("path", path, "why", why) }), nil
}

// thisDaemonsRepairs is the name a warm-up request of this daemon process gives the build it asks
// for (paneuser.WarmCodegraphRequest.Repairer): one random word, made once and the same for the
// life of the process, so the one index repair of a workspace a daemon allows is this process's
// and a daemon started again allows one more.
var thisDaemonsRepairs = sync.OnceValue(rand.Text)

// WarmCodegraphIndex starts the warm-up of a freshly provisioned workspace's codegraph index and
// returns at once, so no launch waits on an index build: a process of the pane user's own,
// started by the helper in a session of its own, which outlives both that helper and this act
// (paneuser.OpWarmCodegraph). ctx is the provision's and bounds no build: it bounds the ask alone.
//
// Each build runs in a process of its own, whose own guard on a repair of an index that is not
// current (workspace's indexed) holds nothing, so the request names this daemon process
// (thisDaemonsRepairs) and the build keeps that guard on the workspace's disk for it, as a marker
// of the first repair it makes for this daemon (workspace.WarmCodegraphIndexNow): an index left
// partial or built by another CodeGraph is repaired at most once per workspace for the life of
// this daemon, at the first warm-up that needs it, as the daemon's own warm-up repairs it with no
// pane user. An `init` of a workspace never initialized spends no repair.
//
// stateDir is the daemon's state directory, under which `panes` — the pane user's own — holds
// the detached build's log file. A warm-up that could not be started is the caller's to log and
// fails no provision: an agent whose workspace has no index reads the source instead, as it does
// where the host has no codegraph at all.
func (a paneUserActs) WarmCodegraphIndex(ctx context.Context, stateDir, dir string) error {
	_, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWarmCodegraph,
		paneuser.WarmCodegraphRequest{Dir: dir, LogDir: paneuser.PaneStateDir(stateDir), Repairer: thisDaemonsRepairs()},
		PaneAnswers{})
	return err
}

// ensureLayout makes the directories above located's clone and workspace — `workspaces/<owner>/`,
// `workspaces/<owner>/<repo>/` and `repos/github.com/<owner>/` — with the mode and group every
// directory a pane writes in gets (paneuser.Modes.SharedDir), leaving one that is already there as
// it is. The roots above them are the boot's (paneuser.PrepareStateDir); these name a repository,
// so each is made when its first issue is provisioned. They are the daemon's to make, at the mode
// and group both users share, before the helper runs: the helper makes its own clone or workspace
// under them as the pane user, and a layout directory that user made first would belong to it
// alone.
//
// Those roots are directories the pane user writes, so a pane may put a symlink of its own
// where one of these stood. Under a pane user each is made with a mkdir under a descriptor of
// the directory above it, opened following no symlink at any step
// (paneuser.Modes.MakeDirIfMissing), so a symlink at an element is refused, naming the path, and
// no directory of the daemon's own is made where it leads: the provision fails with that error
// and deletes nothing. One that is already there, a symlink among them, is left alone and takes
// neither group nor mode — an operator may have widened it on purpose, and one the workspace
// helper made as the pane user is not the daemon's to take over.
//
// Without a pane user they are made by os.MkdirAll alone, 0700 less the umask and nobody else's,
// as the daemon has always made them, and neither mode nor group of one that stands is changed.
func ensureLayout(located workspace.Workspace, modes paneuser.Modes) error {
	// The order matters: `workspaces/<owner>/<repo>/` is made under `workspaces/<owner>/`, so the
	// latter is made first.
	for _, dir := range []string{filepath.Dir(filepath.Dir(located.Dir)), filepath.Dir(located.Dir), filepath.Dir(located.Clone)} {
		if err := modes.MakeDirIfMissing(dir, modes.SharedDir()); err != nil {
			return fmt.Errorf("make the workspace layout directory %s: %w", dir, err)
		}
	}
	return nil
}

// WorkspaceAt is a workspace as the request to a helper names it. The repository travels as
// `owner/name`, the one spelling both ends read it from, and the helper answers its own
// provisions with this same function (cmd/legion's workspace act), so neither end names a
// workspace the other did not.
func WorkspaceAt(working workspace.Workspace) paneuser.WorkspaceAt {
	return paneuser.WorkspaceAt{
		Dir: working.Dir, Bookmark: working.Bookmark, Clone: working.Clone,
		Repo: working.Repo.String(), DefaultBranch: working.DefaultBranch,
	}
}

// PaneAnswers is what the daemon answers an act's questions from while that act runs as the pane
// user, each one nil where the act may ask for it and this daemon grants it to everyone: a nil
// Store or Slot is a lock or a place that holds nothing back, as a workspace request with neither
// holds nothing back in this process, and a nil Token mints nothing, which fails the act that
// asked rather than reach GitHub as nobody.
//
// Located and CloneRoot are what the act may name back, which the daemon takes from the request
// it sent rather than from the answer: an act that may name neither leaves them empty, and a
// line naming anything else ends the act.
type PaneAnswers struct {
	// Store is the lock the daemon holds for every act on one repository's shared clone, and
	// Slot the wait for one of the places it bounds its checkouts by, which answers the release
	// of the place it took (workspace.Request.StoreLock and CheckoutSlot).
	Store sync.Locker
	Slot  func(ctx context.Context) (release func(), err error)
	// Token mints the GitHub App token the act presents to GitHub, read when the act asks for it
	// and not before (paneUserActs.Provision's token, a reviewOrigin's Token), under the act's own
	// bound: a mint that waits ends with the act, and with it the store lock the act holds.
	Token func(context.Context) (string, error)
	// Log is where the act's log lines go, and Step takes the name of each step it began, which
	// the daemon hands to the request's own Steps. Log is a plain logger (paneuser.Lines):
	// PaneAct relays the lines to it within the bound on how many lines of one act the daemon
	// logs and on how much of each (paneuser.Relay), since what a helper writes on its output
	// carries what a process it starts for its act prints, and a process of the pane user's that
	// may trace the helper writes there as it likes.
	Log  paneuser.Lines
	Step func(name string)
	// Wrote is where each shared clone the credential fix-up rewrote is named, Passed each entry
	// below the shared clones it passed over, with why, and CloneRoot is where every clone and
	// entry it may name stands (workspace.CloneRoot of the state directory the request named):
	// each clone below it, and each entry passed below it or at it, since a root whose names the
	// helper could not read is passed over too. Wrote and Passed are plain loggers
	// (paneuser.Entries): PaneAct names the entries to each within the bound of one step's
	// entries (paneuser.StepLog), the clone, the path and why under "clone", "path" and "why".
	Wrote     paneuser.Entries
	Passed    paneuser.Entries
	CloneRoot string
	// Located is the one workspace the act may answer with, which the daemon located from the
	// request it sent (workspace.Location): a provision's. Every other act answers none.
	Located paneuser.WorkspaceAt
}

// PaneAct makes one act of this daemon's as the pane user: it sends request through host as op,
// answers each question the helper asks while the act runs from answers, logs what the act
// logged, and returns the act's own answer (its done line). Anything the helper took and did not
// let go of — the store lock, a checkout place — is let go of here, however the act ended: a
// helper killed mid-act must not leave a repository's lock held for the life of the daemon.
//
// The act runs under its op's bound (paneuser.WithBound), the tighter of it and ctx's own end,
// which the switch holds the helper to and which every wait of the daemon's own an answer makes
// is held to too: a wait for the store lock that another act holds ends at that bound, so no act
// holds its helper's answer, or the goroutine reading it, past the bound (lockWithin). At the
// bound the switch ends a helper that will not stop before it answers, and what that helper held
// is let go of only then.
//
// What the act logs, and the clones and entries the fix-up names, are logged within the bound the
// daemon holds a pane's lines to, which PaneAct keeps itself whatever logger its caller hands it:
// each line of the act relayed (paneuser.Relay), each entry named (paneuser.StepLog), and once the
// act is over one line naming what it dropped.
//
// A helper that ends without its done line ended mid-act, which is the act's error; an act that
// answers an error of its own is that error here, cut to paneuser.LineKept with the bytes cut
// named (paneuser.CutError): the helper is the pane user's, which writes it as long as it likes,
// and every caller logs it, wraps it or keeps it as a launch's failure. The exchange is ordered,
// and a line out of its order, or one carrying what the act may not name (readable), ends the
// act, naming the op and the line's kind, cut the same way, and never a token or anything else
// the line carried.
//
// Its callers in the daemon are this package's own acts: paneUserActs, and the boot gate
// (pluginGate.verifyAsThePaneUser). It is exported because the round trip of this protocol
// against a real helper is cmd/legion's test, which drives this end of it
// (TestTheRealSwitchRoundTripsEachOpWithTheHost).
func PaneAct(ctx context.Context, host paneuser.Switch, op string, request any, answers PaneAnswers) (paneuser.ActLine, error) {
	ctx, unbound := paneuser.WithBound(ctx, op)
	defer unbound()
	replies := &paneuser.Replies{}
	act := &paneActRun{
		op: op, answers: answers, replies: replies,
		relay: paneuser.NewRelay(answers.Log), wrote: paneuser.NewStepLog(answers.Wrote), passed: paneuser.NewStepLog(answers.Passed),
	}
	defer act.letGo()
	defer act.endLogs()
	err := host.Host(paneuser.WithReplies(ctx, replies), op, request, func(line []byte) error {
		return act.took(ctx, line)
	})
	switch {
	case err != nil:
		return paneuser.ActLine{}, err
	case !act.answered:
		return paneuser.ActLine{}, fmt.Errorf("the %s helper ended before it answered", op)
	case act.answer.Error != "" && boundPassed(ctx):
		// A helper told to stop at the bound answers what its stop did, in its own words, which
		// name no bound: the act failed because the bound passed.
		return act.answer, fmt.Errorf("%w: %s", context.Cause(ctx), paneuser.CutText(act.answer.Error))
	case act.answer.Error != "":
		return act.answer, paneuser.CutError(act.answer.Error)
	}
	return act.answer, nil
}

// boundPassed is whether ctx, an act's bound, has ended. Where its deadline has passed and its end
// has not yet reached this process, it waits for that end, which comes at once: the helper is
// told that deadline (paneuser.Request.Deadline) and its own context ends there too, so a helper
// that stopped at it, such as a wait for the lock of a shared clone a pane holds, can answer a
// moment before this process sees its own end, and its act failed because the bound passed all
// the same.
func boundPassed(ctx context.Context) bool {
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		<-ctx.Done()
	}
	return ctx.Err() != nil
}

// paneActRun is one act in flight: what the helper has taken of the daemon's, the answer it has
// given, and the bounded logs of what it wrote.
type paneActRun struct {
	op      string
	answers PaneAnswers
	replies *paneuser.Replies
	// relay relays the act's log lines to answers.Log, and wrote and passed name the fix-up's
	// clones and entries to answers.Wrote and answers.Passed, each within its bound.
	relay         *paneuser.Relay
	wrote, passed *paneuser.StepLog
	// locked is whether the helper holds the store lock, and release the release of the checkout
	// place it holds, nil where it holds none.
	locked   bool
	release  func()
	answered bool
	answer   paneuser.ActLine
}

// endLogs logs, once the act is over, the one line of each bound that dropped or counted what the
// helper wrote past it.
func (a *paneActRun) endLogs() {
	a.relay.End()
	a.wrote.End()
	a.passed.End()
}

// took takes one line the helper wrote.
func (a *paneActRun) took(ctx context.Context, raw []byte) error {
	var line paneuser.ActLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return fmt.Errorf("read a line of the %s act: %w", a.op, paneuser.CutError(err.Error()))
	}
	if a.answered {
		return fmt.Errorf("the %s helper wrote a %s line after it had answered", a.op, paneuser.CutText(line.Kind))
	}
	if err := a.readable(line); err != nil {
		return err
	}
	switch a.op {
	case paneuser.OpConfigureCredential:
		return a.tookOfTheCredentialFixUp(line)
	case paneuser.OpGate, paneuser.OpWarmCodegraph:
		return a.tookOfAnActThatAsksNothing(line)
	}
	switch line.Kind {
	case paneuser.LineLock:
		if a.locked {
			return a.outOfOrder(line.Kind, "it already holds it")
		}
		if err := lockWithin(ctx, a.answers.Store); err != nil {
			return fmt.Errorf("the %s act waited for the repository's store lock: %w", a.op, err)
		}
		a.locked = true
		return a.replies.Send(paneuser.ActReply{Kind: line.Kind})
	case paneuser.LineUnlock:
		if !a.locked {
			return a.outOfOrder(line.Kind, "it holds no store lock")
		}
		a.unlock()
		return a.replies.Send(paneuser.ActReply{Kind: line.Kind})
	case paneuser.LineSlot:
		if a.release != nil {
			return a.outOfOrder(line.Kind, "it already holds one")
		}
		if a.answers.Slot == nil {
			a.release = func() {}
			return a.replies.Send(paneuser.ActReply{Kind: line.Kind})
		}
		release, err := a.answers.Slot(ctx)
		if err != nil {
			return a.replies.Send(paneuser.ActReply{Kind: line.Kind, Error: err.Error()})
		}
		a.release = release
		return a.replies.Send(paneuser.ActReply{Kind: line.Kind})
	case paneuser.LineRelease:
		if a.release == nil {
			return a.outOfOrder(line.Kind, "it holds no checkout place")
		}
		a.releasePlace()
		return a.replies.Send(paneuser.ActReply{Kind: line.Kind})
	case paneuser.LineToken:
		if a.answers.Token == nil {
			return a.replies.Send(paneuser.ActReply{Kind: line.Kind,
				Error: "this act was given no GitHub source to mint a token from, so it reaches GitHub as nobody"})
		}
		token, err := a.answers.Token(ctx)
		if err != nil {
			return a.replies.Send(paneuser.ActReply{Kind: line.Kind, Error: err.Error()})
		}
		return a.replies.Send(paneuser.ActReply{Kind: line.Kind, Token: token})
	case paneuser.LineLog:
		a.relay.Line(line.Text)
		return nil
	case paneuser.LineStep:
		if a.answers.Step != nil {
			a.answers.Step(line.Text)
		}
		return nil
	case paneuser.LineDone:
		a.answered, a.answer = true, line
		return nil
	}
	return a.outOfOrder(line.Kind, "no act of this op writes one")
}

// readable refuses a line whose fields the daemon may not read. The helper runs as the pane
// user, which owns it and may write on its output, so every field of every line is untrusted
// input: a step name that is no step name panics the step clock, and a workspace, a clone or a
// path taken from a line would be a path of that user's choosing that the daemon then acts on.
// So a line is held to what this act asked for — the workspace the daemon located, the clones
// under its own clone root and, for an entry the fix-up passed over, that root itself, which the
// helper names where it could not read the root's names (paneuser.SharedClones) — and anything
// else ends the act, as a line out of its order does. What is left is the text of a log line,
// which the daemon's own log prints within the bound PaneAct keeps (paneuser.Relay) and nothing
// acts on, and the reason and the error of a done line, which the act answers its caller with.
func (a *paneActRun) readable(line paneuser.ActLine) error {
	switch line.Kind {
	case paneuser.LineStep:
		if !workspace.IsStepName(line.Text) {
			return a.outOfOrder(line.Kind, "its text is no step name, which is lower-case words joined by hyphens")
		}
	case paneuser.LineClone:
		if !underDir(a.answers.CloneRoot, line.Text) {
			return a.outOfOrder(line.Kind, "it names no shared clone of this daemon's")
		}
	case paneuser.LinePassed:
		if !atOrUnderDir(a.answers.CloneRoot, line.Text) {
			return a.outOfOrder(line.Kind, "it names nothing at or below this daemon's shared clones")
		}
	case paneuser.LineDone:
		if line.Workspace != (paneuser.WorkspaceAt{}) && line.Workspace != a.answers.Located {
			return a.outOfOrder(line.Kind, "it names a workspace this act did not ask for")
		}
		if line.Path != "" {
			return a.outOfOrder(line.Kind, "no act of this op answers a path")
		}
	}
	return nil
}

// underDir is whether path stands below dir, both read as they were written: a path that is no
// clean absolute path under dir is none of this daemon's, whatever it would resolve to.
func underDir(dir, path string) bool {
	if dir == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}

// atOrUnderDir is whether path is dir itself or stands below it, read as underDir reads it.
func atOrUnderDir(dir, path string) bool {
	if dir != "" && path == dir {
		return filepath.IsAbs(path) && filepath.Clean(path) == path
	}
	return underDir(dir, path)
}

// tookOfTheCredentialFixUp takes one line of the configure-credential act, which asks the daemon
// nothing: it names each clone it rewrote and each entry it passed over, and then answers.
func (a *paneActRun) tookOfTheCredentialFixUp(line paneuser.ActLine) error {
	switch line.Kind {
	case paneuser.LineClone:
		a.wrote.Line("clone", line.Text)
		return nil
	case paneuser.LinePassed:
		a.passed.Line("path", line.Text, "why", line.Error)
		return nil
	case paneuser.LineDone:
		a.answered, a.answer = true, line
		return nil
	}
	return a.outOfOrder(line.Kind, "no act of this op writes one")
}

// tookOfAnActThatAsksNothing takes one line of the boot gate or the codegraph warm-up. Neither
// holds anything of the daemon's while it runs — no store lock, no checkout place, no token —
// so a line that asks for one of those is refused rather than answered: each act sends what it
// logged and then answers.
func (a *paneActRun) tookOfAnActThatAsksNothing(line paneuser.ActLine) error {
	switch line.Kind {
	case paneuser.LineLog:
		a.relay.Line(line.Text)
		return nil
	case paneuser.LineDone:
		a.answered, a.answer = true, line
		return nil
	}
	return a.outOfOrder(line.Kind, "no act of this op writes one")
}

// outOfOrder ends the act on a line it did not expect. It names the op and the line's kind,
// which the helper wrote and so is cut (paneuser.CutText), and nothing else the line carried: a
// token line's own answer is a secret, and so is anything a helper could put in a line's text.
func (a *paneActRun) outOfOrder(kind, why string) error {
	return fmt.Errorf("the %s helper wrote a %s line and %s", a.op, paneuser.CutText(kind), why)
}

func (a *paneActRun) unlock() {
	if a.answers.Store != nil {
		a.answers.Store.Unlock()
	}
	a.locked = false
}

func (a *paneActRun) releasePlace() {
	a.release()
	a.release = nil
}

// letGo lets go of everything the helper still held when the act ended, however it ended.
func (a *paneActRun) letGo() {
	if a.locked {
		a.unlock()
	}
	if a.release != nil {
		a.releasePlace()
	}
}

// lockWithin takes store, or answers ctx's cause once ctx ends first: the store lock of a
// repository another act holds, whose helper the pane user may have stopped, is waited for no
// longer than the act that asks for it may run. A lock that comes after that end is let go of
// again at once, by the goroutine that took it, so a wait given up holds nothing. A nil store is
// a lock that holds nothing back (PaneAnswers), which is taken at once.
func lockWithin(ctx context.Context, store sync.Locker) error {
	if store == nil {
		return nil
	}
	taken := make(chan struct{})
	go func() {
		store.Lock()
		close(taken)
	}()
	select {
	case <-taken:
		return nil
	case <-ctx.Done():
	}
	go func() {
		<-taken
		store.Unlock()
	}()
	return context.Cause(ctx)
}

// configureCloneCredentials brings every shared clone under stateDir, one per repository, to the
// credential helper every clone gets now (workspace.ConfigureRepositoryCredential), running git
// through run, and hands each clone it rewrote to wrote: the fix-up of a daemon with no pane user,
// made in its own process (ownActs.ConfigureCloneCredential). A state directory with no clone yet
// is nothing to do: provisioning writes the helper into a clone it makes. Every entry there is
// this daemon's own, so the first it cannot read or configure is its error, which stops the boot.
func configureCloneCredentials(ctx context.Context, run workspace.Runner, stateDir string, wrote func(clone string)) error {
	clones, err := sharedClones(stateDir)
	if err != nil {
		return err
	}
	for _, clone := range clones {
		changed, err := workspace.ConfigureRepositoryCredential(ctx, run, clone.Clone)
		if err != nil {
			return fmt.Errorf("set the shared clone %s's git credential helper: %w", clone.Clone, err)
		}
		if changed {
			wrote(clone.Clone)
		}
	}
	return nil
}

// ConfigurePaneUsersCloneCredentials is the fix-up of a deployment with a pane user, as that user,
// who owns every clone: it brings each shared clone under stateDir to the credential helper every
// clone gets now (workspace.ConfigureRepositoryCredential), running git through run, and hands
// each clone it rewrote to wrote.
//
// The pane user writes every directory the clones stand in, so what stands there may be a pane's
// own. The clones are read with no symlink followed and only under a repository's name
// (paneUsersSharedClones), and each entry that is no such clone, and each clone git cannot
// configure — an empty `.git`, a `.git/config` git cannot read — is handed to passed with its path
// and why; the fix-up goes on to the next, so nothing a pane left there stops a boot. A clone
// passed keeps the helper it had, and its repository's next provision writes the helper again
// (workspace.Provision), failing that provision alone where git still cannot.
//
// Its error is ctx's end alone, which leaves every clone it had not yet configured as it was: the
// error names each of them, for the daemon's line of the act's failure.
//
// It is exported for `legion worker-shim host configure-credential`, which runs it as the pane
// user (paneUserActs.ConfigureCloneCredential).
func ConfigurePaneUsersCloneCredentials(ctx context.Context, run workspace.Runner, stateDir string, wrote func(clone string), passed func(path, why string)) error {
	clones := paneUsersSharedClones(stateDir, passed)
	for i, clone := range clones {
		changed, err := workspace.ConfigureRepositoryCredential(ctx, run, clone.Clone)
		switch {
		case err != nil && ctx.Err() != nil:
			return notConfigured(ctx, clones[i:])
		case err != nil:
			passed(clone.Clone, fmt.Sprintf("set its git credential helper: %v", err))
		case changed:
			wrote(clone.Clone)
		}
	}
	return nil
}

// notConfigured is the fix-up's error where ctx ended before it had configured left: each clone
// it names, and why it stopped.
func notConfigured(ctx context.Context, left []workspace.Workspace) error {
	names := make([]string, len(left))
	for i, clone := range left {
		names[i] = clone.Clone
	}
	return fmt.Errorf("the fix-up ended before it configured %s: %w", strings.Join(names, ", "), context.Cause(ctx))
}
