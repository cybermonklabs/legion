package daemon

import (
	"bytes"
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

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
)

const repositoryRolesDir = ".legion/roles"
const repositoryRoleHeadMaxAge = 30 * time.Minute

func repositoryRolePath(role claim.Role) string {
	return repositoryRolesDir + "/" + string(role) + ".md"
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

	mu       sync.Mutex
	kept     map[string]roleFile
	listings map[repositoryRoleBranch]roleListing
	heads    map[repositoryRoleBranch]*repositoryRoleHead
	pushes   map[repositoryRoleBranch]repositoryCacheEvent
	pushed   map[repositoryRoleBranch]repositoryRolePush
}

type repositoryRoleBranch struct {
	repo   string
	branch string
}

type repositoryRoleHead struct {
	done        chan struct{}
	commit      string
	expires     time.Time
	err         error
	provisional bool
	span        repositoryCacheSpan
}

// repositoryRolePush is a push GitHub reported for one branch: it moved the branch from before to
// commit. commit is empty where the push deleted the branch, and before where it made the branch.
type repositoryRolePush struct {
	repositoryCacheChange
	commit string
	before string
}

func (p repositoryRolePush) supersedes(commit string, span repositoryCacheSpan) bool {
	return span.supersededBy(p.at, commit == p.commit, p.before != "" && commit == p.before)
}

type roleListing struct {
	commit string
	names  []claim.Role
	sizes  map[claim.Role]int
	full   bool
	unsure bool
}

const roleFileRecheckWait = 3 * time.Second

type roleFile struct {
	text     string
	role     prompts.RepositoryRole
	commit   string
	skills   []api.RepositorySkillFile
	blobs    map[string][]byte
	unsure   bool
	tooLarge bool
}

const controllerRoleKey = "the controller"

func newRepositoryRoles(tokens appauth.Tokens, repos *repositories, githubAPI string, branches *defaultBranches, project string,
	defaultRepo func(ctx context.Context, project string) (string, error), now func() time.Time, log *slog.Logger) *repositoryRoles {
	return &repositoryRoles{tokens: tokens, repos: repos, githubAPI: githubAPI, branches: branches, project: project, defaultRepo: defaultRepo,
		log: log, now: now, wait: time.After, kept: map[string]roleFile{}, listings: map[repositoryRoleBranch]roleListing{},
		heads: map[repositoryRoleBranch]*repositoryRoleHead{}, pushes: map[repositoryRoleBranch]repositoryCacheEvent{},
		pushed: map[repositoryRoleBranch]repositoryRolePush{}}
}

func (r *repositoryRoles) branchKey(repo ghrepo.Repository, branch string) repositoryRoleBranch {
	return repositoryRoleBranch{repo: strings.ToLower(r.repos.serving(repo).String()), branch: branch}
}

func (b repositoryRoleBranch) fileKey(role claim.Role) string {
	return b.repo + " " + b.branch + " " + string(role)
}

