package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
)

func repositoryRolePath(role claim.Role) string {
	return ".legion/roles/" + string(role) + ".md"
}

type repositoryRoles struct {
	tokens      appauth.Tokens
	repos       *repositories
	githubAPI   string
	branches    *defaultBranches
	project     string
	defaultRepo func(ctx context.Context, project string) (string, error)
	log         *slog.Logger
	now         func() time.Time
	wait        func(time.Duration) <-chan time.Time

	mu    sync.Mutex
	kept  map[string]roleFile
	heads map[string]roleBranchHead
}

const roleFileHeadTrust = time.Hour

const roleFileRecheckWait = 3 * time.Second

type roleBranchHead struct {
	commit string
	at     time.Time
	newest string
	heard  time.Time
	past   []string
}

const roleBranchPushMemory = 16

func (h roleBranchHead) trusts(commit string, now time.Time) bool {
	return h.newest != "" && (commit == h.newest || now.Sub(h.heard) >= roleFileHeadTrust)
}

type roleFile struct {
	text   string
	role   prompts.RepositoryRole
	commit string
	skills []api.RepositorySkillFile
	blobs  map[string][]byte
	unsure bool
}

const controllerRoleKey = "the controller"

func newRepositoryRoles(tokens appauth.Tokens, repos *repositories, githubAPI string, branches *defaultBranches, project string,
	defaultRepo func(ctx context.Context, project string) (string, error), now func() time.Time, log *slog.Logger) *repositoryRoles {
	return &repositoryRoles{tokens: tokens, repos: repos, githubAPI: githubAPI, branches: branches, project: project, defaultRepo: defaultRepo,
		log: log, now: now, wait: time.After, kept: map[string]roleFile{}, heads: map[string]roleBranchHead{}}
}

func roleBranchKey(repo, branch string) string {
	return strings.ToLower(repo) + " " + branch
}

func (r *repositoryRoles) pushed(repo, branch, before, after string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo, branch)
	head, held := r.heads[key]
	if !held {
		return
	}
	follows := head.commit != "" && before == head.commit && !commitid.Zero(after)
	switch {
	case head.commit != "" && after == head.commit:
	case follows:
		head.commit, head.at = after, r.now()
	default:
		head.commit = ""
	}
	newer := follows || commitid.Zero(after) || (head.newest != "" && before == head.newest) ||
		(after != head.newest && !slices.Contains(head.past, after))
	if newer {
		head.newest, head.heard = after, r.now()
	}
	if !commitid.Zero(before) && !slices.Contains(head.past, before) {
		head.past = append(head.past, before)
		if len(head.past) > roleBranchPushMemory {
			head.past = head.past[1:]
		}
	}
	r.heads[key] = head
}

func (r *repositoryRoles) knownHead(repo ghrepo.Repository, branch string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo.String(), branch)
	head, held := r.heads[key]
	switch {
	case !held:
		r.heads[key] = roleBranchHead{}
		return ""
	case head.commit == "" || r.now().Sub(head.at) >= roleFileHeadTrust:
		return ""
	}
	return head.commit
}

func (r *repositoryRoles) learnHead(repo ghrepo.Repository, branch, commit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo.String(), branch)
	if head, now := r.heads[key], r.now(); head.trusts(commit, now) {
		head.commit, head.at = commit, now
		r.heads[key] = head
	}
}

func (r *repositoryRoles) headLags(repo ghrepo.Repository, branch, commit string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	head := r.heads[roleBranchKey(repo.String(), branch)]
	return head.newest != "" && !head.trusts(commit, r.now())
}

func (r *repositoryRoles) forgetHead(repo ghrepo.Repository, branch, commit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo.String(), branch)
	if head := r.heads[key]; head.commit == commit {
		head.commit = ""
		r.heads[key] = head
	}
}

func roleFileKey(repo ghrepo.Repository, role claim.Role) string {
	return strings.ToLower(repo.String()) + " " + string(role)
}

func (r *repositoryRoles) read(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error) {
	file, err := r.readFile(ctx, repo, branch, role)
	return file.role, err
}

func (r *repositoryRoles) readFile(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	key := roleFileKey(repo, role)
	head := r.knownHead(repo, branch)
	if kept := r.keptFile(key); head != "" && kept.commit == head {
		r.log.Info("legion launch carries the repository role file it holds at the commit its default branch stands at",
			"repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", head, "skillFiles", len(kept.skills))
		return kept, nil
	}
	file, err := r.fetch(ctx, repo, branch, head, role)
	switch {
	case err == nil:
		r.keep(key, file)
		if head == "" {
			r.learnHead(repo, branch, file.commit)
		}
		r.log.Info("legion launch reads the repository role file at the commit its default branch stands at",
			"repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", file.commit, "skillFiles", len(file.skills))
		return file, nil
	case ctx.Err() != nil:
		return roleFile{}, err
	}
	return r.fallBack(key, repo.String(), role, err)
}

