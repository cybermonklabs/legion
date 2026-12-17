package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// SavedRefPrefix is where on origin a backlog pause saves an issue's unpushed work: one branch per
// working copy, legion-saved/<KEY>/<working copy's name> (SavedRef), which a person finds in the
// repository's branch list and which no ruleset of the issue's legion/ branches matches.
const SavedRefPrefix = "refs/heads/" + savedBookmarkPrefix

// savedBookmarkPrefix is the saved branches' prefix. The restore fetches a saved branch into a
// local branch of the same name, which jj imports as a mutable bookmark, since jj resolves no
// commit its view does not hold and edits none an untracked remote bookmark holds. jj deletes it
// again, not git: an import of a branch git deleted abandons the commits it alone reached, the
// working copy's among them, where git.abandon-unreachable-commits is on.
const savedBookmarkPrefix = "legion-saved/"

// copyWorkRevset is the work one working copy holds that origin does not: WorkRevset read from
// that copy's own working copy alone.
const copyWorkRevset = `(::@ ~ ::(remote_bookmarks() | tags())) ~ (empty() & description(exact:""))`

// SavedCopy is one working copy's saved work: the ref on origin and the working-copy commit it
// holds.
type SavedCopy struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}

// SavedRef is the ref a save pushes the working copy named copy of issue to.
func SavedRef(issue, copy string) string {
	return SavedRefPrefix + issue + "/" + copy
}

// preSessionCopyName is the name the release before gave the shared copy of the branch a session's
// copy named name works, <key> or <key>.<part>, and whether name is a session's copy: the name less
// its last agentCopyMarker and an agent that can have copies (copyAgent, copyNamed).
func preSessionCopyName(name string) (string, bool) {
	cut := strings.LastIndex(name, agentCopyMarker)
	if cut <= 0 || !copyAgent(claim.Agent(name[cut+len(agentCopyMarker):])) {
		return "", false
	}
	return name[:cut], true
}

// SharedCopyBranch is the branch whose shared copy a save of issue names copy (SavedRef), as the
// release before named its copies: issue's own branch for <key>, a task's for <key>.<part>. ok is
// false for a session's copy (preSessionCopyName) and for a name of no copy of issue. A launch a
// daemon of the release before made restores these saves (internal/shim's restoreAtLaunch).
func SharedCopyBranch(issue, copy string) (string, bool) {
	if _, session := preSessionCopyName(copy); session {
		return "", false
	}
	key := strings.ToLower(issue)
	if copy == key {
		return claim.IssueBranch(issue), true
	}
	if part, ok := strings.CutPrefix(copy, key+"."); ok && part != "" {
		return claim.TaskBranch(issue, part), true
	}
	return "", false
}

