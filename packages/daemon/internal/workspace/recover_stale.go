package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const (
	pendingWorkspaceRecovery = "legion-stale-pending"
	workspaceRecoveryPrefix  = "legion-stale-recovery-"
)

var (
	recordedWorkspaceOperation = regexp.MustCompile(`(?m)^Current operation: OperationId\("([0-9a-f]{128})"\)$`)
	operationIDPattern         = regexp.MustCompile(`^[0-9a-f]{128}$`)
	commitTreeFields           = regexp.MustCompile(`(?ms)^    (root_tree: .*?^    conflict_labels: .*?),\n    change_id:`)
	recoveryNoncePattern       = regexp.MustCompile(`^[A-Z2-7]{26}$`)
)

type staleWorkspace struct {
	ctx context.Context
	run Runner
	ws  Workspace
}

type pendingStaleUpdate struct {
	operation, before, nonce string
}

func updateRetainedWorkspace(ctx context.Context, run Runner, ws Workspace, steps Steps, log func(string)) error {
	copy := staleWorkspace{ctx, run, ws}
	jj, err := openJJ(ws.Dir, nil)
	if err != nil {
		return err
	}
	defer jj.Close()
	pending, err := readPendingStaleUpdate(jj)
	if err != nil {
		return err
	}
	head, err := copy.read("op", "log", "--limit=1", "--no-graph", "-T", "id")
	if err != nil {
		if pending.nonce != "" && strings.Contains(err.Error(), `Error: The "@" expression resolved to more than one operation`) {
			return copy.resumeUpdate(jj, pending, steps, log)
		}
		return err
	}
	if !operationIDPattern.MatchString(head) {
		return fmt.Errorf("read the current operation of workspace %s: jj op log gave no single operation ID", ws.Dir)
	}
	debug, err := copy.read("debug", "working-copy")
	if err != nil {
		return err
	}
	ids := recordedWorkspaceOperation.FindAllStringSubmatch(debug, -1)
	if len(ids) != 1 {
		return fmt.Errorf("read the operation of workspace %s: jj debug working-copy gave no single operation ID", ws.Dir)
	}
	recorded := ids[0][1]
	if head == recorded {
		return copy.finishPending(jj, pending, log)
	}
	before, err := copy.commitAt(recorded)
	if err != nil {
		if !strings.Contains(err.Error(), `Error: No operation ID matching "`+recorded+`"`) {
			return err
		}
		return copy.resumeUpdate(jj, pending, steps, log)
	}
	ops, err := copy.read("op", "log", "--no-graph", "-T", `id ++ "\n"`, "--at-op", head)
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(ops), recorded) {
		return fmt.Errorf("workspace %s recorded operation %s beside the current operation %s. Run jj op integrate in the workspace before provisioning again", ws.Dir, recorded, head)
	}
	current, err := copy.commitAt(head)
	if err != nil {
		return err
	}
	same, err := copy.sameTree(before, current)
	if err != nil {
		return err
	}
	if same {
		return copy.finishPending(jj, pending, log)
	}
	if pending.nonce == "" {
		pending = pendingStaleUpdate{recorded, before, rand.Text()}
		if err := writeRecoveryFile(jj, pendingWorkspaceRecovery, pending.operation+"\n"+pending.before+"\n"+pending.nonce+"\n"); err != nil {
			return err
		}
	}
	return copy.resumeUpdate(jj, pending, steps, log)
}

func (copy staleWorkspace) resumeUpdate(jj *os.File, pending pendingStaleUpdate, steps Steps, log func(string)) error {
	if err := copy.update(steps, pending.nonce); err != nil {
		return err
	}
	return copy.finishPending(jj, pending, log)
}

func (copy staleWorkspace) update(steps Steps, nonce string) error {
	steps.Begin("update-stale")
	args := []string{"jj", "workspace", "update-stale"}
	if nonce != "" {
		args = append(args, "--config=legion.recovery="+TOMLString(nonce))
	}
	_, err := RunCheckedIn(copy.ctx, copy.run, copy.ws, args)
	return err
}

