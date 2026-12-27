package api

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheFirstBacklinkFrameChecksAccessAfterItsCountRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		reader    string
		stored    bool
		afterRead bool
	}{
		{name: "revoked-while-the-read-waits", reader: "alice", stored: true},
		{name: "revoked-after-the-read", reader: "alice", stored: true, afterRead: true},
		{name: "authorized-stored", reader: "bob", stored: true},
		{name: "authorized-none-stored", reader: "bob"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const storedCountRead = "c.part = any("
			gate := storetest.NewStatementGate()
			between := storetest.NewCommitBetweenReads(storedCountRead)
			var tracer pgx.QueryTracer = gate
			if row.afterRead {
				tracer = between
			}
			rig := newBacklinkRelayRig(t, testServerOptions{
				store:               tracePublicSocketStore(t, storetest.Open(t), tracer),
				liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			})
			createReferenceAPIProject(t, rig.handler, "ACME")
			target := rig.issue(t, "ACME", "Counted target", nil)
			rig.settle(t)
			if !row.stored {
				if _, err := rig.database.Pool.Exec(t.Context(), `delete from issue_backlink_counts where issue_key = $1`, target); err != nil {
					t.Fatalf("take %s's counts out: %v", target, err)
				}
			}
			before := storedCount(t, rig.handler, target, row.reader)
			if (before != "null") != row.stored {
				t.Fatalf("the initial stored read answers %s, want stored=%t", before, row.stored)
			}
			if !rig.relay.holdSubscribe(target) {
				t.Fatal("the subscription hold was already armed")
			}
			testcleanup.Add(t, func() { rig.relay.releaseSubscribe(target) })
			client := rig.dialBuild(t, "dev", asUser(row.reader))
			client.send(t, backlinkSubscribe(t, "b", target))
			testwait.Eventually(t, "the registered subscription to reach its read hold", func() bool {
				return rig.relay.subscribeHeld(target)
			})
			rig.subscriptions(t, 1)

			reading, proceed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			testcleanup.Add(t, release)
			hold := func() {
				close(reading)
				<-proceed
			}
			if row.afterRead {
				between.Arm(hold)
			} else {
				gate.Arm(func(query pgx.TraceQueryStartData) bool {
					return strings.Contains(query.SQL, storedCountRead)
				}, func(context.Context, *pgx.Conn) { hold() })
			}
			rig.relay.releaseSubscribe(target)
			testwait.Receive(t, "the first frame's read of the stored count", reading)
			rig.makePrivate(t, "ACME", "bob")
			if row.stored {
				rig.recount(t, target)
			}
			release()

			if row.reader == "alice" {
				client.refusal(t, "b", apicode.NotFound.V1Name())
				return
			}
			want := storedCount(t, rig.handler, target, row.reader)
			if row.stored && (want == "null" || want == before) || !row.stored && want != "null" {
				t.Fatalf("the stored read after the held read answers %s (before %s), want a moved stored count or null", want, before)
			}
			requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame"), "b", target, want)
		})
	}
}

func TestAnAccessChangeStopsAQueuedFirstBacklinkFrame(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reader string
		stored bool
	}{
		{name: "revoked", reader: "alice", stored: true},
		{name: "authorized-stored", reader: "bob", stored: true},
		{name: "authorized-none-stored", reader: "bob"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			notices := newNoticeHub(database)
			rig := newBacklinkRelayRig(t, testServerOptions{
				store: database, notices: notices.hub,
				liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			})
			createReferenceAPIProject(t, rig.handler, "ACME")
			target := rig.issue(t, "ACME", "Counted target", nil)
			rig.recount(t, target)
			if !row.stored {
				if _, err := database.Pool.Exec(t.Context(), `delete from issue_backlink_counts where issue_key = $1`, target); err != nil {
					t.Fatalf("take %s's counts out: %v", target, err)
				}
			}
			want := storedCount(t, rig.handler, target, row.reader)
			if (want != "null") != row.stored {
				t.Fatalf("the initial stored read answers %s, want stored=%t", want, row.stored)
			}
			invalidated := make(chan struct{}, 1)
			notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(invalidated) })
			notices.run(t)

			writer := newIdleWriterHold(t)
			rig.served.liveWriterBeforePick = writer.beforePick
			writer.holdNext()
			client := rig.dialBuild(t, "dev", asUser(row.reader))
			writer.waitHeld(t)
			socket := rig.sockets(t, 1)[0]
			client.send(t, backlinkSubscribe(t, "b", target))
			testwait.Eventually(t, "the first frame to queue behind the held writer", func() bool {
				return len(socket.stream) > 0
			})
			rig.makePrivate(t, "ACME", "bob")
			testwait.Receive(t, "the access notice to invalidate the socket's readers", invalidated)
			writer.release()

			if row.reader == "alice" {
				client.refusal(t, "b", apicode.NotFound.V1Name())
				return
			}
			requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame"), "b", target, want)
		})
	}
}

