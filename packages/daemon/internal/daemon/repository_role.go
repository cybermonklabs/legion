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
// (githubrest.Client.GetRaw), never at the branch, which could move between two reads; GitHub's
// 404 for a file the commit does not hold ("Not Found") is no file, and adds nothing. That commit
// is GitHub's answer for the branch's head (/git/ref/heads/<branch>), read first, unless the daemon
// holds it from the branch's pushes, and asked on condition of GitHub's last answer for that head
// (etags), so a head that has not moved is GitHub's 304, which spends none of the installation's
// rate limit, while that answer is in the shared 16 MiB cache (etagBytes) and was read with the
// token this read uses: GitHub gives each token its own ETag, and the token manager mints a new one
// about every 40 minutes (appauth's refreshWindow). A file at a commit never changes, so where the
// copy kept below was read at the commit the daemon holds or the head names, the launch asks GitHub
// for no file, and launches that overlap at one commit share one read of the file (atCommit), which
// fails for all of them when one of its requests passes its bound (roleReadBound). It is never read
// at an issue's branch, so a change cannot set the rules it is reviewed by. Each read GitHub answers
// logs one INFO line naming the repository, the role, the path and the commit, and so does each
// launch the copy answers and each launch that waited for another launch's read, each in words of
// its own (roleFileSource), so what a launch was given, and how, can be told from the log.
//
// The daemon learns the commit a branch a launch read stands at from the pushes of that branch,
// which reach it as facts (pushed). A push names that commit only where it moved the branch on
// from the commit the daemon holds, since Dispatch's redelivery of a failed delivery can bring a
// push after a later one; any other push leaves the daemon holding none, and the next launch reads
// the branch's head. GitHub can answer a read just after a push from before it, so a read of the
// head teaches the daemon the commit only where it names the commit the newest push the daemon
// heard left the branch at, or comes roleFileHeadTrust after that push, when another commit is a
// push the daemon never heard rather than GitHub's lag (roleBranchHead.trusts). A read that names
// another commit sooner is asked once more after roleFileRecheckWait; the launch takes the file at
// the commit the second read names, and the daemon learns that commit only by the same rule.
// Until a push to the branch has come since a launch first read it, nothing says the daemon hears
// its pushes, so each launch reads the head, as it does roleFileHeadTrust after the daemon last
// learned the commit. A 404 saying GitHub knows no such commit, as it can answer for a commit a push
// or the branch's head names before it serves the files at it, says nothing yet of the file: the
// read asks once more after roleFileRecheckWait, and a second such answer fails the read, which the
// copy answers; at a held commit it also leaves the daemon holding no commit of the branch, and a
// role with no copy reads the head and the file at it instead. A 404 whose message is neither of
// those two leaves the file unknown: the launch takes no file, and the daemon logs a WARN and keeps
// no copy, so the next launch reads the file again.
//
// Every answer GitHub gives is kept, in memory, as the last good copy of that repository's file
// for that role, with the commit it was read at, a missing file's among them, and the controller's
// with its skills, but the answer to a read that started before the read whose answer the copy
// holds, which is dropped, so a slow read of the file never replaces the copy that a read of it
// which started later kept (atCommit); the controller's answer is kept only where the copy of its
// repository's controller file is at the same commit (keepController). A read that fails in any
// other way — the mint, any call, GitHub's refusal or its rate limit — is answered from that copy,
// and the daemon logs one WARN naming the repository, the role, the path, the copy's commit and the
// error, as it does for an instructions file that no longer reads (instructionsCopies.refresh). So
// is a file GitHub answered whose front matter prompts.ParseRepositoryRole refuses, such as one
// naming a mode that is neither overlay nor replace: no launch reads a file as other than its
// writer meant. With no copy kept the read fails, naming the repository and the role, and so does
// the launch, which the supervisor retries after its backoff. A read whose context ended is that end
// and never a fallback.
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
	// readBound is how long each request of a read of a role file at a commit may take, its
	// answer's body included, launches waiting on the read included (bounded): roleReadBound, which a
	// test shortens.
	readBound time.Duration

	mu sync.Mutex
	// kept is the last file GitHub answered for each repository's role file, by its lowercased
	// repository and its role (roleFileKey), with no text for a file GitHub answered missing; and,
	// under controllerRoleKey, the controller's last answer.
	kept map[string]roleFile
	// heads is the commit each branch a launch read stands at, by roleBranchKey, held from the
	// branch's first read, so the pushes of a branch no launch reads hold nothing.
	heads map[string]roleBranchHead
	// reading is each read of a role file at a commit not ended yet (atCommit), by its roleReadKey.
	reading map[roleReadKey]*roleRead
	// started counts the reads of role files atCommit has started, and keptRead is, by roleFileKey,
	// that count at the start of the read whose answer kept holds, so a read that ends after one of
	// the same file that started later keeps nothing over that later read's answer.
	started  uint64
	keptRead map[string]uint64
	// etags is what the conditional reads of branches' heads keep (githubrest.Client.ETags): the
	// workflow's own (workflowRuntime.etags).
	etags *githubrest.ETags
}

