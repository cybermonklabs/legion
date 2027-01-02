package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim a daemon failed before the claims kept their failure sentence keeps none, and the migration
// that added the cause gave one only to a failure with a sentence (0050_claim_failure,
// 20261111212544_claim_failure_cause). The failure of such a claim's task launch still reaches its
// architect, as a worker-died notice that names no failure; a claim that names its cause has the
// notice name that cause.
func TestATaskLaunchFailureOfAClaimThatNamesNoCauseStillReachesItsArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		cause           supervise.FailureCause
		failure         string
		namesTheCauseOf bool
		outside         bool
	}{
		{name: "a claim failed before the claims kept a cause"},
		{name: "a claim whose launch the runtime refused", cause: supervise.CauseLaunchRefused, failure: "launch failures ran out",
			namesTheCauseOf: true},
		{name: "a failed outside task reaches only the taking architect without source details", cause: supervise.CauseLaunchRefused,
			failure: "private source task detail", namesTheCauseOf: true, outside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			worker, err := claim.NewToken("legion", custodyTestIssue, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1},
				take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			failed := supervise.Claim{Token: worker, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleTester,
				Generation: 1, Session: "ses_tester", State: supervise.StateFailed, Failure: tc.failure, FailureCause: tc.cause,
				Budgets: supervise.Budgets{LaunchFailures: 3}}
			if tc.outside {
				failed.Issue += "0"
			}

			w := &workflowRuntime{pool: st.Pool(), records: record.NewStore()}
			if err := w.noticeTaskLaunchFailure(ctx, failed, launch); err != nil {
				t.Fatalf("notice the failed launch of %s, failed with the cause %q: %v", worker, tc.cause, err)
			}
			rows, err := st.Pool().Query(ctx, `select payload from outbox where issue = $1 and kind = $2`, failed.Issue, string(record.OutboxKindNotice))
			if err != nil {
				t.Fatal(err)
			}
			var notices []record.Notice
			for rows.Next() {
				var payload []byte
				if err := rows.Scan(&payload); err != nil {
					t.Fatal(err)
				}
				var notice record.Notice
				if err := json.Unmarshal(payload, &notice); err != nil {
					t.Fatal(err)
				}
				notices = append(notices, notice)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if len(notices) != 1 || notices[0].Kind != "worker-died" || notices[0].Role != claim.RoleTester {
				t.Fatalf("the failed launch of %s queued the notices %+v; want one worker-died notice of its tester", worker, notices)
			}
			got := notices[0].Failure
			if !tc.namesTheCauseOf && got != nil {
				t.Fatalf("the notice of %s, which names no cause, names the failure %+v; want none", worker, *got)
			}
			wantDetail := tc.failure
			if tc.outside {
				wantDetail = ""
				if strings.Contains(notices[0].Reason, launch.Task) || strings.Contains(notices[0].Reason, launch.Issue) ||
					strings.Contains(notices[0].Reason, launch.BindingID) || strings.Contains(notices[0].Reason, launch.Attempt) {
					t.Fatal("the outside notice discloses a source identifier")
				}
				if count := outboxRowsOfKind(t, st.Pool(), launch.Issue, record.OutboxKindNotice); count != 0 {
					t.Fatalf("the source architect received %d worker-failure notices; want none", count)
				}
			}
			if tc.namesTheCauseOf && (got == nil || got.Cause != string(tc.cause) || got.Detail != wantDetail) {
				t.Fatal("the notice did not preserve its cause and redact detail only for outside work")
			}
		})
	}
}
