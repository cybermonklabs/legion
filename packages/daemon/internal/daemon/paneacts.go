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

type workspaceActs interface {
	Provision(ctx context.Context, request workspace.Request, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Workspace, error)
	PrepareReview(ctx context.Context, stateDir string, review reviewObjects, origin reviewOrigin, log paneuser.Lines) error
	Remove(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error
	RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error
	Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error)
	WarmCodegraphIndex(ctx context.Context, stateDir, dir string) error
	CloneLockAcross(clone string) sync.Locker
}

type reviewObjects struct {
	located    workspace.Workspace
	git        string
	base, head string
	store      sync.Locker
}

type reviewOrigin struct {
	URL   string
	Token func(context.Context) (string, error)
	Git   workspace.GitOrigin
}

func tokenOf(ctx context.Context, token func(context.Context) (string, error)) func() (string, error) {
	if token == nil {
		return nil
	}
	return func() (string, error) { return token(ctx) }
}

type paneActs interface {
	workspaceActs
	ProvisionSession(context.Context, workspace.Request, workspace.Checkout, func(context.Context) (string, error), paneuser.Lines) (workspace.Copy, error)
	ConfigureCloneCredential(ctx context.Context, stateDir string, wrote, passed paneuser.Entries, log *slog.Logger) error
	SharedClones(stateDir string, passed paneuser.Entries) ([]workspace.Workspace, error)
}

func newPaneActs(pane *paneuser.Deployment, tools map[string]string, path string) paneActs {
	if pane == nil {
		return ownActs{tools: tools, path: path}
	}
	return paneUserActs{pane: pane, tools: tools}
}

type ownActs struct {
	tools map[string]string
	path  string
}

func (a ownActs) runner() workspace.Runner {
	return a.runnerOf(a.tools)
}

func (a ownActs) runnerOf(tools map[string]string) workspace.Runner {
	if a.path == "" {
		return workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, tools)
	}
	return workspace.NewRunnerIn(procgroup.NoReaper, append(os.Environ(), "PATH="+a.path), workspace.CommandTimeout, tools)
}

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

type paneUserActs struct {
	pane  *paneuser.Deployment
	tools map[string]string
}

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

func ensureLayout(located workspace.Workspace, modes paneuser.Modes) error {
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
	Store     sync.Locker
	Slot      func(ctx context.Context) (release func(), err error)
	Token     func(context.Context) (string, error)
	Log       paneuser.Lines
	Step      func(name string)
	Wrote     paneuser.Entries
	Passed    paneuser.Entries
	CloneRoot string
	Located   paneuser.WorkspaceAt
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
		return act.answer, fmt.Errorf("%w: %s", context.Cause(ctx), paneuser.CutText(act.answer.Error))
	case act.answer.Error != "":
		return act.answer, paneuser.CutError(act.answer.Error)
	}
	return act.answer, nil
}

func boundPassed(ctx context.Context) bool {
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		<-ctx.Done()
	}
	return ctx.Err() != nil
}

type paneActRun struct {
	op            string
	answers       PaneAnswers
	replies       *paneuser.Replies
	relay         *paneuser.Relay
	wrote, passed *paneuser.StepLog
	locked        bool
	release       func()
	answered      bool
	answer        paneuser.ActLine
}

func (a *paneActRun) endLogs() {
	a.relay.End()
	a.wrote.End()
	a.passed.End()
}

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

func underDir(dir, path string) bool {
	if dir == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}

func atOrUnderDir(dir, path string) bool {
	if dir != "" && path == dir {
		return filepath.IsAbs(path) && filepath.Clean(path) == path
	}
	return underDir(dir, path)
}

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

func (a *paneActRun) letGo() {
	if a.locked {
		a.unlock()
	}
	if a.release != nil {
		a.releasePlace()
	}
}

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

func notConfigured(ctx context.Context, left []workspace.Workspace) error {
	names := make([]string, len(left))
	for i, clone := range left {
		names[i] = clone.Clone
	}
	return fmt.Errorf("the fix-up ended before it configured %s: %w", strings.Join(names, ", "), context.Cause(ctx))
}
