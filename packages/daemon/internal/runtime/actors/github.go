package actors

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// GitHubCredentials mint the gh configuration a role's slot is given, as the Agent Sandbox
// runtime's GitHubBundles, ControllerCredential and GitHubRepositoryCredential do: an issue role's
// from the role's App for its issue and repository, the controller's from the controller's App, a
// task's repository-only credential, and the credential of an outside task's original authority.
type GitHubCredentials interface {
	Role(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error)
	Controller(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error)
	Repository(ctx context.Context, role runtime.TaskGitHubRole, repo ghrepo.Repository) (ghconfig.Bundle, error)
	OutsideTask(ctx context.Context, loc runtime.Locator) (*appauth.OutsideTaskLease, error)
	OutsideTaskBundle(ctx context.Context, lease appauth.OutsideTaskLease) (ghconfig.Bundle, error)
}

const gitHubRefreshInterval = time.Minute

type gitHubSlot struct {
	owner string
	slot  claim.Agent
}

type slotGitHub struct {
	actor   string
	token   claim.Token
	role    claim.Role
	owner   string
	files   map[string]string
	scope   *runtime.TaskGitHubRole
	repo    ghrepo.Repository
	outside bool
	located *runtime.Locator
}

func gitHubFiles(bundle ghconfig.Bundle) map[string]string {
	if len(bundle.Dirs) == 0 {
		return nil
	}
	files := make(map[string]string, 2*len(bundle.Dirs)+1)
	for _, dir := range bundle.DirNames() {
		rendered := bundle.Dirs[dir]
		files[dir+"/"+ghconfig.HostsFile], files[dir+"/"+ghconfig.ConfigFile] = rendered.Hosts, rendered.Config
	}
	files[ghconfig.PairsFile] = ghconfig.RenderPairs(bundle.Pairs)
	return files
}

func (r *Runtime) slotBundle(ctx context.Context, kind OwnerKind, issue string, role claim.Role, repo ghrepo.Repository, defaultOwner string) (ghconfig.Bundle, error) {
	var bundle ghconfig.Bundle
	var err error
	if kind == OwnerController {
		bundle, err = r.github.Controller(ctx, defaultOwner)
		if errors.Is(err, runtime.ErrNoGitHubOwner) {
			return ghconfig.Bundle{}, nil
		}
	} else {
		bundle, err = r.github.Role(ctx, issue, role, repo)
	}
	if err == nil {
		err = bundle.Validate()
	}
	return bundle, err
}

func (r *Runtime) taskBundle(ctx context.Context, scope runtime.TaskGitHubRole, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	bundle, err := r.github.Repository(ctx, scope, repo)
	if err == nil {
		err = bundle.Validate()
	}
	if err == nil && len(bundle.Dirs) != 1 {
		err = fmt.Errorf("%w: the task's credential bundle for %s contains more than one account", appauth.ErrNarrowingRefused, repo)
	}
	return bundle, err
}

func blankOthers(files, earlier map[string]string) {
	for name := range earlier {
		if _, kept := files[name]; !kept {
			files[name] = ""
		}
	}
}

func (r *Runtime) roleGitHubFiles(ctx context.Context, kind OwnerKind, spec runtime.SpawnSpec) map[string]string {
	bundle, err := r.slotBundle(ctx, kind, spec.Issue, spec.Role, spec.Repository, "")
	if err != nil {
		r.log.Warn("actor runtime: the task's slot cannot name the gh files its role's App gives it; only the files this daemon wrote there are emptied",
			"claim", spec.Claim, "error", err)
		return nil
	}
	return gitHubFiles(bundle)
}

func (r *Runtime) outsideBundle(ctx context.Context, last slotGitHub, workspace ghrepo.Repository) (ghconfig.Bundle, error) {
	loc, ok := r.recorded(last.token)
	if !ok && last.located != nil {
		loc, ok = *last.located, true
	}
	if !ok || loc.Actor == nil || loc.Actor.UID != last.actor || !loc.OutsideTask {
		return ghconfig.Bundle{}, errors.New("the outside task's slot has no exact current process")
	}
	original, err := r.github.OutsideTask(ctx, loc)
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	if original == nil {
		return ghconfig.Bundle{}, errors.New("the outside task's slot has no current original credential authority")
	}
	if last.scope == nil {
		if last.located != nil && !workspace.IsZero() && !r.renames.Same(workspace.String(), original.Repository.String()) {
			// A slot restored from the store keeps no scope: its task's other repository names it.
			role, err := original.RepositoryRole()
			if err != nil {
				return ghconfig.Bundle{}, err
			}
			return r.taskBundle(ctx, runtime.TaskGitHubRole{App: string(role.App), Profile: role.Profile}, original.Repository)
		}
		if workspace.IsZero() || !r.renames.Same(workspace.String(), original.Repository.String()) {
			return ghconfig.Bundle{}, errors.New("the outside task's slot is missing its repository-only credential scope")
		}
		bundle, err := r.github.OutsideTaskBundle(ctx, *original)
		if err == nil {
			err = bundle.Validate()
		}
		return bundle, err
	}
	role, err := original.RepositoryRole()
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	if !r.renames.Same(last.repo.String(), original.Repository.String()) || string(role.App) != last.scope.App || role.Profile != last.scope.Profile {
		return ghconfig.Bundle{}, errors.New("the slot's scoped credential differs from the original task's authority")
	}
	return r.taskBundle(ctx, *last.scope, last.repo)
}