func TestAnAccessChangeStopsAQueuedBacklinkNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reader string
	}{
		{name: "revoked", reader: "alice"},
		{name: "retained", reader: "bob"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			notices := newNoticeHub(database)
			gate := storetest.NewStatementGate()
			rig := newBacklinkRelayRig(t, testServerOptions{
				store: tracePublicSocketStore(t, database, gate), notices: notices.hub,
				liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			})
			createReferenceAPIProject(t, rig.handler, "ACME")
			target := rig.issue(t, "ACME", "Counted target", nil)
			rig.settle(t)
			invalidated := make(chan struct{}, 1)
			notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(invalidated) })
			notices.run(t)

			writer := newIdleWriterHold(t)
			rig.served.liveWriterBeforePick = writer.beforePick
			writer.holdNext()
			client := rig.dialBuild(t, "dev", asUser(row.reader))
			writer.waitHeld(t)
			socket := rig.sockets(t, 1)[0]
			client.send(t, backlinkSubscribe(t, "b", target))
			testwait.Eventually(t, "the first frame to queue behind the held writer", func() bool {
				return len(socket.stream) > 0
			})
			writer.holdNext()
			writer.release()
			requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame"), "b", target,
				storedCount(t, rig.handler, target, row.reader))
			writer.waitHeld(t)
			rig.listening(t)
			rig.scans(t, 1)

			rig.recount(t, target)
			testwait.Eventually(t, "the second frame to queue behind the held writer", func() bool {
				return len(socket.stream) > 0
			})
			rig.makePrivate(t, "ACME", "bob")
			testwait.Receive(t, "the access notice to invalidate the queued second frame", invalidated)
			rechecking, proceed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			testcleanup.Add(t, release)
			gate.Arm(func(query pgx.TraceQueryStartData) bool {
				return query.SQL == "select "+access.IssueProjectClause("$1::text", "$2")
			}, func(context.Context, *pgx.Conn) {
				close(rechecking)
				<-proceed
			})
			writer.release()
			testwait.UntilBeforeAnswer(t, "the queued notice's fresh access check", "the socket", client.frames, func() (bool, bool) {
				select {
				case <-rechecking:
					return true, true
				default:
					return false, false
				}
			})
			release()

			if row.reader == "alice" {
				client.refusal(t, "b", apicode.NotFound.V1Name())
				rig.subscriptions(t, 0)
				return
			}
			requireBacklinkFrame(t, client.backlinkMembers(t, "the owed notice after access is checked again"), "b", target, "")
			rig.recount(t, target)
			requireBacklinkFrame(t, client.backlinkMembers(t, "the next count's notice"), "b", target, "")
		})
	}
}

func TestABacklinkFrameRejectsAccessResolvedBeforeInvalidation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reader string
		first  bool
	}{
		{name: "revoked", reader: "alice"},
		{name: "retained", reader: "bob"},
		{name: "first-frame-revoked", reader: "alice", first: true},
		{name: "first-frame-retained", reader: "bob", first: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			notices := newNoticeHub(database)
			gate := storetest.NewStatementGate()
			rig := newBacklinkRelayRig(t, testServerOptions{
				store: tracePublicSocketStore(t, database, gate), notices: notices.hub,
				liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			})
			createReferenceAPIProject(t, rig.handler, "ACME")
			target := rig.issue(t, "ACME", "Counted target", nil)
			rig.settle(t)
			invalidated := make(chan struct{}, 1)
			notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(invalidated) })
			notices.run(t)
			client := rig.dialBuild(t, "dev", asUser(row.reader))
			if row.first {
				if !rig.relay.holdSubscribe(target) {
					t.Fatal("the subscription hold was already armed")
				}
				testcleanup.Add(t, func() { rig.relay.releaseSubscribe(target) })
				client.send(t, backlinkSubscribe(t, "b", target))
				testwait.Eventually(t, "the admitted subscription to reach its hold", func() bool {
					return rig.relay.subscribeHeld(target)
				})
			} else {
				client.subscribeBacklink(t, "b", target)
			}
			rig.listening(t)
			rig.scans(t, 1)

			resolved, proceed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			testcleanup.Add(t, release)
			gate.Arm(func(query pgx.TraceQueryStartData) bool {
				return query.SQL == "select "+access.IssueProjectClause("$1::text", "$2")
			}, func(context.Context, *pgx.Conn) {
				close(resolved)
				<-proceed
			})
			if row.first {
				rig.relay.releaseSubscribe(target)
			} else {
				rig.recount(t, target)
			}
			testwait.Receive(t, "the frame's access check after its viewer was resolved", resolved)
			rig.makePrivate(t, "ACME", "bob")
			testwait.Receive(t, "the access notice to invalidate the resolved viewer", invalidated)
			release()

			if row.reader == "alice" {
				client.refusal(t, "b", apicode.NotFound.V1Name())
				return
			}
			count := ""
			if row.first {
				count = storedCount(t, rig.handler, target, row.reader)
			}
			requireBacklinkFrame(t, client.backlinkMembers(t, "the frame after access is resolved again"), "b", target, count)
		})
	}
}
