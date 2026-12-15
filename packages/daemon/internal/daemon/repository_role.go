package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
)

// repositoryRolePath is where a repository keeps its role file for role, `.legion/roles/<role>.md`:
// it is named for the role alone, so a tree's root architect and a child's architect read one file.
func repositoryRolePath(role claim.Role) string {
	return ".legion/roles/" + string(role) + ".md"
}

// repositoryRoles reads a repository's role file (repositoryRolePath), which each launch composes
// with Legion's own role text as the file's front matter says (prompts.ParseRepositoryRole;
// specs.repositoryRole, runtime.PromptParts.RepositoryRole): a
// worker's from its issue's repository at the default branch the issue's record names (read), and
// the controller's from its project's default repository at that repository's default branch
// (controller), with the skills that repository holds for an agent's harness at the same commit
// (api.RepositorySkillDirs), since the controller works no checkout to find them in. Each read asks
// GitHub, as the implement App with a read token for the owner GitHub holds the repository under
// now (repositories.serving), first for the commit the branch stands at (/git/ref/heads/<branch>),
// since no record of the branch's pushes proves that it has not moved, conditionally on GitHub's
// last answer for that branch (refs); and then for the file's own bytes at that commit
// (githubrest.Client.GetRaw), never at the branch, which could move between the two reads. A
// commit's file never changes, so a read at a commit the last good copy (below) or one of GitHub's
// latest answers for the file (texts) was read at asks GitHub for no file, and reads of one file at
// one commit that overlap share one (reading). A 404 is no file, and adds nothing. A role file is
// never read at an issue's branch, so a change cannot set the rules it is reviewed by. Each read
// logs one INFO line naming the repository, the role, the path and the commit, so what a launch
// was given can be told from the log.
//
// Every answer GitHub gives is kept, in memory, as the last good copy of that repository's file
// for that role, with the commit it was read at, a missing file's among them, and the controller's
// with its skills. A read that fails in any other way — the mint, any call, GitHub's refusal or its
// rate limit — is answered from that copy, and the daemon logs one WARN naming the repository, the
// role, the path, the copy's commit and the error, as it does for an instructions file that no
// longer reads (instructionsCopies.refresh). So is a file GitHub answered whose front matter
// prompts.ParseRepositoryRole refuses, such as one naming a mode that is neither overlay nor
// replace: no launch reads a file as other than its writer meant. With no copy kept the read
// fails, naming the repository and the role, and so does the launch, which the supervisor retries
// after its backoff. A read whose context ended is that end and never a fallback.
type repositoryRoles struct {
	tokens    appauth.Tokens
	repos     *repositories
	githubAPI string
	branches  *defaultBranches
	// project is the daemon's project, and defaultRepo its default repository as Dispatch lists it,
	// "" for none (dispatch.HTTPClient.ProjectDefaultRepo).
	project     string
	defaultRepo func(ctx context.Context, project string) (string, error)
	log         *slog.Logger

	mu sync.Mutex
	// kept is the last file GitHub answered for each repository's role file, by its lowercased
	// repository and its role (roleFileKey), with no text for a file GitHub answered missing; and,
	// under controllerRoleKey, the controller's last answer.
	kept map[string]roleFile
	// texts is GitHub's answers for each repository's role file (roleFileKey) at the last
	// roleCommitsKept commits it was read at, the one read most recently first, each kept as GitHub
	// gives it, so a read whose skills fail after it still keeps it, and none replaces kept.
	texts map[string][]roleText
	// reading is each read of a role file at a commit not ended yet (atCommit), by roleFileKey and
	// commit.
	reading map[string]*roleRead
	// skillWork is, for each repository's controller file (roleFileKey), the blobs the last failed
	// read of its skills had in hand, each GitHub's answer, and where it read them: a read again there
	// takes them rather than asking again, and a read that succeeds drops them, its blobs going to
	// kept. Each holds at most one read's skills, which never stand as a skill set of their own.
	skillWork map[string]skillWork
	// refs is what the conditional reads of branches' heads keep (githubrest.ETags, fetch): GitHub
	// answers a head that has not moved 304, which costs the installation none of its rate limit.
	refs *githubrest.ETags
}

// roleRefBytes bounds the answers refs keeps: GitHub answers a branch's head in a few hundred
// bytes, so this holds thousands of branches.
const roleRefBytes = 1 << 20

// roleCommitsKept is how many commits texts keeps each role file at: a branch that a revert or a
// forced push moves back to a commit it stood at shortly before reads its files there again.
const roleCommitsKept = 4

// roleText is GitHub's answer for a role file at commit: its bytes, or missing for a 404.
type roleText struct {
	commit, text string
	missing      bool
}

