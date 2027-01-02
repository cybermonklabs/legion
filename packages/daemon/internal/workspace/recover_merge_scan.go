package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	mergeScanTimeout = 2 * time.Minute
	mergeScanCommits = 100_000
)

var (
	recordedWorkspaceTree = regexp.MustCompile(`(?m)^Current tree: MergedTree \{ tree_ids: (Resolved\([^\n]*?\)|Conflicted\(\[[^\n]*?\]\)), labels:`)
	workspaceTreeID       = regexp.MustCompile(`TreeId\("([0-9a-f]+)"\)`)
)

func (copy staleWorkspace) findCollectedMerge(recorded, head string) (string, error) {
	debug, err := copy.read("debug", "working-copy")
	if err != nil {
		return "", err
	}
	op := recordedWorkspaceOperation.FindStringSubmatch(debug)
	if op == nil || op[1] != recorded {
		return "", fmt.Errorf("the recorded operation of working copy %s changed during recovery", copy.ws.Dir)
	}
	match := recordedWorkspaceTree.FindStringSubmatch(debug)
	if match == nil {
		return "", fmt.Errorf("jj did not name the recorded tree of working copy %s", copy.ws.Dir)
	}
	var trees []string
	for _, row := range workspaceTreeID.FindAllStringSubmatch(match[1], -1) {
		if !commitid.Valid(row[1]) {
			return "", fmt.Errorf("jj named an invalid tree ID in working copy %s", copy.ws.Dir)
		}
		trees = append(trees, row[1])
	}
	if len(trees) == 0 {
		return "", fmt.Errorf("jj named no tree ID in working copy %s", copy.ws.Dir)
	}

	bounded, cancel := context.WithTimeout(copy.ctx, mergeScanTimeout)
	defer cancel()
	scan := func(cmd Command, args ...string) (string, error) {
		cmd.Argv = append([]string{"git", "--git-dir=" + filepath.Join(copy.ws.Clone, ".git")}, args...)
		cmd.Dir, cmd.Timeout = copy.ws.Dir, mergeScanTimeout
		cmd.Env = []string{"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"}
		result, err := copy.run.Run(bounded, cmd)
		if errors.Is(bounded.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("the Git merge search exceeded %s", mergeScanTimeout)
		}
		result, err = checkedResult(cmd.Argv, result, err)
		return string(result.stdoutBytes), err
	}
	var commits strings.Builder
	var count int
	readCommits := func(stdout io.Reader) error {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line, ok := bytes.CutPrefix(scanner.Bytes(), []byte("commit "))
			if !ok {
				continue
			}
			count++
			if count > mergeScanCommits {
				return fmt.Errorf("Git listed more than %d commits", mergeScanCommits)
			}
			if !commitid.Valid(string(line)) {
				return fmt.Errorf("Git listed an invalid commit ID")
			}
			commits.Write(line)
			commits.WriteByte('\n')
		}
		return scanner.Err()
	}
	if _, err := scan(Command{readStdout: readCommits}, "cat-file", "--batch-all-objects", "--unordered", "--batch-check=%(objecttype) %(objectname)"); err != nil {
		return "", err
	}
	if count == 0 {
		return "", nil
	}
	rows, err := scan(Command{Stdin: commits.String(), stdoutLimit: mergeScanCommits * 350}, "rev-list", "--stdin", "--no-walk=unsorted", "--no-commit-header", "--format=%H %T %P")
	if err != nil {
		return "", err
	}
	var candidates []string
	for line := range strings.Lines(rows) {
		fields := strings.Fields(line)
		if len(fields) < 2 || !commitid.Valid(fields[0]) || !commitid.Valid(fields[1]) {
			return "", fmt.Errorf("Git gave an invalid commit or tree ID while searching for a merge")
		}
		if len(fields) < 4 || fields[2] != head || len(trees) == 1 && fields[1] != trees[0] {
			continue
		}
		candidates = append(candidates, fields[0])
	}
	if len(trees) > 1 && len(candidates) != 0 {
		objects, err := scan(Command{Stdin: strings.Join(candidates, "\n") + "\n", stdoutLimit: mergeScanCommits * 350}, "cat-file", "--batch")
		if err != nil {
			return "", err
		}
		candidates, err = matchesConflictedTree(objects, candidates, strings.Join(trees, " "))
		if err != nil {
			return "", err
		}
	}
	switch len(candidates) {
	case 0:
		return "", nil
	case 1:
		return candidates[0], nil
	default:
		return "", collectedMergeMismatch(copy.ws.Dir, recorded, candidates)
	}
}

func collectedMergeMismatch(dir, recorded string, candidates []string) error {
	const shortIDBytes = 12
	const separator = ", "
	const summaryBytes = shimwire.MaxAnswerErrorBytes/2 - 64

	slices.Sort(candidates)
	summary := fmt.Sprintf("checkout mismatch in %s: operation %s was collected; %d merges match",
		dir, recorded[:shortIDBytes], len(candidates))
	more := fmt.Sprintf(" and %d more", len(candidates))
	room := summaryBytes - len(summary) - len(": ")
	shown := len(candidates)
	if shown*(shortIDBytes+len(separator))-len(separator) > room {
		shown = max(0, (room-len(more)+len(separator))/(shortIDBytes+len(separator)))
	}
	if shown != 0 {
		short := make([]string, shown)
		for i, id := range candidates[:shown] {
			short[i] = id[:shortIDBytes]
		}
		summary += ": " + strings.Join(short, separator)
	}
	if shown < len(candidates) {
		summary += fmt.Sprintf(" and %d more", len(candidates)-shown)
	}
	return workspaceLayoutError{fmt.Errorf("%s\nRecorded operation %s. Full Git merge IDs: %s",
		summary, recorded, strings.Join(candidates, separator))}
}

func matchesConflictedTree(batch string, candidates []string, trees string) ([]string, error) {
	var matches []string
	for _, commit := range candidates {
		line, rest, _ := strings.Cut(batch, "\n")
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != commit || fields[1] != "commit" {
			return nil, fmt.Errorf("Git did not return the merge commit %s", commit)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("Git did not return the full merge commit %s", commit)
		}
		header, _, _ := strings.Cut(rest[:size], "\n\n")
		batch = rest[size+1:]
		for line := range strings.Lines(header) {
			if strings.TrimSuffix(line, "\n") == "jj:trees "+trees {
				matches = append(matches, commit)
				break
			}
		}
	}
	if batch != "" {
		return nil, fmt.Errorf("Git returned extra data while reading merge commits")
	}
	return matches, nil
}
