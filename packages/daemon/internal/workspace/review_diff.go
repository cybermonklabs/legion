package workspace

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const ReviewComparisonEnv = "LEGION_REVIEW_COMPARISON"

type ReviewDiff struct {
	Patch []byte
	From  string
	Full  string
}

func (d ReviewDiff) Decision() string {
	if d.Full == "" {
		return "incremental diff from the previous head " + d.From
	}
	return fmt.Sprintf("full pull request diff from the merge base %s: %s", d.From, d.Full)
}

func ReadReviewPullDiff(ctx context.Context, start procgroup.Starter, git, dir, base, head, previous string) (ReviewDiff, error) {
	return readReviewPullDiff(ctx, start, git, dir, base, head, previous, "", nil)
}

func ReadWorkerReviewPullDiff(ctx context.Context, start procgroup.Starter, git, dir, base, head, previous string, environ []string) (ReviewDiff, error) {
	executable, err := os.Executable()
	if err != nil {
		return ReviewDiff{}, fmt.Errorf("find the review reader's credential helper: %w", err)
	}
	return readReviewPullDiff(ctx, start, git, dir, base, head, previous, executable, environ)
}

func readReviewPullDiff(ctx context.Context, start procgroup.Starter, git, dir, base, head, previous, executable string, environ []string) (ReviewDiff, error) {
	format, ok := reviewFormatOf(base, head)
	if !ok {
		return ReviewDiff{}, fmt.Errorf("review needs full base and head commit IDs of one object format, got %q and %q", base, head)
	}
	if previous != "" && !format.valid(previous) {
		return ReviewDiff{}, fmt.Errorf("review needs a full previous commit ID of the head's object format, got %q", previous)
	}
	store, err := openReviewRead(ctx, start, git, dir, format)
	if err != nil {
		return ReviewDiff{}, err
	}
	defer store.close()
	var comparison *report.ReviewComparison
	for _, entry := range environ {
		if value, found := strings.CutPrefix(entry, ReviewComparisonEnv+"="); found {
			var recorded report.ReviewComparison
			if err := json.Unmarshal([]byte(value), &recorded); err != nil {
				return ReviewDiff{}, fmt.Errorf("invalid recorded review comparison: %w", err)
			}
			comparison = &recorded
		}
	}
	var recorded ReviewDiff
	if comparison != nil {
		recorded, err = store.recordedReviewRange(*comparison, base, head, previous)
		if err != nil {
			return ReviewDiff{}, err
		}
	}
	var origin ReviewOrigin
	if executable != "" {
		origin, err = store.workerReviewOrigin(start, git, executable, environ)
		if err != nil {
			return ReviewDiff{}, err
		}
	}
	if comparison != nil {
		if _, err := store.prepare(ctx, base, head, origin, false); err != nil {
			return ReviewDiff{}, err
		}
		if recorded.From != base && recorded.From != head {
			if _, err := store.prepare(ctx, "", recorded.From, origin, false); err != nil {
				return ReviewDiff{}, err
			}
		}
		return store.renderReviewRange(ctx, recorded, head)
	}
	return store.pullDiff(ctx, base, head, previous, origin)
}

func (store *reviewObjectStore) recordedReviewRange(c report.ReviewComparison, base, head, previous string) (ReviewDiff, error) {
	if !strings.EqualFold(c.Repository, store.repo.String()) || c.PullRequest <= 0 || c.Base != base || c.Head != head {
		return ReviewDiff{}, errors.New("the recorded comparison belongs to a different review checkout")
	}
	if c.State == report.ReviewComparisonAmbiguous {
		return ReviewDiff{}, errors.New("the recorded target and head have more than one merge base")
	}
	if !c.ProvesFull() {
		return ReviewDiff{}, errors.New("Dispatch did not prove a merge base for this review")
	}
	switch {
	case previous == "":
		return ReviewDiff{From: c.MergeBase, Full: "no previous head was given"}, nil
	case previous != c.Previous || c.PreviousReceipt == "" || c.PreviousAncestor == nil:
		return ReviewDiff{}, errors.New("Dispatch did not prove the requested previous head for this review")
	case *c.PreviousAncestor:
		return ReviewDiff{From: previous}, nil
	default:
		return ReviewDiff{From: c.MergeBase, Full: "the recorded previous head is not an ancestor"}, nil
	}
}

