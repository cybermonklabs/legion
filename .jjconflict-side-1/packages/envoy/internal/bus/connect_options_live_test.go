//go:build natslive

// Two options of Connect a service's client takes (nats.go): WithRemoteNATSAuthorization, which
// Connect honours as Dial does, and WithoutStreamSubjects, with which the client reads none of
// ENVOY_NOTIFICATIONS' subjects, against the in-process nats-server v2.15.1 packages/envoy/go.mod
// links. The catch-up service connects its two clients with both, and Verification checks of that
// service rely on them, so the file sits behind the natslive tag, and the envoy-go CI job runs the
// tests that tag adds to this package, their names read off the source by
// .github/scripts/go-tagged-tests.sh (.github/workflows/ci-job-envoy-go.yaml, "Test the
// container-backed NATS matrix (natslive)").

package bus

import (
	"errors"
	"net/url"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Connect refuses a server the run has not said it may reach, here one behind a proxy, which is
// remote reach whatever the URL says, with no authorization and with WithRemoteNATSAuthorization
// false, before any dial; with WithRemoteNATSAuthorization true it dials it, as Dial does, and so
// does ConnectOwningStream's start, which shares Connect's.
func TestConnectHonoursWithRemoteNATSAuthorizationAsDialDoes(t *testing.T) {
	t.Parallel()
	parsed, err := url.Parse(testnats.URL(t))
	if err != nil {
		t.Fatalf("parse the server's URL: %v", err)
	}
	proxy := testsocks5.Start(t, parsed.Host)
	parsed.Host = "configured.example.invalid:4222"
	remote := []string{parsed.String()}
	lookup := func(name string) (string, bool) {
		if name == SOCKS5ProxyEnvVar {
			return proxy.Addr, true
		}
		return "", false
	}

	if _, err := Connect(remote, WithEnvironment(lookup)); !errors.Is(err, ErrRemoteNATS) {
		t.Fatalf("Connect behind a proxy with no authorization = %v, want ErrRemoteNATS", err)
	}
	if _, err := Connect(remote, WithEnvironment(lookup), WithRemoteNATSAuthorization(false)); !errors.Is(err, ErrRemoteNATS) {
		t.Fatalf("Connect behind a proxy with the authorization false = %v, want ErrRemoteNATS", err)
	}
	if requests := proxy.Requests(); len(requests) != 0 {
		t.Fatalf("the refused connects reached the proxy %d times, want none", len(requests))
	}
	client, err := Connect(remote, answered(t, WithName(t.Name()), WithEnvironment(lookup), WithRemoteNATSAuthorization(true))...)
	if err != nil {
		t.Fatalf("Connect behind a proxy with the authorization: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if !client.Connected() {
		t.Errorf("the authorized client is not connected")
	}
	if requests := proxy.Requests(); len(requests) != 1 {
		t.Errorf("the authorized connect reached the proxy %d times, want once", len(requests))
	}
	if _, err := ConnectOwningStream(remote, WithEnvironment(lookup)); !errors.Is(err, ErrRemoteNATS) {
		t.Errorf("ConnectOwningStream behind a proxy with no authorization = %v, want ErrRemoteNATS", err)
	}
}

// A client made WithoutStreamSubjects reads none of ENVOY_NOTIFICATIONS' subjects at its start,
// where a client without it reads them, and refuses a stored publish of an envelope, which those
// subjects would judge, with an ErrRefused before anything is sent; StoreMessage, which needs none
// of them, stores on such a client as on any other.
func TestAClientWithoutStreamSubjectsReadsNoneAndRefusesAStoredEnvelope(t *testing.T) {
	t.Parallel()
	const subject = "notifications.agent.ses_a"
	uri := testnats.URL(t)
	monitor := testnats.Connect(t, uri)
	t.Cleanup(monitor.Close)
	reads := watchSubject(t, monitor, streamInfoSubject)
	stored := watchSubject(t, monitor, subject)
	sentinels := watchSubject(t, monitor, "sentinel.>")
	// takeBefore is every message sub holds once a sentinel client sends now has reached the
	// monitor: every message client sent before it.
	takeBefore := func(client *Client, sub interface{ Pending() (int, int, error) }, name string) int {
		t.Helper()
		if err := client.Send(SubjectWrite{Subject: "sentinel." + name}); err != nil {
			t.Fatalf("send the sentinel: %v", err)
		}
		if err := client.Flush(testwait.Context(t)); err != nil {
			t.Fatalf("flush the sentinel: %v", err)
		}
		if _, err := sentinels.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("receive the sentinel: %v", err)
		}
		pending, _, err := sub.Pending()
		if err != nil {
			t.Fatalf("count the monitor's messages: %v", err)
		}
		return pending
	}

	reading := serverClient(t, uri)
	if n := takeBefore(reading, reads, "reading"); n != 1 {
		t.Fatalf("a client without the option sent %d reads of the stream's subjects at its start, want 1", n)
	}
	if _, err := reads.NextMsg(0); err != nil {
		t.Fatalf("take the read of the client without the option: %v", err)
	}

	client := serverClient(t, uri, WithoutStreamSubjects())
	envelope := contracts.Envelope{EventID: "evt-1", Source: "agent", SourceEventID: "src-1", Topic: subject, DedupeKey: "key-1", IssuedAt: contracts.NowMillis(), PayloadSummary: "a message", TraceID: "trace-1"}
	_, err := client.Store(testwait.Context(t), subject, "msg-1", envelope)
	if !errors.Is(err, ErrRefused) || !errors.Is(err, ErrNoStreamSubjects) {
		t.Errorf("Store on a client without the stream's subjects = %v, want ErrNoStreamSubjects, an ErrRefused", err)
	}
	if err := client.PublishStoredAs(testwait.Context(t), subject, envelope, "msg-1"); !errors.Is(err, ErrNoStreamSubjects) {
		t.Errorf("PublishStoredAs on a client without the stream's subjects = %v, want ErrNoStreamSubjects", err)
	}
	if n := takeBefore(client, reads, "without"); n != 0 {
		t.Errorf("the client without the stream's subjects sent %d reads of them, want none", n)
	}
	if pending, _, err := stored.Pending(); err != nil || pending != 0 {
		t.Errorf("the refused stored publish sent %d messages (%v), want none", pending, err)
	}

	admin, err := jetstream.New(monitor, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := admin.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: "WITHOUT", Subjects: []string{"without.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream WITHOUT: %v", err)
	}
	if ack, err := client.StoreMessage(testwait.Context(t), "WITHOUT", SubjectWrite{Subject: "without.a", Data: []byte("stored")}, "req-1"); err != nil || ack.Sequence != 1 {
		t.Errorf("StoreMessage on a client without the stream's subjects = %+v, %v; want it stored at 1", ack, err)
	}
}
