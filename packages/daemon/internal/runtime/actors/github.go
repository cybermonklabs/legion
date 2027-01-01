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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// GitHubCredentials mint the gh configuration a role's slot is given, as the Agent Sandbox
// runtime's GitHubBundles and ControllerCredential do: an issue role's from the role's App for its
// issue and repository, and the controller's from the controller's App.
type GitHubCredentials interface {
	Role(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error)
	Controller(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error)
}

const gitHubRefreshInterval = time.Minute

type gitHubSlot struct {
	owner string
	slot  claim.Agent
}

type slotGitHub struct {
	actor string
	token claim.Token
	role  claim.Role
	owner string
	files map[string]string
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

func (r *Runtime) launchGitHub(ctx context.Context, kind OwnerKind, key string, owner Owner, slot claim.Agent,
	spec runtime.SpawnSpec, session *launcherconn.Session) (slotGitHub, error) {
	if r.github == nil {
		return slotGitHub{}, nil
	}
	at := gitHubSlot{owner: key, slot: slot}
	held, _ := r.heldGitHub(at, owner.UID)
	bundle, err := r.slotBundle(ctx, kind, spec.Issue, spec.Role, spec.Repository, held.owner)
	if err != nil {
		return slotGitHub{}, err
	}
	wrote := slotGitHub{actor: owner.UID, token: spec.Claim, role: spec.Role, owner: bundle.Default, files: gitHubFiles(bundle)}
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
		last, ok := held[at]
		if !ok || last.owner == "" || last.actor != session.PodUID || last.token != session.Token {
			continue
		}
		if state, connected := r.launchers.State(session.Token, session.PodUID); !connected || state.Child == nil {
			continue
		}
		if err := r.refreshSlotGitHub(ctx, kind, at, last, session); err != nil && ctx.Err() == nil {
			r.log.Warn("actor runtime: the running role did not receive its refreshed gh files", "claim", session.Token, "actor", session.PodUID, "error", err)
		}
	}
}

func (r *Runtime) refreshSlotGitHub(ctx context.Context, kind OwnerKind, at gitHubSlot, last slotGitHub, session *launcherconn.Session) error {
	unlock, ok := r.tryLock(at.owner)
	if !ok {
		return nil
	}
	defer unlock()
	if current, ok := r.heldGitHub(at, last.actor); !ok || current.token != last.token {
		return nil
	}
	var repo ghrepo.Repository
	if kind == OwnerIssue {
		r.mu.Lock()
		repo = r.repos[at.owner]
		r.mu.Unlock()
	}
	refreshing, cancel := context.WithTimeout(ctx, gitHubRefreshInterval)
	defer cancel()
	bundle, err := r.slotBundle(refreshing, kind, at.owner, last.role, repo, last.owner)
	if err != nil {
		return err
	}
	wrote := slotGitHub{actor: last.actor, token: last.token, role: last.role, owner: last.owner, files: gitHubFiles(bundle)}
	if len(wrote.files) == 0 {
		return nil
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
