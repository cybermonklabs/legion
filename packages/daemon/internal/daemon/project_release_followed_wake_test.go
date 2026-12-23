package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type queuedStart struct {
	request   record.SuperviseRequest
	attempts  int
	lastError string
}

func queuedStarts(t *testing.T, pool *store.Pool, issue string) []queuedStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload, attempts, last_error from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	starts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queuedStart, error) {
		var payload []byte
		var start queuedStart
		if err := row.Scan(&payload, &start.attempts, &start.lastError); err != nil {
			return queuedStart{}, err
		}
		return start, json.Unmarshal(payload, &start.request)
	})
	if err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	return starts
}

// A message on a topic that the session of a root architect follows, published while the project
// release holds the daemon and while that architect's session has ended, starts the architect
// again as on any other day (the workflow's sessionWake): the wake queues the claim's start, of the
// kind followed_topic. A root architect is the role whose ended session a message starts again,
// so it is the claim this wake reaches. The release holds that start in the outbox, unrun and with
// no attempt counted (record.HeldByProjectRelease), so the released daemon starts no role for the
// message and the claim stays queued. The next process, whose mark is clear, runs the start, and
// the claim's role starts again.
func TestAReleasedDaemonStartsNoRoleForAFollowedTopicMessage(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	c := r.seedRole(supervise.StateQueued, claim.RoleArchitect)
	r.report(c, intake.ListenerWakeFollowed)
	if starts := queuedStarts(t, r.pool, c.Issue); len(starts) != 1 || starts[0].request.WakeKind != pods.WakeFollowedTopic ||
		starts[0].request.Role != c.Role {
		t.Fatalf("the starts of %s after the message on a topic its session follows = %+v, want the one wake of its %s of kind %s",
			c.Issue, starts, c.Role, pods.WakeFollowedTopic)
	}
	// The start of a queued claim that kept its session provisions its issue's workspace first
	// (the outbox's provisionWorkspace), so each runner takes the rig's provision and the rig
	// runner's stand-ins for the workflow core.
	runStarts := func(release *projectRelease, now func() time.Time) {
		runner := &outbox{log: quietLogger(), pool: r.pool, records: r.records, supervisor: r.sup, trees: r.st,
			project: "legion", dispatchProject: "LEGION", now: now, release: release,
			tokens: outboxTokens{}, stateDir: r.stateDir, acts: r.runner.acts,
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
		rows, err := runner.listDue(t.Context(), c.Issue, []record.OutboxKind{record.OutboxKindSupervise}, now().UTC())
		if err != nil {
			t.Fatalf("list the due start rows of %s: %v", c.Issue, err)
		}
		for _, row := range rows {
			if err := runner.runRow(t.Context(), row); err != nil {
				t.Fatalf("run row %d: %v", row.ID, err)
			}
		}
	}

	runStarts(releasedMark(t), time.Now)
	if held := queuedStarts(t, r.pool, c.Issue); len(held) != 1 || held[0].attempts != 0 || !strings.Contains(held[0].lastError, api.ProjectReleaseHeldSentence) {
		t.Fatalf("the starts of %s while the release holds = %+v, want the wake waiting in the outbox on the release with no attempt counted", c.Issue, held)
	}
	machine, ok := r.sup.Machine(c.Token)
	if !ok {
		t.Fatalf("%s is not supervised", c.Token)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("the claim while the release holds is %s, want it still queued", got.State)
	}
	if launches := r.rt.launches(); len(launches) != 0 {
		t.Fatalf("the runtime launched %v while the release holds, want nothing", launches)
	}

	runStarts(&projectRelease{}, func() time.Time { return time.Now().Add(time.Hour) })
	wantWakeOrder(t, r.run(1), []claim.Token{c.Token})
	if left := queuedStarts(t, r.pool, c.Issue); len(left) != 0 {
		t.Fatalf("the starts of %s once the next process ran them = %+v, want none", c.Issue, left)
	}
}