// roleReadBound is how long each request of a read of a role file at a commit may take, its
// answer's body included, before it fails the read with errRoleReadBound (bounded): past it a
// request GitHub stalls would hold every launch that overlaps the read at that commit (atCommit). It
// bounds no read as a whole, so the controller's walk of its skills, one request after another,
// takes as long as its requests take.
const roleReadBound = time.Minute

// errRoleReadBound is the failure of a read of a role file one of whose requests ran past
// roleReadBound.
var errRoleReadBound = errors.New("a request of the read of the repository role file ran past its bound")

// roleFileHeadTrust is how long a launch takes the commit the daemon learned a branch stands at
// without reading the branch's head again. A push the daemon never hears would otherwise leave
// every launch on the file at an older commit until the branch's next push or the daemon's restart;
// the bound costs a branch no push moves one read of its head an hour. It is also how long after
// the newest push the daemon heard to a branch a read of the head naming another commit is taken
// as GitHub's lag behind that push, which lasts seconds, rather than a push the daemon never heard.
const roleFileHeadTrust = time.Hour

// roleFileRecheckWait is how long a read waits before it asks GitHub again where GitHub's answer
// may be from before a push the daemon heard: a file GitHub answered it knows no such commit for
// (commitUnknown), which says nothing yet of the file, or a head naming a commit other than the
// newest push's (repositoryRoles.headLags). GitHub can send a push before it serves the commit.
const roleFileRecheckWait = 3 * time.Second

// roleBranchHead is what the daemon holds of the commit a branch a launch read stands at, from the
// branch's first read on: commit is the commit the branch stands at as a read of its head or a push
// that followed one last named it, "" for none, and at is when that was; newest is the commit the
// newest push applied to the branch left it at, "" before any (record.NoCommit for a deletion), and
// heard when it came; past holds the commits the roleBranchPushMemory latest pushes heard moved the
// branch from, oldest first, so a push redelivered after later ones, which moved the branch to one
// of them, is never taken as the newest. Since a read of the head is learned only where it names
// newest, or roleFileHeadTrust after heard (trusts), neither a read GitHub answers from before a
// push nor one a push came during teaches the daemon a commit.
type roleBranchHead struct {
	commit string
	at     time.Time
	newest string
	heard  time.Time
	past   []string
}

// roleBranchPushMemory is how many pushes' starting commits a branch keeps (roleBranchHead.past).
// Dispatch's redelivery sweep asks GitHub again for a failed delivery after 2, 4, 8, 16 and 32
// minutes, then every hour, until 72 hours after its first failed attempt (redeliver.backoff,
// redeliver.retention), so a redelivered push most often comes minutes late, but after an outage it
// can come hours late, behind more pushes than this. Such a push costs each launch with no held
// commit two reads of the head and a wait until the next push or an hour, never an older file.
const roleBranchPushMemory = 16

// trusts is whether GitHub's answer commit for the branch's head, at now, names the commit the
// branch stands at: a push has come since the branch's first read, and commit is the commit the
// newest one left it at, or that push came roleFileHeadTrust ago or longer, so another commit is a
// push the daemon never heard rather than GitHub's lag behind the newest.
func (h roleBranchHead) trusts(commit string, now time.Time) bool {
	return h.newest != "" && (commit == h.newest || now.Sub(h.heard) >= roleFileHeadTrust)
}

