package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
)

// A silent phase worker whose claim stands behind the phase entry its run holds is sent the
// work of that entry at that entry (repairSilence, OwedEntry, sendOwedEntry), as the ready of
// such a claim is (TestTheReadyOfAWorkerBehindItsEntrySendsThatEntrysWork, readyWorkerTask) and
// the boot's resume of one is (TestTheBootsResumeOfAWorkerBehindItsEntrySendsThatEntrysWork):
// the phase's resume task says to carry the existing phase work on, and the work of an entry
// this claim was never given is work it does not have, so the resume would spend the turn on the
// wrong prompt and the completion it answered with would be refused as behind that entry. A
// silent claim level with its run's entry is sent the phase's resume task at no entry, marked as
// the resume, since it is on that entry already. Neither start raises an entry.
func TestASilentWorkerIsSentTheWorkOfTheEntryItIsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// given is the entry the silent claim was last given work of (record.RoleClaim.GivenEntry).
		given int64
		// want is the task the repair's start must carry, "" for the phase's resume task
		// (phaseResumeTask), entry the entry that start must be of and resume whether it is marked the
		// phase's resume task: the row's own entry and work for a claim behind it, and no entry with
		// the resume for a claim level with it.
		want   string
		entry  int64
		resume bool
		// namesGiven is whether the architect's notice names the entry the claim was last given,
		// beside the entry its run stands on, which every notice names: a claim behind that entry
		// is reported with the entry it was given, and a claim level with it is not.
		namesGiven bool
	}{
		{name: "behind the entry its row names", given: silenceEntry - 1,
			want: silenceEntryTask, entry: silenceEntry, namesGiven: true},
		{name: "level with the entry its row names", given: silenceEntry,
			entry: 0, resume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			rec := aSilentTester()
			rec.given = tc.given
			seedSilence(t, pool, rec)
			engine := testEngine(config.DesignGateRootIssues, nil)

			if err := applySilence(t, pool, engine, aSilenceOf(claim.RoleTester, 1)); err != nil {
				t.Fatalf("apply the silence: %v", err)
			}

			starts := superviseRowsOf(t, pool, silenceIssue, "start")
			if len(starts) != 1 {
				t.Fatalf("the silence queued %+v, want the one start it writes for the silent claim", starts)
			}
			start, want := starts[0], tc.want
			if tc.resume {
				want = phaseResumeTask(t, pool, engine, silenceIssue)
			}
			if start.Task != want || start.Entry != tc.entry || start.ResumeTask != tc.resume ||
				start.ResendEntry || start.RuleResume || !start.NeedsSlot {
				t.Fatalf("the silence of a claim given entry %d under a row at entry %d sent %q at entry %d, resume task %t, resend %t, rule resume %t, needs slot %t; want %q at entry %d, resume task %t, no resend, no rule resume, waiting for the slot",
					tc.given, silenceEntry, start.Task, start.Entry, start.ResumeTask, start.ResendEntry, start.RuleResume, start.NeedsSlot,
					want, tc.entry, tc.resume)
			}
			notices := noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
			if len(notices) != 1 {
				t.Fatalf("the %s notices of %s = %d, want the one its architect is owed", workerSilentNotice, silenceIssue, len(notices))
			}
			namesTheSilence(t, notices[0].Reason, fmt.Sprintf("phase entry %d", silenceEntry), "")
			given := fmt.Sprintf("given entry %d", tc.given)
			switch named := strings.Contains(notices[0].Reason, given); {
			case tc.namesGiven && !named:
				t.Errorf("the notice's reason %q names no %q, the entry the claim was last given", notices[0].Reason, given)
			case !tc.namesGiven && named:
				t.Errorf("the notice's reason %q names %q, which reports the claim behind the entry its run stands on, and the claim is level with it", notices[0].Reason, given)
			}
			// The tester's entry is its run's (seedSilence seeds it there): the repair raises none,
			// so the run of its highest entry is the one it stood at, with that entry's work.
			if run := entryOf(t, pool, silenceIssue, claim.RoleTester); run.Entry.Entry != silenceEntry || run.Entry.Task != silenceEntryTask {
				t.Fatalf("after the silence the tester's run is at entry %d carrying %q, want the entry %d and work %q it stood at: the repair hands no new entry",
					run.Entry.Entry, run.Entry.Task, silenceEntry, silenceEntryTask)
			}
		})
	}
}
