package queue

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// copyOracle answers the conflict questions of a queue under capacity mode as a test scripts
// them, by the subject copy and what it is asked against, and keeps each question in the order
// the rule asked it.
type copyOracle struct {
	conflicts map[[2]string]bool
	asked     []string
}

// Conflicts answers the scripted answer of the question and keeps it.
func (o *copyOracle) Conflicts(question sim.ConflictQuestion) bool {
	against := entryName(question.Opposing)
	o.asked = append(o.asked, fmt.Sprintf("%s vs %s at %s in %s", question.Subject.Copy, against, question.Point, question.Group))
	return o.conflicts[[2]string{question.Subject.Copy, against}]
}

// entryName names what a question asks a copy against: the base at its arrival, a copy by its
// identity, or a pull request by its number.
func entryName(e sim.QueueEntry) string {
	switch {
	case e.PullRequest == 0:
		return "base"
	case e.Copy != "":
		return e.Copy
	}
	return "#" + strconv.Itoa(e.PullRequest)
}

// resolutionAt is one group resolution the job model gives a queue under capacity mode, at a
// moment of the fixtures' day.
type resolutionAt struct {
	at     time.Time
	group  string
	passed bool
}

// copyArrival is a copy asking to enter the queue at its arrival, under the handle of its own a
// capacity run gives it, in its first stay.
func copyArrival(t *testing.T, handle int, id string, source int, asks string) arrival {
	t.Helper()
	moment := at(t, asks)
	return arrival{at: moment, entry: sim.QueueEntry{PullRequest: handle, Copy: id, Stay: id + "/s1", Arrived: moment, Source: source}}
}

// runCapacity runs the driver's queue under capacity mode to until, as driver.run runs one under
// any other: at each moment a stay asks to enter, a step of the rule named, or the job model
// resolves a group, the rule is asked what the queue does, reading the resolutions due then and
// the oracle's answers to its conflict questions.
func runCapacity(d *driver, oracle *copyOracle, resolutions []resolutionAt, until time.Time) {
	for {
		next := d.wake
		if len(d.arrivals) > 0 && (next.IsZero() || d.arrivals[0].at.Before(next)) {
			next = d.arrivals[0].at
		}
		if len(resolutions) > 0 && (next.IsZero() || resolutions[0].at.Before(next)) {
			next = resolutions[0].at
		}
		if next.IsZero() || next.After(until) {
			return
		}
		d.now = next
		for len(d.arrivals) > 0 && !d.arrivals[0].at.After(d.now) {
			d.waiting = append(d.waiting, d.arrivals[0].entry)
			d.arrivals = d.arrivals[1:]
		}
		var due []sim.GroupResolved
		for len(resolutions) > 0 && !resolutions[0].at.After(d.now) {
			due = append(due, sim.GroupResolved{Group: resolutions[0].group, Passed: resolutions[0].passed})
			resolutions = resolutions[1:]
		}
		if d.wake.Equal(d.now) {
			d.wake = time.Time{}
		}
		d.capacity = &sim.QueueCapacity{Mode: sim.ModeSimulatedHistorical, Resolutions: due, Conflicts: oracle}
		d.step()
	}
}

// Under capacity mode a merge moves the base under every group still building, and the rule asks
// each building group's copy again whether it conflicts with the entry merged. Three copies build
// at 10:00:10, each on the copies ahead of it, and a recorded stay the run plays as the record
// shows it enters behind them at 10:05 and merges at 10:07. Where the middle copy conflicts with
// that entry, it leaves with the cause conflict at the merge, the copy ahead keeps its group and
// merges once its jobs pass, and the group behind, which stood on the copy removed, is built again
// without it once the rebuild lag has run. Where the recheck finds it clean, every group stands.
// The question is asked in both, at the base move and of the group then building.
func TestABaseMoveRechecksABuildingGroup(t *testing.T) {
	t.Parallel()
	const ahead, subject, behind = "acme/repo-1#10/1", "acme/repo-1#20/1", "acme/repo-1#40/1"
	for _, row := range []struct {
		name     string
		conflict bool
		leaving  map[int]string
		groups   []string
	}{
		{
			name: "a copy that conflicts with the entry merged under its group leaves", conflict: true,
			leaving: map[int]string{60: "10:07:00 merged", -2: "10:07:00 conflict", -1: "10:20:13.5 merged"},
			groups: []string{
				"#-1 on [] 10:00:10 to 10:20:00",
				"#-2 on [-1] 10:00:10 to never",
				"#-3 on [-1 -2] 10:00:10 to never",
				"#-3 on [-1] 10:07:20 to never rebuilt",
			},
		},
		{
			name:    "a copy the recheck finds clean keeps its group",
			leaving: map[int]string{60: "10:07:00 merged", -1: "10:20:13.5 merged"},
			groups: []string{
				"#-1 on [] 10:00:10 to 10:20:00",
				"#-2 on [-1] 10:00:10 to never",
				"#-3 on [-1 -2] 10:00:10 to never",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := []window.QueueSettings{
				inForce(t, "00:00", window.QueueParams{MaxEntriesToBuild: 5, MaxEntriesToMerge: 1, MinEntriesToMerge: 1}),
			}
			d := newDriver(t, "github-queue", nil, settings, nil)
			d.arrivals = []arrival{
				copyArrival(t, -1, ahead, 10, "10:00"),
				copyArrival(t, -2, subject, 20, "10:00:01"),
				copyArrival(t, -3, behind, 40, "10:00:02"),
				{at: at(t, "10:05"), entry: sim.QueueEntry{
					PullRequest: 60, Playback: true, RecordedEntered: at(t, "10:05"), RecordedExited: at(t, "10:07"),
					RecordedMerged: true, RecordedCause: "merged",
				}},
			}
			oracle := &copyOracle{conflicts: map[[2]string]bool{{subject, "#60"}: row.conflict}}
			runCapacity(d, oracle, []resolutionAt{{at: at(t, "10:20"), group: ahead + "/s1/g1", passed: true}}, at(t, "12:00"))
			requireLeaving(t, d.leaving(), row.leaving)
			if got := d.groups(); !slices.Equal(got, row.groups) {
				t.Errorf("the queue built the groups\n%q\nwant\n%q", got, row.groups)
			}
			recheck := subject + " vs #60 at base_move in " + subject + "/s1/g1"
			if !slices.Contains(oracle.asked, recheck) {
				t.Errorf("the merge of #60 under the building group asked no %q; the rule asked\n%q", recheck, oracle.asked)
			}
		})
	}
}