func (r *Runtime) launchGitHub(ctx context.Context, kind OwnerKind, key string, owner Owner, slot claim.Agent,
	spec runtime.SpawnSpec, session *launcherconn.Session) (slotGitHub, error) {
	if r.github == nil {
		return slotGitHub{}, nil
	}
	at := gitHubSlot{owner: key, slot: slot}
	held, _ := r.heldGitHub(at, owner.UID)
	scope := spec.TaskRepositoryCredential
	var bundle ghconfig.Bundle
	var err error
	if scope != nil {
		if !session.CredentialWait {
			return slotGitHub{}, errors.New("the launcher cannot wait for the task's repository credential")
		}
		bundle, err = r.taskBundle(ctx, *scope, spec.Repository)
	} else {
		bundle, err = r.slotBundle(ctx, kind, spec.Issue, spec.Role, spec.Repository, held.owner)
	}
	if err != nil {
		return slotGitHub{}, err
	}
	wrote := slotGitHub{actor: owner.UID, token: spec.Claim, role: spec.Role, owner: bundle.Default, files: gitHubFiles(bundle),
		scope: scope, repo: spec.Repository, outside: spec.TaskScope}
	if scope != nil {
		earlier := held.files
		if earlier == nil {
			earlier = r.roleGitHubFiles(ctx, kind, spec)
		}
		blankOthers(wrote.files, earlier)
	}
	if len(wrote.files) != 0 {
		if err := r.pushGitHub(ctx, session, wrote.files); err != nil {
			return slotGitHub{}, err
		}
	}
	r.keepGitHub(at, wrote)
	return wrote, nil
}

func (s slotGitHub) credential(ctx context.Context, now time.Time) (*shimwire.LauncherGitHubCredential, error) {
	hostsFile := s.owner + "/" + ghconfig.HostsFile
	token, err := ghconfig.TokenFromHosts([]byte(s.files[hostsFile]))
	if err != nil {
		return nil, fmt.Errorf("the credential's %s: %w", s.owner, err)
	}
	wait := time.Millisecond
	if deadline, bounded := ctx.Deadline(); bounded {
		wait = max(deadline.Sub(now), time.Millisecond)
	}
	return &shimwire.LauncherGitHubCredential{
		HostsFile: hostsFile, TokenDigest: shimwire.GitHubTokenDigest(token), WaitMs: int(wait.Milliseconds()),
	}, nil
}

func (r *Runtime) pushGitHub(ctx context.Context, session *launcherconn.Session, files map[string]string) error {
	frame := shimwire.LauncherRefreshGitHub{ID: rand.Text(), GH: files}
	answer, _, err := r.launchers.RequestSession(ctx, session, frame, frame.ID)
	if err != nil {
		return err
	}
	result, ok := answer.(shimwire.LauncherRefreshGitHubResult)
	if !ok {
		return fmt.Errorf("the role's launcher answered its gh files with a %s frame", answer.FrameType())
	}
	if !result.OK {
		return fmt.Errorf("the role's launcher refused its gh files: %s", result.Error)
	}
	return nil
}

func (r *Runtime) heldGitHub(at gitHubSlot, actor string) (slotGitHub, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held, ok := r.gitHub[at]
	if !ok || held.actor != actor {
		return slotGitHub{}, false
	}
	return held, true
}

func (r *Runtime) keepGitHub(at gitHubSlot, wrote slotGitHub) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gitHub[at] = wrote
}

func (r *Runtime) adoptedGitHub(owner Owner, slot claim.Agent) map[string]string {
	held, _ := r.heldGitHub(gitHubSlot{owner: owner.Key, slot: slot}, owner.UID)
	return held.files
}

