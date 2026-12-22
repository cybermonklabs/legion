package daemon

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnUnheardPodNoticeReachesScratchDispatchAndTheAlertTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := noticeTree(t, pool, records, false)
	if issue != root.Key {
		t.Fatalf("scratch issue is %s, daemon record is for %s", issue, root.Key)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, issue, supervise.StateWorking, "ses_arch")
	publisher := &outboxPublisher{err: notify.ErrRefusedByHolder{Holder: "ses_arch"}}
	publisher.holds(string(mustClaimToken(t, issue, claim.RoleArchitect)), "ses_arch")
	var logged bytes.Buffer
	alerts := &pubsubStandin{}
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	runner := &outbox{
		log:             quietLogger(),
		pool:            pool,
		records:         records,
		dispatch:        client,
		notices:         publisher,
		supervisor:      sup,
		alerts:          alertRouteTo(t, &logged, alerts),
		project:         "legion",
		dispatchProject: "LEGION",
		now:             clock,
		owedDelivered:   tellCoreNothing,
		corePoint:       refuseCorePoint,
		coreNow:         clock,
	}
	const detail = "Scratch pod's disk holds a commit not present on its remote."
	notice := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: detail}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, notice, now))
	for range 2 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("drain notice and its effects: %v", err)
		}
	}
	bodies, err := client.MessageBodiesSince(ctx, issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0], detail) {
		t.Fatalf("Dispatch issue %s returned messages %q, error %v; want one message with %q", issue, bodies, err, detail)
	}
	_, posts := alerts.state()
	if len(posts) != 1 || !strings.Contains(posts[0]["instructions"], detail) {
		t.Fatalf("deployment topic received %v, want one alert with %q", posts, detail)
	}
}
