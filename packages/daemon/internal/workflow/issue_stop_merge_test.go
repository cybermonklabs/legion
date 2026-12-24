package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAMergeDuringAStopIsRecordedAndStartsNoAgent(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{true, false} {
		t.Run(map[bool]string{true: "the issue stopped by a person's backlog", false: "control: the issue running"}[stopped], func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			if stopped {
				applyWaitFacts(t, rig.pool, rig.engine, "the-stop", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2,
					Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U", HandedOver: true, PersonActor: "smoke"})
			}
			before := len(superviseRowsOf(t, rig.pool, "LEGION-208", "start"))

			applyWaitFacts(t, rig.pool, rig.engine, "the-merge", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head1",
				Base: "main", MergeSHA: "merge1", MergedAt: wakeAt.Add(time.Minute)})

			var pr *record.PullRequest
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				var err error
				pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, "sjawhar/legion", 42)
				return err
			})
			if pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge1" {
				t.Fatalf("the pull request after its merge = %+v, want it recorded merged at merge1", pr)
			}
			starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")[before:]
			if stopped && len(starts) != 0 {
				t.Fatalf("the merge of the stopped issue's pull request queued %+v, want no start: the stop holds until the issue's own todo", starts)
			}
			if !stopped && len(starts) == 0 {
				t.Fatal("the merge of the running issue's pull request queued no start, want the work after the merge started: the control's premise")
			}
		})
	}
}