func (r *repositoryRoles) head(ctx context.Context, repo ghrepo.Repository, key repositoryRoleBranch) (string, error) {
	r.mu.Lock()
	started := r.now()
	kept := r.heads[key]
	if kept != nil {
		if kept.done != nil && kept.expires.IsZero() {
			r.mu.Unlock()
			select {
			case <-kept.done:
				return kept.commit, kept.err
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		if started.Before(kept.expires) {
			r.mu.Unlock()
			return kept.commit, nil
		}
	}
	event := r.pushes[key]
	loading := &repositoryRoleHead{done: make(chan struct{})}
	r.heads[key] = loading
	r.mu.Unlock()

	github, err := r.readClient(ctx, repo)
	var commit string
	if err == nil {
		commit, err = readHead(ctx, github, repo, key.branch)
	}
	r.mu.Lock()
	now := r.now()
	loading.span = repositoryCacheReadSpan(started, now)
	push, pushed := r.pushed[key]
	switch {
	case !pushed || err != nil:
		loading.provisional = event.needsRecheck(started, commit)
	case push.commit != "" && push.supersedes(commit, loading.span):
		commit, loading.span = push.commit, repositoryCacheEventSpan(push.at)
	case commit != push.commit:
		loading.provisional = event.needsRecheck(started, commit)
	}
	loading.commit, loading.err = commit, err
	loading.expires = now.Add(repositoryRoleHeadMaxAge)
	if loading.provisional {
		loading.expires = now.Add(repositoryCacheRecheckWait)
	}
	if err != nil && r.heads[key] == loading {
		delete(r.heads, key)
	}
	close(loading.done)
	r.mu.Unlock()
	return commit, err
}

func (r *repositoryRoles) invalidateHead(repo ghrepo.Repository, branch string) {
	key := repositoryRoleBranch{repo: strings.ToLower(repo.String()), branch: branch}
	r.mu.Lock()
	now := r.now()
	pruneRepositoryCacheEvents(r.pushes, now)
	event := repositoryCacheEvent{until: now.Add(repositoryCacheEventWindow)}
	if kept := r.heads[key]; kept != nil && !kept.expires.IsZero() && !kept.provisional {
		event.previous = kept.commit
	}
	r.pushes[key] = event
	delete(r.heads, key)
	r.mu.Unlock()
}

// holdsHead reports whether the daemon keeps or is reading the head of branch, so that a change of
// it is worth asking Dispatch about.
func (r *repositoryRoles) holdsHead(repo ghrepo.Repository, branch string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.heads[repositoryRoleBranch{repo: strings.ToLower(repo.String()), branch: branch}] != nil
}

// pushedHead records a push of branch, which GitHub's webhook reported, so that no GitHub read is
// needed to learn its commit. The push replaces a kept head it supersedes or the notice of it left
// unknown, and is kept a while for a read in flight. A deleted branch is kept by no head: its next
// read fails at GitHub as before.
func (r *repositoryRoles) pushedHead(repo ghrepo.Repository, branch string, push repositoryRolePush) {
	key := repositoryRoleBranch{repo: strings.ToLower(repo.String()), branch: branch}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	pruneRepositoryCacheChanges(r.pushed, now)
	if last, ok := r.pushed[key]; ok && !push.after(last.repositoryCacheChange) {
		return
	}
	push.until = now.Add(repositoryCacheEventWindow)
	r.pushed[key] = push
	kept := r.heads[key]
	switch {
	case kept != nil && kept.expires.IsZero():
	case push.commit == "":
		if kept != nil && push.supersedes(kept.commit, kept.span) {
			delete(r.heads, key)
		}
	case kept == nil:
		r.heads[key] = &repositoryRoleHead{commit: push.commit, expires: now.Add(repositoryRoleHeadMaxAge), span: repositoryCacheEventSpan(push.at)}
	case kept.provisional && kept.commit == push.commit, push.supersedes(kept.commit, kept.span):
		expires := kept.expires
		if kept.provisional {
			expires = now.Add(repositoryRoleHeadMaxAge)
		}
		r.heads[key] = &repositoryRoleHead{commit: push.commit, expires: expires, span: repositoryCacheEventSpan(push.at)}
	}
}

func (r *repositoryRoles) read(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error) {
	file, err := r.readFile(ctx, repo, branch, role)
	return file.role, err
}

func (r *repositoryRoles) definitions(ctx context.Context, repo ghrepo.Repository, branch string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	key := r.branchKey(repo, branch)
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = repositoryRolePath(claim.Role(name))
	}
	commit, err := r.head(ctx, repo, key)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s of %s: %w", strings.Join(paths, ", "), repo, err)
	}
	listing, err := r.listRoleFilesAt(ctx, repo, key, commit)
	switch {
	case err != nil:
		return nil, nil, fmt.Errorf("read %s of %s: %w", strings.Join(paths, ", "), repo, err)
	case listing.unsure:
		return nil, nil, fmt.Errorf("read %s of %s at %s: GitHub's 404 for %s says neither that the commit holds no such directory nor that GitHub knows no such commit",
			strings.Join(paths, ", "), repo, commit, repositoryRolesDir)
	}
	var defined []stepplan.PlanRole
	refused := map[string]stepplan.Refusal{}
	for _, name := range names {
		role := claim.Role(name)
		size, listed := listing.sizes[role]
		switch {
		case !listed && !listing.full:
			continue
		case size > prompts.MostRoleFileBytes:
			refused[name] = stepplan.Refusal{Reason: fmt.Sprintf("%s of %s at %s defines no role: it is %d bytes, more than the %d a role file may hold.",
				repositoryRolePath(role), repo, commit, size, prompts.MostRoleFileBytes)}
			continue
		}
		file, err := r.readCurrentAt(ctx, repo, key, role, commit)
		switch {
		case err != nil:
			return nil, nil, err
		case file.unsure:
			return nil, nil, fmt.Errorf("read %s of %s at %s: GitHub's 404 says neither that the commit holds no such file nor that GitHub knows no such commit",
				repositoryRolePath(role), repo, commit)
		case file.tooLarge:
			refused[name] = stepplan.Refusal{Reason: fmt.Sprintf("%s of %s at %s defines no role: %v.", repositoryRolePath(role), repo, commit, errRoleFileTooLarge)}
			continue
		case file.text == "":
			continue
		}
		definition, err := prompts.ParseRepositoryRoleDefinition(name, file.text)
		if err != nil {
			refused[name] = stepplan.Refusal{Reason: fmt.Sprintf("%s of %s at %s defines no role: %v.", repositoryRolePath(role), repo, commit, err)}
			continue
		}
		defined = append(defined, definition)
	}
	return defined, refused, nil
}

