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
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const (
	updatedWorkspaceRecovery = "legion-stale-updated-"
	pendingWorkspaceRecovery = "legion-stale-pending"
	lostWorkspaceRecovery    = "legion-stale-lost-"
	replayWorkspaceRecovery  = "legion-stale-replay-"
	workspaceArchivePrefix   = "legion-stale-archive-"
	workspaceRecoveryPrefix  = "legion-stale-recovery-"
	retrySnapshotSuffix      = "-retry"
	lostCheckoutVersions     = 256
)

var (
	recordedWorkspaceOperation = regexp.MustCompile(`(?m)^Current operation: OperationId\("([0-9a-f]{128})"\)$`)
	recordedWorkspaceTree      = regexp.MustCompile(`(?m)^Current tree: MergedTree \{ tree_ids: Resolved\(TreeId\("([0-9a-f]{40,64})"\)\)`)
	operationIDPattern         = regexp.MustCompile(`^[0-9a-f]{128}$`)
	recoveryNoncePattern       = regexp.MustCompile(`^[A-Z2-7]{26}$`)
	duplicateSnapshotCommit    = regexp.MustCompile(`(?m)^Caused by: Newly-created commit [0-9a-f]{40} already exists$`)
)

type staleWorkspace struct {
	ctx context.Context
	run Runner
	ws  Workspace
}

type pendingStaleUpdate struct {
	operation, before, nonce string
	head, target, retained   string
}

func updateRetainedWorkspace(ctx context.Context, run Runner, ws Workspace, steps Steps) error {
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
	if err := copy.settleWitnesses(jj); err != nil {
		return err
	}
	if pending.nonce != "" {
		lost, kept, err := readLostCheckout(jj, pending.nonce)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil {
			return copy.finishLostCheckout(jj, pending, lost, kept, steps)
		}
	}
	recorded, err := copy.checkoutOperation()
	if err != nil {
		return err
	}
	head, err := copy.read("op", "log", "--limit=1", "--no-graph", "-T", "id")
	if err != nil {
		return err
	}
	if !operationIDPattern.MatchString(head) {
		return fmt.Errorf("read the current operation of workspace %s: jj op log gave no single operation ID", ws.Dir)
	}
	if pending.nonce != "" {
		complete, err := copy.reopenedAt(recorded, pending.nonce)
		if err != nil {
			return err
		}
		if complete {
			if err := copy.restoreRetryEdits(jj, pending); err != nil {
				return err
			}
			if err := clearPendingStaleUpdate(jj, pending); err != nil {
				return err
			}
			pending = pendingStaleUpdate{}
		}
	}
	if head == recorded {
		return copy.finishPending(jj, pending, recorded, false)
	}
	before, err := copy.commitAt(recorded)
	if err != nil {
		if !strings.Contains(err.Error(), `Error: No operation ID matching "`+recorded+`"`) {
			return err
		}
		return copy.recoverLostCheckout(jj, pending, recorded, head, steps)
	}
	current, err := copy.commitAt(head)
	if err != nil {
		return err
	}
	ops, err := copy.read("op", "log", "--no-graph", "-T", `id ++ "\n"`, "--at-op", head)
	if err != nil {
		return err
	}
	beside := !slices.Contains(strings.Fields(ops), recorded)
	if before == current {
		if beside {
			return copy.resumeUpdate(jj, pending, steps)
		}
		return copy.finishPending(jj, pending, recorded, false)
	}
	if pending.nonce == "" {
		directed, err := copy.directedChange(head, before, current)
		if err != nil {
			return err
		}
		pending = pendingStaleUpdate{operation: recorded, before: before, nonce: rand.Text(), head: head, target: current, retained: directed}
		fields := []string{pending.operation, pending.before, pending.nonce, pending.head, pending.target}
		if pending.retained != "" {
			fields = append(fields, pending.retained)
		}
		body := strings.Join(fields, "\n") + "\n"
		if err := writeRecoveryFile(jj, pendingWorkspaceRecovery, body); err != nil {
			return err
		}
	}
	return copy.resumeUpdate(jj, pending, steps)
}

