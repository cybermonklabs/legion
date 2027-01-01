package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const announcementLockKey int64 = 0x44414E4E4F554E43

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestStartAnnouncerKeepsItsAdmittedRequestCountedBehindAnotherHeldWriter(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	conn := publisher.Connection()
	stream, err := publisher.NotificationStreamInfo(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the notification stream before the announcement: %v", err)
	}
	withheld := hold.WithholdPublishAck(bus.Stream, stream.LastSeq+1)
	run := heldAnnouncerRun{database: storetest.Open(t), commit: strings.Repeat("ad", 20), release: func() {}}
	if err := run.database.Pool.QueryRow(testwait.Context(t),
		`insert into server_build_announcements (commit, tuple_kinds) values ($1, $2) returning seq`,
		run.commit, []string{"in_document"}).Scan(&run.seq); err != nil {
		t.Fatalf("insert an unpublished announcement: %v", err)
	}
	eventID := fmt.Sprintf("dispatch-server-started-%s-%d", run.commit, run.seq)
	answers := make(chan publishAnswer, 1)
	ctx, cancel := context.WithCancel(t.Context())
	run.state = &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, announcer: startup.New(startup.Deps{
		Pool: run.database.Pool, Publisher: answeringPublisher{Client: publisher, answers: answers}, Commit: run.commit,
		TupleKinds: func() []string { return nil },
	})}
	t.Cleanup(func() {
		run.release()
		withheld.Release()
		cancel()
		testwait.Returns(t, "the announcer and its request children to return at cleanup", func() { closeAnnouncerOwners(run.state) })
	})
	lockFree := func() bool {
		t.Helper()
		var taken bool
		if err := run.database.Pool.QueryRow(testwait.Context(t), `select pg_try_advisory_xact_lock($1)`, announcementLockKey).Scan(&taken); err != nil {
			t.Fatalf("try the announcement lock: %v", err)
		}
		return taken
	}

	parent := goroutinetest.ID()
	run.state.startAnnouncer()
	run.body = testwait.Until(t, "the actual startup announcer to run on its publisher producer", func() (uint64, bool) {
		for _, id := range goroutinetest.Running("/startup.(*Announcer).Run(") {
			trace, live := goroutinetest.Trace(id)
			if live && strings.Contains(trace, ".(*startupState).startAnnouncer.func1(") &&
				strings.Contains(trace, "/duty.(*Work).launch") && strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", parent)) {
				return id, true
			}
		}
		if run.state.publisherProducers.Running() == 0 {
			t.Fatal("the startup announcer runs on no publisher producer: its start was refused or its body has returned")
		}
		return 0, false
	})
	testwait.Receive(t, "the server to store the announcement and the proxy to withhold its acknowledgement", withheld.Held())
	var child uint64
	waiting := testwait.Until(t, "the announcer's admitted JetStream request to wait for its reply", func() (string, bool) {
		for _, id := range goroutinetest.Running("(*Conn).requestWithContext(") {
			trace, live := goroutinetest.Trace(id)
			header, _, _ := strings.Cut(trace, "\n")
			creator, caller, created := createdBy(trace)
			if !live || !created || !strings.Contains(header, "[select") || !strings.Contains(trace, "(*Client).sendStored.") ||
				!strings.Contains(creator, "/bus.RequestOnConnectionWithoutWait[") {
				continue
			}
			callerTrace, callerLive := goroutinetest.Trace(caller)
			callerCreator, callerParent, callerCreated := createdBy(callerTrace)
			if callerLive && callerCreated && callerParent == run.body && strings.Contains(callerCreator, "(*Client).sendStored") {
				child = id
				return trace + "\n\n" + callerTrace, true
			}
		}
		return "", false
	})
	if bodyTrace, live := goroutinetest.Trace(run.body); !live || !strings.Contains(bodyTrace, "/startup.(*Announcer).publish(") ||
		!strings.Contains(bodyTrace, ".(*Client).sendStored(") {
		t.Fatalf("the announcer is not inside its publish's stored send while its request waits:\n%s", bodyTrace)
	}
	if lockFree() {
		t.Fatal("the announcement lock was free while the announcer's publishing transaction waited on its request")
	}
	t.Logf("announcement %s waits for its withheld acknowledgement after connection admission:\n%s", eventID, waiting)

	run.release = hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}
	select {
	case got := <-answers:
		t.Fatalf("the announcer's publish answered %v before the test cancelled it: its own publish bound ended while the writer was staged", got.err)
	default:
	}
	if trace, live := goroutinetest.Trace(child); !live || !strings.Contains(trace, "(*Conn).requestWithContext(") {
		t.Fatalf("the announcer's request child left its reply wait before cancellation:\n%s", trace)
	}
	testnats.RequireLockHeld(t, conn)

	requireChildBehindWriter := func() {
		t.Helper()
		trace, live := goroutinetest.Trace(child)
		if !live || !childWaitsForLock(trace) || strings.Contains(trace, "internal/poll.(*FD).Write(") {
			t.Fatalf("the announcer's request child is not waiting for the connection lock outside the transport write:\n%s", trace)
		}
		writers := 0
		for _, id := range goroutinetest.Running("/testnats.publishUntil(") {
			trace, live := goroutinetest.Trace(id)
			header, _, _ := strings.Cut(trace, "\n")
			if live && strings.Contains(header, "[IO wait") && strings.Contains(trace, "internal/poll.(*FD).Write(") {
				writers++
			}
		}
		if writers != 1 {
			t.Fatalf("found %d stalled fixture writers inside the transport write, want exactly one other writer holding the connection lock", writers)
		}
		testnats.RequireLockHeld(t, conn)
	}

	run.state.cancel()
	got := testwait.Receive(t, "the announcer's cancelled publish to answer", answers)
	if got.eventID != eventID || got.duplicate || !errors.Is(got.err, context.Canceled) || !errors.Is(got.err, bus.ErrUnacknowledged) {
		t.Fatalf("the cancelled publish answered (%s, duplicate %t, %v), want an unacknowledged context.Canceled answer for %s", got.eventID, got.duplicate, got.err, eventID)
	}
	testnats.RequireLockHeld(t, conn)
	testwait.Until(t, "the announcer's cancelled request child to wait for the connection lock", func() (string, bool) {
		trace, live := goroutinetest.Trace(child)
		return trace, live && childWaitsForLock(trace)
	})
	testwait.Eventually(t, "the announcer's publishing transaction to end and free the announcement lock", lockFree)
	returned := testwait.Until(t, "Announcer.Run to return after the publish answered", func() (string, bool) {
		trace, live := goroutinetest.Trace(run.body)
		return trace, !live || retainsRequestsAfterRun(trace)
	})
	requireChildBehindWriter()
	t.Logf("Announcer.Run returned while its admitted request child waits behind the held writer:\n%s", returned)

	bodyClosed := make(chan struct{})
	go func() {
		defer close(bodyClosed)
		run.state.publisherProducers.Close()
	}()
	if _, returned := testwait.Within(bodyClosed, 2*time.Second); !returned {
		trace, _ := goroutinetest.Trace(run.body)
		t.Fatalf("publisherProducers.Close did not return within 2s of Announcer.Run's return while its request child waited behind the held writer:\n%s", trace)
	}
	requireChildBehindWriter()

	ids, closed := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(closed)
		ids <- goroutinetest.ID()
		run.state.announcerRequests.Close()
	}()
	t.Cleanup(func() {
		run.release()
		withheld.Release()
		cancel()
		testwait.Receive(t, "the test's announcerRequests.Close call to return at cleanup", closed)
	})
	closer := testwait.Receive(t, "the announcerRequests.Close caller to start", ids)
	testwait.Until(t, "announcerRequests.Close to wait for the announcer's request child", func() (string, bool) {
		select {
		case <-closed:
			trace, _ := goroutinetest.Trace(child)
			t.Fatalf("announcerRequests.Close returned while the announcer's request child still waited behind the held writer:\n%s", trace)
		default:
		}
		trace, live := goroutinetest.Trace(closer)
		header, _, _ := strings.Cut(trace, "\n")
		parked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		if !live || !parked || !strings.Contains(trace, "/duty.(*Work).Wait(") || !strings.Contains(trace, "/duty.(*Work).Close(") {
			return trace, false
		}
		body, bodyLive := goroutinetest.Trace(run.body)
		return trace + "\n\n" + body, bodyLive && retainsRequestsAfterRun(body)
	})
	if !run.state.announcerRequests.Stopped() {
		t.Fatal("announcerRequests.Close left retained-request admission open")
	}
	if err := run.state.announcerRequests.WaitContext(run.state.ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("announcerRequests reports no work while the announcer's request child waits behind the held writer: WaitContext = %v", err)
	}
	requireChildBehindWriter()

	run.release()
	testwait.Receive(t, "announcerRequests.Close to return after the held writer's release", closed)
	testwait.Eventually(t, "the announcer's request child to return after the writer's release", func() bool {
		return !goroutinetest.Live(child)
	})
	testwait.Eventually(t, "the announcer's retained invocation to return after its request child", func() bool {
		return !goroutinetest.Live(run.body)
	})
	if err := run.state.announcerRequests.WaitContext(run.state.ctx); err != nil {
		t.Fatalf("announcerRequests stayed busy after its announcer and request child returned: %v", err)
	}
	run.requireUnpublished(t)
}