func (r *repositoryRoles) readClient(ctx context.Context, repo ghrepo.Repository) (githubrest.Client, error) {
	served := r.repos.serving(repo)
	lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return githubrest.Client{}, fmt.Errorf("mint the implement App's read token for %s: %w", served.Owner(), err)
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(r.githubAPI, served)}, nil
}

func (w *workflowRuntime) repositoryRoleDefinitions() func(ctx context.Context, issue string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
	return func(ctx context.Context, issue string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
		repo, branch, err := w.issueRepository(ctx, issue)
		if err != nil {
			return nil, nil, err
		}
		return w.roleFiles.definitions(ctx, repo, branch, names)
	}
}

func (r *repositoryRoles) definedRoles(ctx context.Context, repo ghrepo.Repository, branch string) ([]stepplan.PlanRole, error) {
	listing, err := r.definedRoleListing(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	roles := make([]stepplan.PlanRole, 0, len(listing.names))
	for _, name := range listing.names {
		if size := listing.sizes[name]; size > prompts.MostRoleFileBytes {
			r.log.Warn("legion launch tells an owner no role of a repository role file over the bound",
				"repo", repo.String(), "path", repositoryRolePath(name), "commit", listing.commit, "bytes", size, "bound", prompts.MostRoleFileBytes)
			continue
		}
		file, err := r.readFile(ctx, repo, branch, name)
		if err != nil {
			return nil, err
		}
		if file.text == "" && !file.tooLarge {
			continue
		}
		var role stepplan.PlanRole
		if file.tooLarge {
			err = errRoleFileTooLarge
		} else {
			role, err = prompts.ParseRepositoryRoleDefinition(string(name), file.text)
		}
		if err != nil {
			r.log.Warn("legion launch tells an owner no role of a repository role file that defines none",
				"repo", repo.String(), "path", repositoryRolePath(name), "commit", file.commit, "err", err)
			continue
		}
		roles = append(roles, role)
	}
	return roles, nil
}

func (r *repositoryRoles) definedRoleListing(ctx context.Context, repo ghrepo.Repository, branch string) (roleListing, error) {
	key := r.branchKey(repo, branch)
	r.mu.Lock()
	kept, held := r.listings[key]
	r.mu.Unlock()
	listing, err := r.listRoleFiles(ctx, repo, key)
	if err != nil {
		if !held || ctx.Err() != nil {
			return roleListing{}, fmt.Errorf("list the role files of %s: %w", repo, err)
		}
		r.log.Warn("legion launch tells an owner the roles of the role files it last listed, where GitHub refuses the listing",
			"repo", repo.String(), "branch", branch, "commit", kept.commit, "err", err)
		return kept, nil
	}
	return listing, nil
}

func (r *repositoryRoles) listRoleFiles(ctx context.Context, repo ghrepo.Repository, key repositoryRoleBranch) (roleListing, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	commit, err := r.head(ctx, repo, key)
	if err != nil {
		return roleListing{}, err
	}
	return r.listRoleFilesAt(ctx, repo, key, commit)
}

func (r *repositoryRoles) listRoleFilesAt(ctx context.Context, repo ghrepo.Repository, key repositoryRoleBranch, commit string) (roleListing, error) {
	r.mu.Lock()
	kept := r.listings[key]
	r.mu.Unlock()
	if kept.commit == commit {
		return kept, nil
	}
	github, err := r.readClient(ctx, repo)
	if err != nil {
		return roleListing{}, err
	}
	listing, err := r.fetchRoleListing(ctx, github, repo, commit)
	if err == nil && !listing.unsure {
		r.mu.Lock()
		if head := r.heads[key]; head != nil && head.commit == commit {
			r.listings[key] = listing
		}
		r.mu.Unlock()
	}
	return listing, err
}

const mostListedEntries = 1000

func (r *repositoryRoles) fetchRoleListing(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, commit string) (roleListing, error) {
	listing := roleListing{commit: commit, sizes: map[claim.Role]int{}}
	var answer json.RawMessage
	dir := "/contents/" + repositoryRolesDir + "?ref=" + url.QueryEscape(commit)
	err := github.Get(ctx, dir, &answer)
	if commitUnknown(err) {
		if err := r.recheckWait(ctx); err != nil {
			return roleListing{}, err
		}
		err = github.Get(ctx, dir, &answer)
	}
	_, is404 := roleFileNotFound(err)
	switch {
	case roleFileMissing(err):
		return listing, nil
	case commitUnknown(err):
		return roleListing{}, fmt.Errorf("list %s of %s at %s: GitHub answered that it knows no such commit, which may be one it does not serve yet",
			repositoryRolesDir, repo, commit)
	case is404:
		listing.unsure = true
		return listing, nil
	case err != nil:
		return roleListing{}, fmt.Errorf("list %s of %s at %s: %w", repositoryRolesDir, repo, commit, err)
	}
	if trimmed := bytes.TrimSpace(answer); len(trimmed) == 0 || trimmed[0] != '[' {
		return listing, nil
	}
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Size int    `json:"size"`
	}
	if err := json.Unmarshal(answer, &entries); err != nil {
		return roleListing{}, fmt.Errorf("list %s of %s at %s: %w", repositoryRolesDir, repo, commit, err)
	}
	listing.full = len(entries) >= mostListedEntries
	for _, entry := range entries {
		name, isFile := strings.CutSuffix(entry.Name, ".md")
		if (entry.Type != "file" && entry.Type != "symlink") || !isFile || !claim.IsRoleName(name) || stepplan.IsLegionName(name) {
			continue
		}
		listing.names = append(listing.names, claim.Role(name))
		listing.sizes[claim.Role(name)] = entry.Size
	}
	slices.Sort(listing.names)
	return listing, nil
}

