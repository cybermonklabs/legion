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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type workspaceActs interface {
	Provision(ctx context.Context, request workspace.Request, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Workspace, error)
	ProvisionTask(ctx context.Context, stateDir string, issue workspace.Workspace, place runtime.Place, origin workspace.GitOrigin, store sync.Locker, token func(context.Context) (string, error), log paneuser.Lines) (string, error)
	PrepareReview(ctx context.Context, stateDir string, review reviewObjects, origin reviewOrigin, log paneuser.Lines) error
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

func (a ownActs) ProvisionTask(ctx context.Context, stateDir string, issue workspace.Workspace, place runtime.Place, origin workspace.GitOrigin, store sync.Locker, token func(context.Context) (string, error), log paneuser.Lines) (string, error) {
	relay := paneuser.NewRelay(log)
	defer relay.End()
	source := workspace.FromGitHub(tokenOf(ctx, token), a.credentialDir(stateDir))
	if checkout := runtime.TaskCheckoutFrom(ctx); checkout.RequestID != "" {
		made, err := workspace.ProvisionCheckout(ctx, a.runner(), workspace.Request{
			StateDir: stateDir, Repo: issue.Repo, Issue: strings.ToUpper(filepath.Base(issue.Dir)), DefaultBranch: checkout.DefaultBranch,
			CredentialHelper: workspace.GitHubCredentialHelper, Source: source, Origin: origin,
			StoreLock: store, Log: relay.Line,
		}, workspace.Checkout{TaskBranch: place.Branch, Commit: place.At, Base: checkout.Base, RequestID: checkout.RequestID})
		return made.Dir, err
	}
	made, err := workspace.ProvisionTaskAtWithSource(ctx, ctx, a.runner(), issue.Dir, place.Branch, place.At, relay.Line, store, source)
	return made.Dir, err
}

func (a ownActs) PrepareReview(ctx context.Context, stateDir string, review reviewObjects, origin reviewOrigin, _ paneuser.Lines) error {
	review.store.Lock()
	defer review.store.Unlock()
	var fetch workspace.ReviewOrigin
	if origin.URL != "" {
		fetch = workspace.OriginWithToken(origin.URL, tokenOf(ctx, origin.Token), a.credentialDir(stateDir)).Trusting(origin.Git)
	}
	return workspace.PrepareReviewObjects(ctx, a.runnerOf(map[string]string{"git": review.git}), review.located.Dir, review.base, review.head, fetch)
}

func (a ownActs) RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, _ paneuser.Lines) error {
	return workspace.RemoveIssue(ctx, a.runner(), working, store)
}

func (ownActs) CloneLockAcross(clone string) sync.Locker {
	return workspace.CloneLock(clone)
}

func (a ownActs) Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error) {
	return workspace.Unprovisioned(ctx, a.runner(), working)
}

func (a ownActs) ConfigureCloneCredential(ctx context.Context, stateDir string, wrote, _ paneuser.Entries, _ *slog.Logger) error {
	rewrote := paneuser.NewStepLog(wrote)
	defer rewrote.End()
	return configureCloneCredentials(ctx, a.runner(), stateDir, func(clone string) { rewrote.Line("clone", clone) })
}

func (ownActs) SharedClones(stateDir string, _ paneuser.Entries) ([]workspace.Workspace, error) {
	return sharedClones(stateDir)
}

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

func (a paneUserActs) ProvisionTask(ctx context.Context, stateDir string, issue workspace.Workspace, place runtime.Place, origin workspace.GitOrigin, store sync.Locker, token func(context.Context) (string, error), log paneuser.Lines) (string, error) {
	if checkout := runtime.TaskCheckoutFrom(ctx); checkout.RequestID != "" {
		return a.provisionCheckout(ctx, stateDir, issue, place, checkout, origin, store, token, log)
	}
	task, err := workspace.TaskLocation(issue, place.Branch)
	if err != nil {
		return "", err
	}
	_, err = PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace, paneuser.WorkspaceRequest{
		Act: paneuser.ActProvisionTask, Tools: a.tools, Workspace: WorkspaceAt(issue),
		CredentialDir: a.credentialDir(stateDir), Branch: place.Branch, Revision: place.At,
	}, PaneAnswers{Store: store, Token: token, Log: log, Located: WorkspaceAt(task)})
	if err != nil {
		return "", err
	}
	return task.Dir, nil
}