func (r *repositoryRoles) controller(ctx context.Context) (prompts.RepositoryRole, error) {
	file, err := r.controllerFile(ctx)
	return file.role, err
}

func (r *repositoryRoles) controllerRepository(ctx context.Context) (api.ControllerRepository, error) {
	file, err := r.controllerFile(ctx)
	return api.ControllerRepository{Role: file.text, Skills: file.skills}, err
}

func (r *repositoryRoles) controllerSkills() []api.RepositorySkillFile {
	return r.keptFile(controllerRoleKey).skills
}

func (r *repositoryRoles) controllerFile(ctx context.Context) (roleFile, error) {
	repo, branch, err := r.projectRepository(ctx)
	switch {
	case err != nil && ctx.Err() != nil:
		return roleFile{}, err
	case err != nil:
		return r.fallBack(controllerRoleKey, "the default repository of project "+r.project, claim.RoleController, err)
	case repo.IsZero():
		r.keep(controllerRoleKey, roleFile{})
		return roleFile{}, nil
	}
	file, err := r.readFile(ctx, repo, branch, claim.RoleController)
	if err != nil {
		return roleFile{}, err
	}
	r.keep(controllerRoleKey, file)
	return file, nil
}

func (r *repositoryRoles) projectRepository(ctx context.Context) (ghrepo.Repository, string, error) {
	named, err := r.defaultRepo(ctx, r.project)
	if err != nil {
		return ghrepo.Repository{}, "", fmt.Errorf("read the default repository of project %s from Dispatch: %w", r.project, err)
	}
	if named == "" {
		return ghrepo.Repository{}, "", nil
	}
	repo, err := ghrepo.Parse("the default repository of project "+r.project, named)
	if err != nil {
		return ghrepo.Repository{}, "", err
	}
	read, err := r.branches.Named(ctx, repo)
	if err != nil {
		return ghrepo.Repository{}, "", err
	}
	return repo, read.DefaultBranch, nil
}

func (r *repositoryRoles) fetch(ctx context.Context, repo ghrepo.Repository, branch, commit string, role claim.Role) (roleFile, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	served := r.repos.serving(repo)
	lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return roleFile{}, fmt.Errorf("mint the implement App's read token for %s: %w", served.Owner(), err)
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(r.githubAPI, served)}
	held := commit != ""
	if !held {
		if commit, err = r.readCurrentHead(ctx, github, repo, branch); err != nil {
			return roleFile{}, err
		}
	}
	text, err := r.readRoleFileAt(ctx, github, role, commit)
	if held && commitUnknown(err) {
		r.forgetHead(repo, branch, commit)
		if !r.holdsCopy(roleFileKey(repo, role)) {
			if commit, err = readHead(ctx, github, repo, branch); err != nil {
				return roleFile{}, err
			}
			text, err = github.GetRaw(ctx, roleFileAt(role, commit))
		}
	}
	file := roleFile{commit: commit}
	_, is404 := roleFileNotFound(err)
	switch {
	case roleFileMissing(err):
	case commitUnknown(err):
		return roleFile{}, fmt.Errorf("read %s of %s at %s: GitHub answered that it knows no such commit, which may be one it does not serve yet",
			repositoryRolePath(role), repo, commit)
	case is404:
		file.unsure = true
		r.log.Warn("legion launch takes no repository role file, and keeps none, where GitHub's 404 for it says neither that the commit holds no such file nor that GitHub knows no such commit",
			"repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", commit, "err", err)
	case err != nil:
		return roleFile{}, fmt.Errorf("read %s of %s at %s: %w", repositoryRolePath(role), repo, commit, err)
	default:
		if file.role, err = prompts.ParseRepositoryRole(text); err != nil {
			return roleFile{}, fmt.Errorf("read %s of %s at %s: %w", repositoryRolePath(role), repo, commit, err)
		}
		file.text = text
	}
	if role == claim.RoleController {
		kept := r.keptFile(roleFileKey(repo, role))
		if kept.commit == commit {
			file.skills, file.blobs = kept.skills, kept.blobs
		} else if file.skills, file.blobs, err = r.fetchSkills(ctx, github, repo, commit, kept.blobs); err != nil {
			return roleFile{}, err
		}
	}
	return file, nil
}

func (r *repositoryRoles) readCurrentHead(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, error) {
	commit, err := readHead(ctx, github, repo, branch)
	if err != nil || !r.headLags(repo, branch, commit) {
		return commit, err
	}
	if err := r.recheckWait(ctx); err != nil {
		return "", err
	}
	return readHead(ctx, github, repo, branch)
}

func (r *repositoryRoles) readRoleFileAt(ctx context.Context, github githubrest.Client, role claim.Role, commit string) (string, error) {
	text, err := github.GetRaw(ctx, roleFileAt(role, commit))
	if !commitUnknown(err) {
		return text, err
	}
	if err := r.recheckWait(ctx); err != nil {
		return "", err
	}
	return github.GetRaw(ctx, roleFileAt(role, commit))
}

