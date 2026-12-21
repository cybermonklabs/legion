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
	"github.com/sjawhar/legion/daemon/internal/record"
)

// repositoryRolesDir is the directory a repository keeps its role files in.
const repositoryRolesDir = ".legion/roles"

// repositoryRolePath is where a repository keeps its role file for role, `.legion/roles/<role>.md`:
// it is named for the role alone, so a tree's root architect and a child's architect read one file.
func repositoryRolePath(role claim.Role) string {
	return repositoryRolesDir + "/" + string(role) + ".md"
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
// holds it from the branch's pushes; where it holds the commit and the copy kept below was read at
// it, the launch asks GitHub nothing, since a file at a commit never changes. It is never read at
// an issue's branch, so a change cannot set the rules it is reviewed by. Each read GitHub answers
// logs one INFO line naming the repository, the role, the path and the commit, and so does each
// launch the copy answers, so what a launch was given can be told from the log. A file for a name
// none of Legion's defines a role of its own, which register_plan reads by the same path from the
// issue's repository at the default branch a launch of the issue works (definitions).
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
// with its skills. A read that fails in any other way — the mint, any call, GitHub's refusal or its
// rate limit — is answered from that copy, and the daemon logs one WARN naming the repository, the
// role, the path, the copy's commit and the error, as it does for an instructions file that no
// longer reads (instructionsCopies.refresh). So is a file GitHub answered whose front matter
// prompts.ParseRepositoryRole refuses, such as one naming a mode that is neither overlay nor
// replace: no launch reads a file as other than its writer meant. With no copy kept the read
// fails, naming the repository and the role, and so does the launch, which the supervisor retries
// after its backoff. A read whose context ended is that end and never a fallback. register_plan's
// read of a role a file defines takes no kept copy for a read that fails (definitions).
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
	// listings is the last listing of each branch's role files GitHub answered (definedRoleListing),
	// by roleBranchKey.
	listings map[string]roleListing
}

// roleListing holds the role names and listed sizes at commit. A symlink's listed size is the
// length of its target's name. A full listing may omit files; an unsure listing is not kept
// because its 404 says neither that the directory is missing nor that the commit is unknown.
type roleListing struct {
	commit string
	names  []claim.Role
	sizes  map[claim.Role]int
	full   bool
	unsure bool
}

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
// that GitHub knows no such commit (unsure), an answer no copy ever holds (keep). A custom file
// over the size limit is kept with tooLarge set and no text.
type roleFile struct {
	text     string
	role     prompts.RepositoryRole
	commit   string
	skills   []api.RepositorySkillFile
	blobs    map[string][]byte
	unsure   bool
	tooLarge bool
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
		log: log, now: now, wait: time.After, kept: map[string]roleFile{}, heads: map[string]roleBranchHead{}, listings: map[string]roleListing{}}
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

// definitions is the role each of names, a name none of Legion's, that repo's role file for it
// defines, every file read at one commit: register_plan's read (api.Options.RepositoryRoles,
// workflowRuntime.repositoryRoleDefinitions). The commit is the one the daemon holds branch at
// (knownHead), else GitHub's answer for its head (readCurrentHead), read once before any file, so
// a push during the read cannot give one plan the files of two commits. The directory
// `.legion/roles` is listed once at that commit (listRoleFilesAt), and only a name the listing
// holds is read, so the files the repository holds bound the reads, however many names a plan
// gives: a name the listing lacks defines nothing and costs no read, unless the listing is full
// (GitHub lists at most mostListedEntries of a directory), when it is read directly. No file is answered from a
// copy kept from an earlier read: the plan records the role it defines, so a copy GitHub did not
// answer for this read would record a file the repository may have changed since. Each is read
// as the role it defines (prompts.ParseRepositoryRoleDefinition); a file the listing gives more
// than prompts.MostRoleFileBytes is not read at all, and each other read checks the bound. A file
// that is missing or holds no text defines nothing. A malformed file is one refusal of the plan,
// keyed by name and naming the file, repository, commit and what is wrong. register_plan uses that
// reason rather than saying that nobody defines the role (plan.Deployment.Unread).
// If GitHub still says it knows no such commit after the retry, the read fails and clears the
// held commit for the caller's next request unless a push moved the head since. A 404 whose
// message identifies neither a missing path nor an unknown commit also fails the read.
func (r *repositoryRoles) definitions(ctx context.Context, repo ghrepo.Repository, branch string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	github, err := r.readClient(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = repositoryRolePath(claim.Role(name))
	}
	commit := r.knownHead(repo, branch)
	if commit == "" {
		if commit, err = r.readCurrentHead(ctx, github, repo, branch); err != nil {
			return nil, nil, fmt.Errorf("read %s of %s: %w", strings.Join(paths, ", "), repo, err)
		}
		r.learnHead(repo, branch, commit)
	}
	listing, err := r.listRoleFilesAt(ctx, github, repo, branch, commit)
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
		text, err := r.readRoleFileAt(ctx, github, role, commit)
		_, is404 := roleFileNotFound(err)
		switch {
		case roleFileMissing(err):
			continue
		case commitUnknown(err):
			r.forgetHead(repo, branch, commit)
			return nil, nil, fmt.Errorf("read %s of %s at %s: GitHub answered that it knows no such commit, which may be one it does not serve yet",
				repositoryRolePath(role), repo, commit)
		case is404:
			return nil, nil, fmt.Errorf("read %s of %s at %s: GitHub's 404 says neither that the commit holds no such file nor that GitHub knows no such commit",
				repositoryRolePath(role), repo, commit)
		case errors.Is(err, errRoleFileTooLarge):
		case err != nil:
			return nil, nil, fmt.Errorf("read %s of %s at %s: %w", repositoryRolePath(role), repo, commit, err)
		case text == "":
			continue
		}
		var definition stepplan.PlanRole
		if err == nil {
			definition, err = prompts.ParseRepositoryRoleDefinition(name, text)
		}
		if err != nil {
			refused[name] = stepplan.Refusal{Reason: fmt.Sprintf("%s of %s at %s defines no role: %v.", repositoryRolePath(role), repo, commit, err)}
			continue
		}
		defined = append(defined, definition)
	}
	return defined, refused, nil
}