// roleFile is one answer for a repository's role file: its text, front matter included, "" for a
// file GitHub answered 404 for; the role a launch composes of it (prompts.ParseRepositoryRole); the
// commit of the branch it was read at, "" for the answer of a project with no default repository,
// which read nothing; for the controller's alone, the files of its repository's skill directories
// at that commit and each blob it read, by its sha: a later read at the same commit takes those
// files rather than asking GitHub again, and a read at another commit takes each blob of a sha it
// holds; and whether GitHub's 404 for the file said neither that the commit holds no such file nor
// that GitHub knows no such commit (unsure), an answer no copy ever holds (keepLocked).
type roleFile struct {
	text   string
	role   prompts.RepositoryRole
	commit string
	skills []api.RepositorySkillFile
	blobs  map[string][]byte
	unsure bool
}

// roleRead is a read of a role file at a commit that launches overlapping it wait for (atCommit):
// done closes once it has ended with file and err; ended says it ended with its own caller's
// context, which answers no other launch.
type roleRead struct {
	done  chan struct{}
	file  roleFile
	err   error
	ended bool
}

// roleReadKey is the key reading holds a read of a role file at a commit under (atCommit): its
// file's roleFileKey, the commit, and whether it asks again where GitHub knows no such commit.
type roleReadKey struct {
	file, commit string
	askAgain     bool
}

// controllerRoleKey keeps the controller's last answer (repositoryRoles.controllerFile): the reads
// of its project's default repository and that repository's default branch come before any read
// of a file, so the copy a failure of one of those falls back to is not one repository's.
const controllerRoleKey = "the controller"

// newRepositoryRoles is the reader of role files under githubAPI, GitHub's REST root ("" is
// https://api.github.com), minting through tokens for the repository repos serves each one under,
// the controller's default branch read through branches and its repository through defaultRepo
// for project, its reads of branches' heads conditional on what etags keeps.
func newRepositoryRoles(tokens appauth.Tokens, repos *repositories, githubAPI string, branches *defaultBranches, project string,
	defaultRepo func(ctx context.Context, project string) (string, error), etags *githubrest.ETags, now func() time.Time, log *slog.Logger) *repositoryRoles {
	return &repositoryRoles{tokens: tokens, repos: repos, githubAPI: githubAPI, branches: branches, project: project, defaultRepo: defaultRepo,
		log: log, now: now, wait: time.After, readBound: roleReadBound, kept: map[string]roleFile{}, heads: map[string]roleBranchHead{},
		reading: map[roleReadKey]*roleRead{}, keptRead: map[string]uint64{}, etags: etags}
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
// daemon holding none. Each push is the newest the branch heard, but one that moved the branch on
// from neither the commit the daemon holds nor the newest push's commit, and moved it to the
// commit the newest push left it at or to a commit one of the roleBranchPushMemory latest pushes
// moved it from: the same push delivered again, or one delivered after later pushes, as Dispatch's
// redelivery sweep brings one. A push from the newest push's commit is newer than it even where it
// moves the branch back to an earlier commit, as a revert by force-push does.
func (r *repositoryRoles) pushed(repo, branch, before, after string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo, branch)
	head, held := r.heads[key]
	if !held {
		return
	}
	follows := head.commit != "" && before == head.commit && after != record.NoCommit
	switch {
	case head.commit != "" && after == head.commit:
	case follows:
		head.commit, head.at = after, r.now()
	default:
		head.commit = ""
	}
	newer := follows || after == record.NoCommit || (head.newest != "" && before == head.newest) ||
		(after != head.newest && !slices.Contains(head.past, after))
	if newer {
		head.newest, head.heard = after, r.now()
	}
	if before != record.NoCommit && !slices.Contains(head.past, before) {
		head.past = append(head.past, before)
		if len(head.past) > roleBranchPushMemory {
			head.past = head.past[1:]
		}
	}
	r.heads[key] = head
}

// knownHead is the commit branch of repo stands at as the daemon holds it, "" where it holds none
// or learned it roleFileHeadTrust ago or longer; the branch's first read starts its holding.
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