func (r *repositoryRoles) recheckWait(ctx context.Context) error {
	select {
	case <-r.wait(roleFileRecheckWait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func readHead(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, error) {
	var head struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := github.Get(ctx, "/git/ref/heads/"+githubrest.RefPath(branch), &head); err != nil {
		return "", fmt.Errorf("read the commit branch %s of %s stands at: %w", branch, repo, err)
	}
	if head.Object.SHA == "" {
		return "", fmt.Errorf("read the commit branch %s of %s stands at: GitHub named none", branch, repo)
	}
	return head.Object.SHA, nil
}

func roleFileAt(role claim.Role, commit string) string {
	return "/contents/" + repositoryRolePath(role) + "?ref=" + url.QueryEscape(commit)
}

func roleFileNotFound(err error) (message string, notFound bool) {
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusNotFound {
		return "", false
	}
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal([]byte(answer.Body), &body)
	return body.Message, true
}

func roleFileMissing(err error) bool {
	message, notFound := roleFileNotFound(err)
	return notFound && message == "Not Found"
}

func commitUnknown(err error) bool {
	message, notFound := roleFileNotFound(err)
	return notFound && strings.HasPrefix(message, "No commit found for the ref")
}

type gitTree struct {
	Tree []struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	} `json:"tree"`
	Truncated bool `json:"truncated"`
}

func (t gitTree) subtree(name string) (string, bool) {
	for _, entry := range t.Tree {
		if entry.Path == name && entry.Type == "tree" {
			return entry.SHA, true
		}
	}
	return "", false
}

const (
	gitFileMode       = "100644"
	gitExecutableMode = "100755"
)

func (r *repositoryRoles) fetchSkills(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, commit string,
	blobs map[string][]byte) ([]api.RepositorySkillFile, map[string][]byte, error) {
	tree := func(sha, what string, recursive bool) (gitTree, error) {
		path := "/git/trees/" + url.PathEscape(sha)
		if recursive {
			path += "?recursive=1"
		}
		var read gitTree
		if err := github.Get(ctx, path, &read); err != nil {
			return gitTree{}, fmt.Errorf("read the tree of %s of %s at %s: %w", what, repo, commit, err)
		}
		if read.Truncated {
			return gitTree{}, fmt.Errorf("read the tree of %s of %s at %s: GitHub listed only part of it", what, repo, commit)
		}
		return read, nil
	}
	root, err := tree(commit, "the commit", false)
	if err != nil {
		return nil, nil, err
	}
	var files []api.RepositorySkillFile
	read := map[string][]byte{}
	for _, dir := range api.RepositorySkillDirs {
		harnessDir, skillsDir, _ := strings.Cut(dir, "/")
		harness, held := root.subtree(harnessDir)
		if !held {
			continue
		}
		holder, err := tree(harness, harnessDir, false)
		if err != nil {
			return nil, nil, err
		}
		skills, held := holder.subtree(skillsDir)
		if !held {
			continue
		}
		listed, err := tree(skills, dir, true)
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range listed.Tree {
			path := dir + "/" + entry.Path
			switch {
			case entry.Type == "tree":
				continue
			case entry.Type != "blob" || (entry.Mode != gitFileMode && entry.Mode != gitExecutableMode):
				r.log.Warn("legion launch gives the controller no file of a repository skill that is no plain file",
					"repo", repo.String(), "path", path, "mode", entry.Mode, "type", entry.Type, "commit", commit)
				continue
			}
			content, held := read[entry.SHA]
			if !held {
				content, held = blobs[entry.SHA]
			}
			if !held {
				raw, err := github.GetRaw(ctx, "/git/blobs/"+url.PathEscape(entry.SHA))
				if err != nil {
					return nil, nil, fmt.Errorf("read %s of %s at %s: %w", path, repo, commit, err)
				}
				content = []byte(raw)
			}
			read[entry.SHA] = content
			files = append(files, api.RepositorySkillFile{Path: path, Content: content, Executable: entry.Mode == gitExecutableMode})
		}
	}
	return files, read, nil
}

func (r *repositoryRoles) keep(key string, file roleFile) {
	if file.unsure {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kept[key] = file
}

func (r *repositoryRoles) keptFile(key string) roleFile {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.kept[key]
}

func (r *repositoryRoles) holdsCopy(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, held := r.kept[key]
	return held
}

func (r *repositoryRoles) fallBack(key, repository string, role claim.Role, err error) (roleFile, error) {
	r.mu.Lock()
	kept, held := r.kept[key]
	r.mu.Unlock()
	if !held {
		return roleFile{}, fmt.Errorf("read the %s's role file of %s, of which the daemon holds no earlier read: %w", role, repository, err)
	}
	r.log.Warn("legion launch carries the repository role file the daemon last read, since reading it again failed",
		"repo", repository, "role", role, "path", repositoryRolePath(role), "commit", kept.commit, "error", err)
	return kept, nil
}