func (copy staleWorkspace) read(args ...string) (string, error) {
	argv := append([]string{"jj", "--ignore-working-copy", "--color=never"}, args...)
	for _, arg := range args {
		if arg == "--at-op" {
			result, err := RunCheckedIn(copy.ctx, copy.run, copy.ws, argv)
			return strings.TrimSpace(result.Stdout), err
		}
	}
	result, err := RunCheckedIn(copy.ctx, copy.run, copy.ws, append(argv, "--at-op=@"))
	return strings.TrimSpace(result.Stdout), err
}

func (copy staleWorkspace) commitAt(op string) (string, error) {
	commit, err := copy.read("log", "--no-graph", "-r", "@", "-T", "commit_id", "--at-op", op)
	if err == nil && !commitid.Valid(commit) {
		err = fmt.Errorf("read workspace %s at operation %s: jj log gave no single full commit ID", copy.ws.Dir, op)
	}
	return commit, err
}

func (copy staleWorkspace) sameTree(first, second string) (bool, error) {
	if first == second {
		return true, nil
	}
	tree := func(commit string) (string, error) {
		dump, err := copy.read("debug", "object", "commit", commit)
		if err != nil {
			return "", err
		}
		fields := commitTreeFields.FindStringSubmatch(dump)
		if fields == nil {
			return "", fmt.Errorf("jj debug object commit %s gave no tree and conflict labels", commit)
		}
		return fields[1], nil
	}
	a, err := tree(first)
	if err != nil {
		return false, err
	}
	b, err := tree(second)
	return a == b, err
}

func readPendingStaleUpdate(jj *os.File) (pendingStaleUpdate, error) {
	body, err := readRecoveryFile(jj, pendingWorkspaceRecovery)
	if errors.Is(err, fs.ErrNotExist) {
		return pendingStaleUpdate{}, nil
	}
	if err != nil {
		return pendingStaleUpdate{}, err
	}
	fields := strings.Fields(body)
	if len(fields) != 3 || !operationIDPattern.MatchString(fields[0]) || !commitid.Valid(fields[1]) || !recoveryNoncePattern.MatchString(fields[2]) {
		return pendingStaleUpdate{}, fmt.Errorf("the recorded stale update in %s does not name its operation, prior commit and command", filepath.Dir(jj.Name()))
	}
	return pendingStaleUpdate{fields[0], fields[1], fields[2]}, nil
}

func (copy staleWorkspace) finishPending(jj *os.File, pending pendingStaleUpdate, log func(string)) error {
	if pending.nonce == "" {
		return nil
	}
	if err := copy.recover(pending, jj, log); err != nil {
		return err
	}
	if err := rolefile.Unlinkat(int(jj.Fd()), pendingWorkspaceRecovery, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return jj.Sync()
}

func (copy staleWorkspace) recover(pending pendingStaleUpdate, jj *os.File, log func(string)) error {
	template := fmt.Sprintf(`if(description == "snapshot working copy" && attributes.contains(%q), id ++ " " ++ parents.map(|p| p.id()).join(" ") ++ "\n")`, pending.nonce)
	snapshots, err := copy.read("op", "log", "--no-graph", "-T", template)
	if err != nil {
		return err
	}
	successors := make(map[string]string)
	for _, line := range OutputLines(snapshots) {
		ids := strings.Fields(line)
		if len(ids) != 2 || !operationIDPattern.MatchString(ids[0]) || !operationIDPattern.MatchString(ids[1]) {
			continue
		}
		if successors[ids[1]] != "" {
			return fmt.Errorf("jj op log in %s found multiple snapshots from the same operation for the interrupted stale update", copy.ws.Dir)
		}
		successors[ids[1]] = ids[0]
	}
	var found string
	for next := successors[pending.operation]; next != ""; next = successors[next] {
		found = next
	}
	if found == "" {
		return nil
	}
	kept, err := copy.commitAt(found)
	if err != nil {
		return err
	}
	current, err := copy.commitAt("@")
	if err != nil {
		return fmt.Errorf("workspace %s saved edits in commit %s: %w", copy.ws.Dir, kept, err)
	}
	same, err := copy.sameTree(kept, current)
	if err != nil || same {
		return err
	}
	if _, err := copy.git("", 0, "update-ref", "refs/legion/workspace-recovery/"+kept, kept); err != nil {
		return fmt.Errorf("retain the recovered edits in %s at commit %s: %w", copy.ws.Dir, kept, err)
	}
	if copy.restorePatch(pending.before, kept) {
		return nil
	}
	issue, _, _ := strings.Cut(filepath.Base(copy.ws.Dir), ".")
	notice := workspaceRecoveryNotice(copy.ws.Dir, strings.ToUpper(issue), kept)
	log(notice)
	if err := writeRecoveryFile(jj, workspaceRecoveryPrefix+kept, kept+"\n"); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("record the recovered edits in %s at commit %s: %w", copy.ws.Dir, kept, err)
	}
	return nil
}

