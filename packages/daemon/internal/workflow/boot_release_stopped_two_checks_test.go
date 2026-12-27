package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheBootStartsAClaimTheProjectReleaseStoppedOnTheNewestOfTwoOpenChecks(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Testing)
	r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, Base: "main", HeadSHA: retroHead(43), MergeSHA: "merge-43"})
	r.person(t, "LEGION-209", "done")
	var open []record.ProductionCheck
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		var err error
		open, err = record.NewStore().OpenProductionChecksOfIssue(t.Context(), tx, "LEGION-209")
		return err
	})
	if len(open) != 1 {
		t.Fatalf("open checks of LEGION-209 after its done = %+v, want the check of merge-43 alone", open)
	}
	older := open[0]
	older.Role, older.Looks, older.LookOpen = claim.RoleTester, 1, true
	older.Task = ""
	older.LookID, older.LookIDLook, older.LookIDOpenedAt = "LOOKIDOFLEGION209OLDERCHECK", 1, older.OpenedAt
	putProductionCheck(t, r.pool, older)
	newer := older
	newer.OpenedAt = older.OpenedAt.Add(time.Minute)
	newer.BoundAt = newer.OpenedAt.Add(48 * time.Hour)
	newer.Number, newer.MergeSHA = 44, "merge-44"
	newer.LookID, newer.LookIDOpenedAt = "LOOKIDOFLEGION209NEWERCHECK", newer.OpenedAt
	putProductionCheck(t, r.pool, newer)
	if _, err := r.pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = 'LEGION-209'
		and payload->>'op' = 'start' and (payload->>'checkLook')::int > 0`); err != nil {
		t.Fatalf("clear the looks' queued starts: %v", err)
	}
	issue := issueRecord(t, r.pool, "LEGION-209")
	seedReleaseStoppedRun(t, r.pool, "LEGION-209", claim.RoleTester, issue.Generation, "ses-tester")

	mark := r.mark(t)
	r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
	looks := ruleResumedLooks(supervisesSince(t, r.pool, "LEGION-209", mark))
	if len(looks) != 1 {
		t.Fatalf("the boot's starts of the tester the project release stopped on a look = %+v, want exactly one, of the newest open check", looks)
	}
	if start := looks[0]; start.Role != claim.RoleTester || !start.RuleResume || start.LookID != newer.LookID ||
		!start.CheckOpenedAt.Equal(newer.OpenedAt) || start.CheckLook != newer.Looks {
		t.Fatalf("the boot's look start of the tester = %+v, want the tester's on look %d of the check of merge-44 opened at %s (look id %s), marked ruleResume, not the older check's (look id %s)",
			start, newer.Looks, newer.OpenedAt, newer.LookID, older.LookID)
	}
	r.apply("boot:LEGION:2", intake.DaemonBooted{Boot: 2})
	if again := ruleResumedLooks(supervisesSince(t, r.pool, "LEGION-209", mark)); len(again) != 1 {
		t.Fatalf("the look starts after a second boot = %+v, want the first boot's one start and no other", again)
	}

	t.Run("separate tasks", func(t *testing.T) {
		older.Task, newer.Task = "first", "second"
		for _, want := range []record.ProductionCheck{older, newer} {
			putProductionCheck(t, r.pool, want)
		}
		for _, want := range []record.ProductionCheck{older, newer} {
			worker, err := claim.AgentToken("legion", issue.Key, want.FreshWorkerSlot())
			if err != nil {
				t.Fatal(err)
			}
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				start, err := OutOfWorkflowStartOf(t.Context(), record.NewStore(), tx, *issue, worker, claim.RoleTester, retroOpened)
				if err == nil && (start.Look == nil || !start.Look.OpenedAt.Equal(want.OpenedAt) || start.Look.LookID != want.LookID) {
					t.Errorf("tester %s resumes %+v, want its own look %s", worker, start.Look, want.LookID)
				}
				return err
			})
		}
	})
}

func ruleResumedLooks(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range checkStartsOf(requests) {
		if request.RuleResume {
			got = append(got, request)
		}
	}
	return got
}
