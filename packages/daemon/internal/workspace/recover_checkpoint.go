package workspace

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const copyRecoveryFile = "legion-copy-recovery"
const keptMergeFile = "legion-kept-merge"

type copyRecovery struct {
	Operation string
	Head      string
	Merge     string
	Attempt   string `json:",omitempty"`
}

func (copy staleWorkspace) readRecovery(name string) (copyRecovery, error) {
	var state copyRecovery
	jj, err := openJJ(copy.ws.Dir, nil)
	if err != nil {
		return state, err
	}
	defer jj.Close()
	path := filepath.Join(jj.Name(), name)
	file, err := rolefile.OpenRegular(int(jj.Fd()), name, path, unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	defer file.Close()
	body, err := rolefile.ReadBounded(file, path, 512)
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(body, &state); err != nil {
		return state, fmt.Errorf("read recovery state for %s: %w", copy.ws.Dir, err)
	}
	if !operationIDPattern.MatchString(state.Operation) || state.Head != "" && !commitid.Valid(state.Head) ||
		state.Merge != "" && (!commitid.Valid(state.Merge) || state.Head == "") ||
		state.Attempt != "" && (state.Head == "" || !recoveryAttemptPattern.MatchString(state.Attempt)) {
		return state, fmt.Errorf("invalid recovery state for %s", copy.ws.Dir)
	}
	return state, nil
}

func (copy staleWorkspace) writeRecovery(target string, state copyRecovery) error {
	jj, err := openJJ(copy.ws.Dir, nil)
	if err != nil {
		return err
	}
	defer jj.Close()
	fd := int(jj.Fd())
	if state.Operation == "" {
		if err := rolefile.Unlinkat(fd, target, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return jj.Sync()
	}
	name := target + "-" + rand.Text()
	file, err := rolefile.OpenRegular(fd, name, filepath.Join(jj.Name(), name), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer rolefile.Unlinkat(fd, name, 0)
	writeErr := json.NewEncoder(file).Encode(state)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := unix.Renameat(fd, name, fd, target); err != nil {
		return err
	}
	return jj.Sync()
}

func (copy staleWorkspace) joinAndRestore(recorded string, steps Steps) error {
	steps.Begin("join-workspace-operation")
	if _, err := copy.read("op", "integrate", recorded); err != nil {
		return err
	}
	joinTemplate := fmt.Sprintf(`if(parents.len() == 2 && parents.filter(|p| p.id().short(128) == %q).len() == 1, id ++ " " ++ parents.map(|p| p.id()).join(" ") ++ "\n")`, recorded)
	joins, err := copy.read("op", "log", "--no-graph", "-T", joinTemplate)
	if err != nil {
		return err
	}
	line, _, _ := strings.Cut(joins, "\n")
	fields := strings.Fields(line)
	if len(fields) != 3 || !operationIDPattern.MatchString(fields[0]) || !operationIDPattern.MatchString(fields[1]) || !operationIDPattern.MatchString(fields[2]) {
		return fmt.Errorf("read the join of workspace %s: jj did not name both operation parents", copy.ws.Dir)
	}
	join, other := fields[0], fields[1]
	if other == recorded {
		other = fields[2]
	}
	restoreTemplate := fmt.Sprintf(`if(description.first_line() == %q && parents.filter(|p| p.id().short(128) == %q).len() == 1, id)`, "restore to operation "+other, join)
	restored, err := copy.read("op", "log", "--no-graph", "-T", restoreTemplate)
	if err != nil {
		return err
	}
	if restored == "" {
		if _, err := copy.read("--at-op", join, "op", "restore", other); err != nil {
			return err
		}
	}
	if _, err := copy.read("git", "import", "--config=git.abandon-unreachable-commits=false"); err != nil {
		return err
	}
	return copy.writeRecovery(copyRecoveryFile, copyRecovery{})
}

func (copy staleWorkspace) keepRef() (string, error) {
	name, err := workspaceName(copy.ws.Bookmark)
	if err != nil {
		return "", err
	}
	return "refs/legion/keep/" + name, nil
}

func (copy staleWorkspace) keepMerge(recorded string) error {
	merge, err := copy.read("log", "--no-graph", "-r", "@", "-T", "if(parents.len() > 1, commit_id)", "--at-op", recorded)
	if err != nil || merge == "" {
		return err
	}
	if !commitid.Valid(merge) {
		return fmt.Errorf("read merge revision of workspace %s: jj did not give a single full commit ID", copy.ws.Dir)
	}
	if err := copy.pinMerge(merge); err != nil {
		return err
	}
	return copy.writeRecovery(keptMergeFile, copyRecovery{Operation: recorded, Head: merge})
}

func (copy staleWorkspace) pinMerge(merge string) error {
	ref, err := copy.keepRef()
	if err != nil {
		return err
	}
	_, err = copy.cloneGit("update-ref", ref, merge)
	return err
}

func (copy staleWorkspace) cloneGit(args ...string) (string, error) {
	return copy.git([]string{"--git-dir=" + filepath.Join(copy.ws.Clone, ".git")}, args...)
}

func (copy staleWorkspace) worktreeGit(args ...string) (string, error) {
	gitDir, dir, present, err := taskGitWorktreeTarget(copy.ws)
	if err != nil {
		return "", err
	}
	if !present {
		return "", fmt.Errorf("the Git worktree of %s is not registered", copy.ws.Dir)
	}
	return copy.git([]string{"--git-dir=" + gitDir, "--work-tree=" + dir}, args...)
}

func (copy staleWorkspace) git(paths []string, args ...string) (string, error) {
	argv := slices.Concat([]string{"git"}, paths, args)
	result, err := RunChecked(copy.ctx, copy.run, argv, []string{"GIT_NO_LAZY_FETCH=1"}, copy.ws.Dir)
	return strings.TrimSpace(result.Stdout), err
}

func (copy staleWorkspace) startCollectedRecovery(recorded string, steps Steps, log func(string)) error {
	head, err := copy.worktreeGit("rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if !commitid.Valid(head) {
		return fmt.Errorf("read Git HEAD for workspace %s: no full commit ID", copy.ws.Dir)
	}
	state := copyRecovery{Operation: recorded, Head: head, Attempt: rand.Text()}
	kept, err := copy.readRecovery(keptMergeFile)
	if err != nil {
		return err
	}
	if kept.Operation == recorded && kept.Head != "" {
		ref, err := copy.keepRef()
		if err != nil {
			return err
		}
		at, err := copy.cloneGit("for-each-ref", "--format=%(objectname)", ref)
		if err != nil {
			return err
		}
		if at == kept.Head {
			parents, err := copy.gitParents(kept.Head)
			if err != nil {
				log(fmt.Sprintf("Could not read previously kept Git merge %s for %s: %v", kept.Head, copy.ws.Dir, err))
			} else if len(parents) > 1 && parents[0] == head {
				state.Merge = kept.Head
			}
		}
	}
	if state.Merge == "" {
		log(fmt.Sprintf("Searching Git for a retained merge of %s (up to %s)", copy.ws.Dir, mergeScanTimeout))
		candidates, err := copy.findCollectedMerges(recorded, head)
		if err != nil {
			log(fmt.Sprintf("Could not identify a retained merge for %s; using Git HEAD %s: %v", copy.ws.Dir, head, err))
		} else {
			state.Merge = copy.selectCollectedMerge(candidates, log)
		}
	}
	if copy.ctx.Err() != nil {
		return copy.ctx.Err()
	}
	if state.Merge == "" {
		if _, err := copy.cloneGit("cat-file", "-e", head+"^{commit}"); err != nil {
			if copy.ctx.Err() != nil {
				return copy.ctx.Err()
			}
			return workspaceLayoutError{fmt.Errorf("checkout mismatch in %s: operation %.12s was collected and no merge or Git HEAD %s can be read: %w",
				copy.ws.Dir, recorded, head, err)}
		}
	}
	if err := copy.writeRecovery(copyRecoveryFile, state); err != nil {
		return err
	}
	return copy.recoverCollected(recorded, state, steps, log)
}

func (copy staleWorkspace) gitParents(revision string) ([]string, error) {
	body, err := copy.cloneGit("cat-file", "commit", revision)
	if err != nil {
		return nil, err
	}
	header, _, _ := strings.Cut(body, "\n\n")
	var parents []string
	for line := range strings.Lines(header) {
		if parent, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "parent "); ok {
			if !commitid.Valid(parent) {
				return nil, fmt.Errorf("invalid Git parent for commit %s in %s", revision, copy.ws.Dir)
			}
			parents = append(parents, parent)
		}
	}
	return parents, nil
}

func (copy staleWorkspace) recoverCollected(recorded string, state copyRecovery, steps Steps, log func(string)) error {
	if state.Attempt == "" {
		state.Attempt = rand.Text()
		if err := copy.writeRecovery(copyRecoveryFile, state); err != nil {
			return err
		}
	}
	if recorded == state.Operation {
		steps.Begin("update-stale")
		if err := copy.runCollectedStep(state, "workspace", "update-stale"); err != nil {
			return err
		}
	}
	if err := copy.recoverCollectedHead(state); err != nil {
		return err
	}
	commit, err := copy.read("log", "--no-graph", "-r", "@", "-T", "commit_id")
	if err != nil {
		return err
	}
	if !commitid.Valid(commit) {
		return fmt.Errorf("read recovered workspace %s: jj did not give a single full commit ID", copy.ws.Dir)
	}
	issue, _, _ := strings.Cut(strings.TrimPrefix(copy.ws.Bookmark, "legion/"), ".")
	log(fmt.Sprintf("%s: Jujutsu recovered working copy %s at commit %s", issue, copy.ws.Dir, commit))
	recoveredAt, err := copy.checkoutOperation()
	if err != nil {
		return err
	}
	if err := copy.keepMerge(recoveredAt); err != nil {
		return err
	}
	return copy.writeRecovery(copyRecoveryFile, copyRecovery{})
}

func (copy staleWorkspace) recoverCollectedHead(state copyRecovery) error {
	parents, err := copy.read("log", "--no-graph", "-r", "@", "-T", `parents.map(|p| p.commit_id()).join(" ")`)
	if err != nil {
		return err
	}
	if state.Merge == "" {
		if parents != state.Head {
			if _, err := copy.worktreeGit("update-ref", "--no-deref", "HEAD", state.Head); err != nil {
				return err
			}
		}
		return copy.runCollectedStep(state, "status")
	}
	keptParents, err := copy.gitParents(state.Merge)
	if err != nil {
		return err
	}
	if slices.Equal(strings.Fields(parents), keptParents) {
		restored, err := copy.mergeEvolutionContains("@", state.Merge)
		if err != nil || restored {
			return err
		}
	}
	if commitid.Valid(parents) && parents != state.Merge {
		actual, err := copy.gitParents(parents)
		if err != nil {
			return err
		}
		if slices.Equal(actual, keptParents) {
			restored, err := copy.mergeEvolutionContains("@-", state.Merge)
			if err != nil {
				return err
			}
			if restored {
				return copy.squashAndEditRecoveredMerge(state, parents)
			}
		}
	}
	if parents != state.Merge {
		if _, err := copy.worktreeGit("update-ref", "--no-deref", "HEAD", state.Merge); err != nil {
			return err
		}
		if err := copy.runCollectedStep(state, "status"); err != nil {
			return err
		}
	}
	return copy.squashAndEditRecoveredMerge(state, state.Merge)
}

func (copy staleWorkspace) squashAndEditRecoveredMerge(state copyRecovery, merge string) error {
	if err := copy.runCollectedStep(state, "squash", "--from", "@ & ~empty()", "--into", byCommitID(merge), "--use-destination-message"); err != nil {
		return err
	}
	return copy.editRecoveredMerge(state)
}

func (copy staleWorkspace) mergeEvolutionContains(revision, kept string) (bool, error) {
	template := fmt.Sprintf(`if(commit.commit_id().short(64) == %q, commit.commit_id())`, kept)
	found, err := copy.read("evolog", "--no-graph", "-r", revision, "-T", template)
	return found == kept, err
}

func (copy staleWorkspace) runCollectedStep(state copyRecovery, args ...string) error {
	args = append(slices.Concat([]string{"jj"}, args), state.operationTag())
	_, err := RunCheckedIn(copy.ctx, copy.run, copy.ws, args)
	return err
}

func (state copyRecovery) operationTag() string {
	return fmt.Sprintf("--config=legion.copy-recovery=%q", state.Attempt)
}

func (copy staleWorkspace) recoveryMatchesCheckout(recorded string, state copyRecovery) (bool, error) {
	if recorded != state.Operation {
		if state.Attempt == "" {
			return false, nil
		}
		attributes, err := copy.read("op", "log", "--no-graph", "--limit=1", "-T", "attributes", "--at-op", recorded)
		if err != nil {
			if operationWasCollected(err, recorded) {
				return false, nil
			}
			return false, err
		}
		if !slices.Contains(strings.Fields(attributes), "'"+state.operationTag()+"'") {
			return false, nil
		}
	}
	head, err := copy.worktreeGit("rev-parse", "--verify", "HEAD")
	if err != nil {
		return false, err
	}
	if !commitid.Valid(head) {
		return false, fmt.Errorf("read Git HEAD for workspace %s: no full commit ID", copy.ws.Dir)
	}
	if head == state.Head {
		return true, nil
	}
	if recorded == state.Operation {
		return false, nil
	}
	if head == state.Merge {
		return true, nil
	}
	parents, err := copy.read("log", "--no-graph", "-r", "@", "-T", `parents.map(|p| p.commit_id()).join(" ")`, "--at-op", recorded)
	parent, _, _ := strings.Cut(parents, " ")
	return commitid.Valid(parent) && head == parent, err
}

func (copy staleWorkspace) editRecoveredMerge(state copyRecovery) error {
	parent, err := copy.read("log", "--no-graph", "-r", "@-", "-T", "commit_id")
	if err != nil {
		return err
	}
	if !commitid.Valid(parent) {
		return fmt.Errorf("read the recovered merge of %s: jj did not give a single full commit ID", copy.ws.Dir)
	}
	return copy.runCollectedStep(state, "edit", byCommitID(parent))
}
