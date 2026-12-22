package codesurvival

import (
	"fmt"
	"testing"
	"time"
)

var epoch = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

func day(n int) time.Time { return epoch.AddDate(0, 0, n) }

func at(n, hour, minute int) time.Time {
	return day(n).Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

// lines is count numbered lines, "<prefix> <n>\n" for n from 0.
func lines(prefix string, count int) string {
	var text string
	for n := range count {
		text += fmt.Sprintf("%s %d\n", prefix, n)
	}
	return text
}

// replayed is a chain and each commit's parsed patch, as Measure reads them.
type replayed struct {
	chain   []Commit
	patches [][]FileDiff
}

func readChain(t *testing.T, repo *gitRepo, command []string) replayed {
	t.Helper()
	var out replayed
	for _, commit := range repo.firstParents(repo.head(), command) {
		files, err := ParseDiff(commit.Patch)
		if err != nil {
			t.Fatalf("parse the patch of %s: %v", commit.SHA, err)
		}
		out.chain = append(out.chain, Commit{SHA: commit.SHA, CommittedAt: commit.CommittedAt})
		out.patches = append(out.patches, files)
	}
	return out
}

func (r replayed) measure(t *testing.T, track ...int) []Result {
	t.Helper()
	results, err := Measure(Input{Chain: r.chain, Track: track,
		Patch: func(i int) ([]FileDiff, error) { return r.patches[i], nil }})
	if err != nil {
		t.Fatalf("measure %v: %v", track, err)
	}
	return results
}

func (r replayed) replayOf(track ...int) *replay {
	replay := newReplay()
	for _, index := range track {
		replay.trackSHA(r.chain[index].SHA)
	}
	for index, commit := range r.chain {
		replay.apply(commit.SHA, r.patches[index])
	}
	return replay
}

func (r replayed) skipping(index int) replayed {
	patches := make([][]FileDiff, len(r.patches))
	copy(patches, r.patches)
	patches[index] = nil
	return replayed{chain: r.chain, patches: patches}
}

// heldIDs is the line numbers in sha's own patch of the lines of sha that path holds now.
func heldIDs(replay *replay, path, sha string) []int {
	var out []int
	held := replay.paths[path]
	at, tracked := replay.index[sha]
	if held == nil || !tracked {
		return nil
	}
	for _, line := range held.lines {
		if line.origin == at {
			out = append(out, int(line.id))
		}
	}
	return out
}

// heldLines is how many tracked lines path holds now, whoever added them.
func heldLines(replay *replay, path string) int {
	if held := replay.paths[path]; held != nil {
		return len(held.lines)
	}
	return 0
}

func removedBy(replay *replay, sha string, by int) int {
	for _, removal := range replay.removals(sha) {
		if removal.By == by {
			return removal.Lines
		}
	}
	return 0
}