// readClient is a client of repo's REST API under the implement App's read token for the
// repository GitHub serves repo under (repositories.serving).
func (r *repositoryRoles) readClient(ctx context.Context, repo ghrepo.Repository) (githubrest.Client, error) {
	served := r.repos.serving(repo)
	lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return githubrest.Client{}, fmt.Errorf("mint the implement App's read token for %s: %w", served.Owner(), err)
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(r.githubAPI, served)}, nil
}

// repositoryRoleDefinitions is register_plan's read of the roles an issue's repository defines
// (api.Options.RepositoryRoles), in the order of names: each name's role file in the repository
// and at the default branch a launch of the issue works (issueRepository, which reads Dispatch for
// an issue the workflow does not record yet; repositoryRoles.definitions). register_plan asks it
// for no name whose role a role file gave the plan in force, which keeps that role.
func (w *workflowRuntime) repositoryRoleDefinitions() func(ctx context.Context, issue string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
	return func(ctx context.Context, issue string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
		repo, branch, err := w.issueRepository(ctx, issue)
		if err != nil {
			return nil, nil, err
		}
		return w.roleFiles.definitions(ctx, repo, branch, names)
	}
}

// definedRoles is each role repo's role files define at the commit branch stands at, in name order,
// as an owner's launch tells it (DeploymentRolesFragment): the files the listing names
// (definedRoleListing), each read as a launch reads a role file (readFile) and read as the role it
// defines (prompts.ParseRepositoryRoleDefinition). A file the listing sizes over
// prompts.MostRoleFileBytes is not read, and is logged; so is a file that defines no role, or that
// GitHub answers missing, which is left out, since register_plan refuses a plan that names it with
// the reason. A read that fails is the error, as a launch's read of its own role file is.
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

// definedRoleListing is the listing of repo's role files at the commit branch stands at: each file
// `.legion/roles/<name>.md` of that commit whose name is of the role grammar (claim.IsRoleName) and
// none of Legion's (stepplan.IsLegionName), in name order, with its listed size (listRoleFiles).
// The listing is kept by branch and commit, so a launch at a commit the daemon holds a listing of
// reads none. A read GitHub fails is answered from the listing last kept, logged, and is the error
// where none is. A full listing (roleListing.full) names the files GitHub lists, which is all an
// owner is told.
func (r *repositoryRoles) definedRoleListing(ctx context.Context, repo ghrepo.Repository, branch string) (roleListing, error) {
	key := roleBranchKey(repo.String(), branch)
	head := r.knownHead(repo, branch)
	r.mu.Lock()
	kept, held := r.listings[key]
	r.mu.Unlock()
	if held && head != "" && kept.commit == head {
		return kept, nil
	}
	listing, err := r.listRoleFiles(ctx, repo, branch, head)
	if err != nil {
		if !held || ctx.Err() != nil {
			return roleListing{}, fmt.Errorf("list the role files of %s: %w", repo, err)
		}
		r.log.Warn("legion launch tells an owner the roles of the role files it last listed, where GitHub refuses the listing",
			"repo", repo.String(), "branch", branch, "commit", kept.commit, "err", err)
		return kept, nil
	}
	if !listing.unsure {
		r.mu.Lock()
		r.listings[key] = listing
		r.mu.Unlock()
	}
	if head == "" {
		r.learnHead(repo, branch, listing.commit)
	}
	return listing, nil
}

// listRoleFiles is GitHub's listing of the role files of repo at commit, the commit branch stands
// at as GitHub names it where commit is "" (readCurrentHead), as listRoleFilesAt reads it.
func (r *repositoryRoles) listRoleFiles(ctx context.Context, repo ghrepo.Repository, branch, commit string) (roleListing, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	github, err := r.readClient(ctx, repo)
	if err != nil {
		return roleListing{}, err
	}
	if commit == "" {
		if commit, err = r.readCurrentHead(ctx, github, repo, branch); err != nil {
			return roleListing{}, err
		}
	}
	return r.listRoleFilesAt(ctx, github, repo, branch, commit)
}

