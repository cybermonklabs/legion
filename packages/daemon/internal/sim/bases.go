package sim

import (
	"slices"
	"sort"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// baseIndex is one repository's chain of base commits read once for the conflict questions a
// run asks of it many times over: the places of the commits GitHub merged, in the order of
// their merges and by place within one moment, the first place of each commit and of the
// merge of each pull request, and the walk of the chain each head read has had (chainScan).
type baseIndex struct {
	repo   *window.Repository
	merged []int
	first  map[string]int
	pulls  map[int]int
	scans  map[*window.PRHead]*chainScan
}

// newBaseIndex reads repo's chain into its index.
func newBaseIndex(repo *window.Repository) *baseIndex {
	index := &baseIndex{
		repo:  repo,
		first: make(map[string]int, len(repo.BaseCommits)),
		pulls: map[int]int{},
	}
	for place, commit := range repo.BaseCommits {
		if !commit.At.IsZero() {
			index.merged = append(index.merged, place)
		}
		if _, held := index.first[commit.SHA]; !held {
			index.first[commit.SHA] = place
		}
		if _, held := index.pulls[commit.PR]; commit.PR > 0 && !held {
			index.pulls[commit.PR] = place
		}
	}
	slices.SortStableFunc(index.merged, func(a, b int) int {
		return repo.BaseCommits[a].At.Compare(repo.BaseCommits[b].At)
	})
	return index
}

// at is the place of the commit the base branch stands at at, as window.Repository.BaseAt
// reads it: the last of the commits merged by then, the one at the later place where two were
// merged at one moment, and -1 where none was. A nil index is a repository the window does not
// hold.
func (b *baseIndex) at(at time.Time) int {
	if b == nil {
		return -1
	}
	after := b.since(at)
	if after == 0 {
		return -1
	}
	return b.merged[after-1]
}

// between is the places of the commits merged after from and before to, in the order of their
// merges.
func (b *baseIndex) between(from, to time.Time) []int {
	if b == nil {
		return nil
	}
	low := b.since(from)
	high := sort.Search(len(b.merged), func(i int) bool { return !b.repo.BaseCommits[b.merged[i]].At.Before(to) })
	if low >= high {
		return nil
	}
	return b.merged[low:high]
}

// since is how many commits were merged at or before at: the place in merged of the first one
// merged after it.
func (b *baseIndex) since(at time.Time) int {
	return sort.Search(len(b.merged), func(i int) bool { return b.repo.BaseCommits[b.merged[i]].At.After(at) })
}

// placeOf is the first place of the commit sha in the chain, -1 where the chain holds none.
func (b *baseIndex) placeOf(sha string) int {
	if place, held := b.first[sha]; held {
		return place
	}
	return -1
}

// ownPlace is the first place of the chain that is the pull request's own merge: its merge
// commit, or a commit the record names as the merge of its number; -1 where none is.
func (b *baseIndex) ownPlace(pull *window.PullRequest) int {
	own := -1
	if pull.MergeCommit != "" {
		own = b.placeOf(pull.MergeCommit)
	}
	if place, held := b.pulls[pull.Number]; pull.Number > 0 && held && (own < 0 || place < own) {
		own = place
	}
	return own
}

// baseIndexes is the index of each of a window's repositories (repos), each read the first time
// a question asks for it.
type baseIndexes struct {
	repos map[string]*window.Repository
	of    map[string]*baseIndex
}

// index is the index of the repository name, nil for one the window does not hold.
func (b *baseIndexes) index(name string) *baseIndex {
	if index, held := b.of[name]; held {
		return index
	}
	var index *baseIndex
	if repo := b.repos[name]; repo != nil {
		index = newBaseIndex(repo)
	}
	if b.of == nil {
		b.of = map[string]*baseIndex{}
	}
	b.of[name] = index
	return index
}