// learnHead has the daemon hold commit, GitHub's answer for the head of branch of repo, as the
// commit the branch stands at, where it trusts that answer (roleBranchHead.trusts).
func (r *repositoryRoles) learnHead(repo ghrepo.Repository, branch, commit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := roleBranchKey(repo.String(), branch)
	if head, now := r.heads[key], r.now(); head.trusts(commit, now) {
		head.commit, head.at = commit, now
		r.heads[key] = head
	}
}

// headLags is whether GitHub's answer commit for the head of branch of repo is one the daemon would
// not learn though a push has come since the branch's first read: an answer GitHub may have given
// from before the newest push, which readCurrentHead asks again.
func (r *repositoryRoles) headLags(repo ghrepo.Repository, branch, commit string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	head := r.heads[roleBranchKey(repo.String(), branch)]
	return head.newest != "" && !head.trusts(commit, r.now())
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

// roleFileKey is the key kept and keptRead hold repo's role file for role under.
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
// where the daemon holds the commit branch stands at and the copy was read at it, else fetch's,
// logged, or that copy where GitHub's read fails (fallBack).
func (r *repositoryRoles) readFile(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	key := roleFileKey(repo, role)
	head := r.knownHead(repo, branch)
	file, source := r.keptFile(key), roleFileCarried
	var err error
	if head == "" || file.commit != head {
		file, source, err = r.fetch(ctx, repo, branch, head, role)
	}
	switch {
	case err == nil:
		if head == "" {
			r.learnHead(repo, branch, file.commit)
		}
		r.log.Info(string(source), "repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", file.commit, "skillFiles", len(file.skills))
		return file, nil
	case ctx.Err() != nil:
		return roleFile{}, err
	}
	return r.fallBack(key, repo.String(), role, err)
}

// roleFileSource is where a launch's role file came from (atCommit), in the words of the INFO line
// the launch logs (readFile): the copy kept from an earlier read (roleFileCarried), a read of GitHub
// the launch made itself (roleFileAsked), or the read of another launch that this one waited for
// (roleFileShared).
type roleFileSource string

const (
	roleFileCarried roleFileSource = "legion launch carries the repository role file it holds at the commit its default branch stands at"
	roleFileAsked   roleFileSource = "legion launch reads the repository role file at the commit its default branch stands at"
	roleFileShared  roleFileSource = "legion launch takes the repository role file another launch's read gave at the commit its default branch stands at"
)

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
	r.keepController(roleFileKey(repo, claim.RoleController), file)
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
// the daemon holds it, or, where commit is "", as GitHub names branch's head first
// (readCurrentHead, on condition of GitHub's last answer for that head: etags): the file at it
// (atCommit), and where it came from. GitHub's answer, asked again, that it knows no such commit
// (commitUnknown) fails the read; at a held commit it first has the daemon stop holding that
// commit, and, where no copy is kept (holdsCopy), reads the head and the file at it instead, the
// file asked once.
func (r *repositoryRoles) fetch(ctx context.Context, repo ghrepo.Repository, branch, commit string, role claim.Role) (roleFile, roleFileSource, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	served := r.repos.serving(repo)
	lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner(), []string{served.Name()})
	if err != nil {
		return roleFile{}, "", fmt.Errorf("mint the implement App's read token for %s: %w", served.Owner(), err)
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(r.githubAPI, served), Scope: roleFileScope(served)}
	heads := github.WithETags(r.etags)
	held := commit != ""
	if !held {
		if commit, err = r.readCurrentHead(ctx, heads, repo, branch); err != nil {
			return roleFile{}, "", err
		}
	}
	file, source, err := r.atCommit(ctx, github, repo, role, commit, true)
	if held && commitUnknown(err) {
		r.forgetHead(repo, branch, commit)
		if !r.holdsCopy(roleFileKey(repo, role)) {
			if commit, err = readHead(ctx, heads, repo, branch); err != nil {
				return roleFile{}, "", err
			}
			file, source, err = r.atCommit(ctx, github, repo, role, commit, false)
		}
	}
	if commitUnknown(err) {
		return roleFile{}, "", fmt.Errorf("read %s of %s at %s: GitHub answered that it knows no such commit, which may be one it does not serve yet",
			repositoryRolePath(role), repo, commit)
	}
	return file, source, err
}

