package workspace

import (
	"bufio"
	"bytes"
	"cmp"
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
)

const (
	mergeScanTimeout = 2 * time.Minute
	mergeScanCommits = 100_000
)

var (
	recordedWorkspaceTree = regexp.MustCompile(`(?m)^Current tree: MergedTree \{ tree_ids: (Resolved\([^\n]*?\)|Conflicted\(\[[^\n]*?\]\)), labels:`)
	workspaceTreeID       = regexp.MustCompile(`TreeId\("([0-9a-f]+)"\)`)
)

type collectedMerge struct {
	revision    string
	parents     string
	committedAt int64
}

func (copy staleWorkspace) findCollectedMerges(recorded, head string) ([]collectedMerge, error) {
	debug, err := copy.read("debug", "working-copy")
	if err != nil {
		return nil, err
	}
	op := recordedWorkspaceOperation.FindStringSubmatch(debug)
	if op == nil || op[1] != recorded {
		return nil, fmt.Errorf("the recorded operation of working copy %s changed during recovery", copy.ws.Dir)
	}
	match := recordedWorkspaceTree.FindStringSubmatch(debug)
	if match == nil {
		return nil, fmt.Errorf("jj did not name the recorded tree of working copy %s", copy.ws.Dir)
	}
	var trees []string
	for _, row := range workspaceTreeID.FindAllStringSubmatch(match[1], -1) {
		if !commitid.Valid(row[1]) {
			return nil, fmt.Errorf("jj named an invalid tree ID in working copy %s", copy.ws.Dir)
		}
		trees = append(trees, row[1])
	}
	if len(trees) == 0 {
		return nil, fmt.Errorf("jj named no tree ID in working copy %s", copy.ws.Dir)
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
		return nil, err
	}
	if count == 0 {
		return nil, nil
	}
	rows, err := scan(Command{Stdin: commits.String(), stdoutLimit: mergeScanCommits * 350}, "rev-list", "--stdin", "--no-walk=unsorted", "--no-commit-header", "--format=%H %T %ct %P")
	if err != nil {
		return nil, err
	}
	var candidates []collectedMerge
	for line := range strings.Lines(rows) {
		fields := strings.Fields(line)
		if len(fields) < 3 || !commitid.Valid(fields[0]) || !commitid.Valid(fields[1]) {
			return nil, fmt.Errorf("Git gave an invalid commit or tree ID while searching for a merge")
		}
		if len(fields) < 5 || fields[3] != head || len(trees) == 1 && fields[1] != trees[0] {
			continue
		}
		committedAt, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("Git gave an invalid committer timestamp for %s: %w", fields[0], err)
		}
		candidates = append(candidates, collectedMerge{revision: fields[0], parents: strings.Join(fields[3:], " "), committedAt: committedAt})
	}
	if len(trees) > 1 && len(candidates) != 0 {
		var revisions strings.Builder
		for _, candidate := range candidates {
			revisions.WriteString(candidate.revision)
			revisions.WriteByte('\n')
		}
		objects, err := scan(Command{Stdin: revisions.String(), stdoutLimit: mergeScanCommits * 350}, "cat-file", "--batch")
		if err != nil {
			return nil, err
		}
		return matchesConflictedTree(objects, candidates, strings.Join(trees, " "))
	}
	return candidates, nil
}

func (copy staleWorkspace) selectCollectedMerge(candidates []collectedMerge, log func(string)) string {
	if len(candidates) > 1 {
		current, _ := copy.read("log", "--no-graph", "-r", "present(@)", "-T", "commit_id")
		slices.SortFunc(candidates, func(a, b collectedMerge) int {
			if preferred := a.revision == current; preferred != (b.revision == current) {
				if preferred {
					return -1
				}
				return 1
			}
			if byTime := cmp.Compare(b.committedAt, a.committedAt); byTime != 0 {
				return byTime
			}
			return strings.Compare(a.revision, b.revision)
		})
	}
	for i, candidate := range candidates {
		if copy.ctx.Err() != nil {
			return ""
		}
		alternatives := copy.keepOtherCollectedMerges(candidate, candidates[i+1:], log)
		if err := copy.pinMerge(candidate.revision); err != nil {
			if _, readErr := copy.cloneGit("cat-file", "-e", candidate.revision+"^{commit}"); readErr != nil {
				log(fmt.Sprintf("Could not read Git merge %s for %s: %v", candidate.revision, copy.ws.Dir, readErr))
				continue
			}
			log(fmt.Sprintf("Could not keep Git merge %s for %s: %v", candidate.revision, copy.ws.Dir, err))
		}
		if len(alternatives) != 0 {
			log(fmt.Sprintf("Selected Git merge %s for %s; other matching merges: %s",
				candidate.revision, copy.ws.Dir, strings.Join(alternatives, ", ")))
		}
		return candidate.revision
	}
	return ""
}

func (copy staleWorkspace) keepOtherCollectedMerges(chosen collectedMerge, others []collectedMerge, log func(string)) []string {
	if len(others) == 0 {
		return nil
	}
	var base string
	if slices.ContainsFunc(others, func(other collectedMerge) bool { return other.parents != chosen.parents }) {
		var err error
		base, err = copy.keepRef()
		if err != nil {
			log(fmt.Sprintf("Could not name Git refs for other merge candidates of %s: %v", copy.ws.Dir, err))
		}
	}
	alternatives := make([]string, 0, len(others))
	for _, other := range others {
		if copy.ctx.Err() != nil {
			return nil
		}
		label := other.revision
		if base != "" {
			ref := base + ".candidate-" + other.revision
			if _, err := copy.cloneGit("update-ref", ref, other.revision); err != nil {
				log(fmt.Sprintf("Could not keep Git merge %s at %s: %v", other.revision, ref, err))
			} else {
				label = ref
			}
		}
		alternatives = append(alternatives, label)
	}
	return alternatives
}

func matchesConflictedTree(batch string, candidates []collectedMerge, trees string) ([]collectedMerge, error) {
	var matches []collectedMerge
	for _, candidate := range candidates {
		line, rest, _ := strings.Cut(batch, "\n")
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == candidate.revision && fields[1] == "missing" {
			batch = rest
			continue
		}
		if len(fields) != 3 || fields[0] != candidate.revision || fields[1] != "commit" {
			return nil, fmt.Errorf("Git did not return the merge commit %s", candidate.revision)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("Git did not return the full merge commit %s", candidate.revision)
		}
		header, _, _ := strings.Cut(rest[:size], "\n\n")
		batch = rest[size+1:]
		for line := range strings.Lines(header) {
			if strings.TrimSuffix(line, "\n") == "jj:trees "+trees {
				matches = append(matches, candidate)
				break
			}
		}
	}
	if batch != "" {
		return nil, fmt.Errorf("Git returned extra data while reading merge commits")
	}
	return matches, nil
}
