package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/rolestart"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/tmux"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func engineWorkspaceDir(cfg config.Config) workflow.WorkspaceDir {
	place := func(repo ghrepo.Repository, issue string) (string, error) {
		return tmux.WorkspaceDir(cfg.StateDir, repo, issue)
	}
	if cfg.Runtime.Name == "kubernetes" {
		place = rolestart.WorkspaceDir
		if k := cfg.Runtime.Kubernetes; k != nil && k.Sandbox.Virtual != nil {
			place = func(repo ghrepo.Repository, name string) (string, error) {
				issue, _, task := strings.Cut(name, ".")
				if !task && k.Sandbox.VirtualWorkspace(issue, repo.String()) {
					return sandbox.VirtualWorkspaceDir(repo, name)
				}
				return rolestart.WorkspaceDir(repo, name)
			}
		}
	}
	return func(key string, repo ghrepo.Repository) string {
		dir, err := place(repo, key)
		if err != nil {
			return ""
		}
		return dir
	}
}

func (w *workflowRuntime) workingCopy(_ context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
	if c.WorkingRepository == nil {
		return d.Task, d.News, nil
	}
	rewrite := func(task string) string { return w.engine.WorkingCopyAtSend(task, c.Issue, *c.WorkingRepository) }
	if c.Locator != nil && c.Locator.Sandbox != nil && w.virtualWorkspaceOf != nil {
		virtual, err := w.virtualWorkspaceOf(*c.Locator)
		if err != nil {
			return "", nil, fmt.Errorf("read the receiving pod's workspace: %w", err)
		}
		dir := func(name string, repo ghrepo.Repository) string {
			_, _, task := strings.Cut(name, ".")
			place := rolestart.WorkspaceDir
			if virtual && !task {
				place = sandbox.VirtualWorkspaceDir
			}
			path, _ := place(repo, name)
			return path
		}
		rewrite = func(task string) string {
			return w.engine.WorkingCopyAtSendIn(task, c.Issue, *c.WorkingRepository, dir)
		}
	}
	task := rewrite(d.Task)
	if len(d.News) == 0 {
		return task, d.News, nil
	}
	carried, err := heldNews(c, d.News)
	if err != nil {
		return "", nil, err
	}
	own := rewrite(carried.Task)
	if own == carried.Task {
		return task, d.News, nil
	}
	carried.Task = own
	news, err := json.Marshal(carried)
	if err != nil {
		return "", nil, fmt.Errorf("encode the news the task held for %s carries: %w", c.Token, err)
	}
	return task, news, nil
}

func (w *workflowRuntime) taskWorkingCopy(ctx context.Context, c supervise.Claim, task string) (string, error) {
	rewritten, _, err := w.workingCopy(ctx, c, supervise.Delivery{Task: task})
	return rewritten, err
}

type ownerStepPlacement int

const (
	ownerStepWaitsForCheckout ownerStepPlacement = iota
	ownerStepCanPublish
	ownerStepNoHolder
)

func (w *workflowRuntime) ownerStepWorkingCopy(ctx context.Context, rt runtime.Runtime, policy *codexIssuePolicy, issue record.Issue, owner supervise.Claim, task string) (string, ownerStepPlacement, error) {
	owner, placement, err := waitingOwnerCheckout(ctx, rt, policy, issue, owner)
	if err != nil || placement != ownerStepCanPublish {
		return "", placement, err
	}
	rendered, err := w.taskWorkingCopy(ctx, owner, task)
	return rendered, placement, err
}

