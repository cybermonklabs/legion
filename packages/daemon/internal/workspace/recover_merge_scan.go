package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
)

const (
	mergeScanTimeout = 15 * time.Second
	mergeScanObjects = 500_000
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
	scan := func(stdin string, limit int64, args ...string) (string, error) {
		argv := append([]string{"git", "--git-dir=" + filepath.Join(copy.ws.Clone, ".git")}, args...)
		cmd := Command{Argv: argv, Dir: copy.ws.Dir, Timeout: copy.run.Timeout(), Stdin: stdin, stdoutLimit: limit,
			Env: []string{"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"}}
		result, err := copy.run.Run(bounded, cmd)
		result, err = checkedResult(argv, result, err)
		return string(result.stdoutBytes), err
	}
	objects, err := scan("", mergeScanObjects*80, "cat-file", "--batch-all-objects", "--unordered", "--batch-check=%(objecttype) %(objectname)")
	if err != nil {
		return "", err
	}
	var commits strings.Builder
	var count, listed int
	for line := range strings.Lines(objects) {
		listed++
		if listed > mergeScanObjects {
			return "", fmt.Errorf("Git would scan more than %d objects", mergeScanObjects)
		}
		commit, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "commit ")
		if !ok {
			continue
		}
		count++
		if count > mergeScanCommits || !commitid.Valid(commit) {
			return "", fmt.Errorf("Git did not list at most %d valid commit IDs", mergeScanCommits)
		}
		commits.WriteString(commit + "\n")
	}
	if count == 0 {
		return "", nil
	}
	rows, err := scan(commits.String(), mergeScanCommits*350, "rev-list", "--stdin", "--no-walk=unsorted", "--no-commit-header", "--format=%H %T %P")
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
		objects, err := scan(strings.Join(candidates, "\n")+"\n", mergeScanCommits*350, "cat-file", "--batch")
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
		return "", fmt.Errorf("more than one Git merge matches the recorded tree and first parent")
	}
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
