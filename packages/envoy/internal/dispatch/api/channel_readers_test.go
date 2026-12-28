package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heardSoFar(t *testing.T, notices *noticeHub) func() {
	t.Helper()
	const marker = "channel_readers_marker"
	heard := make(chan struct{}, 1)
	notices.hub.Handle(marker, func(string) { signalOnce(heard) })
	return func() {
		t.Helper()
		notifyChannel(t, notices.database, marker, "")
		testwait.Receive(t, "the notifications before this one", heard)
	}
}

func TestASessionsReachOfAPrivateProjectEndsTheSocketsAccessAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	notices := newNoticeHub(database)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub}, nil)
	settle := heardSoFar(t, notices)
	notices.run(t)
	createTestProject(t, rig.handler, "PRIV")
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}
	settle()

	epoch := rig.served.socketAccess.Epoch()
	if err := access.RecordListedReach(t.Context(), database.Pool, "ses_token", []string{"PRIV"}); err != nil {
		t.Fatalf("record that the session reached PRIV: %v", err)
	}
	testwait.Receive(t, "the end of the access answers from before the session reached PRIV", epoch)
}

func TestAGoingRunsWritesWakeItsReaders(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	run := startCommandBarRun(t, handler, "alice")
	readers := NewGoingRunEventSignal()
	notices := newNoticeHub(database)
	notices.hub.Handle(goingrun.EventsChannel, readers.Notify)
	notices.hub.Handle(goingrun.RunsChannel, readers.NotifyRunChanged)
	settle := heardSoFar(t, notices)
	notices.run(t)
	lease, err := goingrun.Claim(t.Context(), database.Pool, "worker", 1)
	if err != nil || lease == nil || lease.ID != run {
		t.Fatalf("claim the run: %+v, %v", lease, err)
	}
	const everyRun = ""
	for _, write := range []struct {
		what, reader string
		make         func() error
	}{
		{"a frame of the run", run, func() error {
			_, err := goingrun.Append(t.Context(), database.Pool, run, lease.LeaseToken, []goingrun.Frame{{Name: "text", Data: []byte(`{"text":"first"}`)}})
			return err
		}},
		{"the run's end", everyRun, func() error { return goingrun.Stop(t.Context(), database.Pool, run, "alice", goingStoppedByPerson) }},
	} {
		settle()
		woken, done := readers.wait(write.reader)
		if err := write.make(); err != nil {
			t.Fatalf("write %s: %v", write.what, err)
		}
		testwait.Receive(t, "the readers to wake after "+write.what, woken)
		done()
	}
}
