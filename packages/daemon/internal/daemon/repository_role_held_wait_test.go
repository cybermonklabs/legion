package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAStartThatMeetsAHeldRoleHeadWaitsForTheRestOfTheLimitAlone(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name       string
		wait, late time.Duration
	}{
		{name: "the start that reads the head", wait: 10 * time.Minute},
		{name: "a start in the middle of the hold", wait: 10 * time.Minute, late: 5 * time.Minute},
		{name: "a start near the end of the hold", wait: time.Hour, late: 59 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRoleFileGitHub(t, nil)
			github.refuseHeads(http.StatusForbidden, func() http.Header {
				return http.Header{"Retry-After": {strconv.Itoa(int(tc.wait.Seconds()))}}
			}, secondaryLimitBody)
			start := time.Now().UTC().Truncate(time.Second)
			now := start
			clock := func() time.Time { return now }
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			files.now = clock
			widgets := ghrepo.MustParse("acme/widgets")
			if _, err := files.read(t.Context(), widgets, "main", claim.RoleTester); err == nil {
				t.Fatal("the first start read a role file through GitHub's limit")
			}

			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: issue, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
			runner := &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: records, notices: &outboxPublisher{},
				log: quietLogger(), now: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock}
			row := leasedOutboxRow(t, pool, records, record.OutboxRow{Issue: issue, Kind: record.OutboxKindSupervise, NextAt: start, CreatedAt: start,
				Payload: json.RawMessage(`{"op":"spawn","role":"implementer"}`)})
			now = start.Add(tc.late)
			_, err := files.read(t.Context(), widgets, "main", claim.RoleImplementer)
			if err == nil {
				t.Fatal("the late start read a role file through GitHub's limit")
			}
			if err := runner.retry(t.Context(), row, err); err != nil {
				t.Fatal(err)
			}
			var next time.Time
			if err := pool.QueryRow(t.Context(), `select next_at from outbox where id=$1`, row.ID).Scan(&next); err != nil {
				t.Fatal(err)
			}
			if end := start.Add(tc.wait); !next.Equal(end) {
				t.Errorf("the start is tried again %s after the limit's end, want at its end", next.Sub(end))
			}
			if got := roleHeadReads(github, "main"); got != 1 {
				t.Errorf("the head was read %d times inside the limit, want 1", got)
			}
		})
	}
}
