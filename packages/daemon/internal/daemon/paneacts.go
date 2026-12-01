package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// paneActs is every act this daemon makes on a workspace of its own host: a provision, a
// removal, the read of why a workspace needs provisioning, the reviewer's own clone of an issue,
// the clone credential fix-up of each boot, and the warm-up of a provisioned workspace's
// codegraph index.
//
// Where the deployment names no pane user, each runs in the daemon's own process, exactly as it
// always has. Where it names one, the clones and the workspaces belong to that user and the
// daemon may not write them, so each act runs in `legion worker-shim host` as that user (D13 of
// the plan of dispatch://INFRA-3930) and the daemon answers the helper's questions while it runs:
// the repository's store lock, the place it bounds checkouts by and the GitHub App token stay the
// daemon's, and the token travels on the one pipe between them, never in the helper's argv or its
// environment.
type paneActs struct {
	// host is the switch every act runs through under a pane user, and nil without one, which is
	// every act in this process.
	host paneuser.Switch
	// tools is the git and jj boot resolved, each by its absolute path: what an act runs here,
	// and what the helper is told to run there, since the PATH a pane gets leads with the
	// launcher directory, whose git and jj are the agents' wrappers.
	tools map[string]string
	// path is the PATH boot read for this daemon, which an act made in this process runs its
	// tools on. A helper is told the pane's own PATH by the switch (paneuser.Request.Path).
	path string
}

// newPaneActs is the acts of a daemon whose panes run as the Unix user host switches to, or of
// one with no pane user at all (a nil host), which makes every act in its own process.
func newPaneActs(host paneuser.Switch, tools map[string]string, path string) paneActs {
	return paneActs{host: host, tools: tools, path: path}
}

// runner is how an act made in this process runs git and jj: the tools boot resolved, on the PATH
// boot read, so that a program one of them starts for itself — git's own git-remote-https — is
// found where boot looked and not wherever this process's PATH points at the moment. Acts that
// name no PATH, which is every outbox a test builds by hand, run them on this process's own.
func (a paneActs) runner() workspace.Runner {
	if a.path == "" {
		return workspace.NewRunner(workspace.CommandTimeout, a.tools)
	}
	return workspace.NewRunnerIn(append(os.Environ(), "PATH="+a.path), workspace.CommandTimeout, a.tools)
}

// credentialDir is where a provision's one-shot GitHub credential is made under stateDir: the
// pane user's own `<state_dir>/panes/credentials`, where the helper makes a 0700 directory of its
// own per provision, and the state directory itself where there is no pane user, which is where
// the daemon has always made it.
func (a paneActs) credentialDir(stateDir string) string {
	if a.host == nil {
		return stateDir
	}
	return paneuser.CredentialsDir(stateDir)
}

// Provision makes or brings up to date the workspace request names (workspace.Provision). Under a
// pane user the helper runs it and asks for the store lock, a checkout place and the GitHub token
// as it needs them; the token comes from the request's own source, which is the daemon's
// (workspace.GitHubSource), and a request that names another kind of source mints nothing, so the
// provision fails there rather than reach GitHub as nobody.
func (a paneActs) Provision(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
	if a.host == nil {
		return workspace.Provision(ctx, a.runner(), request)
	}
	asked := paneuser.WorkspaceRequest{
		Act: paneuser.ActProvision, Tools: a.tools,
		StateDir: request.StateDir, Repo: request.Repo.String(), Issue: request.Issue,
		DefaultBranch: request.DefaultBranch, CredentialHelper: request.CredentialHelper,
	}
	answers := PaneAnswers{Store: request.StoreLock, Slot: request.CheckoutSlot, Log: request.Log, Step: request.Steps.Begin}
	if source, ok := request.Source.(workspace.GitHubSource); ok {
		asked.CredentialDir, answers.Token = source.Credentials(), source.Mint()
	}
	line, err := PaneAct(ctx, a.host, paneuser.OpWorkspace, asked, answers)
	if err != nil {
		return workspace.Workspace{}, err
	}
	return workspaceOf(line.Workspace)
}

