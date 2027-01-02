package workspace

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

var (
	recordedWorkspaceOperation = regexp.MustCompile(`(?m)^Current operation: OperationId\("([0-9a-f]{128})"\)$`)
	operationIDPattern         = regexp.MustCompile(`^[0-9a-f]{128}$`)
	recoveryAttemptPattern     = regexp.MustCompile(`^[A-Z2-7]{26,64}$`)
	immutableWorkspaceCommit   = regexp.MustCompile(`(?m)^Error: Commit [0-9a-f]+ is immutable$`)
)

type staleWorkspace struct {
	ctx context.Context
	run Runner
	ws  Workspace
}

func updateRetainedWorkspace(ctx context.Context, run Runner, ws Workspace, steps Steps, log func(string), beforeJoin func() error) error {
	copy := staleWorkspace{ctx, run, ws}
	recorded, err := copy.checkoutOperation()
	if err != nil {
		return err
	}
	pending, err := copy.readRecovery(copyRecoveryFile)
	if err != nil {
		return err
	}
	if pending.Operation != "" {
		matches := pending.Operation == recorded
		if pending.Head != "" {
			matches, err = copy.recoveryMatchesCheckout(recorded, pending)
			if err != nil {
				return err
			}
		}
		if !matches {
			if err := copy.writeRecovery(copyRecoveryFile, copyRecovery{}); err != nil {
				return err
			}
			pending = copyRecovery{}
		}
	}
	if pending.Head != "" {
		return copy.recoverCollected(recorded, pending, steps, log)
	}
	if pending.Operation != "" {
		if err := copy.joinAndRestore(pending.Operation, steps); err != nil {
			if !operationWasCollected(err, pending.Operation) {
				return err
			}
			return copy.startCollectedRecovery(recorded, steps, log)
		}
	}
	head, err := copy.read("op", "log", "--limit=1", "--no-graph", "-T", "id")
	if err != nil {
		return err
	}
	if !operationIDPattern.MatchString(head) {
		return fmt.Errorf("read the current operation of workspace %s: jj op log gave no single operation ID", ws.Dir)
	}
	if head == recorded {
		return copy.keepMerge(recorded)
	}
	before, err := copy.commitAt(recorded)
	if err != nil {
		if operationWasCollected(err, recorded) {
			return copy.startCollectedRecovery(recorded, steps, log)
		}
		return err
	}
	match := fmt.Sprintf(`if(id.short(128) == %q, id)`, recorded)
	found, err := copy.read("op", "log", "--no-graph", "-T", match, "--at-op", head)
	if err != nil {
		return err
	}
	if found == "" {
		if beforeJoin != nil {
			if err := beforeJoin(); err != nil {
				return err
			}
		}
		if err := copy.writeRecovery(copyRecoveryFile, copyRecovery{Operation: recorded}); err != nil {
			return err
		}
		if err := copy.joinAndRestore(recorded, steps); err != nil {
			if operationWasCollected(err, recorded) {
				return copy.startCollectedRecovery(recorded, steps, log)
			}
			return err
		}
	}
	if err := copy.keepTree(before, steps); err != nil {
		return err
	}
	return copy.keepMerge(recorded)
}

func operationWasCollected(err error, operation string) bool {
	return strings.Contains(err.Error(), `No operation ID matching "`+operation+`"`)
}

func (copy staleWorkspace) keepTree(commit string, steps Steps) error {
	before := byCommitID(commit)
	current, err := copy.read("log", "--no-graph", "-r", "present(@)", "-T", "commit_id")
	if err != nil || current == commit {
		return err
	}
	if current != "" {
		if !commitid.Valid(current) {
			return fmt.Errorf("read current workspace %s: jj log gave no single full commit ID", copy.ws.Dir)
		}
		diff, err := copy.read("diff", "--summary", "--from", before, "--to", byCommitID(current))
		if err != nil {
			return err
		}
		if diff == "" {
			parents, err := copy.read("log", "--no-graph", "-r", before, "-T", `if(parents.len() > 1, parents.map(|p| p.commit_id()).join(" "))`)
			if err != nil || parents == "" {
				return err
			}
			currentParents, err := copy.read("log", "--no-graph", "-r", byCommitID(current), "-T", `parents.map(|p| p.commit_id()).join(" ")`)
			if err != nil || parents == currentParents {
				return err
			}
		}
	}
	steps.Begin("keep-revision")
	_, err = copy.read("edit", before)
	if err != nil && immutableWorkspaceCommit.MatchString(err.Error()) {
		_, err = copy.read("new", before)
	}
	return err
}

func (copy staleWorkspace) read(args ...string) (string, error) {
	argv := append([]string{"jj", "--ignore-working-copy", "--color=never"}, args...)
	result, err := RunCheckedIn(copy.ctx, copy.run, copy.ws, argv)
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
		err = fmt.Errorf("read workspace %s at operation %q: jj log gave no single full commit ID", copy.ws.Dir, op)
	}
	return commit, err
}