func waitingOwnerCheckout(ctx context.Context, rt runtime.Runtime, policy *codexIssuePolicy, issue record.Issue, owner supervise.Claim) (supervise.Claim, ownerStepPlacement, error) {
	missing := owner.Token == "" && owner.Issue == ""
	if policy == nil || policy.cfg.Runtime.Name != "kubernetes" || (!missing && owner.Issue != issue.Key) {
		return owner, ownerStepCanPublish, nil
	}
	scoped, err := policy.wasAdmitted(ctx, issue.Key)
	if err != nil {
		return owner, ownerStepWaitsForCheckout, err
	}
	if !scoped {
		return owner, ownerStepCanPublish, nil
	}
	if record.ClaimEnded(owner.State) {
		return owner, ownerStepNoHolder, nil
	}
	loc := owner.Locator
	if !supervise.SaidReady(owner.State) || loc == nil || loc.Sandbox == nil || loc.Claim != owner.Token ||
		loc.Sandbox.Generation != owner.Generation {
		return owner, ownerStepWaitsForCheckout, nil
	}
	pods, ok := rt.(runtime.IssuePodReader)
	if !ok {
		return owner, ownerStepWaitsForCheckout, nil
	}
	uid, read := pods.IssuePod(issue.Key)
	if !read || uid == "" || uid != loc.Sandbox.PodUID {
		return owner, ownerStepWaitsForCheckout, nil
	}
	process, err := rt.Probe(ctx, *loc)
	if err != nil || process.Kind != runtime.Alive {
		return owner, ownerStepWaitsForCheckout, err
	}
	physical, err := rt.PodRepository(ctx, runtime.Known{Claim: owner.Token, Locator: loc})
	if err != nil || physical == "" {
		return owner, ownerStepWaitsForCheckout, err
	}
	repo, err := ghrepo.Parse("the retained checkout of "+issue.Key, physical)
	if err != nil {
		return owner, ownerStepWaitsForCheckout, err
	}
	owner.WorkingRepository = &repo
	return owner, ownerStepCanPublish, nil
}

func (w *workflowRuntime) identityAs(ctx context.Context, app appauth.AppRole, role claim.Role, recorded ghrepo.Repository) (runtime.GitIdentity, error) {
	served := w.repositories.serving(recorded)
	lease, err := w.tokens.Token(ctx, app, served.Owner())
	if err != nil {
		return runtime.GitIdentity{}, fmt.Errorf("mint the %s App lease for %s on %s: %w", app, role, served, err)
	}
	return lease.Identity, nil
}

func (w *workflowRuntime) knownIdentity(app appauth.AppRole) (runtime.GitIdentity, bool) {
	known, ok := w.tokens.(appauth.KnownIdentities)
	if !ok {
		return runtime.GitIdentity{}, false
	}
	return known.KnownIdentity(app)
}

func (w *workflowRuntime) ensureWorkspace(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error {
	if w.outbox == nil {
		return fmt.Errorf("provision the workspace of %s: the workflow's outbox is not attached yet", issue)
	}
	return w.outbox.ensureWorkspace(ctx, issue, repo, defaultBranch)
}

func (w *workflowRuntime) provisionTask(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string, task runtime.TaskWorktree) (string, error) {
	if w.outbox == nil {
		return "", fmt.Errorf("provision the task workspace of %s: the workflow's outbox is not attached", issue)
	}
	return w.outbox.provisionTask(ctx, issue, repo, defaultBranch, task)
}

func (w *workflowRuntime) ensureReviewObjects(ctx context.Context, issue string, repo ghrepo.Repository, git, base, head string) error {
	if w.outbox == nil {
		return fmt.Errorf("prepare review of %s: the workflow's outbox is not attached", issue)
	}
	return w.outbox.ensureReviewObjects(ctx, issue, repo, git, base, head)
}

func workspaceHeldBy(rt runtime.Runtime, stateDir string) func(issue string, repo ghrepo.Repository) bool {
	if pods, ok := rt.(issuePods); ok {
		return func(issue string, _ ghrepo.Repository) bool {
			_, present := pods.IssueSandbox(issue)
			return present
		}
	}
	return func(issue string, repo ghrepo.Repository) bool {
		_, err := workspaceDir(stateDir, repo, issue)
		return err == nil
	}
}

func workspaceDir(stateDir string, repo ghrepo.Repository, issue string) (string, error) {
	location, err := workspace.Location(stateDir, repo, issue)
	if err != nil {
		return "", err
	}
	_, err = os.Stat(location.Dir)
	return location.Dir, err
}
