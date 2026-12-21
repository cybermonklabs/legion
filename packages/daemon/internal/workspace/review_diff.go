package workspace

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// ReviewDiff is a verified diff of the recorded head and the commit it starts from.
type ReviewDiff struct {
	Patch []byte
	// From is the verified commit the diff starts from: the previous head for an incremental
	// diff, else the merge base of the base tip and the head.
	From string
	// Full is why the diff is the full pull request diff, "" for an incremental one.
	Full string
}

// Decision says which diff Patch is, and why when it is the full one.
func (d ReviewDiff) Decision() string {
	if d.Full == "" {
		return "incremental diff from the previous head " + d.From
	}
	return fmt.Sprintf("full pull request diff from the merge base %s: %s", d.From, d.Full)
}

// ReadReviewPullDiff uses only prepared objects so the read never contacts a workspace remote.
func ReadReviewPullDiff(ctx context.Context, start procgroup.Starter, git, dir, base, head, previous string) (ReviewDiff, error) {
	if !reviewround.IsHead(base) || !reviewround.IsHead(head) {
		return ReviewDiff{}, fmt.Errorf("review needs full base and head commit IDs, got %q and %q", base, head)
	}
	if previous != "" && !reviewround.IsHead(previous) {
		return ReviewDiff{}, fmt.Errorf("review needs a full previous commit ID, got %q", previous)
	}
	store, err := openReviewRead(ctx, start, git, dir)
	if err != nil {
		return ReviewDiff{}, err
	}
	defer store.close()
	diff, err := store.pullDiff(ctx, base, head, previous)
	if errors.Is(err, errReviewTooLarge) {
		return ReviewDiff{}, fmt.Errorf("%w; read the files it changes one at a time", err)
	}
	return diff, err
}

func (store *reviewObjectStore) pullDiff(ctx context.Context, base, head, previous string) (ReviewDiff, error) {
	full, err := store.fullDiffReason(ctx, head, previous)
	if err != nil {
		return ReviewDiff{}, err
	}
	if full == "" {
		patch, err := store.diffBetween(ctx, previous, head)
		if err == nil {
			return ReviewDiff{From: previous, Patch: patch}, nil
		}
		var object *reviewObjectError
		if !errors.As(err, &object) || object.kind != "blob" || !errors.Is(err, errReviewObjectMissing) || !store.hasPromisorPacks() {
			return ReviewDiff{}, err
		}
		// Launch prepares only the pinned snapshots, not every preceding version of their files.
		full = "the incremental diff needs a file version missing from the workspace's object store"
	}
	from, err := store.mergeBase(ctx, base, head)
	if err != nil {
		return ReviewDiff{}, err
	}
	patch, err := store.diffBetween(ctx, from, head)
	return ReviewDiff{From: from, Full: full, Patch: patch}, err
}

func (store *reviewObjectStore) diffBetween(ctx context.Context, from, head string) ([]byte, error) {
	before, err := store.rootTree(ctx, from)
	if err != nil {
		return nil, err
	}
	after, err := store.rootTree(ctx, head)
	if err != nil {
		return nil, err
	}
	if err := store.importChanges(ctx, before, after); err != nil {
		return nil, err
	}
	return store.render(ctx, before, after)
}

// fullDiffReason is "" when previous is a verified ancestor of head, else why the diff is the
// full pull request diff. An object or an ancestry it cannot read is an error, never a full diff.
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

// reviewPair is two trees a diff compares at path.
type reviewPair struct {
	before, after, path string
}

// importChanges verifies, into the read's own object store, every object Git's diff of the trees
// before and after reads: both trees of each pair that differ, a level at a time, and both
// versions of each file whose entry changed. A pair is walked once wherever it repeats, so a tree
// that a commit holds many times costs one walk; the rendered diff still prints every path.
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
					// No file, or a submodule commit, which Git prints by its ID.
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

// parseTree is the entries of the verified tree oid, counted against the read's bound.
func (store *reviewObjectStore) parseTree(oid string, tree []byte) (map[string]reviewEntry, error) {
	entries := make(map[string]reviewEntry)
	for len(tree) != 0 {
		if store.entries++; store.entries > reviewLimits.treeEntries {
			return nil, reviewTooLarge("the tree entries this read parses", int64(reviewLimits.treeEntries), "entries")
		}
		name, mode, objectID, rest, err := nextReviewEntry(tree)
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

// render has Git write the diff of the trees before and after from the read's own object store,
// which holds only the objects importChanges verified, to a private stdout buffer that stops the
// process at reviewLimits.patchBytes. Git reads no workspace configuration or attributes there,
// runs no external diff or text conversion, detects no renames, names a path with a byte outside
// ASCII by its own bytes (core.quotePath off), as ReadReviewPaths lists it, and prints a file
// larger than reviewLimits.textBytes as binary.
func (store *reviewObjectStore) render(ctx context.Context, before, after string) ([]byte, error) {
	if before == after {
		return nil, nil
	}
	result, err := store.gitOKBounded(ctx, store.own(), "", reviewLimits.patchBytes, "-c", "core.quotePath=false", "-c", "core.bigFileThreshold="+strconv.FormatInt(reviewLimits.textBytes, 10),
		"diff-tree", "-r", "-p", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color", before, after, "--")
	if errors.Is(err, errCommandStdoutTooLarge) {
		return nil, reviewTooLarge("the rendered diff's bytes", reviewLimits.patchBytes, "bytes")
	}
	if err != nil {
		return nil, fmt.Errorf("render the verified diff: %w", err)
	}
	return result.stdoutBytes, nil
}