func (copy staleWorkspace) restorePatch(before, kept string) bool {
	const patchLimit = 32 << 20
	patch, err := copy.git("", patchLimit, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--binary", before, kept, "--")
	if err != nil {
		return false
	}
	if len(patch.stdoutBytes) == 0 {
		return true
	}
	body := string(patch.stdoutBytes)
	if _, err := copy.git(body, 0, "apply", "--reverse", "--check", "--whitespace=nowarn", "-"); err == nil {
		return true
	}
	_, err = copy.git(body, 0, "apply", "--whitespace=nowarn", "-")
	return err == nil
}

func (copy staleWorkspace) git(stdin string, limit int64, args ...string) (Result, error) {
	argv := append([]string{"git", "--git-dir=" + filepath.Join(copy.ws.Clone, ".git"), "--work-tree=" + copy.ws.Dir}, args...)
	result, err := copy.run.Run(copy.ctx, Command{Argv: argv, Dir: copy.ws.Dir, Timeout: copy.run.Timeout(), Stdin: stdin, stdoutLimit: limit})
	return checkedResult(argv, result, err)
}

func writeRecoveryFile(jj *os.File, name, body string) error {
	fd := int(jj.Fd())
	file, err := rolefile.OpenRegular(fd, name, filepath.Join(jj.Name(), name), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err = io.WriteString(file, body); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, rolefile.Unlinkat(fd, name, 0))
	}
	return jj.Sync()
}

func readRecoveryFile(jj *os.File, name string) (string, error) {
	file, err := rolefile.OpenRegular(int(jj.Fd()), name, filepath.Join(jj.Name(), name), unix.O_RDONLY, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 512))
	if err == nil && len(body) == 512 {
		err = fmt.Errorf("the stale-workspace record %s exceeds its size limit", name)
	}
	return string(body), err
}

func workspaceRecoveryNotice(dir, issue, commit string) string {
	return fmt.Sprintf("%s: Jujutsu saved edits from working copy %s in commit %s. The edits are not on disk. Run `jj diff -r %s` in that copy to see them.", issue, dir, commit, commit)
}

// RecoveryNotices reads the retained recovery commits of this working copy for its next role.
func RecoveryNotices(dir, issue string) ([]string, error) {
	if dir == "" || issue == "" {
		return nil, nil
	}
	commits, err := RecoveryCommits(dir)
	var notices []string
	for _, commit := range commits {
		notices = append(notices, workspaceRecoveryNotice(dir, issue, commit))
	}
	return notices, err
}

// RecoveryCommits reads the full commit IDs recorded for this working copy.
func RecoveryCommits(dir string) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	jj, err := openJJ(dir, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer jj.Close()
	names, err := jj.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var commits []string
	for _, name := range names {
		commit, ok := strings.CutPrefix(name, workspaceRecoveryPrefix)
		if !ok || !commitid.Valid(commit) {
			continue
		}
		body, err := readRecoveryFile(jj, name)
		if err != nil {
			return commits, err
		}
		if body != commit+"\n" {
			return commits, fmt.Errorf("one stale-workspace record in %s disagrees with its commit name %s", dir, commit)
		}
		commits = append(commits, commit)
	}
	return commits, nil
}
