package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// (api.RepositorySkillDirs), since the controller works no checkout to find them in. A read asks
// GitHub, as the implement App with a read token for the owner GitHub holds the repository under
// now (repositories.serving), for the file's own bytes at the commit the branch stands at
// (githubrest.Client.GetRaw), never at the branch, which could move between two reads; a 404 after
// a read of the branch's head is no file, and adds nothing. That commit is GitHub's answer for the
// branch's head (/git/ref/heads/<branch>), read first, unless the daemon holds it from the branch's
// pushes; where it holds the commit and the copy kept below was read at it, the launch asks GitHub
// nothing, since a file at a commit never changes. It is never read at an issue's branch, so a
// change cannot set the rules it is reviewed by. Each read GitHub answers logs one INFO line naming
// the repository, the role, the path and the commit, and so does each launch the copy answers, so
// what a launch was given can be told from the log.
//
// The daemon learns the commit a branch a launch read stands at from the pushes of that branch,
// which reach it as facts (pushed). A push names that commit only where it moved the branch on
// from the commit the daemon holds, since Dispatch's redelivery of a failed delivery can bring a
// push after a later one; any other push leaves the daemon holding none, and the next launch reads
// the branch's head, which teaches the daemon the commit unless a push came during that read. Until
// a push to the branch has come since a launch first read it, nothing says the daemon hears its
// pushes, so each launch reads the head, as it does roleFileHeadTrust after the daemon last learned
// the commit. A 404 for the file at a held commit is no file, as after a read of the head, unless
// GitHub says it knows no such commit, as it can just after a push: then the read asks once more
// after roleFileRecheckWait, and a second such answer leaves the daemon holding no commit of the
// branch and fails the read, which the copy answers, or, with no copy, reads the head and the file.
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
	now         func() time.Time
	// wait is time.After, the wait before a read asks GitHub again (roleFileRecheckWait).
	wait func(time.Duration) <-chan time.Time

	mu sync.Mutex
	// kept is the last file GitHub answered for each repository's role file, by its lowercased
	// repository and its role (roleFileKey), with no text for a file GitHub answered missing; and,
	// under controllerRoleKey, the controller's last answer.
	kept map[string]roleFile
	// heads is the commit each branch a launch read stands at, by roleBranchKey, held from the
	// branch's first read, so the pushes of a branch no launch reads hold nothing.
	heads map[string]roleBranchHead
}

// roleFileHeadTrust is how long a launch takes the commit the daemon learned a branch stands at
// without reading the branch's head again. A push the daemon never hears would otherwise leave
// every launch on the file at an older commit until the branch's next push or the daemon's restart;
// the bound costs a branch no push moves one read of its head an hour.
const roleFileHeadTrust = time.Hour

// roleFileRecheckWait is how long a read waits before it asks GitHub again for a file at a held
// commit GitHub answered it knows no such commit for (commitUnknown): GitHub can send a push before
// it serves the commit, so that answer says nothing yet of the file.
const roleFileRecheckWait = 3 * time.Second

// roleBranchHead is what the daemon holds of the commit a branch a launch read stands at: pushes
// counts the pushes applied to the branch since its first read, which a read of its head compares
// before and after, so a push during the read keeps the read from teaching the daemon a commit;
// commit is the commit the branch stands at as a read of its head or a push that followed one last
// named it, "" for none; at is when that was.
type roleBranchHead struct {
	pushes uint64
	commit string
	at     time.Time
}

// roleFile is one answer for a repository's role file: its text, front matter included, "" for a
// file GitHub answered 404 for; the role a launch composes of it (prompts.ParseRepositoryRole); the
// commit of the branch it was read at, "" for the answer of a project with no default repository,
// which read nothing; and, for the controller's alone, the files of its repository's skill
// directories at that commit and each blob it read, by its sha: a later read at the same commit
// takes those files rather than asking GitHub again, and a read at another commit takes each blob
// of a sha it holds.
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
	defaultRepo func(ctx context.Context, project string) (string, error), now func() time.Time, log *slog.Logger) *repositoryRoles {
	return &repositoryRoles{tokens: tokens, repos: repos, githubAPI: githubAPI, branches: branches, project: project, defaultRepo: defaultRepo,
		log: log, now: now, wait: time.After, kept: map[string]roleFile{}, heads: map[string]roleBranchHead{}}
}

// roleBranchKey is the key heads holds repo's branch under.
func roleBranchKey(repo, branch string) string {
	return strings.ToLower(repo) + " " + branch
}

// pushed is told each push to a branch the workflow applies, once its fact commits
// (workflow.Config.BasePushed): the repository GitHub sent it in, the branch, and the commits it
// moved the branch from (before) and to (after). On a branch a launch read, a push that moved the
// branch on from the commit the daemon holds names the commit it stands at, and the same push
// delivered again changes nothing; any other push, a deletion of the branch among them, leaves the
// daemon holding none.
func (r *repositoryRoles) pushed(repo, branch, before, after string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo, branch)
	head, held := r.heads[key]
	if !held {
		return
	}
	head.pushes++
	switch {
	case head.commit != "" && after == head.commit:
	case head.commit != "" && before == head.commit && after != record.NoCommit:
		head.commit, head.at = after, r.now()
	default:
		head.commit = ""
	}
	r.heads[key] = head
}