func (copy staleWorkspace) resumeUpdate(jj *os.File, pending pendingStaleUpdate, steps Steps) error {
	nonce := pending.nonce
	retryingSnapshot := false
	if nonce != "" {
		snapshot, err := copy.recoverySnapshot(pending)
		if err != nil {
			return err
		}
		retryingSnapshot = snapshot != ""
		if retryingSnapshot {
			nonce += retrySnapshotSuffix
		}
	}
	if err := copy.update(jj, steps, nonce); err != nil {
		if !retryingSnapshot || !duplicateSnapshotCommit.MatchString(err.Error()) {
			return err
		}
		// Git stores the committer time in seconds. A stale snapshot can
		// rewrite to the same commit as the interrupted attempt in that second.
		nextSecond := time.Now().Truncate(time.Second).Add(time.Second)
		timer := time.NewTimer(time.Until(nextSecond))
		defer timer.Stop()
		select {
		case <-copy.ctx.Done():
			return copy.ctx.Err()
		case <-timer.C:
		}
		if err := copy.update(jj, steps, nonce); err != nil {
			return err
		}
	}
	if pending.nonce == "" {
		return nil
	}
	recorded, err := copy.checkoutOperation()
	if err != nil {
		return err
	}
	return copy.finishPending(jj, pending, recorded, true)
}

func (copy staleWorkspace) update(jj *os.File, steps Steps, nonce string) error {
	steps.Begin("update-stale")
	args := []string{"jj", "workspace", "update-stale"}
	if nonce != "" {
		args = append(args, "--config=legion.recovery="+TOMLString(nonce))
	}
	return copy.runCheckout(jj, nonce, args)
}

func (copy staleWorkspace) recoverLostCheckout(jj *os.File, pending pendingStaleUpdate, recorded, head string, steps Steps) error {
	lost, err := copy.lostCheckout(head)
	if err != nil {
		return err
	}
	if lost == "" {
		return copy.resumeUpdate(jj, pending, steps)
	}
	if pending.nonce == "" {
		pending = pendingStaleUpdate{operation: recorded, before: lost, nonce: rand.Text()}
		body := strings.Join([]string{pending.operation, pending.before, pending.nonce}, "\n") + "\n"
		if err := writeRecoveryFile(jj, pendingWorkspaceRecovery, body); err != nil {
			return err
		}
	}
	if err := writeLostCheckout(jj, pending.nonce, lost, ""); err != nil {
		return err
	}
	return copy.finishLostCheckout(jj, pending, lost, "", steps)
}

func (copy staleWorkspace) finishLostCheckout(jj *os.File, pending pendingStaleUpdate, lost, kept string, steps Steps) error {
	if kept == "" {
		if err := copy.update(jj, steps, pending.nonce); err != nil {
			return err
		}
		updated, err := copy.checkoutOperation()
		if err != nil {
			return err
		}
		if kept, err = copy.commitAt(updated); err != nil {
			return err
		}
		if err := copy.pinRecoveryCommit(kept); err != nil {
			return err
		}
		if err := writeLostCheckout(jj, pending.nonce, lost, kept); err != nil {
			return err
		}
	}
	recorded, err := copy.checkoutOperation()
	if err != nil {
		return err
	}
	current, err := copy.commitAt(recorded)
	if err != nil {
		return err
	}
	if current != lost {
		argv := []string{"jj", "edit", lost, "--config=legion.recovery-edit=" + TOMLString(pending.nonce)}
		if err := copy.runCheckout(jj, pending.nonce, argv); err != nil {
			return fmt.Errorf("reopen workspace %s at the retained commit %s: %w", copy.ws.Dir, lost, err)
		}
	}
	if kept != lost {
		if err := copy.restoreEdits(jj, pending, lost, kept); err != nil {
			return err
		}
	}
	if err := copy.ctx.Err(); err != nil {
		return err
	}
	return clearPendingStaleUpdate(jj, pending)
}

func (copy staleWorkspace) lostCheckout(head string) (string, error) {
	debug, err := copy.read("debug", "working-copy")
	if err != nil {
		return "", err
	}
	found := recordedWorkspaceTree.FindAllStringSubmatch(debug, -1)
	if len(found) != 1 {
		return "", nil
	}
	recorded := found[0][1]
	current, err := copy.commitAt(head)
	if err != nil {
		return "", err
	}
	rows, err := copy.read("evolog", "--no-graph", "-r", current, "-T", `commit.commit_id() ++ "\n"`, "--at-op", head)
	if err != nil {
		return "", err
	}
	versions := OutputLines(rows)
	if len(versions) > lostCheckoutVersions {
		versions = versions[:lostCheckoutVersions]
	}
	for _, version := range versions {
		if !commitid.Valid(version) {
			return "", nil
		}
	}
	if len(versions) == 0 {
		return "", nil
	}
	listed, err := copy.recoveryGit(copy.ws.Dir, "", 0, append(append([]string{"log", "--no-walk=unsorted", "--format=%H %T"}, versions...), "--")...)
	if err != nil {
		return "", err
	}
	trees := make(map[string]string, len(versions))
	for _, row := range OutputLines(listed.Stdout) {
		if revision, tree, split := strings.Cut(row, " "); split {
			trees[revision] = tree
		}
	}
	lost := ""
	for _, version := range versions {
		if trees[version] == "" || trees[version] != recorded {
			if lost != "" {
				break
			}
			continue
		}
		lost = version
	}
	return lost, nil
}