func (a paneUserActs) provisionCheckout(ctx context.Context, stateDir string, issue workspace.Workspace, place runtime.Place,
	checkout runtime.TaskCheckout, origin workspace.GitOrigin, store sync.Locker, token func(context.Context) (string, error), log paneuser.Lines) (string, error) {
	task := issue
	if place.OwnCopy() {
		var err error
		task, err = workspace.TaskLocation(issue, place.Branch)
		if err != nil {
			return "", err
		}
	}
	if err := ensureLayout(task, a.pane.Modes()); err != nil {
		return "", err
	}
	ca, err := paneGitCA(origin)
	if err != nil {
		return "", err
	}
	answer, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace, paneuser.WorkspaceRequest{
		Act: paneuser.ActOpenTaskCheckout, Tools: a.tools, Workspace: WorkspaceAt(issue),
		StateDir: stateDir, Repo: issue.Repo.String(), Issue: strings.ToUpper(filepath.Base(issue.Dir)), DefaultBranch: checkout.DefaultBranch,
		CredentialHelper: workspace.GitHubCredentialHelper, CredentialDir: a.credentialDir(stateDir),
		Branch: place.Branch, Revision: place.At, Base: checkout.Base, CheckoutRequestID: checkout.RequestID,
		GitBase: origin.Base, GitCA: ca,
	}, PaneAnswers{Store: store, Token: token, Log: log, Located: WorkspaceAt(task)})
	if err != nil && ctx.Err() == nil && answer.WorkspaceUnopenable {
		return "", fmt.Errorf("%w: %w", workspace.ErrWorkspaceUnopenable, err)
	}
	if err != nil && ctx.Err() == nil && answer.MissingHead != "" && answer.MissingHead == place.At {
		return "", &workspace.MissingReviewHead{Head: answer.MissingHead, Err: err}
	}
	if err != nil {
		return "", err
	}
	return task.Dir, nil
}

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
	answer, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace, asked, answers)
	if err != nil && ctx.Err() == nil && answer.MissingHead != "" && answer.MissingHead == review.head {
		return &workspace.MissingReviewHead{Head: answer.MissingHead, Err: err}
	}
	return err
}

func paneGitCA(origin workspace.GitOrigin) (string, error) {
	if origin.CAFile == "" {
		return "", nil
	}
	return readGitOriginCA(origin.CAFile)
}

func (a paneUserActs) RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error {
	_, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActRemoveIssue, Tools: a.tools, Workspace: WorkspaceAt(working)},
		PaneAnswers{Store: store, Log: log})
	return err
}

func (paneUserActs) CloneLockAcross(string) sync.Locker {
	return nil
}

func (a paneUserActs) Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error) {
	line, err := PaneAct(ctx, a.pane.Switch(), paneuser.OpWorkspace,
		paneuser.WorkspaceRequest{Act: paneuser.ActState, Tools: a.tools, Workspace: WorkspaceAt(working)},
		PaneAnswers{})
	return line.Reason, err
}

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

func (paneUserActs) SharedClones(stateDir string, passed paneuser.Entries) ([]workspace.Workspace, error) {
	named := paneuser.NewStepLog(passed)
	defer named.End()
	return paneUsersSharedClones(stateDir, func(path, why string) { named.Line("path", path, "why", why) }), nil
}

var thisDaemonsRepairs = sync.OnceValue(rand.Text)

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

func WorkspaceAt(working workspace.Workspace) paneuser.WorkspaceAt {
	return paneuser.WorkspaceAt{
		Dir: working.Dir, Bookmark: working.Bookmark, Clone: working.Clone,
		Repo: working.Repo.String(), DefaultBranch: working.DefaultBranch,
	}
}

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
		return paneuser.ActLine{}, act.interrupted(err)
	case !act.answered:
		return paneuser.ActLine{}, act.interrupted(fmt.Errorf("the %s helper ended before it answered", op))
	case act.answer.Error != "" && boundPassed(ctx):
		return act.answer, act.failed(fmt.Errorf("%w: %s", context.Cause(ctx), paneuser.CutText(act.answer.Error)))
	case act.answer.Error != "":
		return act.answer, act.failed(paneuser.CutError(act.answer.Error))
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
	tokenErr      error
}

func (a *paneActRun) failed(err error) error {
	if a.tokenErr == nil {
		return err
	}
	return &actTokenError{act: err, token: a.tokenErr}
}

func (a *paneActRun) interrupted(err error) error {
	if a.tokenErr != nil {
		mint := appauth.LaunchFailure(a.tokenErr)
		if errors.As(mint, new(*runtime.CredentialRefused)) || errors.As(mint, new(*runtime.CredentialWaits)) {
			return fmt.Errorf("%w: %w", mint, err)
		}
	}
	return err
}

type actTokenError struct{ act, token error }

func (e *actTokenError) Error() string   { return e.act.Error() }
func (e *actTokenError) Unwrap() []error { return []error{e.act, e.token} }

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
		a.tokenErr = err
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