// ProvisionReview makes the reviewer's own clone request names, or brings the one there to the
// head under review (workspace.ProvisionReviewClone). Under a pane user the shared clone it is
// made from and the clone it makes are that user's, so the helper runs it and asks for the store
// lock, a checkout place and — for the fetch of a head only origin holds — the GitHub token, as
// a provision does; the token comes from the request's own way to origin
// (workspace.OriginWithToken), and a request that names another kind of origin mints nothing, so
// such a fetch fails there rather than reach GitHub as nobody.
func (a paneActs) ProvisionReview(ctx context.Context, request workspace.ReviewRequest) error {
	if a.host == nil {
		return workspace.ProvisionReviewClone(ctx, a.runner(), request)
	}
	asked := paneuser.WorkspaceRequest{
		Act: paneuser.ActReview, Tools: a.tools,
		Repo: request.Repo.String(), Issue: request.Issue, DefaultBranch: request.DefaultBranch,
		Workspace: paneuser.WorkspaceAt{Clone: request.Clone},
		Review:    request.Dir, Head: request.Head,
	}
	answers := PaneAnswers{Store: request.StoreLock, Slot: request.CheckoutSlot, Log: request.Log}
	if !request.Origin.IsZero() {
		asked.OriginURL, asked.CredentialDir, answers.Token = request.Origin.URL, request.Origin.Credentials(), request.Origin.Mint()
	}
	_, err := PaneAct(ctx, a.host, paneuser.OpWorkspace, asked, answers)
	return err
}

// Remove takes the workspace off this host (workspace.Remove), holding store for every step on
// the shared clone: under a pane user the helper takes and lets go of that same lock over the
// pipe, since it is the daemon's.
func (a paneActs) Remove(ctx context.Context, working workspace.Workspace, store sync.Locker) error {
	if a.host == nil {
		return workspace.Remove(ctx, a.runner(), working, store)
	}
	_, err := PaneAct(ctx, a.host, paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActRemove, Tools: a.tools, Workspace: WorkspaceAt(working)},
		PaneAnswers{Store: store})
	return err
}

// RemoveReview takes the reviewer's own clone at dir off this host
// (workspace.RemoveReviewClone), which the removal of its issue's workspace does with the
// workspace. It holds nothing of the daemon's: the clone's only writer is its reviewer, which is
// not running when its issue's linger has expired. Under a pane user the clone and every file
// below it are that user's, which the daemon may not delete, so the helper removes it; a
// directory that is not there is nothing to remove, here and there.
func (a paneActs) RemoveReview(ctx context.Context, dir string) error {
	if a.host == nil {
		return workspace.RemoveReviewClone(dir)
	}
	_, err := PaneAct(ctx, a.host, paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActRemoveReview, Tools: a.tools, Review: dir},
		PaneAnswers{})
	return err
}

// Unprovisioned is why the workspace needs a provision before a launch works in it, or "" where
// it needs none (workspace.Unprovisioned). It is one act, and so one helper, because its three
// reads are one question and every one of them belongs to whoever owns the workspace.
func (a paneActs) Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error) {
	if a.host == nil {
		return workspace.Unprovisioned(ctx, a.runner(), working)
	}
	line, err := PaneAct(ctx, a.host, paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActState, Tools: a.tools, Workspace: WorkspaceAt(working)},
		PaneAnswers{})
	return line.Reason, err
}

// ConfigureCloneCredential brings every shared clone under stateDir to the credential helper every
// clone gets now (ConfigureCloneCredentials), and hands each clone it rewrote to wrote. Under a
// pane user the whole of it runs in the helper: the clones are that user's, and a clone the daemon
// cannot enter answers no configuration key.
func (a paneActs) ConfigureCloneCredential(ctx context.Context, stateDir string, wrote func(clone string)) error {
	if a.host == nil {
		return ConfigureCloneCredentials(ctx, a.runner(), stateDir, wrote)
	}
	_, err := PaneAct(ctx, a.host, paneuser.OpConfigureCredential,
		paneuser.ConfigureCredentialRequest{StateDir: stateDir, Tools: a.tools},
		PaneAnswers{Wrote: wrote})
	return err
}