func writeLostCheckout(jj *os.File, nonce, lost, kept string) error {
	name := lostWorkspaceRecovery + nonce
	body := lost + "\n"
	if kept != "" {
		body += kept + "\n"
	}
	if err := rolefile.Unlinkat(int(jj.Fd()), name, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return writeRecoveryFile(jj, name, body)
}

func readLostCheckout(jj *os.File, nonce string) (lost, kept string, err error) {
	body, err := readRecoveryCheckpoint(jj, lostWorkspaceRecovery+nonce)
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(body)
	if len(fields) == 0 || len(fields) > 2 || !commitid.Valid(fields[0]) || len(fields) == 2 && !commitid.Valid(fields[1]) {
		return "", "", fmt.Errorf("the recorded lost checkout in %s is invalid", filepath.Dir(jj.Name()))
	}
	if len(fields) == 2 {
		kept = fields[1]
	}
	return fields[0], kept, nil
}

func (copy staleWorkspace) read(args ...string) (string, error) {
	base := []string{"jj", "--ignore-working-copy", "--color=never"}
	at := slices.Index(args, "--at-op")
	if at == -1 {
		at = len(args)
		args = append(args, "--at-op", "@")
	}
	argv := append(slices.Clone(base), args...)
	result, err := RunCheckedIn(copy.ctx, copy.run, copy.ws, argv)
	if err == nil || args[at+1] != "@" || !strings.Contains(err.Error(), `Error: The "@" expression resolved to more than one operation`) {
		return strings.TrimSpace(result.Stdout), err
	}
	joined, err := RunCheckedIn(copy.ctx, copy.run, copy.ws, append(base, "op", "log", "--limit=1", "--no-graph", "-T", "id"))
	if err != nil {
		return "", err
	}
	head := strings.TrimSpace(joined.Stdout)
	if !operationIDPattern.MatchString(head) {
		return "", fmt.Errorf("reconcile the operation heads of workspace %s: jj op log gave no single operation ID", copy.ws.Dir)
	}
	argv[len(base)+at+1] = head
	result, err = RunCheckedIn(copy.ctx, copy.run, copy.ws, argv)
	return strings.TrimSpace(result.Stdout), err
}

func (copy staleWorkspace) checkoutOperation() (string, error) {
	debug, err := copy.read("debug", "working-copy")
	if err != nil {
		return "", err
	}
	ids := recordedWorkspaceOperation.FindAllStringSubmatch(debug, -1)
	if len(ids) != 1 {
		return "", fmt.Errorf("read the operation of workspace %s: jj debug working-copy gave no single operation ID", copy.ws.Dir)
	}
	return ids[0][1], nil
}

func (copy staleWorkspace) commitAt(op string) (string, error) {
	commit, err := copy.read("log", "--no-graph", "-r", "@", "-T", "commit_id", "--at-op", op)
	if err == nil && !commitid.Valid(commit) {
		err = fmt.Errorf("read workspace %s at operation %s: jj log gave no single full commit ID", copy.ws.Dir, op)
	}
	return commit, err
}

func (copy staleWorkspace) directedChange(head, before, current string) (string, error) {
	const evolution = `commit.commit_id() ++ "\t" ++ predecessors.map(|p| p.commit_id()).join(",") ++ "\t" ++ if(operation, operation.description(), "") ++ "\n"`
	rows, err := copy.read("evolog", "--no-graph", "-r", current, "-T", evolution, "--at-op", head)
	if err != nil {
		return "", err
	}
	next, directed := current, ""
	for _, row := range OutputLines(rows) {
		revision, fields, _ := strings.Cut(row, "\t")
		if revision != next {
			continue
		}
		if revision == before {
			return directed, nil
		}
		previous, operation, _ := strings.Cut(fields, "\t")
		if !commitid.Valid(previous) {
			return "", nil
		}
		if directed == "" {
			switch operation {
			case "rebase commit " + previous, "rebase commit " + previous + " and descendants", "describe commit " + previous:
				directed = revision
			}
		}
		next = previous
	}
	return "", nil
}

func (copy staleWorkspace) inheritedRewrite(recorded, before, current string) (bool, error) {
	workspace, err := copy.read("workspace", "list", "-T", `if(current_workspace, name ++ "@")`, "--at-op", recorded)
	if err != nil || workspace == "" {
		return false, err
	}
	description, err := copy.read("op", "log", "--no-graph", "--limit=1", "-T", "description", "--at-op", recorded)
	if err != nil || strings.HasPrefix(description, "edit commit ") {
		return false, err
	}
	const template = `commit.commit_id() ++ "\t" ++ predecessors.map(|p| p.commit_id()).join(",") ++ "\t" ++ if(operation, operation.workspace_name() ++ "\t" ++ operation.description(), "") ++ "\t" ++ commit.parents().map(|p| p.commit_id()).join(",") ++ "\n"`
	output, err := copy.read("evolog", "--no-graph", "-r", current, "-T", template, "--at-op", recorded)
	if err != nil {
		return false, err
	}
	next, childParents := current, ""
	for _, line := range OutputLines(output) {
		fields := strings.Split(line, "\t")
		if len(fields) != 5 || fields[0] != next {
			continue
		}
		revision, predecessor, sourceWorkspace, action, parents := fields[0], fields[1], fields[2], fields[3], fields[4]
		if childParents != "" && parents == childParents {
			return false, nil
		}
		if revision == before {
			return true, nil
		}
		if !commitid.Valid(predecessor) || !rewroteWorkspaceParent(predecessor, action, sourceWorkspace, workspace) {
			return false, nil
		}
		next, childParents = predecessor, parents
	}
	return false, nil
}

func rewroteWorkspaceParent(predecessor, action, sourceWorkspace, workspace string) bool {
	if action == "snapshot working copy" {
		return sourceWorkspace != "" && sourceWorkspace != workspace
	}
	if destination, ok := strings.CutPrefix(action, "squash commits into "); ok {
		return sourceWorkspace != "" && sourceWorkspace != workspace && commitid.Valid(destination) && destination != predecessor
	}
	for _, prefix := range []string{"describe commit ", "rebase commit "} {
		if target, ok := strings.CutPrefix(action, prefix); ok {
			target = strings.TrimSuffix(target, " and descendants")
			return commitid.Valid(target) && target != predecessor
		}
	}
	return false
}

func readPendingStaleUpdate(jj *os.File) (pendingStaleUpdate, error) {
	body, err := readRecoveryCheckpoint(jj, pendingWorkspaceRecovery)
	if errors.Is(err, fs.ErrNotExist) {
		return pendingStaleUpdate{}, nil
	}
	if err != nil {
		return pendingStaleUpdate{}, err
	}
	fields := strings.Fields(body)
	if (len(fields) != 3 && len(fields) != 5 && len(fields) != 6) || !operationIDPattern.MatchString(fields[0]) || !commitid.Valid(fields[1]) || !recoveryNoncePattern.MatchString(fields[2]) {
		return pendingStaleUpdate{}, fmt.Errorf("the recorded stale update in %s does not name its operation, prior commit and command", filepath.Dir(jj.Name()))
	}
	pending := pendingStaleUpdate{operation: fields[0], before: fields[1], nonce: fields[2]}
	if len(fields) >= 5 {
		pending.head, pending.target = fields[3], fields[4]
		if !operationIDPattern.MatchString(pending.head) || !commitid.Valid(pending.target) {
			return pendingStaleUpdate{}, fmt.Errorf("the recorded stale update in %s does not name a valid update target", filepath.Dir(jj.Name()))
		}
	}
	if len(fields) == 6 {
		pending.retained = fields[5]
		if !commitid.Valid(pending.retained) {
			return pendingStaleUpdate{}, fmt.Errorf("the recorded stale update in %s does not name a valid retained revision", filepath.Dir(jj.Name()))
		}
	}
	return pending, nil
}

func (copy staleWorkspace) finishPending(jj *os.File, pending pendingStaleUpdate, recorded string, justUpdated bool) error {
	if pending.nonce == "" {
		return nil
	}
	if err := copy.recover(jj, pending, recorded, justUpdated); err != nil {
		return err
	}
	if err := copy.restoreRetryEdits(jj, pending); err != nil {
		return err
	}
	if err := copy.ctx.Err(); err != nil {
		return err
	}
	return clearPendingStaleUpdate(jj, pending)
}

func clearPendingStaleUpdate(jj *os.File, pending pendingStaleUpdate) error {
	root, err := os.OpenRoot(filepath.Dir(jj.Name()))
	if err != nil {
		return err
	}
	defer root.Close()
	fd, err := rolefile.Openat(int(jj.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), jj.Name())
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	var disposable []string
	prefix := replayWorkspaceRecovery + pending.nonce + "-"
	for _, name := range names {
		suffix, matches := strings.CutPrefix(name, prefix)
		if !matches {
			continue
		}
		replay := filepath.Join(".jj", name)
		displaced, err := replayDisplacements(root, replay)
		if err != nil && !errors.Is(err, unix.ENOTDIR) && !errors.Is(err, unix.ELOOP) {
			return fmt.Errorf("check displaced files in %s: %w", filepath.Join(root.Name(), replay), err)
		}
		if err == nil && len(displaced) == 0 {
			disposable = append(disposable, name)
			continue
		}
		if err := syncReplayTree(filepath.Join(root.Name(), replay, "removed")); err != nil {
			return err
		}
		if err := syncReplayDirs(root, filepath.Join(replay, "removed")); err != nil {
			return err
		}
		marker := workspaceArchivePrefix + pending.nonce + "-" + suffix
		if err := writeRecoveryFile(jj, marker, name+"\n"); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	if err := rolefile.Unlinkat(int(jj.Fd()), pendingWorkspaceRecovery, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := rolefile.Unlinkat(int(jj.Fd()), updatedWorkspaceRecovery+pending.nonce, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := rolefile.Unlinkat(int(jj.Fd()), lostWorkspaceRecovery+pending.nonce, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := jj.Sync(); err != nil {
		return err
	}
	for _, name := range disposable {
		if err := rolefile.RemoveTreeAt(int(jj.Fd()), jj.Name(), name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		marker := workspaceArchivePrefix + strings.TrimPrefix(name, replayWorkspaceRecovery)
		if err := rolefile.Unlinkat(int(jj.Fd()), marker, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return jj.Sync()
}

func (copy staleWorkspace) reopenedAt(recorded, nonce string) (bool, error) {
	template := fmt.Sprintf(`if(description.starts_with("edit commit ") && attributes.contains(%q), id ++ "\n")`, nonce)
	edits, err := copy.read("op", "log", "--no-graph", "-T", template, "--at-op", recorded)
	if err != nil && strings.Contains(err.Error(), `Error: No operation ID matching "`+recorded+`"`) {
		return false, nil
	}
	return edits != "", err
}

func (copy staleWorkspace) recoverySnapshot(pending pendingStaleUpdate) (string, error) {
	template := fmt.Sprintf(`if(description == "snapshot working copy" && attributes.contains(%q) && !attributes.contains(%q) && !attributes.contains("legion.recovery-edit="), id ++ " " ++ parents.map(|p| p.id()).join(" ") ++ "\n")`, pending.nonce, pending.nonce+retrySnapshotSuffix)
	snapshots, err := copy.read("op", "log", "--no-graph", "-T", template)
	if err != nil {
		return "", err
	}
	successors := make(map[string]string)
	for _, line := range OutputLines(snapshots) {
		ids := strings.Fields(line)
		if len(ids) != 2 || !operationIDPattern.MatchString(ids[0]) || !operationIDPattern.MatchString(ids[1]) {
			continue
		}
		if successors[ids[1]] != "" {
			return "", fmt.Errorf("jj op log in %s found multiple snapshots from the same operation for the interrupted stale update", copy.ws.Dir)
		}
		successors[ids[1]] = ids[0]
	}
	var found string
	for next := successors[pending.operation]; next != ""; next = successors[next] {
		found = next
	}
	return found, nil
}

func (copy staleWorkspace) restoreRetryEdits(jj *os.File, pending pendingStaleUpdate) error {
	explicit := pending.retained != ""
	if !explicit {
		_, retained, err := readPostUpdateCommit(jj, updatedWorkspaceRecovery+pending.nonce)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		explicit = retained != ""
	}
	if explicit {
		found, err := copy.recoverySnapshot(pending)
		if err != nil {
			return err
		}
		if found != "" {
			snapshot, err := copy.commitAt(found)
			if err != nil {
				return err
			}
			if err := copy.restoreEdits(jj, pending, pending.before, snapshot); err != nil {
				return err
			}
		}
	}
	snapshots, err := copy.retrySnapshots(pending)
	if err != nil {
		return err
	}
	for _, snapshot := range snapshots {
		base := snapshot.parent
		if base == pending.operation {
			base, err = copy.recoverySnapshot(pending)
			if err != nil {
				return err
			}
		}
		before, err := copy.commitAt(base)
		if err != nil {
			return err
		}
		kept, err := copy.commitAt(snapshot.id)
		if err != nil {
			return err
		}
		if err := copy.restoreEdits(jj, pending, before, kept); err != nil {
			return err
		}
	}
	return nil
}

type retrySnapshot struct{ id, parent string }

func (copy staleWorkspace) retrySnapshots(pending pendingStaleUpdate) ([]retrySnapshot, error) {
	template := fmt.Sprintf(`if(attributes.contains(%q) && (attributes.contains(%q) || attributes.contains("legion.recovery-edit=")) && (description == "snapshot working copy" || description == "reconcile divergent operations"), if(description == "snapshot working copy", "snapshot", "reconcile") ++ " " ++ id ++ " " ++ parents.map(|p| p.id()).join(" ") ++ "\n")`, pending.nonce, pending.nonce+retrySnapshotSuffix)
	output, err := copy.read("op", "log", "--no-graph", "-T", template)
	if err != nil {
		return nil, err
	}
	var snapshots []retrySnapshot
	var reconciled [][]string
	bases := make(map[string]string)
	for _, line := range OutputLines(output) {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] == "snapshot" && len(fields) != 3 {
			return nil, fmt.Errorf("jj op log in %s gave no retry operation and parents", copy.ws.Dir)
		}
		for _, op := range fields[1:] {
			if !operationIDPattern.MatchString(op) {
				return nil, fmt.Errorf("jj op log in %s gave an invalid retry operation", copy.ws.Dir)
			}
		}
		if fields[0] == "snapshot" {
			snapshots = append(snapshots, retrySnapshot{id: fields[1], parent: fields[2]})
			bases[fields[1]] = fields[2]
		} else {
			reconciled = append(reconciled, fields[2:])
		}
	}
	observed := make(map[string]bool)
	latest := make(map[string]string)
	for _, parents := range reconciled {
		chosen := make(map[string]string)
		for _, op := range parents {
			base, isSnapshot := bases[op]
			if !isSnapshot {
				continue
			}
			observed[op] = true
			if _, exists := chosen[base]; exists {
				chosen[base] = ""
			} else {
				chosen[base] = op
			}
		}
		for base, op := range chosen {
			if _, exists := latest[base]; !exists {
				latest[base] = op
			}
		}
	}
	slices.Reverse(snapshots)
	return slices.DeleteFunc(snapshots, func(snapshot retrySnapshot) bool {
		preferred := latest[snapshot.parent]
		return observed[snapshot.id] && preferred != "" && preferred != snapshot.id
	}), nil
}

func (copy staleWorkspace) recover(jj *os.File, pending pendingStaleUpdate, recorded string, justUpdated bool) error {
	found, err := copy.recoverySnapshot(pending)
	if err != nil {
		return err
	}
	kept := pending.before
	if found != "" {
		var err error
		kept, err = copy.commitAt(found)
		if err != nil {
			return err
		}
	}
	current, err := copy.commitAt(recorded)
	if err != nil {
		return fmt.Errorf("workspace %s saved edits in commit %s: %w", copy.ws.Dir, kept, err)
	}
	target := kept
	if pending.retained != "" {
		target = pending.retained
	}
	if target == current {
		return nil
	}
	if err := copy.pinRecoveryCommit(kept); err != nil {
		return err
	}
	updated, retained, err := copy.postUpdateCommit(jj, pending, recorded, current, justUpdated)
	if err != nil {
		return err
	}
	if retained != "" {
		target = retained
	}
	if target == current || (pending.retained != "" || retained != "") && updated != current {
		return nil
	}
	if updated == "" {
		return copy.restoreEdits(jj, pending, pending.before, kept)
	}
	if updated != current {
		return copy.restoreEditsFrom(jj, pending, pending.before, updated, kept)
	}
	argv := []string{"jj", "edit", target, "--config=legion.recovery-edit=" + TOMLString(pending.nonce)}
	if err := copy.runCheckout(jj, pending.nonce, argv); err != nil {
		return fmt.Errorf("reopen workspace %s at the retained commit %s: %w", copy.ws.Dir, target, err)
	}
	return nil
}

func readPostUpdateCommit(jj *os.File, marker string) (updated, retained string, err error) {
	body, err := readRecoveryCheckpoint(jj, marker)
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(body)
	if len(fields) == 0 || len(fields) > 2 || !commitid.Valid(fields[0]) || len(fields) == 2 && !commitid.Valid(fields[1]) {
		return "", "", fmt.Errorf("the recorded post-update commit in %s is invalid", filepath.Dir(jj.Name()))
	}
	if len(fields) == 2 {
		retained = fields[1]
	}
	return fields[0], retained, nil
}

func (copy staleWorkspace) postUpdateCommit(jj *os.File, pending pendingStaleUpdate, recorded, current string, justUpdated bool) (updated, retained string, err error) {
	marker := updatedWorkspaceRecovery + pending.nonce
	if updated, retained, err := readPostUpdateCommit(jj, marker); !errors.Is(err, fs.ErrNotExist) {
		return updated, retained, err
	}
	match := fmt.Sprintf(`(attributes.contains(%q) || attributes.contains(%q))`, "legion.recovery="+TOMLString(pending.nonce), "legion.recovery="+TOMLString(pending.nonce+retrySnapshotSuffix))
	template := fmt.Sprintf(`if((description == "reset git head" || description == "reconcile divergent operations" || description == "import git head" || description == "import git refs") && %s, id ++ "\n")`, match)
	updates, err := copy.read("op", "log", "--no-graph", "-T", template, "--at-op", recorded)
	if err != nil {
		return "", "", err
	}
	if ops := OutputLines(updates); len(ops) > 0 {
		updated, err = copy.commitAt(ops[0])
		if err != nil {
			return "", "", err
		}
	} else if pending.head != "" {
		history, err := copy.read("op", "log", "--no-graph", "-T", `id ++ "\n"`, "--at-op", recorded)
		if err != nil {
			return "", "", err
		}
		if slices.Contains(strings.Fields(history), pending.head) {
			updated = pending.target
			if current != updated {
				directed, err := copy.directedChange(recorded, updated, current)
				if err != nil {
					return "", "", err
				}
				base := updated
				if directed != "" {
					base = directed
				}
				inherited, err := copy.inheritedRewrite(recorded, base, current)
				if err != nil {
					return "", "", err
				}
				if inherited || current == directed {
					updated, retained = current, directed
				}
			}
		}
	} else if justUpdated {
		updated = current
	} else if current != pending.before {
		inherited, err := copy.inheritedRewrite(recorded, pending.before, current)
		if err != nil {
			return "", "", err
		}
		if inherited {
			updated = current
		}
	}
	if updated == "" {
		return "", "", nil
	}
	body := updated + "\n"
	if retained != "" {
		body += retained + "\n"
	}
	return updated, retained, writeRecoveryFile(jj, marker, body)
}

func (copy staleWorkspace) restoreEdits(jj *os.File, pending pendingStaleUpdate, before, kept string) error {
	return copy.restoreEditsFrom(jj, pending, before, before, kept)
}

func (copy staleWorkspace) restoreEditsFrom(jj *os.File, pending pendingStaleUpdate, original, before, kept string) error {
	var paths []string
	if original != before {
		var err error
		paths, err = copy.replayPaths(original, kept, nil)
		if err != nil {
			return copy.saveRecoveryNotice(jj, kept)
		}
		if len(paths) == 0 {
			return nil
		}
	}
	body, err := copy.replayDiff(before, kept, paths)
	if err == nil {
		if body == "" {
			return nil
		}
		applied, err := copy.replayPatch(jj, pending, before, kept, body, paths)
		var incomplete incompleteReplayError
		if errors.As(err, &incomplete) {
			return errors.Join(err, copy.pinRecoveryCommit(kept))
		}
		if err == nil && applied {
			return nil
		}
	}
	return copy.saveRecoveryNotice(jj, kept)
}

func (copy staleWorkspace) saveRecoveryNotice(jj *os.File, kept string) error {
	if err := copy.ctx.Err(); err != nil {
		return err
	}
	if err := copy.pinRecoveryCommit(kept); err != nil {
		return err
	}
	if err := writeRecoveryFile(jj, workspaceRecoveryPrefix+kept, kept+"\n"); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

func (copy staleWorkspace) recoveryGit(dir, stdin string, limit int64, args ...string) (Result, error) {
	argv := append([]string{"git", "--git-dir=" + filepath.Join(copy.ws.Clone, ".git"), "--work-tree=" + dir}, args...)
	result, err := copy.run.Run(copy.ctx, Command{Argv: argv, Dir: dir, Timeout: copy.run.Timeout(), Stdin: stdin, stdoutLimit: limit})
	return checkedResult(argv, result, err)
}

func (copy staleWorkspace) pinRecoveryCommit(commit string) error {
	argv := []string{"git", "--git-dir=" + filepath.Join(copy.ws.Clone, ".git"), "--work-tree=" + copy.ws.Dir,
		"update-ref", "refs/legion/workspace-recovery/" + commit, commit}
	if _, err := RunChecked(copy.ctx, copy.run, argv, nil, copy.ws.Dir); err != nil {
		return fmt.Errorf("retain the recovered edits in %s at commit %s: %w", copy.ws.Dir, commit, err)
	}
	return nil
}

func writeRecoveryFile(jj *os.File, name, body string) error {
	fd := int(jj.Fd())
	temp := "legion-stale-writing-" + rand.Text()
	file, err := rolefile.OpenRegular(fd, temp, filepath.Join(jj.Name(), temp), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = rolefile.Unlinkat(fd, temp, 0) }()
	if _, err = io.WriteString(file, body); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := unix.Linkat(fd, temp, fd, name, 0); err != nil {
		return &os.LinkError{Op: "publish recovery record", Old: file.Name(), New: filepath.Join(jj.Name(), name), Err: err}
	}
	return errors.Join(rolefile.Unlinkat(fd, temp, 0), jj.Sync())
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

func readRecoveryCheckpoint(jj *os.File, name string) (string, error) {
	body, err := readRecoveryFile(jj, name)
	if err != nil || body != "" {
		return body, err
	}
	if err := rolefile.Unlinkat(int(jj.Fd()), name, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return "", fs.ErrNotExist
}

func workspaceRecoveryNotice(dir, issue, commit string) string {
	return fmt.Sprintf("%s: Jujutsu saved edits from working copy %s in commit %s. The edits are not on disk. Run `jj diff -r %s` in that copy to see them.", issue, dir, commit, commit)
}

// RecoveryNotices reports saved commits and archives that differ or could not be verified.
func RecoveryNotices(dir, issue string) ([]string, error) {
	return recoveryNotices(dir, issue, false)
}

// RecoveryPromptNotices includes retained displaced files because an editor can
// still write to an open file after the prompt is composed.
func RecoveryPromptNotices(dir, issue string) ([]string, error) {
	return recoveryNotices(dir, issue, true)
}

func recoveryNotices(dir, issue string, includeUnchangedArchives bool) ([]string, error) {
	if dir == "" || issue == "" {
		return nil, nil
	}
	jj, names, err := openRecoveryRecords(dir)
	if err != nil || jj == nil {
		return nil, err
	}
	defer jj.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	commits, err := readRecoveryCommits(jj, names)
	var notices []string
	for _, commit := range commits {
		notices = append(notices, workspaceRecoveryNotice(dir, issue, commit))
	}
	for _, name := range names {
		suffix, ok := strings.CutPrefix(name, workspaceArchivePrefix)
		if !ok {
			continue
		}
		replay := replayWorkspaceRecovery + suffix
		body, readErr := readRecoveryFile(jj, name)
		if readErr != nil {
			return notices, errors.Join(err, readErr)
		}
		if !strings.HasPrefix(replay+"\n", body) {
			return notices, errors.Join(err, fmt.Errorf("the file archive record in %s disagrees with its journal name %s", dir, replay))
		}
		state, readErr := inspectReplayArchive(root, filepath.Join(".jj", replay))
		err = errors.Join(err, readErr)
		var observation string
		switch state {
		case archiveEmpty:
			continue
		case archiveUnchanged:
			if !includeUnchangedArchives {
				continue
			}
			observation = "No difference was observed when the archive was checked; an editor can still write through an open file."
		case archiveDifferent:
			observation = "The archive differs from the recorded snapshot in contents or file metadata."
		case archiveUnverified:
			observation = "Workspace recovery could not verify the archive's contents."
		}
		journal := filepath.Join(jj.Name(), replay)
		notices = append(notices, fmt.Sprintf("%s: Workspace recovery retained an archive at %q. %s See replay.json in the journal for the original paths.", issue, filepath.Join(journal, "removed"), observation))
	}
	return notices, err
}

// RecoveryCommits reads the full commit IDs recorded for this working copy.
func RecoveryCommits(dir string) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	jj, names, err := openRecoveryRecords(dir)
	if err != nil || jj == nil {
		return nil, err
	}
	defer jj.Close()
	return readRecoveryCommits(jj, names)
}

func openRecoveryRecords(dir string) (*os.File, []string, error) {
	jj, err := openJJ(dir, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	names, err := jj.Readdirnames(-1)
	if err != nil {
		return nil, nil, errors.Join(err, jj.Close())
	}
	slices.Sort(names)
	return jj, names, nil
}

func readRecoveryCommits(jj *os.File, names []string) ([]string, error) {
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
		if !strings.HasPrefix(commit+"\n", body) {
			return commits, fmt.Errorf("one stale-workspace record in %s disagrees with its commit name %s", filepath.Dir(jj.Name()), commit)
		}
		commits = append(commits, commit)
	}
	return commits, nil
}
