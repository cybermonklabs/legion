package queue

import (
	"strings"
	"testing"
	"time"
)

// TestAnotherProjectsEntryTakesABuildSlotWhileItRuns proves R1's build limit and R2's entries
// of other projects together: GitHub's max_entries_to_build counts every entry the queue builds,
// another project's included. Under a build limit of one, another project's pull request #9
// stands in the queue from 10:00 to the 10:30 the record shows it merging, so the queue builds no
// group of this project's #1, which asks to enter at 10:00:01, before #9's slot comes free at
// 10:30.
func TestAnotherProjectsEntryTakesABuildSlotWhileItRuns(t *testing.T) {
	t.Parallel()
	d := newDriver(t, "github-queue+build=1", record(t, groupRun{pull: 1, length: 10 * time.Minute}), nil, []stay{
		{pull: 9, other: true, asks: "10:00", entered: "10:00", exited: "10:30", merged: true},
		{pull: 1, asks: "10:00:01"},
	})
	d.run(at(t, "20:00"))

	freed := at(t, "10:30")
	built := false
	for _, group := range d.rule.(*GitHubRule).Groups() {
		if group.PullRequest != 1 {
			continue
		}
		built = true
		if group.Start.Before(freed) {
			t.Errorf("the queue built #1's group at %s while another project's #9 held the one build slot to %s\n%s",
				clock(group.Start), clock(freed), strings.Join(d.groups(), "\n"))
		}
	}
	if !built {
		t.Errorf("the queue built no group of #1\n%s", strings.Join(d.groups(), "\n"))
	}
	if got := d.leaving()[1]; !strings.HasSuffix(got, "merged") {
		t.Errorf("#1 left the queue %s; want it merged once #9's slot came free", orNever(got))
	}
}
