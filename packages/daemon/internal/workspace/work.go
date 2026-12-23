package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The workspace read: whether the workspace every role of an issue shares holds work that no
// branch or tag on origin holds. A role's shim makes it in the workspace it works in, and the
// issue pod's launcher makes it where no role process runs (R6 of #5285). A pod
// update round that replaces the pod without waiting for every role reads it to name what goes
// with the pod, and the idle release, the release of a pod no claim owns and the close of a left
// pod read it to take the pod only when it holds no work. Each reader records the working copy
// of each task of the issue first (SnapshotTaskWorkingCopies) and then runs ReadWork, except that
// a disk a project's pause holds unused takes ReadAllWork, which reads more of jj's and Git's
// commits.

// WorkRevset is the work the read counts where its caller names no merged head: every commit
// under a workspace's working copy, a local bookmark or a local tag, less commits that origin's
// remote bookmarks or tags reach and commits with no change and no description. A local tag that
// was never pushed is work. Where the caller names the final heads of the issue's merged pull
// requests, the read also subtracts those heads and their ancestors (lessMerged).
//
// A commit origin holds is not work: the replacement pod's fetch gets it back. Origin's tags are
// subtracted beside its remote bookmarks because a clone can hold many tags pointing at commits
// that no remote bookmark reaches. A tag that exists only in the clone is not evidence that
// origin holds its target.
//
// A commit with no change and no description is not work: it carries nothing a replacement can
// lose, whether it is a working copy or the parent a bare `jj new` leaves. Every issue pod's clone
// keeps such a working copy, and jj 0.45.1 keeps the old empty working copy as the new one's
// parent after a bare `jj new` (measured). A described empty commit is work: a role wrote its
// description.
//
// A side head that no working copy, bookmark or tag reaches is work where the clone made it, such
// as a role's change left behind when the role ran `jj new <base>` over it, and ReadWork counts it
// and its unpushed ancestors (ownSideHeads, workRevsetWith). An otherwise-unreferenced commit that
// an origin fetch left visible is not work: Legion's clones keep unreachable commits
// (git.abandon-unreachable-commits = false, ensureFetchConfiguration), so after a role's
// `jj git fetch` the old commits of a branch origin deleted or rewrote stay visible with no
// bookmark. Origin held such a commit when the fetch brought it in, and it may be another issue's
// or person's work. WorkRevset alone counts neither kind.
//
// This is the ordinary round and release read. A disk retained by a project
// pause uses ReadAllWork until a role runs again.
const WorkRevset = workRevsetPrefix + workRevsetRoots + workRevsetFilter

const (
	workRevsetPrefix = `(::(`
	workRevsetRoots  = `working_copies() | bookmarks() | tags()`
	originRevset     = `remote_bookmarks(remote=exact:"origin") | remote_tags(remote=exact:"origin")`
	workRevsetFilter = `) ~ ::(` + originRevset + `)) ~ (empty() & description(exact:""))`
)

// sideHeadCandidates is every head of the visible commits that hold a change or a description and
// that no working copy, local bookmark, remote bookmark or tag reaches: a side head the clone made,
// or a commit a fetch left visible, which ownSideHeads tells apart.
const sideHeadCandidates = `heads((visible() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | tags())) ~ (empty() & description(exact:"")))`

// workRevsetWith is WorkRevset with sideHeads, commits ownSideHeads answered, counted beside the
// working copies, local bookmarks and tags: each side head and every ancestor of one that origin's
// branches and tags do not reach, less a commit with no change and no description.
func workRevsetWith(sideHeads []string) string {
	if len(sideHeads) == 0 {
		return WorkRevset
	}
	return workRevsetPrefix + workRevsetRoots + ` | ` + commitIDs(sideHeads) + workRevsetFilter
}

// commitIDs is the revset `commit_id(<id>) | …` of ids, each a whole commit id jj answered.
// commit_id() names the commit alone, for the reason mergedAncestry gives.
func commitIDs(ids []string) string {
	named := make([]string, len(ids))
	for i, id := range ids {
		named[i] = "commit_id(" + id + ")"
	}
	return strings.Join(named, " | ")
}

// jjRead is one read's jj: run runs one command and answers its trimmed standard output, jj is the
// jj it runs, dir the workspace it reads, tempDir the directory of its revision-set files
// (withRevset), and global the jj options the caller puts before each command's own.
type jjRead struct {
	run     func(args ...string) (string, error)
	jj      string
	dir     string
	tempDir string
	global  []string
}

// command is the argument list of one jj command of the read: jj, the caller's options, args.
func (r jjRead) command(args ...string) []string {
	return slices.Concat([]string{r.jj}, r.global, args)
}