// WarmCodegraphIndex starts the warm-up of a freshly provisioned workspace's codegraph index and
// returns at once, so no launch waits on an index build. Where the deployment names no pane user
// it is a goroutine of this process (workspace.WarmCodegraphIndexInBackground), which the daemon
// outlives; under one it is a process of the pane user's own, started by the helper in a session
// of its own, which outlives both that helper and this act (paneuser.OpWarmCodegraph). ctx is
// the provision's and bounds neither build: it bounds the ask alone.
//
// stateDir is the daemon's state directory, under which `panes` — the pane user's own — holds
// the detached build's log file. A warm-up that could not be started is the caller's to log and
// fails no provision: an agent whose workspace has no index reads the source instead, as it does
// where the host has no codegraph at all.
func (a paneActs) WarmCodegraphIndex(ctx context.Context, stateDir, dir string) error {
	if a.host == nil {
		workspace.WarmCodegraphIndexInBackground(procgroup.NoReaper, dir)
		return nil
	}
	_, err := PaneAct(ctx, a.host, paneuser.OpWarmCodegraph,
		paneuser.WarmCodegraphRequest{Dir: dir, LogDir: paneuser.PaneStateDir(stateDir)},
		PaneAnswers{})
	return err
}

// WorkspaceAt is a workspace as the request to a helper names it, and workspaceOf is the
// workspace a helper's answer names. The repository travels as `owner/name`, the one spelling
// both ends read it from, and the helper answers its own provisions with this same function
// (cmd/legion's workspace act).
func WorkspaceAt(working workspace.Workspace) paneuser.WorkspaceAt {
	return paneuser.WorkspaceAt{
		Dir: working.Dir, Bookmark: working.Bookmark, Clone: working.Clone,
		Repo: working.Repo.String(), DefaultBranch: working.DefaultBranch,
	}
}

func workspaceOf(at paneuser.WorkspaceAt) (workspace.Workspace, error) {
	working := workspace.Workspace{Dir: at.Dir, Bookmark: at.Bookmark, Clone: at.Clone, DefaultBranch: at.DefaultBranch}
	if at.Repo == "" {
		return working, nil
	}
	repo, err := ghrepo.Parse("the workspace the pane user's helper answered with", at.Repo)
	if err != nil {
		return workspace.Workspace{}, err
	}
	working.Repo = repo
	return working, nil
}

// PaneAnswers is what the daemon answers an act's questions from while that act runs as the pane
// user, each one nil where the act may ask for it and this daemon grants it to everyone: a nil
// Store or Slot is a lock or a place that holds nothing back, as a workspace request with neither
// holds nothing back in this process, and a nil Token mints nothing, which fails the act that
// asked rather than reach GitHub as nobody.
type PaneAnswers struct {
	// Store is the lock the daemon holds for every act on one repository's shared clone, and
	// Slot the wait for one of the places it bounds its checkouts by, which answers the release
	// of the place it took (workspace.Request.StoreLock and CheckoutSlot).
	Store sync.Locker
	Slot  func(ctx context.Context) (release func(), err error)
	// Token mints the GitHub App token the act presents to GitHub, read when the act asks for it
	// and not before (workspace.GitHubSource.Mint).
	Token func() (string, error)
	// Log takes each line the act logged and Step the name of each step it began, which the
	// daemon hands to the request's own Log and Steps.
	Log  func(line string)
	Step func(name string)
	// Wrote takes each shared clone the credential fix-up rewrote.
	Wrote func(clone string)
}