func (r *repositoryRoles) readFile(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	file, err := r.readCurrent(ctx, repo, branch, role)
	if err == nil || ctx.Err() != nil {
		return file, err
	}
	return r.fallBack(r.branchKey(repo, branch).fileKey(role), repo.String(), role, err)
}

func (r *repositoryRoles) readCurrent(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	key := r.branchKey(repo, branch)
	commit, err := r.head(ctx, repo, key)
	if err != nil {
		return roleFile{}, err
	}
	return r.readCurrentAt(ctx, repo, key, role, commit)
}

func (r *repositoryRoles) readCurrentAt(ctx context.Context, repo ghrepo.Repository, branch repositoryRoleBranch, role claim.Role, commit string) (roleFile, error) {
	key := branch.fileKey(role)
	kept := r.keptFile(key)
	if kept.commit == commit {
		return kept, nil
	}
	file, err := r.fetch(ctx, repo, role, commit, kept)
	if err != nil {
		return roleFile{}, err
	}
	if !file.unsure {
		r.mu.Lock()
		if head := r.heads[branch]; head != nil && head.commit == commit {
			r.kept[key] = file
		}
		r.mu.Unlock()
	}
	r.log.Info("legion launch reads the repository role file at the commit its default branch stands at",
		"repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", file.commit, "skillFiles", len(file.skills))
	return file, nil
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

func (r *repositoryRoles) fetch(ctx context.Context, repo ghrepo.Repository, role claim.Role, commit string, kept roleFile) (roleFile, error) {
	github, err := r.readClient(ctx, repo)
	if err != nil {
		return roleFile{}, err
	}
	text, err := r.readRoleFileAt(ctx, github, role, commit)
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
	case errors.Is(err, errRoleFileTooLarge):
		file.tooLarge = true
	case err != nil:
		return roleFile{}, fmt.Errorf("read %s of %s at %s: %w", repositoryRolePath(role), repo, commit, err)
	default:
		if stepplan.IsLegionName(string(role)) {
			if file.role, err = prompts.ParseRepositoryRole(text); err != nil {
				return roleFile{}, fmt.Errorf("read %s of %s at %s: %w", repositoryRolePath(role), repo, commit, err)
			}
		}
		file.text = text
	}
	if role == claim.RoleController {
		if file.skills, file.blobs, err = r.fetchSkills(ctx, github, repo, commit, kept.blobs); err != nil {
			return roleFile{}, err
		}
	}
	return file, nil
}

func (r *repositoryRoles) readRoleFileAt(ctx context.Context, github githubrest.Client, role claim.Role, commit string) (string, error) {
	text, err := rawRoleFileAt(ctx, github, role, commit)
	if !commitUnknown(err) {
		return text, err
	}
	if err := r.recheckWait(ctx); err != nil {
		return "", err
	}
	return rawRoleFileAt(ctx, github, role, commit)
}

var errRoleFileTooLarge = fmt.Errorf("it is at least %d bytes, more than the %d a role file may hold",
	prompts.MostRoleFileBytes+1, prompts.MostRoleFileBytes)

func rawRoleFileAt(ctx context.Context, github githubrest.Client, role claim.Role, commit string) (string, error) {
	path := roleFileAt(role, commit)
	if stepplan.IsLegionName(string(role)) {
		return github.GetRaw(ctx, path)
	}
	text, err := github.GetRawBounded(ctx, path, prompts.MostRoleFileBytes)
	if errors.Is(err, githubrest.ErrRawTooLarge) {
		return "", errRoleFileTooLarge
	}
	return text, err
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