// roleRead is a read of a role file at a commit that others overlapping it wait for (atCommit):
// done closes once it has ended with file and err; ended says it ended with its own caller's
// context, which answers no other caller.
type roleRead struct {
	done  chan struct{}
	file  roleFile
	err   error
	ended bool
}

// skillWork is the blobs a failed read of a repository's skills had in hand (fetchSkills), by sha,
// and at, where it read them: its client's Scope, its repository's API address and the commit.
type skillWork struct {
	at    string
	blobs map[string][]byte
}

// roleFile is one answer for a repository's role file: its text, front matter included, "" for a
// file GitHub answered 404 for; the role a launch composes of it (prompts.ParseRepositoryRole); the
// commit of the branch it was read at, "" for the answer of a project with no default repository,
// which read nothing; and, for the controller's alone, the files of its repository's skill
// directories at that commit and each blob it read, by its sha, which a read at another commit
// takes for each blob of a sha it holds.
type roleFile struct {
	text   string
	role   prompts.RepositoryRole
	commit string
	skills []api.RepositorySkillFile
	blobs  map[string][]byte
}

// controllerRoleKey keeps the controller's last answer (repositoryRoles.controllerFile): the reads
// of its project's default repository and that repository's default branch come before any read
// of a file, so the copy a failure of one of those falls back to is not one repository's.
const controllerRoleKey = "the controller"

// newRepositoryRoles is the reader of role files under githubAPI, GitHub's REST root ("" is
// https://api.github.com), minting through tokens for the repository repos serves each one under,
// the controller's default branch read through branches and its repository through defaultRepo
// for project.
func newRepositoryRoles(tokens appauth.Tokens, repos *repositories, githubAPI string, branches *defaultBranches, project string,
	defaultRepo func(ctx context.Context, project string) (string, error), log *slog.Logger) *repositoryRoles {
	return &repositoryRoles{tokens: tokens, repos: repos, githubAPI: githubAPI, branches: branches, project: project, defaultRepo: defaultRepo,
		log: log, kept: map[string]roleFile{}, texts: map[string][]roleText{}, reading: map[string]*roleRead{},
		skillWork: map[string]skillWork{}, refs: githubrest.NewETags(roleRefBytes)}
}

// roleFileKey is the key kept, texts and reading hold repo's role file for role under.
func roleFileKey(repo ghrepo.Repository, role claim.Role) string {
	return strings.ToLower(repo.String()) + " " + string(role)
}

// read is the role a launch composes of repo's role file for role at the commit branch stands at:
// specs.roleFile, at a worker's launch, given the issue's repository and the default branch its
// record names.
func (r *repositoryRoles) read(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error) {
	file, err := r.readFile(ctx, repo, branch, role)
	return file.role, err
}

// readFile is read's answer with the commit it was read at: GitHub's, logged, or the copy kept from
// an earlier read where GitHub's read fails (fallBack).
func (r *repositoryRoles) readFile(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	key := roleFileKey(repo, role)
	file, err := r.fetch(ctx, repo, branch, role)
	switch {
	case err == nil:
		r.log.Info("legion launch reads the repository role file at the commit its default branch stands at",
			"repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", file.commit, "skillFiles", len(file.skills))
		return file, nil
	case ctx.Err() != nil:
		return roleFile{}, err
	}
	return r.fallBack(key, repo.String(), role, err)
}

// controller is the role the controller composes of its role file: specs.controllerRoleFile
// (controllerFile).
func (r *repositoryRoles) controller(ctx context.Context) (prompts.RepositoryRole, error) {
	file, err := r.controllerFile(ctx)
	return file.role, err
}

// controllerRepository is the controller's role file, front matter included, and its repository's
// skills (controllerFile): the controller secret's answer to `legion controller start`
// (api.Options.ControllerRepository).
func (r *repositoryRoles) controllerRepository(ctx context.Context) (api.ControllerRepository, error) {
	file, err := r.controllerFile(ctx)
	return api.ControllerRepository{Role: file.text, Skills: file.skills}, err
}

// controllerSkills are the skills of the controller's last answer (controllerFile), with no read of
// GitHub: what the registration of the daemon's own controller answers
// (api.Options.ControllerSkills), its launch having read them with its role file.
func (r *repositoryRoles) controllerSkills() []api.RepositorySkillFile {
	return r.keptFile(controllerRoleKey).skills
}

// controllerFile is the controller's role file and its repository's skills. They are those of the
// project's default repository as Dispatch lists it, at the commit that repository's default
// branch as GitHub names it (defaultBranches.Named) stands at, and none for a project with no
// default repository, which reads nothing of GitHub. A failed read of Dispatch's list or of the
// default branch is answered from the controller's last answer, as readFile answers a failed read
// of a file.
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

// projectRepository is the project's default repository and its default branch, the zero
// repository for a project with none.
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