// atCommit is repo's role file for role at commit, and where it came from (roleFileSource): the copy
// kept under its key where that copy was read at commit, which asks GitHub nothing, since a file at
// a commit never changes; else the answer of the read of that file at commit already in flight that
// asks as this one would (askAgain), which a launch that overlaps it waits for rather than asking
// again, unless that read ended with its own caller's context, when the launch reads again; else
// readAt's, given the kept copy's blobs and askAgain, and kept (keepLocked) before the read ends,
// unless a read of that file started after it has kept its answer already, so no launch after it
// asks again and a slow read of the file never replaces the copy that a read of it which started
// later kept. A read that asks once is never the answer of one that would ask again, so a launch
// never takes GitHub's first answer that it knows no such commit where its own rule waits and asks
// once more. A request of the read that runs past readBound fails the read with errRoleReadBound,
// for its own launch and every launch waiting on it, so a request GitHub stalls holds none of them
// past that bound, and a read of many healthy requests is never cut.
func (r *repositoryRoles) atCommit(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, role claim.Role, commit string,
	askAgain bool) (roleFile, roleFileSource, error) {
	key := roleFileKey(repo, role)
	flight := roleReadKey{file: key, commit: commit, askAgain: askAgain}
	for {
		r.mu.Lock()
		kept, held := r.kept[key]
		if held && kept.commit == commit {
			r.mu.Unlock()
			return kept, roleFileCarried, nil
		}
		read, overlaps := r.reading[flight]
		if !overlaps {
			read = &roleRead{done: make(chan struct{})}
			r.reading[flight] = read
			r.started++
			order := r.started
			r.mu.Unlock()
			file, err := r.readAt(ctx, github, repo, role, commit, kept.blobs, askAgain)
			r.mu.Lock()
			if err == nil && order > r.keptRead[key] && r.keepLocked(key, file) {
				r.keptRead[key] = order
			}
			read.file, read.err, read.ended = file, err, err != nil && ctx.Err() != nil
			delete(r.reading, flight)
			r.mu.Unlock()
			close(read.done)
			return file, roleFileAsked, err
		}
		r.mu.Unlock()
		select {
		case <-read.done:
		case <-ctx.Done():
			return roleFile{}, "", ctx.Err()
		}
		if !read.ended {
			return read.file, roleFileShared, read.err
		}
	}
}

// readAt is GitHub's answer for repo's role file for role at commit (readRoleFileAt, given
// askAgain), with no text for a file the commit does not hold (roleFileMissing), read as a launch
// composes it (prompts.ParseRepositoryRole), whose refusal fails the read; and, for the controller,
// its repository's skills at the same commit (fetchSkills), taking each blob of blobs.
// GitHub's answer that it knows no such commit (commitUnknown) is returned as GitHub gave it, for
// fetch to judge. A 404 with any other message is an unsure answer with no text, which the daemon
// logs one WARN for, naming the repository, the role, the path, the commit and GitHub's answer.
func (r *repositoryRoles) readAt(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, role claim.Role, commit string,
	blobs map[string][]byte, askAgain bool) (roleFile, error) {
	text, err := r.readRoleFileAt(ctx, github, role, commit, askAgain)
	file := roleFile{commit: commit}
	_, is404 := roleFileNotFound(err)
	switch {
	case roleFileMissing(err):
	case commitUnknown(err):
		return roleFile{}, err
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
		if file.skills, file.blobs, err = r.fetchSkills(ctx, github, repo, commit, blobs); err != nil {
			return roleFile{}, err
		}
	}
	return file, nil
}

// roleFileScope is the Scope of the client fetch reads repository's role file with
// (githubrest.Client.Scope): the implement App, its read permissions and repository's owner, as
// implementScope is that App's write client's, so a conditional read of a branch's head is never
// answered from the write client's answers.
func roleFileScope(repository ghrepo.Repository) string {
	return "implement read " + strings.ToLower(repository.Owner())
}

// readCurrentHead is the commit GitHub names branch of repo stands at (readHead), asked once more
// after roleFileRecheckWait where the first answer names a commit the daemon would not learn though
// a push has come since the branch's first read (headLags): GitHub can answer a read just after a
// push from before it.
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