// SaveWork pushes, for each working copy of issue in the clone of dir (the issue's own working
// copy) that holds work origin does not hold, its working-copy commit to SavedRef on origin, with
// the git credential of the environment run runs in. A copy that holds nothing saves nothing. It
// answers the refs it pushed. Work that no working copy reaches, such as a commit under a local
// bookmark alone, is refused naming its commits, since no copy's ref would carry it; so is a
// merged head that is not a commit id (CheckMergedHeads). mergedHeads are left out as ReadWork
// leaves them out. A saved branch whose commit the copy's working copy does not reach is saved work
// a restore has not put back, and the save is refused naming it rather than push over it.
func SaveWork(run func(dir string, args ...string) (string, error), jj, git, dir, issue string, mergedHeads []string) ([]SavedCopy, error) {
	if err := CheckMergedHeads(mergedHeads); err != nil {
		return nil, err
	}
	if filepath.Base(dir) != strings.ToLower(issue) {
		return nil, fmt.Errorf("the working copy %s is not the issue %s's own", dir, issue)
	}
	if _, err := run(dir, jj, "log", "-R", dir, "-r", "@", "--no-graph", "-T", "commit_id"); err != nil {
		return nil, err
	}
	tasks, err := snapshotTaskCopies(run, jj, dir, issue, nil)
	if err != nil {
		return nil, err
	}
	var saved []SavedCopy
	for _, copy := range append([]string{dir}, tasks...) {
		held, err := run(copy, jj, "log", "-R", copy, "--ignore-working-copy", "-r", lessMerged(copyWorkRevset, mergedHeads), "--no-graph", "-T", `commit_id ++ "\n"`, "--limit", "1")
		if err != nil {
			return nil, err
		}
		if held == "" {
			continue
		}
		head, err := run(copy, jj, "log", "-R", copy, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
		if err != nil {
			return nil, err
		}
		saved = append(saved, SavedCopy{Ref: SavedRef(issue, filepath.Base(copy)), Commit: head})
	}
	gitDir, err := run(dir, jj, "git", "root", "-R", dir)
	if err != nil {
		return nil, err
	}
	if len(saved) > 0 {
		onOrigin, err := savedRefs(run, git, dir, gitDir, issue)
		if err != nil {
			return nil, err
		}
		push := []string{git, "--git-dir=" + gitDir, "push", "--quiet", "origin"}
		for _, copy := range saved {
			if old := onOrigin[copy.Ref]; old != "" && old != copy.Commit {
				copyDir := filepath.Join(filepath.Dir(dir), strings.TrimPrefix(copy.Ref, SavedRef(issue, "")))
				back, err := savedWorkBack(run, jj, copyDir, old)
				if err != nil {
					return nil, err
				}
				if !back {
					return nil, fmt.Errorf("the branch %s of origin holds saved work (commit %s) that no restore put back in this working copy, so the save does not push over it: in %s, fetch it with `jj git fetch --remote origin --branch %s` and merge it into the copy with `jj new @ %s`, or delete the branch, then save again",
						strings.TrimPrefix(copy.Ref, "refs/heads/"), old, copyDir, strings.TrimPrefix(copy.Ref, "refs/heads/"), old)
				}
			}
			push = append(push, "+"+copy.Commit+":"+copy.Ref)
		}
		if _, err := run(dir, push...); err != nil {
			return nil, err
		}
	}
	unsaved := lessMerged(WorkRevset, mergedHeads)
	if len(saved) > 0 {
		heads := make([]string, len(saved))
		for i, copy := range saved {
			heads[i] = copy.Commit
		}
		unsaved = "(" + unsaved + ") ~ " + mergedAncestry(heads)
	}
	left, err := run(dir, jj, "log", "-R", dir, "--ignore-working-copy", "-r", unsaved, "--no-graph", "-T", `commit_id ++ "\n"`)
	if err != nil {
		return nil, err
	}
	if commits := OutputLines(left); len(commits) > 0 {
		return nil, fmt.Errorf("no working copy reaches %s, which origin does not hold, so no saved ref carries it: push it, or put a working copy on it, then save again", fewCommits(commits))
	}
	return saved, nil
}

// savedWorkBack is whether the working copy dir stands on the saved commit old: old's change, as
// the copy has since amended it, is the working copy or under it. A working-copy commit is
// rewritten at each snapshot, so the commit a save pushed is no longer in ::@ once the copy is
// edited again, while its change is. A copy whose clone has never held old has not put it back.
func savedWorkBack(run func(dir string, args ...string) (string, error), jj, dir, old string) (bool, error) {
	change, err := run(dir, jj, "log", "-R", dir, "--ignore-working-copy", "-r", "present(commit_id("+old+"))", "--no-graph", "-T", "change_id")
	if err != nil || change == "" {
		return false, err
	}
	reached, err := run(dir, jj, "log", "-R", dir, "--ignore-working-copy", "-r", "present(change_id("+change+")) & ::@", "--no-graph", "-T", "commit_id")
	return reached != "", err
}

// SavedCopies names each working copy of issue that a save pushed work for (SavedRef), as origin
// lists the branches, read from the working copy dir with the git credential of the environment
// run runs in.
func SavedCopies(run func(dir string, args ...string) (string, error), jj, git, dir, issue string) ([]string, error) {
	gitDir, err := run(dir, jj, "git", "root", "-R", dir)
	if err != nil {
		return nil, err
	}
	refs, err := savedRefs(run, git, dir, gitDir, issue)
	if err != nil {
		return nil, err
	}
	copies := make([]string, 0, len(refs))
	for ref := range refs {
		copies = append(copies, strings.TrimPrefix(ref, SavedRef(issue, "")))
	}
	slices.Sort(copies)
	return copies, nil
}

// savedRefs is each saved branch of issue on origin, by ref, with the commit it holds.
func savedRefs(run func(dir string, args ...string) (string, error), git, dir, gitDir, issue string) (map[string]string, error) {
	listed, err := run(dir, git, "--git-dir="+gitDir, "ls-remote", "origin", SavedRef(issue, "")+"*")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range OutputLines(listed) {
		if commit, ref, ok := strings.Cut(line, "\t"); ok {
			refs[ref] = commit
		}
	}
	return refs, nil
}

// RestoreSaved puts the working copy dir of issue back on the work a save pushed for it
// (SavedRef), fetched from origin with the git credential of the environment run runs in, and
// deletes that branch once the copy stands on it. It answers whether the copy had saved work. A
// session's copy with no save of its own name takes the save the release before made of its
// branch's shared copy, <key> or <key>.<part> (preSessionCopyName), so such a save goes into the
// first session copy of its branch to be restored, and, its branch deleted, into no later one. A
// copy that already stands on its saved work, edited since or not (savedWorkBack), only has the
// branch deleted. A copy that holds other work of its own is refused naming the branch, which
// stays on origin. The branch is fetched, tracked
// and deleted through jj alone: a tracked bookmark's commit is mutable where an untracked remote
// bookmark's is not, and jj's own push of the deletion leaves no git-side ref deletion for an
// import to abandon the working copy over.
func RestoreSaved(run func(dir string, args ...string) (string, error), jj, git, dir, issue string) (bool, error) {
	name, key := filepath.Base(dir), strings.ToLower(issue)
	if name != key && !strings.HasPrefix(name, key+".") {
		return false, fmt.Errorf("the working copy %s is not one of the issue %s's", dir, issue)
	}
	gitDir, err := run(dir, jj, "git", "root", "-R", dir)
	if err != nil {
		return false, err
	}
	saved := func(name string) (string, string, error) {
		ref := SavedRef(issue, name)
		listed, err := run(dir, git, "--git-dir="+gitDir, "ls-remote", "origin", ref)
		if err != nil {
			return "", "", err
		}
		commit, _, _ := strings.Cut(listed, "\t")
		if commit != "" && !commitID.MatchString(commit) {
			return "", "", fmt.Errorf("origin answered %q for %s, not a commit id", listed, ref)
		}
		return ref, commit, nil
	}
	ref, commit, err := saved(name)
	if err != nil {
		return false, err
	}
	if shared, ok := preSessionCopyName(name); commit == "" && ok {
		// Every session copy of the branch falls back to the one save the release before made of
		// its shared copy, and two that restore at once would both take it: the fallback holds the
		// lock of that shared copy's name (lockTaskCopy) and reads the save again under it, so the
		// second finds it deleted.
		unlock, err := lockTaskCopy(context.Background(), filepath.Join(filepath.Dir(dir), shared), func(string) {})
		if err != nil {
			return false, err
		}
		defer unlock()
		if ref, commit, err = saved(shared); err != nil {
			return false, err
		}
	}
	if commit == "" {
		return false, nil
	}
	if _, err := run(dir, jj, "log", "-R", dir, "-r", "@", "--no-graph", "-T", "commit_id"); err != nil {
		return false, err
	}
	back, err := savedWorkBack(run, jj, dir, commit)
	if err != nil {
		return false, err
	}
	bookmark := strings.TrimPrefix(ref, "refs/heads/")
	if _, err := run(dir, jj, "git", "fetch", "-R", dir, "--remote", "origin", "--branch", "exact:"+bookmark); err != nil {
		return false, err
	}
	if _, err := run(dir, jj, "bookmark", "track", "-R", dir, bookmark+"@origin"); err != nil {
		return false, err
	}
	if !back {
		own, err := run(dir, jj, "log", "-R", dir, "--ignore-working-copy", "-r", copyWorkRevset, "--no-graph", "-T", `commit_id ++ "\n"`)
		if err != nil {
			return false, err
		}
		if commits := OutputLines(own); len(commits) > 0 {
			return false, fmt.Errorf("the working copy %s holds %s of its own, so its saved work on the branch %s of origin (commit %s) was not put back: merge it into the copy by hand with `jj new @ %s`, then delete the branch with `jj bookmark delete %s` and `jj git push --bookmark %s`",
				dir, fewCommits(commits), bookmark, commit, commit, bookmark, bookmark)
		}
		if _, err := run(dir, jj, "edit", "-R", dir, "commit_id("+commit+")"); err != nil {
			return false, err
		}
	}
	if _, err := run(dir, jj, "bookmark", "delete", "-R", dir, bookmark); err != nil {
		return false, err
	}
	if _, err := run(dir, jj, "git", "push", "-R", dir, "--remote", "origin", "--bookmark", bookmark); err != nil {
		return false, err
	}
	return true, nil
}