// mostListedEntries is the most entries GitHub's contents API lists of one directory: a listing
// of that many may leave files out (roleListing.full).
const mostListedEntries = 1000

// listRoleFilesAt is the contents of the directory `.legion/roles` of repo at commit
// (/contents/.legion/roles?ref=<commit>), asked once more after roleFileRecheckWait where GitHub
// says it knows no such commit, as a role file is (readRoleFileAt). It keeps every file a direct
// read of its path would find: an entry of type symlink is a file, since GitHub's read of the path
// follows it; a `.legion/roles` that is a file, which GitHub answers as one object, lists none;
// and a listing of mostListedEntries entries is full, so its reader reads a name it lacks
// directly. GitHub's 404 for a directory the commit does not hold (roleFileMissing) lists none,
// and so does a 404 that says neither that nor that GitHub knows no such commit, which is unsure
// and kept by no listing, as a role file's is (fetch). Any other refusal fails the read.
func (r *repositoryRoles) listRoleFilesAt(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch, commit string) (roleListing, error) {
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
		r.forgetHead(repo, branch, commit)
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

// readFile is read's answer with the commit it was read at: readCurrent's, or the copy kept from
// an earlier read where GitHub's read fails (fallBack).
func (r *repositoryRoles) readFile(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	file, err := r.readCurrent(ctx, repo, branch, role)
	if err == nil || ctx.Err() != nil {
		return file, err
	}
	return r.fallBack(roleFileKey(repo, role), repo.String(), role, err)
}

// readCurrent is the role file of repo for role at the commit branch stands at: the copy kept from
// an earlier read where the daemon holds that commit and the copy was read at it, else GitHub's,
// logged and kept (keep); a read GitHub fails is the error.
func (r *repositoryRoles) readCurrent(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (roleFile, error) {
	key := roleFileKey(repo, role)
	head := r.knownHead(repo, branch)
	if kept := r.keptFile(key); head != "" && kept.commit == head {
		r.log.Info("legion launch carries the repository role file it holds at the commit its default branch stands at",
			"repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", head, "skillFiles", len(kept.skills))
		return kept, nil
	}
	file, err := r.fetch(ctx, repo, branch, head, role)
	if err != nil {
		return roleFile{}, err
	}
	r.keep(key, file)
	if head == "" {
		r.learnHead(repo, branch, file.commit)
	}
	r.log.Info("legion launch reads the repository role file at the commit its default branch stands at",
		"repo", repo.String(), "role", role, "path", repositoryRolePath(role), "commit", file.commit, "skillFiles", len(file.skills))
	return file, nil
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
// the daemon holds it, or, where commit is "", as GitHub names branch's head first
// (readCurrentHead): the file at it (readRoleFileAt), with no text for a file the commit does not
// hold (roleFileMissing). A file for a name of Legion's is read as a launch composes it
// (prompts.ParseRepositoryRole), whose refusal fails the read; a file for any other name is kept
// as its text alone, since it defines a role whose refusal register_plan answers (definitions).
// For the controller, the answer holds its repository's skills at the same commit: those of the
// copy readFile keeps where that copy was read at the commit, else GitHub's (fetchSkills), taking
// each blob that copy holds. GitHub's answer, asked again, that it knows no such commit
// (commitUnknown) fails the read; at a held commit it first has the daemon stop holding that
// commit, and, where readFile keeps no copy, reads the head and the file at it instead. A 404 with
// any other message is an unsure answer with no text, which the daemon logs one WARN for, naming
// the repository, the role, the path, the commit and GitHub's answer.
func (r *repositoryRoles) fetch(ctx context.Context, repo ghrepo.Repository, branch, commit string, role claim.Role) (roleFile, error) {
	ctx = githubrate.WithCaller(ctx, callerRoleFile)
	github, err := r.readClient(ctx, repo)
	if err != nil {
		return roleFile{}, err
	}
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
			text, err = rawRoleFileAt(ctx, github, role, commit)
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
		kept := r.keptFile(roleFileKey(repo, role))
		if kept.commit == commit {
			file.skills, file.blobs = kept.skills, kept.blobs
		} else if file.skills, file.blobs, err = r.fetchSkills(ctx, github, repo, commit, kept.blobs); err != nil {
			return roleFile{}, err
		}
	}
	return file, nil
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

// readRoleFileAt retries once where GitHub says it knows no such commit, as it can right after a push.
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

// recheckWait waits roleFileRecheckWait, or answers ctx's error where ctx ends first.
func (r *repositoryRoles) recheckWait(ctx context.Context) error {
	select {
	case <-r.wait(roleFileRecheckWait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
// (commitUnknown); a 404 whose message is neither is no answer a copy is kept of (fetch), so a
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

// keep keeps file as the last good copy under key, the one store of a copy, a worker's role file's
// and the controller's answer alike, but where file is unsure (roleFile.unsure): that answer leaves
// the copy kept before it, and so the next launch reads GitHub again.
func (r *repositoryRoles) keep(key string, file roleFile) {
	if file.unsure {
		return
	}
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