// readRoleFileAt is GitHub's answer for role's file at commit (githubrest.Client.GetRaw), asked
// once more after roleFileRecheckWait where it says GitHub knows no such commit (commitUnknown) and
// askAgain is set.
func (r *repositoryRoles) readRoleFileAt(ctx context.Context, github githubrest.Client, role claim.Role, commit string, askAgain bool) (string, error) {
	text, err := r.getRaw(ctx, github, roleFileAt(role, commit))
	if !askAgain || !commitUnknown(err) {
		return text, err
	}
	if err := r.recheckWait(ctx); err != nil {
		return "", err
	}
	return r.getRaw(ctx, github, roleFileAt(role, commit))
}

// recheckWait waits roleFileRecheckWait, or answers ctx's error where ctx ends first.
func (r *repositoryRoles) recheckWait(ctx context.Context) error {
	select {
	case <-r.wait(roleFileRecheckWait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// bounded is call given ctx bounded at readBound: one request of a read of a role file at a
// commit. A request GitHub stalls, the body of its answer included, fails with errRoleReadBound and
// so frees every launch waiting on the read (atCommit); a read of many healthy requests, as the
// controller's walk of its skills is, takes as long as its requests take.
func (r *repositoryRoles) bounded(ctx context.Context, call func(context.Context) error) error {
	request, stop := context.WithTimeoutCause(ctx, r.readBound, errRoleReadBound)
	defer stop()
	err := call(request)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(request), errRoleReadBound) {
		return fmt.Errorf("%w: %w", errRoleReadBound, err)
	}
	return err
}

// getRaw is github's GetRaw of path, bounded (bounded).
func (r *repositoryRoles) getRaw(ctx context.Context, github githubrest.Client, path string) (string, error) {
	var text string
	err := r.bounded(ctx, func(ctx context.Context) error {
		var err error
		text, err = github.GetRaw(ctx, path)
		return err
	})
	return text, err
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

// roleFileNotFound is whether err is GitHub's 404, and its message where it is one.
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

// roleFileMissing is whether err is GitHub's 404 for a file the commit does not hold, whose message
// is "Not Found". GitHub's other 404 for a contents read says it knows no such commit
// (commitUnknown); a 404 whose message is neither is no answer a copy is kept of (readAt), so a
// change of GitHub's wording has each launch read the file again rather than keep no file.
func roleFileMissing(err error) bool {
	message, notFound := roleFileNotFound(err)
	return notFound && message == "Not Found"
}

// commitUnknown is whether err is GitHub's 404 saying it knows no commit of the ref a read named,
// "No commit found for the ref <ref>", which it can answer for a commit a push or a branch's head
// named before it serves the files at it, unlike the plain 404 of a file the commit does not hold.
func commitUnknown(err error) bool {
	message, notFound := roleFileNotFound(err)
	return notFound && strings.HasPrefix(message, "No commit found for the ref")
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
		if err := r.bounded(ctx, func(ctx context.Context) error { return github.Get(ctx, path, &read) }); err != nil {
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
				raw, err := r.getRaw(ctx, github, "/git/blobs/"+url.PathEscape(entry.SHA))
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

// keep is keepLocked, taking r.mu: the store of the controller's answer for a project with no
// default repository (controllerFile).
func (r *repositoryRoles) keep(key string, file roleFile) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keepLocked(key, file)
}

// keepController keeps file as the controller's answer (controllerRoleKey), unless the copy of the
// repository's controller file, under repoKey, is at another commit: a read of that file that
// started later kept that copy (atCommit), or file is unsure and so kept under neither key
// (keepLocked). Either way the controller's answer stays as it was.
func (r *repositoryRoles) keepController(repoKey string, file roleFile) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if kept, held := r.kept[repoKey]; held && kept.commit != file.commit {
		return
	}
	r.keepLocked(controllerRoleKey, file)
}

// keepLocked keeps file as the last good copy under key, with r.mu held: the one store of a copy, a
// worker's role file's (atCommit) and the controller's answer (keep, keepController) alike, but
// where file is unsure (roleFile.unsure), which leaves the copy kept before it, and so the next
// launch reads GitHub again. It reports whether it kept file.
func (r *repositoryRoles) keepLocked(key string, file roleFile) bool {
	if file.unsure {
		return false
	}
	r.kept[key] = file
	return true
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