func (store *reviewObjectStore) workerReviewOrigin(start procgroup.Starter, git, executable string, environ []string) (ReviewOrigin, error) {
	var transport []string
	values := make(map[string]string)
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		switch name {
		case GitBaseURLVariable, GitOriginCAFileVariable, ReviewFetchRepoEnv:
			values[name] = value
		case "PATH", "GH_CONFIG_DIR", "LEGION_GH_OWNERS_DIR", "LEGION_GH_PATH",
			"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "all_proxy", "no_proxy",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "GIT_SSL_CAINFO", "GIT_SSL_CAPATH":
			transport = append(transport, entry)
		default:
			if isGitConfigPair(entry) {
				transport = append(transport, entry)
			}
		}
	}
	helper := "!exec " + shellprefix.Literal(executable) + " git-credential"
	origin, err := store.originFromWorker(values[GitBaseURLVariable], values[GitOriginCAFileVariable], values[ReviewFetchRepoEnv], helper)
	if err != nil {
		return ReviewOrigin{}, err
	}
	origin.runner = NewPodRunner(start, append(transport, "LC_ALL=C"), CommandTimeout, map[string]string{"git": git})
	return origin, nil
}

func (store *reviewObjectStore) pullDiff(ctx context.Context, base, head, previous string, origin ReviewOrigin) (ReviewDiff, error) {
	mergeBase, err := store.prepare(ctx, base, head, origin, true)
	if err != nil {
		return ReviewDiff{}, err
	}
	return store.renderReviewDiff(ctx, mergeBase, head, previous)
}

func (store *reviewObjectStore) renderReviewDiff(ctx context.Context, mergeBase, head, previous string) (ReviewDiff, error) {
	full, err := store.fullDiffReason(ctx, head, previous)
	if err != nil {
		return ReviewDiff{}, err
	}
	diff := ReviewDiff{From: previous, Full: full}
	if full != "" {
		diff.From = mergeBase
	}
	return store.renderReviewRange(ctx, diff, head)
}

func (store *reviewObjectStore) renderReviewRange(ctx context.Context, diff ReviewDiff, head string) (_ ReviewDiff, err error) {
	defer func() {
		if errors.Is(err, errReviewTooLarge) {
			err = fmt.Errorf("%w; read the files it changes one at a time", err)
		}
	}()
	before, err := store.rootTree(ctx, diff.From)
	if err != nil {
		return ReviewDiff{}, err
	}
	after, err := store.rootTree(ctx, head)
	if err != nil {
		return ReviewDiff{}, err
	}
	if err := store.importChanges(ctx, before, after); err != nil {
		return ReviewDiff{}, err
	}
	diff.Patch, err = store.render(ctx, before, after)
	return diff, err
}

func (store *reviewObjectStore) fullDiffReason(ctx context.Context, head, previous string) (string, error) {
	if previous == "" {
		return "no previous head was given", nil
	}
	switch _, err := store.read(ctx, previous, "commit"); {
	case errors.Is(err, errReviewObjectMissing):
		return fmt.Sprintf("the previous head %s is not in the workspace's object store", previous), nil
	case err != nil:
		return "", fmt.Errorf("read the previous head: %w; ask for the full diff without a previous head", err)
	}
	ancestor, err := store.isAncestor(ctx, previous, head)
	if err != nil {
		return "", fmt.Errorf("verify whether the previous head %s is an ancestor of %s: %w; ask for the full diff without a previous head", previous, head, err)
	}
	if !ancestor {
		return fmt.Sprintf("the previous head %s is not an ancestor of %s", previous, head), nil
	}
	return "", nil
}

type reviewPair struct {
	before, after, path string
}

