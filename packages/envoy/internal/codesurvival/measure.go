package codesurvival

import (
	"errors"
	"fmt"
	"time"
)

const markAge = 30 * 24 * time.Hour

type Commit struct {
	SHA         string
	CommittedAt time.Time
}

type Input struct {
	Chain []Commit
	Track []int
	Patch func(i int) ([]FileDiff, error)
}

type Result struct {
	Index    int
	Added    int
	Standing int
	Removals []Removal
}

type Removal struct {
	By    int
	Lines int
}

func Mark(committedAt time.Time) time.Time { return committedAt.Add(markAge) }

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

func applyPatch(replay *replay, in Input, index int) error {
	files, err := in.Patch(index)
	if err != nil {
		return fmt.Errorf("codesurvival: the patch of %s, chain index %d: %w", in.Chain[index].SHA, index, err)
	}
	replay.apply(in.Chain[index].SHA, files)
	return nil
}
