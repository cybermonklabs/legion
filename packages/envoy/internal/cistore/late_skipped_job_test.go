package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestASkippedJobThatGitHubStartsAfterItsRunsEndKeepsNoOldFailure(t *testing.T) {
	t.Parallel()
	const older, newer = "501", "502"
	job := func(h head, suite, name string, id uint64, conclusion, started, completed string) contracts.CIObservation {
		run := concludedRun(h, name, id, suite, conclusion, "00:00", "00:00")
		run.StartedAt, run.CompletedAt, run.ObservedAt = started, completed, completed
		return run
	}
	late := func(h head, suite string, at string) []contracts.CIObservation {
		var skips []contracts.CIObservation
		for i, name := range []string{"age", "image-cold", "inputs", "build", "image-build", "shards (${{ matrix.shard }})"} {
			skips = append(skips, job(h, suite, name, 110+uint64(i), "skipped", at, "2027-01-02T03:26:10Z"))
		}
		return skips
	}
	for i, tc := range []struct {
		name, older, newer string
		replaced           bool
	}{
		{"no job starts after its run's end", "2027-01-02T03:26:16Z", "2027-01-02T04:04:54Z", true},
		{"three seconds after the older run's end", "2027-01-02T03:26:20Z", "2027-01-02T04:04:54Z", true},
		{"three seconds after the newer run's end", "2027-01-02T03:26:16Z", "2027-01-02T04:06:08Z", true},
		{"twenty minutes after the older run's end, as a rerun's copies", "2027-01-02T03:46:17Z", "2027-01-02T04:04:54Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(8720+i)
			r.attempt(h, older, 1, "2027-01-02T03:26:10Z")
			skips := late(h, older, tc.older)
			r.record(append(skips, job(h, older, "ci", 101, "failure", "2027-01-02T03:26:13Z", "2027-01-02T03:26:16Z"),
				completedSuite(h, older, len(skips)+1, "2027-01-02T03:26:17Z"))...)
			r.attemptEnds(h, older, 1, "2027-01-02T03:26:17Z")
			r.attempt(h, newer, 1, "2027-01-02T03:44:29Z")
			r.record(job(h, newer, "ci", 201, "success", "2027-01-02T04:06:01Z", "2027-01-02T04:06:05Z"),
				job(h, newer, "prune", 202, "skipped", tc.newer, "2027-01-02T04:04:54Z"),
				completedSuite(h, newer, 2, "2027-01-02T04:06:05Z"))
			r.attemptEnds(h, newer, 1, "2027-01-02T04:06:05Z")
			want := RunCounts{Passed: 1, Skipped: len(skips) + 1}
			if !tc.replaced {
				want.Failed = 1
			}
			sum := r.wantSettled(h, 1, want, tc.name)
			if got := slices.Contains(sum.SupersededRunIDs, uint64(101)); got != tc.replaced {
				t.Errorf("the older ci is replaced: %v, want %v; replaced runs %v", got, tc.replaced, sum.SupersededRunIDs)
			}
		})
	}
}