func (store *reviewObjectStore) importChanges(ctx context.Context, before, after string) error {
	if before == after {
		return nil
	}
	level := []reviewPair{{before, after, ""}}
	walked := map[[2]string]bool{{before, after}: true}
	for len(level) != 0 {
		var trees []string
		parsed := make(map[string]map[string]reviewEntry)
		for _, pair := range level {
			for _, tree := range []string{pair.before, pair.after} {
				if _, listed := parsed[tree]; tree != "" && !listed {
					parsed[tree] = nil
					trees = append(trees, tree)
				}
			}
		}
		if err := store.readEach(ctx, "tree", trees, true, func(i int, data []byte) error {
			entries, err := store.parseTree(trees[i], data)
			parsed[trees[i]] = entries
			return err
		}); err != nil {
			return err
		}
		var next []reviewPair
		var blobs []string
		paths := make(map[string]string)
		changed := func(path string, a, b reviewEntry) error {
			if a == b {
				return nil
			}
			var oldTree, newTree string
			if a.mode == reviewTreeMode {
				oldTree, a = a.oid, reviewEntry{}
			}
			if b.mode == reviewTreeMode {
				newTree, b = b.oid, reviewEntry{}
			}
			if key := [2]string{oldTree, newTree}; oldTree != newTree && !walked[key] {
				walked[key] = true
				next = append(next, reviewPair{oldTree, newTree, path + "/"})
			}
			for _, file := range [2]reviewEntry{a, b} {
				switch {
				case file.mode == "" || file.mode == "160000":
				case isReviewFileMode(file.mode):
					if _, queued := paths[file.oid]; !queued && !store.verified[file.oid] {
						paths[file.oid] = path
						blobs = append(blobs, file.oid)
					}
				default:
					return fmt.Errorf("review path %q has unsupported Git file mode %q", path, file.mode)
				}
			}
			return nil
		}
		for _, pair := range level {
			older, newer := parsed[pair.before], parsed[pair.after]
			for name, a := range older {
				if err := changed(pair.path+name, a, newer[name]); err != nil {
					return err
				}
			}
			for name, b := range newer {
				if _, ok := older[name]; !ok {
					if err := changed(pair.path+name, reviewEntry{}, b); err != nil {
						return err
					}
				}
			}
		}
		err := store.readEach(ctx, "blob", blobs, true, func(int, []byte) error { return nil })
		var refused *reviewObjectError
		if errors.As(err, &refused) && paths[refused.oid] != "" {
			return fmt.Errorf("review path %q: %w", paths[refused.oid], err)
		}
		if err != nil {
			return err
		}
		level = next
	}
	return nil
}

func (store *reviewObjectStore) parseTree(oid string, tree []byte) (map[string]reviewEntry, error) {
	entries := make(map[string]reviewEntry)
	for len(tree) != 0 {
		if store.entries++; store.entries > store.limits.treeEntries {
			return nil, reviewTooLarge("the tree entries this read parses", int64(store.limits.treeEntries), "entries")
		}
		name, mode, objectID, rest, err := nextReviewEntry(tree, store.format)
		if err != nil {
			return nil, fmt.Errorf("review tree %s: %w", oid, err)
		}
		key := string(name)
		if _, duplicate := entries[key]; duplicate {
			return nil, fmt.Errorf("review tree %s repeats %q", oid, name)
		}
		entries[key] = reviewEntry{mode: string(mode), oid: hex.EncodeToString(objectID)}
		tree = rest
	}
	return entries, nil
}

func (store *reviewObjectStore) render(ctx context.Context, before, after string) ([]byte, error) {
	if before == after {
		return nil, nil
	}
	result, err := store.gitOKBounded(ctx, store.own(), "", store.limits.patchBytes, "-c", "core.quotePath=false", "-c", "core.bigFileThreshold="+strconv.FormatInt(store.limits.textBytes, 10),
		"diff-tree", "-r", "-p", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color", before, after, "--")
	if errors.Is(err, errCommandStdoutTooLarge) {
		return nil, reviewTooLarge("the rendered diff's bytes", store.limits.patchBytes, "bytes")
	}
	if err != nil {
		return nil, fmt.Errorf("render the verified diff: %w", err)
	}
	return result.stdoutBytes, nil
}

func objectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
