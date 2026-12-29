//go:build testhooks

package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type agentEpochReplaySource struct {
	*agentstream.Memory
	readers   chan model.Actor
	answering chan struct{}
}

func (s *agentEpochReplaySource) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	reader, _ := model.SocketReader(ctx)
	select {
	case s.readers <- reader:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-s.answering:
		return s.Memory.Replay(ctx, sessionID)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestAgentReplayRetryRenewsSocketViewerAfterAnAccessNotice(t *testing.T) {
	t.Parallel()
	const (
		login        = "bob"
		priorProject = "BASE"
		addedProject = "ADDED"
		replay       = `{"v":1,"kind":"late-replay"}`
	)
	database := storetest.Open(t)
	notices := newNoticeHub(database)
	source := &agentEpochReplaySource{
		Memory: agentstream.NewMemory(), readers: make(chan model.Actor, 2), answering: make(chan struct{}),
	}
	source.SetReplay(plannerSessionID, agentstream.Frame(replay))
	fake := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, agentStream: source, clock: fake,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	notified := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(notified) })
	notices.run(t)
	createTestProject(t, rig.handler, priorProject)
	client := rig.dialBuild(t, "dev", asUser(login))
	client.subscribeAgent(t, "agent", plannerSessionID)

	first := testwait.Receive(t, "the reader sent to the initial agent replay", source.readers)
	if first.ID != login || first.Viewer == nil || first.Viewer.Person != login ||
		!slices.Contains(first.Viewer.Sees, priorProject) || slices.Contains(first.Viewer.Sees, addedProject) {
		t.Fatalf("initial replay reader = %q, viewer = %+v; want %s seeing %s but not %s", first.ID, first.Viewer, login, priorProject, addedProject)
	}
	fake.Set(fake.Now().Add(agentStreamReplayTimeout))
	if got := client.agentFrame(t, "agent", "responder"); got != `{"v":1,"responding":true}` {
		t.Fatalf("responder after unanswered replay = %s, want responding:true", got)
	}

	epoch := rig.served.socketAccess.Epoch()
	createTestProject(t, rig.handler, addedProject)
	fresh, err := access.RecordedViewer(t.Context(), database.Pool, model.Actor{Kind: "user", ID: login})
	if err != nil {
		t.Fatalf("read %s's projects independently of the socket: %v", login, err)
	}
	if !slices.Contains(fresh.Sees, priorProject) || !slices.Contains(fresh.Sees, addedProject) || fresh.AnyPrivate {
		t.Fatalf("public project fixture: %s sees %v (any private: %t), want both %s and %s public", login, fresh.Sees, fresh.AnyPrivate, priorProject, addedProject)
	}
	accessWrite(t, database, "announce the new public project", func(tx pgx.Tx) error {
		return store.AnnounceAccessChange(t.Context(), tx)
	})
	testwait.Receive(t, "the access notice to reach the socket server", notified)
	select {
	case <-epoch:
	default:
		t.Fatal("the access notice did not invalidate the socket access epoch")
	}

	retryAt := fake.Now().Add(agentStreamWatchInterval)
	fake.AwaitArmedAt(t, "the first agent re-arm", retryAt)
	close(source.answering)
	fake.Set(retryAt)
	retry := testwait.Receive(t, "the reader sent to the agent replay retry", source.readers)
	if retry.ID != login || retry.Viewer == nil || retry.Viewer.Person != login ||
		!slices.Contains(retry.Viewer.Sees, priorProject) || !slices.Contains(retry.Viewer.Sees, addedProject) {
		t.Errorf("retry replay reader = %q, viewer = %+v; want %s seeing both %s and %s after the access notice", retry.ID, retry.Viewer, login, priorProject, addedProject)
	}
	if got := client.agentFrame(t, "agent", "replay"); got != replay {
		t.Errorf("replay after the re-arm = %s, want %s", got, replay)
	}
}