func (r *Runtime) refreshGitHubEvery(ctx context.Context) {
	tick := time.NewTicker(gitHubRefreshInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.refreshGitHub(ctx)
		}
	}
}

func (r *Runtime) refreshGitHub(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, runtime.CredentialRefreshCaller)
	r.mu.Lock()
	held := maps.Clone(r.gitHub)
	r.mu.Unlock()
	for _, session := range r.launchers.Sessions() {
		slot, ok := session.Token.Slot()
		if !ok {
			continue
		}
		kind, key, err := ownerOf(r.project, session.Token)
		if err != nil {
			continue
		}
		at := gitHubSlot{owner: key, slot: slot}
		state, connected := r.launchers.State(session.Token, session.PodUID)
		if !connected || state.Child == nil {
			continue
		}
		last, ok := held[at]
		restoring := !ok
		if restoring {
			if last, ok = r.restoredGitHub(ctx, session, state.Child.Generation); !ok {
				continue
			}
		} else if last.owner == "" || last.actor != session.PodUID || last.token != session.Token {
			continue
		}
		if err := r.refreshSlotGitHub(ctx, kind, at, last, session, restoring); err != nil && ctx.Err() == nil {
			r.log.Warn("actor runtime: the running role did not receive its refreshed gh files", "claim", session.Token, "actor", session.PodUID, "error", err)
		}
	}
}

// restoredGitHub is the gh state of a slot this runtime started nothing in, as after the daemon's
// restart, from the store's record of its claim's process (Options.ClaimProcess), as the Agent
// Sandbox runtime reads the stored claims at each refresh: only a process in the session's actor at
// the generation its launcher runs. Its default owner is the one its first refresh mints.
func (r *Runtime) restoredGitHub(ctx context.Context, session *launcherconn.Session, running uint64) (slotGitHub, bool) {
	if r.claimProcess == nil {
		return slotGitHub{}, false
	}
	process, found, err := r.claimProcess(ctx, session.Token)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("actor runtime: the refresh cannot read the stored process of a running role; its gh files are not refreshed", "claim", session.Token, "error", err)
		}
		return slotGitHub{}, false
	}
	loc := process.Locator
	if !found || loc.Runtime != runtime.RuntimeActors || loc.Claim != session.Token || loc.Actor == nil ||
		loc.Actor.UID != session.PodUID || loc.Actor.RoleGeneration != running {
		return slotGitHub{}, false
	}
	return slotGitHub{actor: session.PodUID, token: session.Token, role: process.Role, repo: process.Repository, outside: loc.OutsideTask, located: &loc}, true
}

func (r *Runtime) refreshSlotGitHub(ctx context.Context, kind OwnerKind, at gitHubSlot, last slotGitHub, session *launcherconn.Session, restoring bool) error {
	unlock, ok := r.tryLock(at.owner)
	if !ok {
		return nil
	}
	defer unlock()
	r.mu.Lock()
	current, held := r.gitHub[at]
	r.mu.Unlock()
	if restoring && held || !restoring && (!held || current.actor != last.actor || current.token != last.token) {
		return nil
	}
	var repo ghrepo.Repository
	if kind == OwnerIssue {
		r.mu.Lock()
		repo = r.repos[at.owner]
		r.mu.Unlock()
		if repo.IsZero() {
			repo = last.repo
		}
	}
	refreshing, cancel := context.WithTimeout(ctx, gitHubRefreshInterval)
	defer cancel()
	var bundle ghconfig.Bundle
	var err error
	if last.scope != nil || last.outside {
		bundle, err = r.outsideBundle(refreshing, last, repo)
	} else {
		bundle, err = r.slotBundle(refreshing, kind, at.owner, last.role, repo, last.owner)
	}
	if err != nil {
		return err
	}
	owner := last.owner
	if restoring {
		if owner = bundle.Default; owner == "" {
			return nil
		}
	}
	if _, held := bundle.Dirs[owner]; !held {
		return fmt.Errorf("the credential holds no directory for the slot's default owner %s", owner)
	}
	wrote := last
	wrote.owner, wrote.files = owner, gitHubFiles(bundle)
	if last.scope != nil {
		blankOthers(wrote.files, last.files)
	}
	if err := r.pushGitHub(refreshing, session, wrote.files); err != nil {
		return err
	}
	r.keepGitHub(at, wrote)
	return nil
}

func (r *Runtime) tryLock(key string) (func(), bool) {
	held, _ := r.keys.LoadOrStore(key, &sync.Mutex{})
	mu := held.(*sync.Mutex)
	if !mu.TryLock() {
		return nil, false
	}
	return mu.Unlock, true
}
