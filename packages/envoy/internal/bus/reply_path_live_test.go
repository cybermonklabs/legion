package bus

import (
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const liveInbox = "_INBOX_envoy.dispatch.host-1.outbox"

func TestAHandGrantNarrowerThanTheInboxIsRefusedOnTheProbe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		subscribe []string
		settled   func(ReplyOutcome) bool
		want      string
	}{
		{"one row of <inbox>.* and one of <inbox>.*.>", []string{liveInbox + ".*", liveInbox + ".*.>"}, isRefused, "RefusedOutcome"},
		{"one row of <inbox>.>", []string{liveInbox + ".>"}, isConfirmed, "ConfirmedOutcome"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{"notifications.>", "$JS.API.>"}},
				Subscribe: testnats.GrantRules{Allow: row.subscribe},
			}})
			rp := dialReplyPathAs(t, server.URL(), seed)
			if status := rp.Status(); !row.settled(status.Settled) {
				t.Fatalf("under a grant of %v the reply path reads %+v once DialReplyPath returned, want %s settled", row.subscribe, status, row.want)
			}
		})
	}
}

func TestARefusalIsRecognisedByItsSubject(t *testing.T) {
	t.Parallel()
	server, seed, regrant := replyPathServer(t)
	rp := dialReplyPathAs(t, server.URL(), seed)
	requireConfirmed(t, rp, "once DialReplyPath returned")

	const denied = "forbidden.subject"
	conn := rp.client.Connection()
	sent := time.Now()
	if err := conn.Publish(denied, nil); err != nil {
		t.Fatalf("publish to %s: %v", denied, err)
	}
	testwait.Until(t, "the client to record the server's denial of the publish to "+denied, func() (error, bool) {
		err := rp.client.deniedPublish(denied, sent)
		return err, err != nil
	})
	if err := conn.LastError(); !errors.Is(err, nats.ErrPermissionViolation) {
		t.Fatalf("the connection's last error after a denied publish is %v, want the denial", err)
	}
	requireConfirmed(t, rp, "after a publish denial set the connection's last error")

	sendOnce(t, rp)
	regrant(false)
	status := awaitReplyStatus(t, rp, "the withdrawn row to refuse the standing reply subscription", func(status ReplyPathStatus) bool {
		return status.State == ReplyRefused
	})
	if !isRefused(status.Settled) || rp.Connected() {
		t.Fatalf("after the withdrawn row refused the reply subscription the reply path reads %+v, fence %t; want RefusedOutcome and the fence shut", status, rp.Connected())
	}
}

func TestARegrantInTheSameLifeReconnectsBeforeTheFenceOpens(t *testing.T) {
	t.Parallel()
	server, seed, regrant := replyPathServer(t)
	rp := dialReplyPathAs(t, server.URL(), seed)
	requireConfirmed(t, rp, "once DialReplyPath returned")
	sendOnce(t, rp)
	refusedLife := clientID(t, rp)

	regrant(false)
	awaitReplyStatus(t, rp, "the withdrawn row to refuse the standing reply subscription", func(status ReplyPathStatus) bool {
		return status.State == ReplyRefused
	})
	if rp.Connected() {
		t.Fatal("the fence is open after the refusal")
	}
	regrant(true)
	testwait.UntilChanged(t, "the fence to open again", func() (struct{}, bool, <-chan struct{}) {
		changed := rp.ConnectionChanged()
		return struct{}{}, rp.Connected(), changed
	})
	if now := clientID(t, rp); now == refusedLife {
		t.Fatalf("the fence opened on connection %d, the life the refusal ended; want a new life first", now)
	}
	requireConfirmed(t, rp, "once the new life is confirmed")
}

func replyPathServer(t *testing.T) (*testnats.Granted, string, func(withRow bool)) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := func(withRow bool) testnats.GrantedUser {
		subscribe := []string{"notifications.reply-path.unused"}
		if withRow {
			subscribe = append(subscribe, liveInbox+".>")
		}
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: []string{"notifications.>", "$JS.API.>"}},
			Subscribe: testnats.GrantRules{Allow: subscribe},
		}}
	}
	server := testnats.StartGranted(t, grant(true))
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("add the stream: %v", err)
	}
	return server, seed, func(withRow bool) { server.Regrant(t, grant(withRow)) }
}