// knownHead is the commit branch of repo stands at as the daemon holds it, "" where it holds none
// or learned it roleFileHeadTrust ago or longer, and the count of pushes it applied to the branch;
// the branch's first read starts its holding.
func (r *repositoryRoles) knownHead(repo ghrepo.Repository, branch string) (string, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo.String(), branch)
	head, held := r.heads[key]
	switch {
	case !held:
		r.heads[key] = roleBranchHead{}
		return "", 0
	case head.commit == "" || r.now().Sub(head.at) >= roleFileHeadTrust:
		return "", head.pushes
	}
	return head.commit, head.pushes
}

// learnHead has the daemon hold commit, GitHub's answer for the head of branch of repo to a read
// that began after pushes pushes, as the commit the branch stands at: where a push has come since
// the branch's first read, and none since that read began.
func (r *repositoryRoles) learnHead(repo ghrepo.Repository, branch string, pushes uint64, commit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo.String(), branch)
	if head := r.heads[key]; head.pushes > 0 && head.pushes == pushes {
		r.heads[key] = roleBranchHead{pushes: pushes, commit: commit, at: r.now()}
	}
}

// forgetHead has the daemon hold no commit of branch of repo where it still holds commit, so a
// push that came since keeps what it named.
func (r *repositoryRoles) forgetHead(repo ghrepo.Repository, branch, commit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo.String(), branch)
	if head := r.heads[key]; head.commit == commit {
		head.commit = ""
		r.heads[key] = head
	}
}

// roleFileKey is the key kept holds repo's role file for role under.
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

// readFile is read's answer with the commit it was read at: the copy kept from an earlier read
// where the daemon holds the commit branch stands at and the copy was read at it, else GitHub's,
// logged and kept, or that copy where GitHub's read fails (fallBack).
func (r *repositoryRoles) readFile(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	key := roleFileKey(repo, role)
	head, pushes := r.knownHead(repo, branch)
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
			r.learnHead(repo, branch, pushes, file.commit)
		}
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

// fetch is GitHub's answer for repo's role file for role at commit, the commit branch stands at as
// the daemon holds it, or, where commit is "", as GitHub names branch's head first (readHead): the
// file at it, with no text for a file GitHub answers 404 for, read as a launch composes it
// (prompts.ParseRepositoryRole), whose refusal fails the read; and, for the controller, its
// repository's skills at the same commit: those of the copy readFile keeps where that copy was read
// at the commit, else GitHub's (fetchSkills), taking each blob that copy holds. A 404 at a held
// commit saying GitHub knows no such commit (commitUnknown) is asked again after
// roleFileRecheckWait; a second such answer has the daemon stop holding that commit, and fails the
// read where readFile keeps a copy, else reads the head and the file at it.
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
		if commit, err = readHead(ctx, github, repo, branch); err != nil {
			return roleFile{}, err
		}
	}
	text, err := github.GetRaw(ctx, roleFileAt(role, commit))
	if held && commitUnknown(err) {
		select {
		case <-r.wait(roleFileRecheckWait):
		case <-ctx.Done():
			return roleFile{}, ctx.Err()
		}
		text, err = github.GetRaw(ctx, roleFileAt(role, commit))
	}
	if held && commitUnknown(err) {
		r.forgetHead(repo, branch, commit)
		if r.holdsCopy(roleFileKey(repo, role)) {
			return roleFile{}, fmt.Errorf("read %s of %s at %s: GitHub answered twice that it knows no such commit, which may be one it does not serve yet",
				repositoryRolePath(role), repo, commit)
		}
		if commit, err = readHead(ctx, github, repo, branch); err != nil {
			return roleFile{}, err
		}
		text, err = github.GetRaw(ctx, roleFileAt(role, commit))
	}
	file := roleFile{commit: commit}
	switch {
	case roleFileNotFound(err):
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

// readHead is the commit GitHub names branch of repo stands at (/git/ref/heads/<branch>, as
// ghbranch reads a branch's head).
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

// roleFileAt is the contents path of role's file at commit.
func roleFileAt(role claim.Role, commit string) string {
	return "/contents/" + repositoryRolePath(role) + "?ref=" + url.QueryEscape(commit)
}

// roleFileNotFound is whether err is GitHub's 404.
func roleFileNotFound(err error) bool {
	var answer *githubrest.Answer
	return errors.As(err, &answer) && answer.Status == http.StatusNotFound
}

// commitUnknown is whether err is GitHub's 404 saying it knows no commit of the ref a read named,
// which it can answer for a commit a push named before it serves it, unlike the plain 404 of a
// file the commit does not hold.
func commitUnknown(err error) bool {
	var answer *githubrest.Answer
	return errors.As(err, &answer) && answer.Status == http.StatusNotFound && strings.Contains(answer.Body, "No commit found for the ref")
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
// GitHub refuses.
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

// holdsCopy is whether a copy is kept under key.
func (r *repositoryRoles) holdsCopy(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, held := r.kept[key]
	return held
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