//nolint:paralleltest // The socket hold attributes an actual write through process-wide goroutine stacks; logtest.SetDefault replaces the process-wide logger.
func TestStartAnnouncerKeepsItsOwnStalledRequestWriteCounted(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	conn := publisher.Connection()
	run := heldAnnouncerRun{database: storetest.Open(t), commit: strings.Repeat("ac", 20), release: func() {}}
	emits := make([]string, 16<<10)
	for i := range emits {
		emits[i] = "step.recorded"
	}
	var announcedAt time.Time
	if err := run.database.Pool.QueryRow(testwait.Context(t),
		`insert into server_build_announcements (commit, tuple_kinds, emits) values ($1, $2, $3) returning seq, announced_at`,
		run.commit, []string{"in_document"}, emits).Scan(&run.seq, &announcedAt); err != nil {
		t.Fatalf("insert a large unpublished announcement: %v", err)
	}
	item, err := startup.Envelope(run.commit, run.seq, announcedAt, startup.BuildLists{Emits: emits})
	if err != nil {
		t.Fatalf("construct the large announcement's valid envelope: %v", err)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the large announcement's envelope: %v", err)
	}
	size := bus.MessageBytes(&natsgo.Msg{Subject: item.Topic, Data: data, Header: natsgo.Header{
		natsgo.MsgIdHdr: []string{bus.StoredMsgID(item)},
	}})
	limit := publisher.PayloadLimit()
	if int64(size) > limit || size < 256<<10 {
		t.Fatalf("the announcement's physical size is %d with payload limit %d, want at least 256 KiB and no physical-size refusal", size, limit)
	}
	if err := publisher.TooLargeToPublish(item); err != nil {
		t.Fatalf("the large announcement does not fit the publisher's physical and relay limits: %v", err)
	}
	answers := make(chan publishAnswer, 1)
	ctx, cancel := context.WithCancel(t.Context())
	run.state = &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, announcer: startup.New(startup.Deps{
		Pool: run.database.Pool, Publisher: answeringPublisher{Client: publisher, answers: answers}, Commit: run.commit,
		TupleKinds: func() []string { return nil },
	})}
	t.Cleanup(func() {
		run.release()
		cancel()
		testwait.Returns(t, "the announcer and its own request write to return at cleanup", func() { closeAnnouncerOwners(run.state) })
	})
	lockFree := func() bool {
		t.Helper()
		var taken bool
		if err := run.database.Pool.QueryRow(testwait.Context(t), `select pg_try_advisory_xact_lock($1)`, announcementLockKey).Scan(&taken); err != nil {
			t.Fatalf("try the announcement lock: %v", err)
		}
		return taken
	}
	parent := goroutinetest.ID()
	var child uint64
	run.release = hold.HoldStalledWriteFrom(t, conn, func() uint64 {
		run.state.startAnnouncer()
		run.body = testwait.UntilBeforeAnswer(t, "the actual startup announcer to run on its publisher producer", "the announcement publish", answers, func() (uint64, bool) {
			for _, id := range goroutinetest.Running("/startup.(*Announcer).Run(") {
				trace, live := goroutinetest.Trace(id)
				if live && strings.Contains(trace, ".(*startupState).startAnnouncer.func1(") &&
					strings.Contains(trace, "/duty.(*Work).launch") && strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", parent)) {
					return id, true
				}
			}
			if run.state.publisherProducers.Running() == 0 {
				t.Fatal("the startup announcer runs on no publisher producer: its start was refused or its body has returned")
			}
			return 0, false
		})
		testwait.UntilBeforeAnswer(t, "the announcer's own JetStream request child to enter its transport write", "the announcement publish", answers, func() (string, bool) {
			for _, id := range goroutinetest.Running("(*Conn).RequestMsgWithContext(") {
				trace, live := goroutinetest.Trace(id)
				creator, caller, created := createdBy(trace)
				if !live || !created || !announcerOwnWrite(trace) || !strings.Contains(trace, "(*Client).sendStored.") ||
					!strings.Contains(creator, "/bus.RequestOnConnectionWithoutWait[") {
					continue
				}
				callerTrace, callerLive := goroutinetest.Trace(caller)
				callerCreator, callerParent, callerCreated := createdBy(callerTrace)
				if callerLive && callerCreated && callerParent == run.body && strings.Contains(callerCreator, "(*Client).sendStored") {
					child = id
					return trace + "\n\n" + callerTrace, true
				}
			}
			trace, _ := goroutinetest.Trace(run.body)
			return trace, false
		})
		return child
	})
	if t.Failed() {
		return
	}
	requireOwnWrite := func() string {
		t.Helper()
		trace, live := goroutinetest.Trace(child)
		if !live || !announcerOwnWrite(trace) {
			t.Fatalf("the announcer's exact request child is no longer inside its own socket write:\n%s", trace)
		}
		if writers := goroutinetest.Running("/testnats.publishUntil("); len(writers) != 0 {
			t.Fatalf("found standalone fixture publish goroutines %v, want only the announcer's own request write", writers)
		}
		testnats.RequireLockHeld(t, conn)
		return trace
	}
	if bodyTrace, live := goroutinetest.Trace(run.body); !live || !strings.Contains(bodyTrace, "/startup.(*Announcer).publish(") ||
		!strings.Contains(bodyTrace, ".(*Client).sendStored(") {
		t.Fatalf("the announcer is not inside its publishing transaction while its request writes:\n%s", bodyTrace)
	}
	if lockFree() {
		t.Fatal("the announcement lock was free while the announcer's own request write held its publishing transaction")
	}
	select {
	case got := <-answers:
		t.Fatalf("the announcer's publish answered %v before cancellation while staging its own write", got.err)
	default:
	}
	t.Logf("announcement %s fits in %d physical bytes under limit %d; its own request child %d is stalled:\n%s",
		item.EventID, size, limit, child, requireOwnWrite())

	run.state.cancel()
	got, answered := testwait.Within(answers, 2*time.Second)
	if !answered {
		t.Fatalf("the announcer's cancelled publish did not answer within 2s while its own request write remained held:\n%s", requireOwnWrite())
	}
	if got.eventID != item.EventID || got.duplicate || !errors.Is(got.err, context.Canceled) || !errors.Is(got.err, bus.ErrUnacknowledged) {
		t.Fatalf("the cancelled publish answered (%s, duplicate %t, %v), want an unacknowledged context.Canceled answer for %s", got.eventID, got.duplicate, got.err, item.EventID)
	}
	requireOwnWrite()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the cancelled publishing transaction to free its advisory lock", lockFree)
	var returned string
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "Announcer.Run to return before its own request write", func() bool {
		trace, live := goroutinetest.Trace(run.body)
		returned = trace
		return !live || retainsRequestsAfterRun(trace)
	})
	t.Logf("the publish answered, its advisory transaction lock became free and Announcer.Run returned while child %d still wrote:\n%s\n\n%s",
		child, returned, requireOwnWrite())
	run.requireUnpublished(t)

	bodyClosed := make(chan struct{})
	go func() {
		defer close(bodyClosed)
		run.state.publisherProducers.Close()
	}()
	if _, returned := testwait.Within(bodyClosed, 2*time.Second); !returned {
		t.Fatalf("publisherProducers.Close did not return within 2s of Announcer.Run's return while its own request child still wrote:\n%s", requireOwnWrite())
	}
	if err := run.state.announcerRequests.WaitContext(run.state.ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("announcerRequests reports no work while the announcer's own request write remains held: WaitContext = %v", err)
	}
	if body, live := goroutinetest.Trace(run.body); !live || !retainsRequestsAfterRun(body) {
		t.Fatalf("the announcer's retained invocation is not waiting for its own request child after Run returned:\n%s", body)
	}
	requireOwnWrite()

	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	exit := &publisherExit{clk: clock.Real(), client: publisher}
	outboxStopped := make(chan struct{})
	close(outboxStopped)
	run.state.publisherExit, run.state.outboxStopped = exit, outboxStopped
	run.state.stopCIPolling, run.state.stopGitHubRate = func() {}, func() {}
	normal := run.state.normalIdleContinuation()
	ids, finished := make(chan uint64, 1), make(chan struct{})
	began := time.Now()
	go func() {
		defer close(finished)
		ids <- goroutinetest.ID()
		normal.normalIdle()
	}()
	t.Cleanup(func() {
		run.release()
		cancel()
		testwait.Receive(t, "the normal-idle continuation to return at cleanup", finished)
	})
	continuation := testwait.Receive(t, "the normal-idle continuation to start", ids)
	if _, returned := testwait.Within(finished, natsExitCloseBound+2*time.Second); !returned {
		trace, _ := goroutinetest.Trace(continuation)
		t.Fatalf("the normal-idle continuation did not return within %s while the proxy kept the own request write frozen:\n%s", natsExitCloseBound+2*time.Second, trace)
	}
	if elapsed := time.Since(began); elapsed < natsExitCloseBound {
		t.Fatalf("the normal-idle continuation returned %s after it began, before the captured Close's %s observation expired", elapsed, natsExitCloseBound)
	}
	exit.close()
	var warnings []map[string]slog.Value
	for _, record := range logged.Records() {
		if record.Message != exitCloseWarning {
			continue
		}
		fields := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			fields[attr.Key] = attr.Value
			return true
		})
		warnings = append(warnings, fields)
	}
	if len(warnings) != 1 || warnings[0]["client"].String() != "publisher" || warnings[0]["bound"].Duration() != natsExitCloseBound {
		t.Fatalf("publisher Close warnings = %v, want one for client=publisher and bound=%s", warnings, natsExitCloseBound)
	}
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the announcer's exact request child to return after the captured release", func() bool {
		return !goroutinetest.Live(child)
	})
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the announcer's retained invocation to return after its own request child", func() bool {
		return !goroutinetest.Live(run.body)
	})
	if !run.state.announcerRequests.Stopped() {
		t.Fatal("the normal-idle continuation left retained-request admission open")
	}
	if err := run.state.announcerRequests.WaitContext(run.state.ctx); err != nil {
		t.Fatalf("announcerRequests stayed busy after the normal-idle continuation returned: %v", err)
	}
	if !conn.IsClosed() {
		t.Fatalf("the normal-idle continuation returned with the publisher's connection status %v", conn.Status())
	}
	run.requireUnpublished(t)
}

