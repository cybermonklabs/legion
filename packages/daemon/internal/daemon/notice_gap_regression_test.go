package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestAKeptNoticeTakeCreditsOnlyTheLaunchThatCouldTakeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		ready, taken  time.Duration
		want          uint64
	}{
		{name: "the ready launch takes the retained copy", session: "ses_tester", ready: time.Second, taken: 2 * time.Second, want: 2},
		{name: "a late take predates the same session's new launch", session: "ses_tester", ready: 2 * time.Second, taken: time.Second},
		{name: "a take by another session credits no launch", session: "ses_previous", ready: time.Second, taken: 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoreRig(t, false, false)
			const issue = "LEGION-1"
			token := mustClaimToken(t, issue, claim.RoleTester)
			c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester,
				State: supervise.StateReady, Generation: 2, Session: "ses_tester", SessionFile: "/tmp/tester.jsonl"}
			if _, _, err := createPinnedForTest(t, r.sup, t.Context(), c, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(t.Context(), `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)`,
				terminalSource, terminalEventID(c, supervise.StateReady), r.clock.Add(tc.ready)); err != nil {
				t.Fatal(err)
			}
			topic := notify.RoleTopicPrefix + string(token)
			r.listener.unhold(topic)
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, issue, record.RoleMessage{Role: string(token), Body: "Read the conflict."}, r.clock))
			var ended int
			var launch uint64
			m := roleNotice{token: token, role: claim.RoleTester, what: "the conflict test notice", message: "Read the conflict.",
				acceptedLaunch: func(notify.Delivery) (uint64, string) {
					t.Error("a 202 is not an accepted launch")
					return 0, ""
				},
				ended: func(_ context.Context, how string, got uint64) error {
					if how != noticeReached {
						t.Errorf("notice ended at %s, want its take", how)
					}
					ended++
					launch = got
					return nil
				}}
			if err := r.runner.runRoleNotice(t.Context(), row, m); !errors.Is(err, wait.ErrWaiting) || ended != 0 {
				t.Fatalf("the kept publish ran %d endings and returned %v, want to wait for a take", ended, err)
			}
			published := r.listener.to(topic)
			if len(published) != 1 {
				t.Fatalf("publishes = %+v, want the one retained copy", published)
			}
			at := r.clock.Add(tc.taken)
			r.clock = r.clock.Add(3 * time.Second)
			fact := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: string(token), Session: tc.session, Key: published[0].key, At: at}
			if _, err := intake.ApplyFact(t.Context(), r.pool, "envoy", "notice-take", fact, noticeReports{r: r.runner}); err != nil {
				t.Fatal(err)
			}
			if err := r.runner.runRoleNotice(t.Context(), row, m); err != nil || ended != 1 || launch != tc.want {
				t.Fatalf("after the receipt: endings=%d launch=%d err=%v, want one ending and launch credit %d", ended, launch, err, tc.want)
			}
		})
	}
}
