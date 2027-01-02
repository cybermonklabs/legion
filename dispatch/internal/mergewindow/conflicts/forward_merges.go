package conflicts

import (
	"context"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

func (r *repository) forwardMergeOnly(ctx context.Context, via remote, base string, pair ForwardMergePair) (ForwardMergeAnswer, error) {
	defer r.worked(ctx)
	r.objects.RLock()
	defer r.objects.RUnlock()
	g := gitRunner{repo: r, dir: r.dir, via: via, shared: true}
	baseOnly, err := g.isAncestor(ctx, pair.From, pair.To)
	if err != nil {
		return ForwardMergeAnswer{}, err
	}
	out, err := g.run(ctx, nil, "rev-list", "--no-commit-header", "--format=%H %T %P", "--end-of-options", pair.From+".."+pair.To, "^"+base, "--")
	if err != nil {
		return ForwardMergeAnswer{}, fmt.Errorf("read the commits that %s adds: %w", pair.To, err)
	}
	merges := []string{}
	var added map[string]bool
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		commit := strings.Fields(line)
		if len(commit) == 0 {
			continue
		}
		if len(commit) != 4 {
			baseOnly = false
		}
		if len(commit) < 4 {
			continue
		}
		if added == nil {
			list, err := g.run(ctx, nil, "rev-list", "--end-of-options", pair.To, "^"+base, "--")
			if err != nil {
				return ForwardMergeAnswer{}, fmt.Errorf("read the commits that %s adds to the base: %w", pair.To, err)
			}
			shas := strings.Fields(string(list))
			added = make(map[string]bool, len(shas))
			for _, sha := range shas {
				added[sha] = true
			}
		}
		baseMerge := false
		for _, parent := range commit[2:] {
			if !added[parent] {
				baseMerge = true
				break
			}
		}
		if !baseMerge {
			baseOnly = false
			continue
		}
		if len(commit) > 4 {
			merges = append(merges, commit[0])
			continue
		}
		conflict, err := r.conflictMerges.get(ctx, commit[0], func() (bool, error) {
			r.hooks.runBeforeRemerge(commit[0])
			out, err := g.run(ctx, nil, "merge-tree", "--write-tree", "--", commit[2], commit[3])
			if ExitedOne(err) {
				return true, nil
			}
			if err != nil {
				return false, fmt.Errorf("merge the parents of %s again: %w", commit[0], err)
			}
			tree := strings.TrimSpace(string(out))
			if !commitid.Valid(tree) {
				return false, fmt.Errorf("git merge-tree returned no tree for the parents of %s", commit[0])
			}
			return tree != commit[1], nil
		})
		if err != nil {
			return ForwardMergeAnswer{}, err
		}
		if conflict {
			merges = append(merges, commit[0])
			if baseOnly {
				adds, err := g.addsBaseAncestry(ctx, added, commit[2], commit[3])
				if err != nil {
					return ForwardMergeAnswer{}, err
				}
				baseOnly = adds
			}
		}
	}
	return ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: baseOnly && len(merges) == 0, BaseMergesOnly: baseOnly, ConflictMerges: merges}, nil
}

func (g *gitRunner) addsBaseAncestry(ctx context.Context, added map[string]bool, first, second string) (bool, error) {
	for _, parents := range [][2]string{{first, second}, {second, first}} {
		if added[parents[0]] {
			continue
		}
		held, err := g.isAncestor(ctx, parents[0], parents[1])
		if err != nil {
			return false, err
		}
		if !held {
			return true, nil
		}
	}
	return false, nil
}