// withRevset runs one jj command of the read, `<verb> -R <dir> --ignore-working-copy -r <revset>
// --no-graph -T <template>`, with revset declared as a revset alias in a private config file rather
// than given as an argument, because a generated revision set can exceed Linux's per-argument limit.
// tempDir is the read's scratch directory; an empty value uses the process's temporary directory. A
// launcher supplies its private read home so a growing query does not fill the small filesystem
// that covers the role's temporary directory.
func (r jjRead) withRevset(verb, revset, template string) (string, error) {
	const alias = "legion_internal_workspace_work()"
	file, err := os.CreateTemp(r.tempDir, "legion-revset-*.toml")
	if err != nil {
		return "", fmt.Errorf("make the file of a jj read's revision set: %w", err)
	}
	defer os.Remove(file.Name())
	_, err = fmt.Fprintf(file, "[revset-aliases]\n%s = %s\n", TOMLString(alias), TOMLString(revset))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("write the file of a jj read's revision set: %w", err)
	}
	return r.run(slices.Concat([]string{r.jj, "--config-file", file.Name()}, r.global, []string{verb, "-R", r.dir, "--ignore-working-copy", "-r", alias, "--no-graph", "-T", template})...)
}

// ownSideHeads is each side head the clone made (sideHeadCandidates, less mergedHeads and their
// ancestors, lessMerged), in jj's order. It leaves out a candidate that origin's branches or tags
// reached at the operation that made it, such as a fetch or import that brought it into the clone.
// Every other candidate counts as work, including one made by a snapshot, a commit or `jj new`.
// jj's evolution log names the operation that made each commit (`jj evolog`), and at_operation
// reads origin's refs as they stood at it. jj's initial Git import records no synthetic
// predecessors, so its commits have no evolution operation. For those candidates, origin's refs
// at that import can still prove they were fetched. Only an import directly after the initial
// workspace's creation, whose parent is the root operation, and whose recorded command is
// the clone's `jj git init --colocate` supplies that proof. Pruning can reparent a later import
// onto that workspace operation, so its graph shape alone does not establish initial provenance. Without proof the candidate counts as work, including
// when operation history has been pruned. r is the read's jj (jjRead); every command here is
// --ignore-working-copy, after the read's one snapshot.
func ownSideHeads(r jjRead, mergedHeads []string) ([]string, error) {
	listed, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", lessMerged(sideHeadCandidates, mergedHeads), "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return nil, fmt.Errorf("read the side heads: %w", err)
	}
	candidates := OutputLines(listed)
	for _, id := range candidates {
		if !commitid.Valid(id) {
			return nil, fmt.Errorf("jj answered %q for a side head, not a commit id", id)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	entries, err := r.withRevset("evolog", commitIDs(candidates), `commit.commit_id() ++ " " ++ operation.id() ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("read the operations that made the side heads: %w", err)
	}
	madeBy := map[string]string{}
	for _, line := range OutputLines(entries) {
		id, op, _ := strings.Cut(line, " ")
		if !commitid.Valid(id) {
			return nil, fmt.Errorf("jj answered %q for a side head's evolution, not a commit id and its operation", line)
		}
		if _, seen := madeBy[id]; !seen {
			if !operationID.MatchString(op) {
				op = ""
			}
			madeBy[id] = op
		}
	}
	var initialImport string
	if slices.ContainsFunc(candidates, func(id string) bool { return madeBy[id] == "" }) {
		imports, err := r.run(r.command("op", "log", "-R", r.dir, "--ignore-working-copy", "--no-graph", "-T", `if(description == "import git refs" && attributes.contains(" git init --colocate ") && stringify(parents.map(|p| p.description()).join(",")) == "add workspace 'default'" && stringify(parents.map(|p| p.parents().map(|g| g.root()).join(",")).join(",")) == "true", id ++ "\n")`)...)
		if err != nil {
			return nil, fmt.Errorf("read the initial Git import: %w", err)
		}
		for _, id := range OutputLines(imports) {
			if !operationID.MatchString(id) {
				return nil, fmt.Errorf("jj answered %q for a Git import, not an operation id", id)
			}
			initialImport = id
		}
	}
	var ops []string
	byOp := map[string][]string{}
	for _, id := range candidates {
		op := madeBy[id]
		if op == "" {
			op = initialImport
			if op == "" {
				continue
			}
		}
		if _, seen := byOp[op]; !seen {
			ops = append(ops, op)
		}
		byOp[op] = append(byOp[op], id)
	}
	fetched := map[string]bool{}
	if len(ops) > 0 {
		terms := make([]string, len(ops))
		for i, op := range ops {
			terms[i] = "((" + commitIDs(byOp[op]) + ") & ::at_operation(" + op + ", " + originRevset + "))"
		}
		held, err := r.withRevset("log", strings.Join(terms, " | "), `commit_id ++ "\n"`)
		if err != nil {
			return nil, fmt.Errorf("read which side heads origin held at their creating operations: %w", err)
		}
		for _, id := range OutputLines(held) {
			fetched[id] = true
		}
	}
	var own []string
	for _, id := range candidates {
		if !fetched[id] {
			own = append(own, id)
		}
	}
	return own, nil
}

// lessMerged is revset, the work a read counts, given mergedHeads, the final head of each of the
// issue's merged pull requests as the daemon recorded it: revset less each head and every ancestor
// of one (mergedAncestry), which for WorkRevset is each head subtracted beside origin's branches and
// tags.
//
// A merged pull request's commits are not work: their change is on the base, and it belongs to the
// pull request, not to this workspace. Origin's branches do not say so after a squash merge, which
// writes a new commit on the base rather than taking the pull request's own: once GitHub deletes the
// pull request's branch, its final head is on no branch of origin, while Legion's clones keep it
// visible (git.abandon-unreachable-commits = false, ensureFetchConfiguration), and a working copy a
// role left on it, or on an empty commit over it, reaches it. Without the heads, the idle release
// and the update round would read that commit as work origin does not hold and keep the pod for
// ever. A commit over a merged head is still work, as is a change in a working copy over one.
func lessMerged(revset string, mergedHeads []string) string {
	if len(mergedHeads) == 0 {
		return revset
	}
	return "(" + revset + ") ~ " + mergedAncestry(mergedHeads)
}

// mergedAncestry is the revset of every merged head and every ancestor of one,
// `::(present(commit_id(<head>)) | …)`, for one or more heads CheckMergedHeads has passed. jj takes
// a bare symbol as a tag, then a bookmark, then a Git ref, and as a commit id only after those, and
// a role can give a bookmark or a tag any name: under a bookmark named with a head's id, a bare
// ::<head> would be the ancestry of that bookmark's commit and subtract the work under it.
// commit_id() names the commit alone. present() answers none for a commit the clone does not hold,
// as a fresh pod's clone lacks a head its fetch found on no branch after a squash merge deleted the
// branch, where jj would answer `Revision "<id>" doesn't exist` and the read fail. A head jj holds
// hidden still names its commit, and jj takes that commit and its ancestors as visible in the one
// revset that names it, all() included, where the subtraction takes them out again
// (TestTheAllHeadReadLeavesOutAMergedHeadOnlyGitHolds).
func mergedAncestry(mergedHeads []string) string {
	named := make([]string, len(mergedHeads))
	for i, head := range mergedHeads {
		named[i] = "present(commit_id(" + head + "))"
	}
	return "::(" + strings.Join(named, " | ") + ")"
}

// CheckMergedHeads refuses a merged head that is not a full commit id of a format Legion works
// (commitid.Valid), naming it. ReadWork and ReadAllWork run it before any command (readWork), since
// each head goes into a jj revset and a git command line, so a value of any other shape is never
// put into either: a revset such as `all()` in a head's place would subtract every commit and read
// a workspace full of work as none. The daemon's frame is held to the same shape
// (shimwire.WorkspaceWork.Validate); this is the read's own guard, which the launcher's read in a
// namespace of its own also runs on the heads its command line carries (internal/launcher's
// WorkspaceRead).
func CheckMergedHeads(mergedHeads []string) error {
	for _, head := range mergedHeads {
		if !commitid.Valid(head) {
			return fmt.Errorf("the merged head %q is not a commit id: the read takes the final head of each merged pull request as a whole commit id, in lowercase hexadecimal as jj prints it", head)
		}
	}
	return nil
}

// leftBehindRevset is the work a start of the working copy at the issue's branch would leave
// behind (StartAtBranch): every commit the working copy reaches that no local bookmark, remote
// bookmark, tag, other workspace's working copy, or the merged head reaches, less a commit with no
// change and no description. Unlike WorkRevset it starts from this working copy alone, the one the
// start moves. It also subtracts each commit a local bookmark, tag or another workspace's working
// copy reaches: where origin does not hold that work, the release and the round still count it
// after the move (WorkRevset), so the start need not refuse it. What this workspace's working copy
// alone reaches a move would leave on a side head, where no working copy and no bookmark shows it
// to a role. The read counts it only through the operation that made it (ownSideHeads), so the start
// refuses that move. As the read does with the merged heads its caller names (lessMerged), it
// subtracts the ancestry of mergedHead, the pull request's final head, not the merge or squash
// commit GitHub writes on the base: a squash merge's head is a commit the branch no longer
// reaches, which no bookmark holds once a fetch has moved the branch off it, but its work is on
// the base and belongs to the merged pull request, not to this workspace, so the start must not
// name it. mergedHead is a commit id the caller has already validated, named as mergedAncestry
// names a merged head. A start needs the merged head — without it the start cannot tell the merged
// pull request's commits from work only this workspace holds — so an empty mergedHead is refused
// before the revset is built (StartAtBranch, whose caller `legion working-copy` takes --base with
// --merged-head), where the read takes no head as no merged pull request to leave out.
func leftBehindRevset(mergedHead string) string {
	return fmt.Sprintf(`(::@ ~ (::(bookmarks() | remote_bookmarks() | tags() | (working_copies() ~ @)) | %s)) ~ (empty() & description(exact:""))`, mergedAncestry([]string{mergedHead}))
}

// ReadWork runs the read's jj commands in the workspace dir with jj, through run, which runs
// one command and answers its trimmed standard output (RunCommand under the caller's budget and
// environment, which for the pod's launcher holds no configuration of anyone's). mergedHeads are
// the final heads of the issue's merged pull requests, which the read leaves out with their
// ancestors (lessMerged); a head that is not a commit id is refused before any command runs
// (CheckMergedHeads). global are jj options the caller puts before each command's own. The first
// command reads the working copy's commit and whether it is empty, and it is the one jj snapshot
// the read makes; every later one is --ignore-working-copy, so all describe one state of the
// workspace. Where heads are given and the working copy is not empty, a second command reads
// whether the working copy's commit is a merged head or an ancestor of one, such as a working copy
// a role made of the head itself with `jj edit`: that commit holds the merged pull request's
// change, not one of this workspace's, so the read answers it unchanged. With no head that command
// does not run. Then the read lists the side heads the clone made, which jj's evolution log and
// origin's refs at each one's making tell from a commit a fetch left visible (ownSideHeads).
// Where jj's initial import omitted evolution records, the read also finds that import's
// operation to check its origin refs. The next command lists
// the work. It answers the working copy's commit, whether that commit holds a change, and every
// work commit (workRevsetWith, lessMerged), newest first. Each command whose revision names every
// side head (the evolution log, the query of origin at their making, the work list and its
// heads()), of which a clone can hold thousands, takes that revision from a file of its own in
// tempDir, removed after the command (jjRead.withRevset). The snapshot is what the read
// writes in the workspace and the clone, as every jj command that reads the working
// copy does: jj records an operation and, where files of the working copy changed, a new
// working-copy commit and the git ref jj keeps for it (refs/jj/keep). The read changes no file of
// the working copy, moves no bookmark and pushes nothing.
//
// Where jj lists work, the read asks jj for the tag targets it knows came from origin
// (originTagHeads), failing the read if that query fails. It then asks Git which of the listed work
// origin's refs reach (lessGitReaches), because jj's record of a commit's parents can be wrong
// where Git's is right. jj records a commit that .git/shallow listed when jj first read it with no
// parent, and keeps that record after Git fetches the history under it. A role's
// `git fetch --depth=1 origin main` in a whole clone writes main's new tip into .git/shallow, so jj
// then counts every older commit of main as one no remote branch reaches, and the read lists main's
// own history under the local bookmark main as work.
// Git reads each commit's parents from the commit's object, leaving .git/shallow out
// (gitReadOptions), so each listed commit that an origin branch, an origin tag or a merged head
// reaches in Git is left out. Where the clone has a .git/shallow and work is still listed, the
// read also walks every commit origin's refs reach (historyWhole). If Git lacks one, it cannot tell
// whether origin holds a listed commit, so the read fails and names the fetch that brings the
// history in. It answers no commit as held by origin that Git did not reach. Every git the read
// runs is ReadAllWork's: plumbing over the Git directory of the clone that the layout derives,
// with gitReadOptions. In a role's shim the environment names no graft file, so a graft a role
// writes into the clone can change the parents that read walks, as a ref the role writes under
// refs/remotes/origin can change what the read knows of origin.
func ReadWork(run func(args ...string) (string, error), jj, dir, tempDir string, mergedHeads []string, global ...string) (head string, changed bool, work []string, err error) {
	r := jjRead{run: run, jj: jj, dir: dir, tempDir: tempDir, global: global}
	head, changed, listed, work, err := readOrdinaryWork(r, "", mergedHeads)
	if err != nil || len(work) == 0 {
		return head, changed, work, err
	}
	located, err := layoutWorkspace(dir)
	if err != nil {
		return "", false, nil, err
	}
	git := readGit(run, located.Clone)
	tags, err := originTagHeads(r)
	if err != nil {
		return "", false, nil, err
	}
	held, err := heldHeads(git, mergedHeads)
	if err != nil {
		return "", false, nil, err
	}
	origin := slices.Concat([]string{"--remotes=origin"}, tags, held)
	if work, err = lessGitReaches(r, git, listed, work, origin); err != nil {
		return "", false, nil, err
	}
	if err := historyWhole(git, located.Clone, work, origin); err != nil {
		return "", false, nil, err
	}
	return head, changed, work, nil
}

// ReadReleaseWork counts ordinary workspace work and the caller's additional issue-attributed
// commits in one jj revset. It does not run Git: the ordinary reader's later Git pass only
// subtracts commits, so omitting it for the destructive release cannot miss ordinary work.
// Merged heads and their ancestors are subtracted from the union. Attribution must be a
// revset constructed from a validated release request.
func ReadReleaseWork(run func(args ...string) (string, error), jj, dir, attribution string, mergedHeads []string) (changed bool, count int, err error) {
	_, changed, _, work, err := readOrdinaryWork(jjRead{run: run, jj: jj, dir: dir}, attribution, mergedHeads)
	return changed, len(work), err
}

func readOrdinaryWork(r jjRead, attribution string, mergedHeads []string) (string, bool, string, []string, error) {
	return readWork(r, func() (string, error) {
		sideHeads, err := ownSideHeads(r, mergedHeads)
		if err != nil {
			return "", err
		}
		ordinary := workRevsetWith(sideHeads)
		if attribution == "" {
			return ordinary, nil
		}
		return "(" + ordinary + ") | ((" + attribution + `) ~ ::(` + originRevset + `) ~ root() ~ (empty() & description(exact:"")))`, nil
	}, mergedHeads)
}

// allWorkRevset is the jj half of ReadAllWork: every visible commit, less what origin's branches
// and tags reach and less each commit with neither a change nor a description. ReadAllWork reads it
// through lessMerged, less each merged head it is given and that head's ancestors.
const allWorkRevset = `(all() ~ ::(remote_bookmarks(remote=exact:"origin") | remote_tags(remote=exact:"origin"))) & (~empty() | ~description(exact:""))`

// ReadAllWork is the read of a disk a project's pause holds unused: ReadWork's head and change, and
// as work every commit that origin's branches and tags do not reach and that has a change or a
// description, wherever jj or Git keeps it. It reads, in the workspace dir and the shared clone the
// layout puts beside it:
//   - every commit jj lists as visible (all()): a working copy's, a bookmark's, a side head that
//     no working copy or bookmark reaches, and a commit a fetch left visible;
//   - every commit Git reaches from a ref other than refs/jj/* (a branch, a local tag, refs/stash,
//     refs/notes/*, a ref of any other name) or from the HEAD of any of the clone's Git
//     worktrees;
//   - every commit Git reaches from an entry of refs/stash's reflog, where `git stash` keeps
//     stash@{1} and older.
//
// It leaves out jj's hidden commits and refs/jj/*, where jj keeps the commits a rewrite hid: those
// are earlier states of visible commits, not unpublished work. jj lists the commits it holds, and
// Git decides each commit only Git holds (gitCommitIsWork). Git then leaves out each commit jj
// listed that origin's branches and tags reach in Git, and fails a read that still lists work on a
// shallow clone whose Git lacks history origin's refs reach, as ReadWork does (lessGitReaches,
// historyWhole): jj records a commit it read while .git/shallow listed it with no parent.
//
// A commit an origin fetch left visible with no working copy, bookmark or tag reaching it counts
// here, though the ordinary read leaves it out: after origin rewrote or deleted a branch and a
// role fetched, jj keeps the branch's old commits visible with no bookmark
// (git.abandon-unreachable-commits = false), and this read does not distinguish them from a side
// head a role made. So a pod whose disk holds such commits is kept, never deleted, wherever the
// daemon asks for this read: the release of a pod no claim owns holds it as unowned_unpushed_work,
// the idle release as unpushed_work, and an update round keeps it and ends with no replacement,
// whatever drift opened the round (internal/daemon's roundKeeps). The daemon asks for this read of
// a pod a pause's hold stands over unused, and of a pod in which a project's pause stopped a role
// for as long as that pod runs, however many roles of the issue have run since (internal/daemon's
// roundClock.needsAllHeads, pods.IdleView.PauseStopCovers). So a pod in which a pause stopped a
// role, and whose disk holds such a commit, stays until an act that does not wait for this read,
// such as a close of the issue's tree, takes it.
//
// mergedHeads, refused before any command as ReadWork refuses them (CheckMergedHeads), are left out
// with their ancestors from both halves, for the reason lessMerged gives: from jj's (allWorkRevset
// through lessMerged), and from Git's walk, which subtracts each head beside origin's branches and
// tags. A head the clone's Git does not hold leaves nothing out and fails nothing: the walk would
// fail on it (`fatal: bad object`), so where heads are given the read first lists those Git holds
// (heldHeads) and hands the walk them alone, and the walk still fails on any other object the clone
// lacks. The working copy's change is ReadWork's: a working copy whose commit is a merged head or an
// ancestor of one holds none.
//
// Every git the read runs is plumbing over the guarded clone's Git directory, never a .git a role
// wrote in the workspace, with the options gitReadOptions gives. One more file of the clone's .git
// has no option: info/grafts, whose entries change a commit's parents, so run's environment must
// name a graft file that does not exist (internal/launcher's launcherReadEnv). With both, no program
// that the clone's configuration names runs, and no replace ref, graft, shallow entry or
// commit-graph file changes which parents Git walks. The read trusts the rest of the clone, which a
// role can also write, and each of these could hide a work commit from it:
//   - its refs under refs/remotes/origin, which the walk subtracts as what origin holds;
//   - its objects, and any object store objects/info/alternates names: plumbing does not check
//     that an object's content matches its id, so a forged object can give a commit other parents;
//   - jj's own view of the commits, which jj keeps from the clone and which a role can rebuild.
//
// Each of them takes a deliberate write by a role that could delete the work as easily. A git that
// fails fails the read, and so does a git that does not know an option of gitReadOptions.
func ReadAllWork(run func(args ...string) (string, error), jj, dir, tempDir string, mergedHeads []string, global ...string) (head string, changed bool, work []string, err error) {
	r := jjRead{run: run, jj: jj, dir: dir, tempDir: tempDir, global: global}
	head, changed, listed, work, err := readWork(r, func() (string, error) {
		return allWorkRevset, nil
	}, mergedHeads)
	if err != nil {
		return "", false, nil, err
	}
	located, err := layoutWorkspace(dir)
	if err != nil {
		return "", false, nil, err
	}
	git := readGit(run, located.Clone)
	tags, err := originTagHeads(r)
	if err != nil {
		return "", false, nil, err
	}
	stashes, err := stashReflog(git)
	if err != nil {
		return "", false, nil, err
	}
	held, err := heldHeads(git, mergedHeads)
	if err != nil {
		return "", false, nil, err
	}
	origin := slices.Concat([]string{"--remotes=origin"}, tags, held)
	if len(work) > 0 {
		if work, err = lessGitReaches(r, git, listed, work, origin); err != nil {
			return "", false, nil, err
		}
	}
	args := slices.Concat([]string{"rev-list", "--exclude=refs/jj/*", "--all"}, stashes, []string{"--not"}, origin)
	refs, err := git(args...)
	if err != nil {
		return "", false, nil, fmt.Errorf("read Git refs: %w", err)
	}
	for _, id := range OutputLines(refs) {
		if slices.Contains(work, id) {
			continue
		}
		holds, err := gitCommitIsWork(git, id)
		if err != nil {
			return "", false, nil, err
		}
		if holds {
			work = append(work, id)
		}
	}
	if err := historyWhole(git, located.Clone, work, origin); err != nil {
		return "", false, nil, err
	}
	return head, changed, work, nil
}

// gitReadOptions are the options before the subcommand of every git ReadWork and ReadAllWork run
// (readGit). The clone's .git and every file its configuration includes are a role's to write, and
// each option keeps one of them from running a program as the reader or from changing which
// parents Git walks (ReadAllWork says what the read still trusts):
//
//   - --no-pager: no pager (core.pager, pager.<command>) runs.
//   - --no-lazy-fetch: an object the clone lacks fails the read, rather than being fetched from a
//     promisor remote by the transport program (core.sshCommand, remote.<name>.uploadpack) or the
//     credential helper that configuration names. git 2.44 and later take the option, and a git
//     that does not know it fails the read. The worker image's git is Debian trixie's 2.47.3.
//   - --no-replace-objects: a ref under refs/replace does not put another commit in the place of
//     one, which would change its description, its change and its parents.
//   - --shallow-file "": no entry of .git/shallow cuts a commit's parents, which would hide every
//     commit behind it. The daemon's clones are whole: ensureRepoClone and its fetches ask for no
//     depth, so such an entry is a role's, written by a fetch with a depth (ReadWork).
//   - --git-dir: the Git directory of clone, the shared clone the guards hold to the layout.
//   - three settings that outrank the clone's own configuration: no signature verification
//     (log.showSignature), no file monitor (core.fsmonitor), and no commit-graph file
//     (core.commitGraph), from which Git would read each commit's parents in place of the commit's
//     own object.
//
// TestTheAllHeadReadRunsNoSignatureProgramTheClonesConfigurationNames,
// TestTheAllHeadReadMakesNoLazyFetchThroughAPromisorTheClonesConfigurationNames and
// TestTheAllHeadReadCountsACommitTheClonesGitFilesHide, in internal/launcher, hold each of them.
func gitReadOptions(clone string) []string {
	return []string{"--no-pager", "--no-lazy-fetch", "--no-replace-objects", "--shallow-file", "",
		"--git-dir=" + filepath.Join(clone, ".git"),
		"-c", "log.showSignature=false", "-c", "core.fsmonitor=false", "-c", "core.commitGraph=false"}
}

// readGit runs one git of a read, through run, with gitReadOptions over the Git directory of clone.
func readGit(run func(args ...string) (string, error), clone string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		return run(slices.Concat([]string{"git"}, gitReadOptions(clone), args)...)
	}
}

// originTagHeads asks jj, through r, the read's jj, which tag targets it knows came from origin. A
// local tag alone does not make its target safe to release. A failed query fails the read rather
// than inventing an answer.
func originTagHeads(r jjRead) ([]string, error) {
	tags, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", `remote_tags(remote=exact:"origin")`, "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return nil, fmt.Errorf("read origin's tags: %w", err)
	}
	return OutputLines(tags), nil
}

// lessGitReaches is listed, the work jj listed under revset in the workspace of r, the read's jj,
// newest first, less each commit Git reaches from origin: the refs and commits a `git rev-list`
// after --not takes as what origin holds. Git walks from the heads of that work, which jj answers
// (heads()), and reads each commit's parents from its own object (git, readGit). jj's parents of a
// commit are Git's, or none where jj read the commit while .git/shallow listed it (ReadWork), so
// every listed commit is under one of those heads in Git too. An answer of no head, or of a head
// that is not a listed commit, fails the read: a walk from no head would leave out every listed
// commit.
func lessGitReaches(r jjRead, git func(args ...string) (string, error), revset string, listed, origin []string) ([]string, error) {
	answered, err := r.withRevset("log", "heads("+revset+")", `commit_id ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("read the heads of the work: %w", err)
	}
	heads := OutputLines(answered)
	if len(heads) == 0 || slices.ContainsFunc(heads, func(id string) bool { return !slices.Contains(listed, id) }) {
		return nil, fmt.Errorf("jj answered %q as the heads of the %d commits of work it listed, which are not commits of that work", heads, len(listed))
	}
	unreached, err := git(slices.Concat([]string{"rev-list"}, heads, []string{"--not"}, origin)...)
	if err != nil {
		return nil, fmt.Errorf("read which of the work origin's refs reach in Git: %w", err)
	}
	kept := make(map[string]bool)
	for _, id := range OutputLines(unreached) {
		kept[id] = true
	}
	return slices.DeleteFunc(listed, func(id string) bool { return !kept[id] }), nil
}

// historyWhole fails where a read lists work, clone has a .git/shallow, and Git lacks a commit of
// the history that origin reaches (origin as lessGitReaches takes it). lessGitReaches leaves
// .git/shallow out, but on its walk from origin Git passes over a commit it lacks without a word,
// so a listed commit that only the missing history reaches would read as one origin does not hold.
// `git rev-list --quiet` over every commit origin reaches stops at the first one Git lacks, and the
// error names the fetch that brings the history in. Only the path's presence is read, never the
// file, which a role can make a fifo: a clone with no .git/shallow holds the history its refs reach,
// and the walk is not made.
func historyWhole(git func(args ...string) (string, error), clone string, work, origin []string) error {
	if len(work) == 0 {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(clone, ".git", "shallow")); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := git(slices.Concat([]string{"rev-list", "--quiet"}, origin)...); err != nil {
		return fmt.Errorf("the clone %s is shallow and its Git lacks part of the history origin's refs reach, so whether origin holds the %d commits of work the read lists cannot be read; `git fetch --unshallow origin` in the clone fetches that history: %w", clone, len(work), err)
	}
	return nil
}

// stashReflog is the commit of every entry of refs/stash's reflog, newest first, through git, which
// runs one git of ReadAllWork's: `git stash` keeps stash@{1} and older there alone. A clone with no
// refs/stash has none, which is no error.
func stashReflog(git func(args ...string) (string, error)) ([]string, error) {
	refs, err := git("for-each-ref", "--format=%(refname)", "refs/stash")
	if err != nil {
		return nil, fmt.Errorf("read whether refs/stash exists: %w", err)
	}
	if !slices.Contains(OutputLines(refs), "refs/stash") {
		return nil, nil
	}
	entries, err := git("rev-list", "--walk-reflogs", "refs/stash")
	if err != nil {
		return nil, fmt.Errorf("read refs/stash's reflog: %w", err)
	}
	return OutputLines(entries), nil
}

// heldHeads is each of mergedHeads that the clone's Git holds as a commit, through git, which runs
// one git of a read's (readGit), and none without running git where no head is given. `git
// rev-list --no-walk --ignore-missing` prints each named commit and skips a name Git does not hold,
// where the walks ReadWork and ReadAllWork make would fail on it (`fatal: bad object`): a clone
// lacks a merged head its fetch found on no branch, as mergedAncestry says. An object that is no
// commit prints nothing either, so the walk is handed commits alone. Git reads a full object id of
// the repository's format as that object before any ref, so here and in the walk a head named bare
// is its commit, whatever ref a role named with its id.
func heldHeads(git func(args ...string) (string, error), mergedHeads []string) ([]string, error) {
	if len(mergedHeads) == 0 {
		return nil, nil
	}
	held, err := git(append([]string{"rev-list", "--no-walk", "--ignore-missing"}, mergedHeads...)...)
	if err != nil {
		return nil, fmt.Errorf("read which merged heads Git holds: %w", err)
	}
	return OutputLines(held), nil
}

// gitCommitIsWork decides commit id, which only Git holds, as WorkRevset decides a jj commit,
// through git: it is work where it has a description or a change. The description is the text
// after the first blank line of the commit object (git cat-file): a header's continuation line,
// such as a signature's, starts with a space, so no header holds a blank line. A change is a
// difference from any parent's tree, and a root commit's is its whole tree (git diff-tree --root -m).
func gitCommitIsWork(git func(args ...string) (string, error), id string) (bool, error) {
	object, err := git("cat-file", "commit", id)
	if err != nil {
		return false, fmt.Errorf("read Git commit %s: %w", id, err)
	}
	if _, description, _ := strings.Cut(object, "\n\n"); strings.TrimSpace(description) != "" {
		return true, nil
	}
	changes, err := git("diff-tree", "--no-commit-id", "--root", "-m", "-r", "--raw", "--no-renames", id)
	if err != nil {
		return false, fmt.Errorf("read Git commit %s's change: %w", id, err)
	}
	return changes != "", nil
}

// readWork is the jj read ReadWork and ReadAllWork share, through r, the read's jj; ReadWork says
// which commands it runs. revset answers the work to list after the read's one snapshot; readWork
// lists it less the merged heads and their ancestors and answers that revset as listed. A check of
// the working copy against the merged heads that answers anything but the working copy's commit
// leaves the change counted, so a reading jj does not answer as expected keeps the pod rather than
// taking it.
func readWork(r jjRead, revset func() (string, error), mergedHeads []string) (head string, changed bool, listed string, work []string, err error) {
	if err := CheckMergedHeads(mergedHeads); err != nil {
		return "", false, "", nil, err
	}
	at, err := r.run(r.command("log", "-R", r.dir, "-r", "@", "--no-graph", "-T", `commit_id ++ " " ++ empty`)...)
	if err != nil {
		return "", false, "", nil, err
	}
	head, empty, _ := strings.Cut(at, " ")
	if head == "" || (empty != "true" && empty != "false") {
		return "", false, "", nil, fmt.Errorf("jj answered %q for the working copy, not its commit and whether it is empty", at)
	}
	changed = empty == "false"
	if changed && len(mergedHeads) > 0 {
		merged, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", "@ & "+mergedAncestry(mergedHeads), "--no-graph", "-T", "commit_id")...)
		if err != nil {
			return "", false, "", nil, fmt.Errorf("read whether the working copy is a merged head or an ancestor of one: %w", err)
		}
		changed = merged != head
	}
	counted, err := revset()
	if err != nil {
		return "", false, "", nil, err
	}
	listed = lessMerged(counted, mergedHeads)
	out, err := r.withRevset("log", listed, `commit_id ++ "\n"`)
	if err != nil {
		return "", false, "", nil, err
	}
	return head, changed, listed, OutputLines(out), nil
}

// SnapshotTaskWorkingCopies records the working copy of each task of issue that the clone of the
// issue's own working copy dir holds, before a read of the clone's work (ReadWork): WorkRevset
// counts the working copy of every workspace of the clone (working_copies()), and jj counts a
// working copy only as its last snapshot left it, while no jj command may have run in a task's
// working copy since its agent last wrote there. A task's working copy is the workspace of the
// clone named for its branch without legion/ and lower-cased, beside the issue's own (TaskDir),
// the part after the key read whole, a later give's `<slug>.<n>` included. A workspace of any
// other name — the clone's own, whose working copy is never snapshotted (onClone), or one of no
// task's branch — is not read, and neither is one whose directory is gone. guard, when not nil,
// runs on each task's directory before any jj command does, as the caller guards the issue's own
// directory (the launcher's GuardJJ), and its refusal is the read's.
//
// run runs one command in the directory it is given, the one its -R names (RunCommand under the
// caller's budget, starter and environment), and answers its trimmed standard output. global are
// jj options the caller puts before each command's own, as for ReadWork. The listing reads no
// working copy (--ignore-working-copy); each recording takes the task's working-copy lock without
// waiting (tryLockTaskCopy) and then reads the working-copy commit, which snapshots it, as
// ReadWork's first command does the issue's. Where another holder has the lock (such as a
// ProvisionTask checkout), the read fails rather than waiting on jj's working-copy lock while
// holding jj's git lock of the clone, so the pod is kept. An error other than a missing directory
// fails the recording, so the caller answers no read rather than one that says the disk holds no
// work.
func SnapshotTaskWorkingCopies(run func(dir string, args ...string) (string, error), jj, dir, issue string, guard func(dir string) error, global ...string) error {
	command := func(args ...string) []string {
		return append(append([]string{jj}, global...), args...)
	}
	listed, err := run(dir, command("workspace", "list", "-R", dir, "--ignore-working-copy", "-T", `name ++ "\n"`)...)
	if err != nil {
		return err
	}
	prefix := strings.ToLower(issue) + "."
	for _, name := range OutputLines(listed) {
		part, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		branch := claim.TaskBranch(issue, part)
		taskDir, err := TaskDir(dir, branch)
		if err != nil || filepath.Base(taskDir) != name {
			continue
		}
		if _, err := os.Lstat(taskDir); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return fmt.Errorf("the working copy of %s: %w", branch, err)
		}
		if guard != nil {
			if err := guard(taskDir); err != nil {
				return err
			}
		}
		unlock, err := tryLockTaskCopy(taskDir)
		if err != nil {
			return err
		}
		_, err = run(taskDir, command("log", "-R", taskDir, "-r", "@", "--no-graph", "-T", "commit_id")...)
		unlock()
		if err != nil {
			return err
		}
	}
	return nil
}
