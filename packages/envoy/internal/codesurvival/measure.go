package codesurvival

import (
	"errors"
	"fmt"
	"time"
)

const markAge = 30 * 24 * time.Hour

// Commit is one first-parent commit of the default branch.
type Commit struct {
	SHA         string
	CommittedAt time.Time // committer time
}

// Input is the replay range in first-parent chain order. Track holds the indexes into Chain of the
// commits to measure, in increasing order. Patch(i) is called exactly once per index, in order
// 0..len(Chain)-1, and returns commit i's file diffs; Measure keeps no patch after it asks for the
// next, so the caller can release each as Measure takes it.
type Input struct {
	Chain []Commit
	Track []int
	Patch func(i int) ([]FileDiff, error)
}

// Result is one tracked commit's reading. Added is the lines its own first-parent diff added;
// Standing is Added minus every line a later commit with CommittedAt <= Mark(tracked) removed;
// Removals is one entry per such commit, in chain order. A commit's committer time decides, not
// its place in the chain, since a commit can be dated before the one the chain holds before it.
type Result struct {
	Index    int
	Added    int
	Standing int
	Removals []Removal
}

// Removal is the lines of a tracked commit that the commit at index By of Chain removed.
type Removal struct {
	By    int
	Lines int
}

// Mark is the moment a commit committed at committedAt is read: 30 days after it.
func Mark(committedAt time.Time) time.Time { return committedAt.Add(markAge) }

// Measure replays every commit of in.Chain in order, carrying the lines of the commits in.Track
// names, and reads each tracked commit at its mark. Its results are in the order of in.Track.
func Measure(in Input) ([]Result, error) {
	if in.Patch == nil {
		return nil, errors.New("codesurvival: no patch to read")
	}
	for position, index := range in.Track {
		if index < 0 || index >= len(in.Chain) {
			return nil, fmt.Errorf("codesurvival: the tracked index %d is outside the chain of %d commits", index, len(in.Chain))
		}
		if position > 0 && index <= in.Track[position-1] {
			return nil, fmt.Errorf("codesurvival: the tracked index %d follows %d, out of chain order", index, in.Track[position-1])
		}
	}
	replay := newReplay()
	for _, index := range in.Track {
		replay.trackSHA(in.Chain[index].SHA)
	}
	for index := range in.Chain {
		if err := applyPatch(replay, in, index); err != nil {
			return nil, err
		}
	}
	results := make([]Result, 0, len(in.Track))
	for _, index := range in.Track {
		tracked := in.Chain[index]
		mark := Mark(tracked.CommittedAt)
		result := Result{Index: index, Added: replay.added(tracked.SHA)}
		result.Standing = result.Added
		for _, removal := range replay.removals(tracked.SHA) {
			if in.Chain[removal.By].CommittedAt.After(mark) {
				continue
			}
			result.Standing -= removal.Lines
			result.Removals = append(result.Removals, removal)
		}
		results = append(results, result)
	}
	return results, nil
}

// applyPatch reads and applies one commit's patch in a frame of its own, so that the patch is
// unreachable from Measure once it returns.
func applyPatch(replay *replay, in Input, index int) error {
	files, err := in.Patch(index)
	if err != nil {
		return fmt.Errorf("codesurvival: the patch of %s, chain index %d: %w", in.Chain[index].SHA, index, err)
	}
	replay.apply(in.Chain[index].SHA, files)
	return nil
}