// fetch is GitHub's answer for repo's role file for role at the commit branch stands at: that
// commit first (/git/ref/heads/<branch>, as ghbranch reads a branch's head, conditional on what
// refs kept), then the file at it (atCommit).
func (r *repositoryRoles) fetch(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	served := r.repos.serving(repo)
	lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return roleFile{}, fmt.Errorf("mint the implement App's read token for %s: %w", served.Owner(), err)
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(r.githubAPI, served), Scope: roleFileScope(served)}
	var head struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := github.WithETags(r.refs).Get(ctx, "/git/ref/heads/"+ghbranch.RefPath(branch), &head); err != nil {
		return roleFile{}, fmt.Errorf("read the commit branch %s of %s stands at: %w", branch, repo, err)
	}
	commit := head.Object.SHA
	if commit == "" {
		return roleFile{}, fmt.Errorf("read the commit branch %s of %s stands at: GitHub named none", branch, repo)
	}
	return r.atCommit(ctx, github, repo, role, commit)
}

// atCommit is repo's role file for role at commit: the last good copy (kept) where it was read at
// commit; else the answer of the read of it at commit in flight, which a read that overlaps waits
// for, unless that read ended with its own caller's context, when the waiter reads again; else
// readAt's, kept as the last good copy before the read ends, so no read after it asks again. A
// caller whose context ends stops waiting with that end.
func (r *repositoryRoles) atCommit(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, role claim.Role, commit string) (roleFile, error) {
	key := roleFileKey(repo, role)
	for {
		r.mu.Lock()
		kept := r.kept[key]
		if kept.commit == commit {
			r.mu.Unlock()
			return kept, nil
		}
		reading, overlaps := r.reading[key+" "+commit]
		if !overlaps {
			reading = &roleRead{done: make(chan struct{})}
			r.reading[key+" "+commit] = reading
			r.mu.Unlock()
			file, err := r.readAt(ctx, github, repo, role, commit, kept.blobs)
			r.mu.Lock()
			if err == nil {
				r.kept[key] = file
			}
			reading.file, reading.err, reading.ended = file, err, err != nil && ctx.Err() != nil
			delete(r.reading, key+" "+commit)
			r.mu.Unlock()
			close(reading.done)
			return file, err
		}
		r.mu.Unlock()
		select {
		case <-reading.done:
		case <-ctx.Done():
			return roleFile{}, ctx.Err()
		}
		if !reading.ended {
			return reading.file, reading.err
		}
	}
}

// readAt is GitHub's answer for repo's role file for role at commit: texts' answer for it there,
// else GitHub's, kept in texts as it comes, with no text for a 404, read as a launch composes it
// (prompts.ParseRepositoryRole), whose refusal fails the read; and, for the controller, its
// repository's skills at commit (fetchSkills), taking each blob of blobs and each the last failed
// read of them at commit had in hand under the same scope and address (skillWork).
func (r *repositoryRoles) readAt(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, role claim.Role, commit string,
	blobs map[string][]byte) (roleFile, error) {
	key, path := roleFileKey(repo, role), repositoryRolePath(role)
	answer, held := r.textAt(key, commit)
	if !held {
		text, err := github.GetRaw(ctx, "/contents/"+path+"?ref="+url.QueryEscape(commit))
		var refusal *githubrest.Answer
		switch {
		case errors.As(err, &refusal) && refusal.Status == http.StatusNotFound:
			answer = roleText{commit: commit, missing: true}
		case err != nil:
			return roleFile{}, fmt.Errorf("read %s of %s at %s: %w", path, repo, commit, err)
		default:
			answer = roleText{commit: commit, text: text}
		}
		r.keepText(key, answer)
	}
	file := roleFile{commit: commit}
	var err error
	if !answer.missing {
		if file.role, err = prompts.ParseRepositoryRole(answer.text); err != nil {
			return roleFile{}, fmt.Errorf("read %s of %s at %s: %w", path, repo, commit, err)
		}
		file.text = answer.text
	}
	if role == claim.RoleController {
		at := github.Scope + " " + github.API + " " + commit
		file.skills, file.blobs, err = r.fetchSkills(ctx, github, repo, commit, r.skillBlobs(key, at, blobs))
		r.keepSkillWork(key, at, file.blobs, err)
		if err != nil {
			return roleFile{}, err
		}
	}
	return file, nil
}

// skillBlobs is blobs and, where the last failed read of key's skills was at at, each blob it had in
// hand.
func (r *repositoryRoles) skillBlobs(key, at string, blobs map[string][]byte) map[string][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	work, held := r.skillWork[key]
	if !held || work.at != at {
		return blobs
	}
	both := maps.Clone(work.blobs)
	maps.Copy(both, blobs)
	return both
}