func dialReplyPathAs(t *testing.T, url, seed string, options ...ConnectOption) *ReplyPath {
	t.Helper()
	rp, err := DialReplyPath([]string{url}, liveInbox, nil,
		append([]ConnectOption{WithEnvironment(testnats.SeedOnly(seed)), WithName(t.Name()), WithConnectInBackground()}, options...)...)
	if err != nil {
		t.Fatalf("dial the reply path: %v", err)
	}
	t.Cleanup(rp.Close)
	return rp
}

type clockWhoseTimersWait struct {
	clock.Clock
	until <-chan struct{}
}

func (c clockWhoseTimersWait) NewTimer(d time.Duration) clock.Timer {
	<-c.until
	return c.Clock.NewTimer(d)
}

func TestDialReplyPathWaitsForNoTryOfTheBackground(t *testing.T) {
	t.Parallel()
	var tries atomic.Int64
	held, silent := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	urls, _ := fakeServersHeld(t, func() {
		if tries.Add(1) == 3 {
			close(silent)
			<-held
		}
	}, "ends", "ends")
	rp, err := DialReplyPath(urls, liveInbox, nil, WithEnvironment(noEnvironment), WithName(t.Name()), WithLogger(slog.New(slog.DiscardHandler)),
		WithCredential(nats.UserInfo("service", "service"), nil), WithClock(clockWhoseTimersWait{Clock: clocktest.New(time.Now()), until: silent}), WithConnectInBackground(), WithRedialWait(func(int, time.Duration) time.Duration { <-held; return 0 }))
	require.NoError(t, err)
	t.Cleanup(rp.Close)
	t.Cleanup(release)
	for range 50 {
		testnats.RequireLockHeld(t, rp.client.Conn)
		testwait.Pause(time.Millisecond)
	}
}

func sendOnce(t *testing.T, rp *ReplyPath) {
	t.Helper()
	if err := testwait.Receive(t, "the window's send to be answered", rp.WindowUntil(nil).PublishAsync(replyPathEnvelope(1))); err != nil {
		t.Fatalf("the window's send was answered %v, want stored", err)
	}
}

func replyPathEnvelope(n int) contracts.Envelope {
	id := "reply-path-" + strconv.Itoa(n)
	return contracts.Envelope{
		EventID:       id,
		Source:        "dispatch",
		SourceEventID: strconv.Itoa(n),
		Topic:         "notifications.dispatch.issue.T-1.message.created",
		DedupeKey:     id,
		IssuedAt:      contracts.NowMillis(),
	}
}

func streamMessages(t *testing.T, server *testnats.Granted) uint64 {
	t.Helper()
	js, err := testnats.Connect(t, server.AdminURL).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	info, err := js.StreamInfo(Stream, nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.Msgs
}

func clientID(t *testing.T, rp *ReplyPath) uint64 {
	t.Helper()
	id, err := rp.client.Connection().GetClientID()
	if err != nil {
		t.Fatalf("read the connection's client id: %v", err)
	}
	return id
}

func awaitReplyStatus(t *testing.T, rp *ReplyPath, what string, holds func(ReplyPathStatus) bool) ReplyPathStatus {
	t.Helper()
	return testwait.UntilChanged(t, what, func() (ReplyPathStatus, bool, <-chan struct{}) {
		changed := rp.ConnectionChanged()
		status := rp.Status()
		return status, holds(status), changed
	})
}

func requireConfirmed(t *testing.T, rp *ReplyPath, when string) {
	t.Helper()
	if status := rp.Status(); status.State != ReplyConfirmed || !isConfirmed(status.Settled) || !status.Up || !rp.Connected() {
		t.Fatalf("%s the reply path reads %+v, fence %t; want a live life, ReplyConfirmed, ConfirmedOutcome and the fence open", when, status, rp.Connected())
	}
}

func isConfirmed(outcome ReplyOutcome) bool {
	_, ok := outcome.(ConfirmedOutcome)
	return ok
}

func isRefused(outcome ReplyOutcome) bool {
	_, ok := outcome.(RefusedOutcome)
	return ok
}