func announcerOwnWrite(trace string) bool {
	header, _, _ := strings.Cut(trace, "\n")
	return strings.Contains(header, "[IO wait") && strings.Contains(trace, "internal/poll.(*FD).Write(") &&
		strings.Contains(trace, "(*natsWriter).flush(") && strings.Contains(trace, "(*Conn).publish(") &&
		strings.Contains(trace, "(*Conn).requestWithContext(") && strings.Contains(trace, "(*Conn).RequestMsgWithContext(")
}

type publishAnswer struct {
	eventID   string
	duplicate bool
	err       error
}

type answeringPublisher struct {
	*bus.Client
	answers chan<- publishAnswer
}

func (p answeringPublisher) PublishReportingDuplicateWithin(ctx context.Context, item contracts.Envelope) (bool, error) {
	duplicate, err := p.Client.PublishReportingDuplicateWithin(ctx, item)
	select {
	case p.answers <- publishAnswer{eventID: item.EventID, duplicate: duplicate, err: err}:
	default:
	}
	return duplicate, err
}

func childWaitsForLock(trace string) bool {
	header, _, _ := strings.Cut(trace, "\n")
	return (strings.Contains(header, "[sync.Mutex.Lock") || strings.Contains(header, "[sync.RWMutex.Lock")) &&
		strings.Contains(trace, "sync.(*RWMutex).Lock(") && strings.Contains(trace, "(*Conn).requestWithContext(")
}

func createdBy(trace string) (creator string, parent uint64, ok bool) {
	_, rest, found := strings.Cut(trace, "\ncreated by ")
	if !found {
		return "", 0, false
	}
	line, _, _ := strings.Cut(rest, "\n")
	creator, id, found := strings.Cut(line, " in goroutine ")
	if !found {
		return "", 0, false
	}
	parent, err := strconv.ParseUint(id, 10, 64)
	return creator, parent, err == nil
}