// PaneAct makes one act of this daemon's as the pane user: it sends request through host as op,
// answers each question the helper asks while the act runs from answers, hands it what the act
// logged, and returns the act's own answer (its done line). Anything the helper took and did not
// let go of — the store lock, a checkout place — is let go of here, however the act ended: a
// helper killed mid-act must not leave a repository's lock held for the life of the daemon.
//
// A helper that ends without its done line ended mid-act, which is the act's error; an act that
// answers an error of its own is that error here. The exchange is ordered, and a line out of its
// order ends the act, naming the op and the line's kind and never a token: the helper's input is
// closed, which ends it and every child it started.
//
// Its callers in the daemon are this package's own acts: paneActs, and the boot gate
// (pluginGate.verifyAsThePaneUser). It is exported because the round trip of this protocol
// against a real helper is cmd/legion's test, which drives this end of it
// (TestTheRealSwitchRoundTripsEachOpWithTheHost).
func PaneAct(ctx context.Context, host paneuser.Switch, op string, request any, answers PaneAnswers) (paneuser.ActLine, error) {
	replies := &paneuser.Replies{}
	act := &paneActRun{op: op, answers: answers, replies: replies}
	defer act.letGo()
	err := host.Host(paneuser.WithReplies(ctx, replies), op, request, func(line []byte) error {
		return act.took(ctx, line)
	})
	switch {
	case err != nil:
		return paneuser.ActLine{}, err
	case !act.answered:
		return paneuser.ActLine{}, fmt.Errorf("the %s helper ended before it answered", op)
	case act.answer.Error != "":
		return act.answer, errors.New(act.answer.Error)
	}
	return act.answer, nil
}

// paneActRun is one act in flight: what the helper has taken of the daemon's, and the answer it
// has given.
type paneActRun struct {
	op      string
	answers PaneAnswers
	replies *paneuser.Replies
	// locked is whether the helper holds the store lock, and release the release of the checkout
	// place it holds, nil where it holds none.
	locked   bool
	release  func()
	answered bool
	answer   paneuser.ActLine
}

// took takes one line the helper wrote.
func (a *paneActRun) took(ctx context.Context, raw []byte) error {
	var line paneuser.ActLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return fmt.Errorf("read a line of the %s act: %w", a.op, err)
	}
	if a.answered {
		return fmt.Errorf("the %s helper wrote a %s line after it had answered", a.op, line.Kind)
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
		if a.answers.Store != nil {
			a.answers.Store.Lock()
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
		token, err := a.answers.Token()
		if err != nil {
			return a.replies.Send(paneuser.ActReply{Kind: line.Kind, Error: err.Error()})
		}
		return a.replies.Send(paneuser.ActReply{Kind: line.Kind, Token: token})
	case paneuser.LineLog:
		if a.answers.Log != nil {
			a.answers.Log(line.Text)
		}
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

// tookOfTheCredentialFixUp takes one line of the configure-credential act, which asks the daemon
// nothing: it names each clone it rewrote and then answers.
func (a *paneActRun) tookOfTheCredentialFixUp(line paneuser.ActLine) error {
	switch line.Kind {
	case paneuser.LineClone:
		if a.answers.Wrote != nil {
			a.answers.Wrote(line.Text)
		}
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
		if a.answers.Log != nil {
			a.answers.Log(line.Text)
		}
		return nil
	case paneuser.LineDone:
		a.answered, a.answer = true, line
		return nil
	}
	return a.outOfOrder(line.Kind, "no act of this op writes one")
}

// outOfOrder ends the act on a line it did not expect. It names the op and the line's kind and
// nothing else the line carried: a token line's own answer is a secret, and so is anything a
// helper could put in a line's text.
func (a *paneActRun) outOfOrder(kind, why string) error {
	return fmt.Errorf("the %s helper wrote a %s line and %s", a.op, kind, why)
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

// ConfigureCloneCredentials brings every shared clone under stateDir, one per repository, to the
// credential helper every clone gets now (workspace.ConfigureRepositoryCredential), running git
// through run, and hands each clone it rewrote to wrote. A state directory with no clone yet is
// nothing to do: provisioning writes the helper into a clone it makes.
//
// It is exported for `legion worker-shim host configure-credential`, which runs it as the pane
// user, those clones' owner (paneActs.ConfigureCloneCredential); a daemon with no pane user runs
// it in its own process from the same call.
func ConfigureCloneCredentials(ctx context.Context, run workspace.Runner, stateDir string, wrote func(clone string)) error {
	clones, err := sharedClones(stateDir)
	if err != nil {
		return err
	}
	for _, clone := range clones {
		changed, err := workspace.ConfigureRepositoryCredential(ctx, run, clone.Clone)
		if err != nil {
			return fmt.Errorf("set the shared clone %s's git credential helper: %w", clone.Clone, err)
		}
		if changed && wrote != nil {
			wrote(clone.Clone)
		}
	}
	return nil
}