// keepSkillWork drops key's skillWork once a read of its skills succeeds, and where one fails with
// err keeps read, the blobs it had in hand at at, beside those a failed read there kept before.
func (r *repositoryRoles) keepSkillWork(key, at string, read map[string][]byte, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	work, held := r.skillWork[key]
	switch {
	case err == nil:
		delete(r.skillWork, key)
	case held && work.at == at:
		maps.Copy(work.blobs, read)
	case len(read) > 0:
		r.skillWork[key] = skillWork{at: at, blobs: read}
	}
}

// textAt is texts' answer for key's file at commit, and whether it holds one, which becomes the one
// read most recently.
func (r *repositoryRoles) textAt(key, commit string) (roleText, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, answer := range r.texts[key] {
		if answer.commit == commit {
			r.putText(key, answer)
			return answer, true
		}
	}
	return roleText{}, false
}

// keepText keeps answer in texts as key's file at its commit (putText).
func (r *repositoryRoles) keepText(key string, answer roleText) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.putText(key, answer)
}

// putText puts answer first among texts' answers for key, in place of any other at its commit,
// keeping at most roleCommitsKept, under r.mu.
func (r *repositoryRoles) putText(key string, answer roleText) {
	texts := []roleText{answer}
	for _, held := range r.texts[key] {
		if held.commit != answer.commit && len(texts) < roleCommitsKept {
			texts = append(texts, held)
		}
	}
	r.texts[key] = texts
}

// roleFileScope is the Scope of the client fetch reads repository's role file with
// (githubrest.Client.Scope): the implement App, its read permissions and repository's owner, as
// implementScope is that App's write client's, so a conditional read of a branch's head is never
// answered from another token's.
func roleFileScope(repository ghrepo.Repository) string {
	return "implement read " + strings.ToLower(repository.Owner())
}

// gitTree is GitHub's answer for a tree (/git/trees/<sha>): each entry's path under the tree, its
// mode, its type and its object's sha, and whether GitHub listed fewer entries than the tree holds.
type gitTree struct {
	Tree []struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	} `json:"tree"`
	Truncated bool `json:"truncated"`
}

// subtree is the sha of the tree t holds at name, and whether it holds one.
func (t gitTree) subtree(name string) (string, bool) {
	for _, entry := range t.Tree {
		if entry.Path == name && entry.Type == "tree" {
			return entry.SHA, true
		}
	}
	return "", false
}

// Git's modes of a file: one git checks out executable, and one it does not.
const (
	gitFileMode       = "100644"
	gitExecutableMode = "100755"
)

// fetchSkills is every file under each of repo's skill directories (api.RepositorySkillDirs) at
// commit, by its path in repo, read as a checkout holds it: the commit's tree first, then the tree
// of the harness's directory each skill directory is in (`.omp`, `.claude`) and the skill
// directory's own tree whole (/git/trees/<sha>?recursive=1), then each file's blob, raw
// (/git/blobs/<sha>), but where blobs holds it by its sha already. A repository with neither
// harness directory costs the one read of the commit's tree. A symbolic link or a submodule under a
// skill directory is no file a checkout's harness reads as a skill's, so it is left out, and the
// daemon logs one WARN naming it. A tree GitHub lists only in part fails the read, as does any call
// GitHub refuses; a read that fails gives no file, and the blobs it had in hand by then, by sha,
// none of them the one whose read failed.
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
	read := map[string][]byte{}
	root, err := tree(commit, "the commit", false)
	if err != nil {
		return nil, read, err
	}
	var files []api.RepositorySkillFile
	for _, dir := range api.RepositorySkillDirs {
		harnessDir, skillsDir, _ := strings.Cut(dir, "/")
		harness, held := root.subtree(harnessDir)
		if !held {
			continue
		}
		holder, err := tree(harness, harnessDir, false)
		if err != nil {
			return nil, read, err
		}
		skills, held := holder.subtree(skillsDir)
		if !held {
			continue
		}
		listed, err := tree(skills, dir, true)
		if err != nil {
			return nil, read, err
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
					return nil, read, fmt.Errorf("read %s of %s at %s: %w", path, repo, commit, err)
				}
				content = []byte(raw)
			}
			read[entry.SHA] = content
			files = append(files, api.RepositorySkillFile{Path: path, Content: content, Executable: entry.Mode == gitExecutableMode})
		}
	}
	return files, read, nil
}

// keep keeps file as the last good copy under key.
func (r *repositoryRoles) keep(key string, file roleFile) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kept[key] = file
}

// keptFile is the last good copy kept under key, the zero file where none is.
func (r *repositoryRoles) keptFile(key string) roleFile {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.kept[key]
}

// fallBack answers a read of key that failed with err from the copy kept under key, logging one
// WARN naming repository, role, the role file's path, the copy's commit and err, or fails naming
// repository and role where none is kept.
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
