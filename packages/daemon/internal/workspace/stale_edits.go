package workspace

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// updateStale brings task, a working copy that is there, up to date (`jj workspace update-stale`)
// and answers each commit in which that update left the edits that no jj command had recorded,
// which are then no longer on disk (provisionCopy names them in its log).
//
// A working copy is stale once another workspace of the clone rewrote or abandoned its commit
// since the working copy last recorded itself. On a stale working copy the update snapshots the
// edits on disk into a commit of the change @ had when the working copy recorded itself and checks
// out another commit, which does not hold them: the change is left divergent, with the edits in
// the commit that is not checked out. So the commits of the changes the update can write into
// (rewrittenChanges) are read before the update and after it, and each commit after it that is new
// and is not @ holds such edits. A working copy whose commit nothing rewrote is fresh: the update
// runs with no read around it. Where the operation the working copy recorded no longer loads (`jj
// op abandon`, then `jj util gc`), the update recovers the working copy with every edit kept on
// disk, and only a new commit of @'s change is named. Every read runs with --ignore-working-copy,
// so none snapshots the working copy or meets its staleness.
//
// A read that fails is an error, and so is an update that fails. An update that fails still
// answers what the read after it found, since it may have written that commit before it failed.
func updateStale(ctx context.Context, run Runner, task Workspace) ([]string, error) {
	read := func(args ...string) (string, error) {
		result, err := RunCheckedIn(ctx, run, task, append(append([]string{"jj"}, args...), "--ignore-working-copy", "--color=never"))
		return strings.TrimSpace(result.Stdout), err
	}
	update := func() error {
		_, err := RunCheckedIn(ctx, run, task, []string{"jj", "workspace", "update-stale"})
		return err
	}
	changes, err := rewrittenChanges(ctx, run, task, read)
	if err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return nil, update()
	}
	revset := "change_id(" + strings.Join(changes, ") | change_id(") + ")"
	before, err := read("log", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`)
	if err != nil {
		return nil, err
	}
	updateErr := update()
	after, err := read("log", "-r", "("+revset+") ~ @", "--no-graph", "-T", `commit_id ++ "\n"`)
	if err != nil {
		if updateErr != nil {
			return nil, updateErr
		}
		return nil, err
	}
	held := OutputLines(before)
	var edits []string
	for _, commit := range OutputLines(after) {
		if !slices.Contains(held, commit) {
			edits = append(edits, commit)
		}
	}
	return edits, updateErr
}

// rewrittenChanges is the changes whose commits updateStale reads around the update of task: none
// where @ at the operation the working copy recorded (recordedOperation) is the commit @ is at the
// head, since then nothing rewrote it and the working copy is fresh; otherwise @'s change, and the
// change @ had at that operation where it is another one, which it is where another workspace
// abandoned @ since; and @'s change alone where that operation no longer loads (operationLost).
func rewrittenChanges(ctx context.Context, run Runner, task Workspace, read func(args ...string) (string, error)) ([]string, error) {
	operation, err := recordedOperation(read)
	if err != nil {
		return nil, err
	}
	const template = `change_id ++ " " ++ commit_id`
	now, err := read("log", "-r", "@", "--no-graph", "-T", template)
	if err != nil {
		return nil, err
	}
	nowChange, nowCommit, err := changeAndCommit("@", now)
	if err != nil {
		return nil, err
	}
	// The read at the recorded operation runs unchecked, so that jj's refusal of an operation it no
	// longer loads is read as that and not as a failed read.
	argv := []string{"jj", "log", "-r", "@", "--no-graph", "-T", template, "--at-op", operation, "--ignore-working-copy", "--color=never", "-R", task.Dir}
	result, err := run.Run(ctx, Command{Argv: argv, Dir: task.Dir, Clone: task.Clone, Timeout: run.Timeout()})
	if err := answered(argv, result, err); err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		if operationLost(result.Stderr, operation) {
			return []string{nowChange}, nil
		}
		return nil, commandFailure(argv, result)
	}
	thenChange, thenCommit, err := changeAndCommit("@ at operation "+operation, strings.TrimSpace(result.Stdout))
	switch {
	case err != nil:
		return nil, err
	case thenCommit == nowCommit:
		return nil, nil
	case thenChange == nowChange:
		return []string{nowChange}, nil
	}
	return []string{nowChange, thenChange}, nil
}

// recordedOperation is the operation the working copy last recorded itself at: the id of the line
// `Current operation: OperationId("<hex>")` that `jj debug working-copy` prints. Every other line
// it prints is passed over.
func recordedOperation(read func(args ...string) (string, error)) (string, error) {
	out, err := read("debug", "working-copy")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(out) {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "Current operation: ")
		if !ok {
			continue
		}
		id, opened := strings.CutPrefix(value, `OperationId("`)
		id, closed := strings.CutSuffix(id, `")`)
		if !opened || !closed || !hexDigits(id) {
			return "", fmt.Errorf("jj debug working-copy printed %q, which names no operation id", line)
		}
		return id, nil
	}
	return "", fmt.Errorf("jj debug working-copy printed no `Current operation:` line; its first line: %q", firstOf(out))
}

// operationLost is whether stderr, a failed jj read's standard error, is jj's refusal of operation
// because it holds no operation of that id: the line `Error: No operation ID matching
// "<operation>"`, which jj prints once `jj op abandon` removed the operation and `jj util gc`
// deleted it. Any other failure is a read that failed.
func operationLost(stderr, operation string) bool {
	refusal := `Error: No operation ID matching "` + operation + `"`
	for line := range strings.Lines(stderr) {
		if strings.TrimSpace(line) == refusal {
			return true
		}
	}
	return false
}

// changeAndCommit splits what `jj log -T 'change_id ++ " " ++ commit_id'` printed of one commit,
// which what names in the error of output that is not a change id and a commit id.
func changeAndCommit(what, out string) (change, commit string, err error) {
	change, commit, _ = strings.Cut(out, " ")
	if !changeDigits(change) || !hexDigits(commit) {
		return "", "", fmt.Errorf("jj log of %s printed %q, which is no change id and commit id", what, firstOf(out))
	}
	return change, commit, nil
}

// hexDigits is whether s is a nonempty run of lowercase hex digits, as jj prints an operation or a
// commit id.
func hexDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789abcdef") == ""
}

// changeDigits is whether s is a nonempty run of the letters k to z, as jj prints a change id.
func changeDigits(s string) bool {
	return s != "" && strings.Trim(s, "klmnopqrstuvwxyz") == ""
}

// firstOf is the first line of out.
func firstOf(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	return line
}

// staleEditsLine is the line provisionCopy logs, for the role that runs `legion working-copy`,
// where bringing the working copy at dir up to date left the edits that no jj command had recorded
// in commits (updateStale).
func staleEditsLine(dir string, commits []string) string {
	stale := "The working copy " + dir + " was stale. Bringing it up to date left the edits that no jj command had recorded in "
	if len(commits) == 1 {
		return stale + "commit " + commits[0] + ", and they are no longer on disk: read them with `jj show " + commits[0] + "` and restore what you need."
	}
	return stale + "commits " + strings.Join(commits, ", ") + ", and they are no longer on disk: read each with `jj show <commit>` and restore what you need."
}
