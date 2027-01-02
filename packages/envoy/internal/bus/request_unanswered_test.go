package bus

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnlyAWaitThatEndedWithoutAWordOfTheHubIsUnanswered(t *testing.T) {
	t.Parallel()
	left, leave := context.WithCancel(context.Background())
	leave()
	outOfTime, end := context.WithTimeout(context.Background(), 0)
	defer end()
	waits := map[string]context.Context{"whose time goes on": context.Background(), "whose time is over": outOfTime}
	for name, ended := range map[string]error{
		"the time ran out":                                   context.DeadlineExceeded,
		"the client's time ran out":                          nats.ErrTimeout,
		"the time ran out before the question went out":      windowEndedBeforePublish{context.DeadlineExceeded},
		"the time ran out before the question was flushed":   maybeSent{errWindowElapsed("a.subject")},
		"nobody saw whether the question went out":           maybeSent{fmt.Errorf("bus: %w", ErrPublishUnconfirmed)},
		"the connection is being made again":                 Reconnecting(nats.ErrConnectionReconnecting),
		"the question went down with the connection":         &connectionLost{},
		"the connection is closed":                           nats.ErrConnectionClosed,
		"the server went away":                               nats.ErrDisconnected,
		"the bus ended the wait and did not say why":         maybeSent{context.Canceled},
		"the wait ended in a way that nobody has thought of": errors.New("the moon is in the way"),
	} {
		for who, ctx := range waits {
			got := unlessHeard(ctx, ended)
			if !errors.Is(got, ErrUnanswered) || !errors.Is(got, ended) || got.Error() != ended.Error() {
				t.Errorf("%s, for an asker %s: %v is unanswered: %t, want it, with its own cause and words", name, who, got, errors.Is(got, ErrUnanswered))
			}
		}
		if got := unlessHeard(left, ended); errors.Is(got, ErrUnanswered) {
			t.Errorf("%s, for an asker who left: it is unanswered, and he did not wait for an answer", name)
		}
	}
	uncertain := &publishUncertain{subject: "a.subject", violation: nats.ErrPermissionViolation}
	for name, heard := range map[string]error{
		"no responders":                        nats.ErrNoResponders,
		"a refusal":                            deniedPublishError("a.subject", nats.ErrPermissionViolation),
		"a refusal, and then the time":         fmt.Errorf("%w: %w", context.DeadlineExceeded, ErrPublishDenied),
		"a refusal that can be another send's": uncertain,
		"such a refusal, and then the time":    uncertainOver(uncertain, maybeSent{context.DeadlineExceeded}),
		"a reply":                              nil,
	} {
		for who, ctx := range waits {
			if got := unlessHeard(ctx, heard); errors.Is(got, ErrUnanswered) || !errors.Is(got, heard) {
				t.Errorf("%s, for an asker %s: %v is unanswered: %t, want the hub's word as it came", name, who, got, errors.Is(got, ErrUnanswered))
			}
		}
	}
}

func TestACallAfterTheEndOfTheTimeKnowsItBehindTheMark(t *testing.T) {
	t.Parallel()
	ctx, end := context.WithTimeout(context.Background(), 0)
	defer end()
	if err := unlessHeard(ctx, ctx.Err()); !endedOnly(err, ctx.Err()) {
		t.Errorf("%v is not read as the end of the caller's time alone", err)
	}
	if err := unlessHeard(ctx, Reconnecting(nats.ErrConnectionReconnecting)); endedOnly(err, ctx.Err()) {
		t.Errorf("%v is read as the end of the caller's time alone", err)
	}
}

type endsAfterLooks struct {
	context.Context
	lost  atomic.Bool
	looks atomic.Int32
	back  func()
}

func (c *endsAfterLooks) Err() error {
	if !c.lost.Load() || c.looks.Add(-1) >= 0 {
		return nil
	}
	c.back()
	return context.DeadlineExceeded
}

func TestARequestSaysThatNobodyAnsweredHoweverItsWaitEnded(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	const subject = "test.request.unanswered"
	connect := func(t *testing.T) (*testnats.UnansweredRelay, *nats.Conn) {
		t.Helper()
		relay := testnats.StartUnansweredRelayOn(t, url, subject)
		conn := testnats.Connect(t, relay.URL(), nats.MaxReconnects(-1), nats.ReconnectWait(5*time.Millisecond), func(o *nats.Options) error {
			o.AllowReconnect = true
			return nil
		})
		relay.Arm(1 << 30)
		return relay, conn
	}
	within := func(t *testing.T, wait time.Duration) context.Context {
		t.Helper()
		ctx, cancel := context.WithTimeout(testwait.Context(t), wait)
		t.Cleanup(cancel)
		return ctx
	}
	asks := func(ctx context.Context, conn *nats.Conn) error {
		_, err := RequestConfirmedOnConn(ctx, conn, subject, nil)
		return err
	}
	whileItWaits := func(t *testing.T, ctx context.Context, does func(*testnats.UnansweredRelay, *nats.Conn)) error {
		t.Helper()
		relay, conn := connect(t)
		answered := make(chan error, 1)
		go func() { answered <- asks(ctx, conn) }()
		testwait.Until(t, "the question to reach the relay, which keeps it", func() (int, bool) { return relay.Sent(), relay.Sent() > 0 })
		does(relay, conn)
		return testwait.Receive(t, "the end of the wait", answered)
	}
	cuts := func(relay *testnats.UnansweredRelay, _ *nats.Conn) { relay.Cut() }

	for name, row := range map[string]func(t *testing.T) error{
		"the time runs out while it waits": func(t *testing.T) error {
			_, conn := connect(t)
			return asks(within(t, 50*time.Millisecond), conn)
		},
		"the time is over before it asks": func(t *testing.T) error {
			_, conn := connect(t)
			return asks(within(t, 0), conn)
		},
		"the connection is cut while it waits": func(t *testing.T) error { return whileItWaits(t, testwait.Context(t), cuts) },
		"the connection is closed while it waits": func(t *testing.T) error {
			return whileItWaits(t, testwait.Context(t), func(_ *testnats.UnansweredRelay, conn *nats.Conn) { conn.Close() })
		},
		"the connection is away all the time": func(t *testing.T) error {
			relay, conn := connect(t)
			relay.Cut()
			testwait.Eventually(t, "the connection to be away", func() bool { return !conn.IsConnected() })
			return asks(within(t, 50*time.Millisecond), conn)
		},
		"the connection was closed before it asks": func(t *testing.T) error {
			_, conn := connect(t)
			conn.Close()
			return asks(within(t, 50*time.Millisecond), conn)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := row(t); !errors.Is(err, ErrUnanswered) {
				t.Errorf("the request says %v, want that nobody answered it", err)
			}
		})
	}
	for looks := range int32(8) {
		for when, isBack := range map[string]bool{"and it stays away": false, "and it is back by then": true} {
			t.Run(fmt.Sprintf("the time ends at look %d after the connection is lost, %s", looks+1, when), func(t *testing.T) {
				t.Parallel()
				ctx := &endsAfterLooks{Context: within(t, time.Minute)}
				ctx.looks.Store(looks)
				err := whileItWaits(t, ctx, func(relay *testnats.UnansweredRelay, conn *nats.Conn) {
					reconnects := conn.Stats().Reconnects
					ctx.back = func() {
						for isBack && conn.Stats().Reconnects == reconnects && ctx.Context.Err() == nil {
							testwait.Pause(time.Millisecond)
						}
					}
					ctx.lost.Store(true)
					if isBack {
						relay.Drop()
					} else {
						relay.Cut()
					}
				})
				if !errors.Is(err, ErrUnanswered) {
					t.Errorf("the request says %v, want that nobody answered it", err)
				}
				t.Logf("the request says: %v", err)
			})
		}
	}

	t.Run("the asker leaves", func(t *testing.T) {
		t.Parallel()
		ctx, leave := context.WithCancel(testwait.Context(t))
		defer leave()
		if err := whileItWaits(t, ctx, func(*testnats.UnansweredRelay, *nats.Conn) { leave() }); errors.Is(err, ErrUnanswered) || !errors.Is(err, context.Canceled) {
			t.Errorf("the request of an asker who left says %v, want his own cancel alone", err)
		}
	})
	t.Run("nobody serves the subject", func(t *testing.T) {
		t.Parallel()
		_, conn := connect(t)
		if _, err := RequestConfirmedOnConn(testwait.Context(t), conn, "test.request.nobody", nil); errors.Is(err, ErrUnanswered) || !errors.Is(err, nats.ErrNoResponders) {
			t.Errorf("the request says %v, want the server's word that nobody serves the subject", err)
		}
	})
}

func TestARefusalThatNoRepeatCanPlaceIsAWordOfTheHub(t *testing.T) {
	t.Parallel()
	const subject = "test.request.refused"
	for name, connect := range map[string]func(t *testing.T, url, seed string) *nats.Conn{
		"on the connection of a client": func(t *testing.T, url, seed string) *nats.Conn {
			client, err := Connect([]string{url}, WithEnvironment(testnats.SeedOnly(seed)))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			return client.Connection()
		},
		"on a connection that no client owns": func(t *testing.T, url, seed string) *nats.Conn {
			conn, err := testnats.ConnectSeed(t, url, seed)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)
			return conn
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			grant := testnats.StartNkeyGranted(t, public, "_INBOX.>")
			conn := connect(t, grant.URL, seed)
			_, err := RequestConfirmedOnConn(testwait.Context(t), conn, subject, nil)
			if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrUnanswered) {
				t.Errorf("the request whose subject the grant refuses while it waits says %v, want the hub's refusal, which nobody can place, and no word that nobody answered it", err)
			}
		})
	}
}

func TestAReadOnAConnectionNoClientOwnsIsSentAgainForItsDefiniteRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "refused"
	confirmed := func(t *testing.T, ctx context.Context, conn *nats.Conn) (string, error) {
		_, err := RequestConfirmedOnConn(ctx, conn, "$JS.API.STREAM.MSG.GET.KV_refused", []byte(`{"last_by_subj":"$KV.refused.key"}`))
		return "$JS.API.STREAM.MSG.GET.KV_refused", err
	}
	bucketGrant := []string{accountInfoSubject(), openSubject(bucket), createSubject(bucket), "$KV." + bucket + ".>"}
	for _, row := range []struct {
		name   string
		dialed bool
		allow  []string
		read   func(t *testing.T, ctx context.Context, conn *nats.Conn) (refused string, err error)
	}{
		{"a confirmed request on a connection the caller dialed", false, nil, confirmed},
		{"a confirmed request on a connection the bus dialed", true, nil, confirmed},
		{"the served config of a stream", true, nil, func(t *testing.T, ctx context.Context, conn *nats.Conn) (string, error) {
			_, err := ServedStreamConfig(ctx, conn, "KV_refused")
			return "$JS.API.STREAM.INFO.KV_refused", err
		}},
		{"the epoch of a stream", true, nil, func(t *testing.T, ctx context.Context, conn *nats.Conn) (string, error) {
			_, _, err := StreamEpochFromLeader(ctx, conn, "REFUSED")
			return "$JS.API.STREAM.INFO.REFUSED", err
		}},
		{"a page of consumer names", true, nil, func(t *testing.T, ctx context.Context, conn *nats.Conn) (string, error) {
			_, err := consumerNamesOn(nil, conn)(ctx, 0)
			return StreamConsumerNamesSubject, err
		}},
		{"the open of a bucket's handle", true, nil, func(t *testing.T, ctx context.Context, conn *nats.Conn) (string, error) {
			_, err := WrapKeyValue(conn, namedBucket{name: bucket})
			return openSubject(bucket), err
		}},
		{"a read of a key", true, bucketGrant, func(t *testing.T, ctx context.Context, conn *nats.Conn) (string, error) {
			kv := bucketOn(t, ctx, conn, bucket)
			_, err := kv.Get("key")
			return kv.getSubjects("key")()[0], err
		}},
		{"a read of a key from its stream's leader", true, bucketGrant, func(t *testing.T, ctx context.Context, conn *nats.Conn) (string, error) {
			_, err := bucketOn(t, ctx, conn, bucket).GetFromLeader(ctx, "key")
			return jsAPI("STREAM.MSG.GET", "KV_"+bucket), err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			grant := testnats.StartNkeyGranted(t, public, append([]string{"_INBOX.>"}, row.allow...)...)
			dial := func() (*nats.Conn, error) { return testnats.ConnectSeed(t, grant.URL, seed) }
			if row.dialed {
				dial = func() (*nats.Conn, error) { return Dial("refused-read", []string{grant.URL}, testnats.SeedOnly(seed)) }
			}
			conn, err := dial()
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)
			refused, err := row.read(t, testwait.Context(t), conn)
			if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
				t.Fatalf("%s whose subject the grant refuses says %v, want ErrPublishDenied from its repeat on a connection with the login of its own, and not ErrPublishUncertain", row.name, err)
			}
			if want := `Permissions Violation for Publish to "` + refused + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused read of %s says %v, want it to name %q", row.name, err, want)
			}
		})
	}
}

func TestARepeatForADefiniteRefusalLogsInAsItsConnectionDid(t *testing.T) {
	t.Parallel()
	const subject = "logins.asked"
	refused, allowed := loginGrants(subject)
	for name, dial := range map[string]func(servers []string) (*nats.Conn, error){
		"a connection the caller dialed": func(servers []string) (*nats.Conn, error) {
			return nats.Connect(strings.Join(servers, ","), nats.DontRandomize(), nats.NoReconnect())
		},
		"a connection the bus dialed": func(servers []string) (*nats.Conn, error) {
			return Dial("pool-login", servers, noEnvironment)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := testnats.StartGranted(t, testnats.GrantedUser{User: "refused", Password: "refused", Grant: refused})
			conn, err := dial([]string{loginURL(t, server.URL(), "allowed"), loginURL(t, server.URL(), "refused")})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)
			if user := loginOf(t, conn.ConnectedUrl()); user != "refused" {
				t.Fatalf("the connection logged in as %q, want refused, the one user of its servers that the server knew", user)
			}
			server.Regrant(t, testnats.GrantedUser{User: "refused", Password: "refused", Grant: refused}, testnats.GrantedUser{User: "allowed", Password: "allowed", Grant: allowed})
			answerOn(t, server.AdminURL, subject)
			_, err = RequestConfirmedOnConn(testwait.Context(t), conn, subject, nil)
			if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
				t.Fatalf("the request that the connection's user may not send says %v, want ErrPublishDenied from a repeat that logs in as the connection did, not the answer to a repeat as the other user of its servers", err)
			}
			if want := `Permissions Violation for Publish to "` + subject + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused request says %v, want it to name %q", err, want)
			}
		})
	}
}

func TestARepeatForADefiniteRefusalKeepsTheLoginItsConnectionGave(t *testing.T) {
	t.Parallel()
	const subject = "logins.asked"
	refused, allowed := loginGrants(subject)
	for _, row := range []struct {
		name    string
		dialed  bool
		changed bool
	}{
		{"a connection the caller dialed whose callback now gives another user", false, true},
		{"a connection the bus dialed whose callback now gives another user", true, true},
		{"a connection the bus dialed whose callback still gives its user", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := testnats.StartGranted(t, testnats.GrantedUser{User: "refused", Password: "refused", Grant: refused},
				testnats.GrantedUser{User: "allowed", Password: "allowed", Grant: allowed})
			var user atomic.Pointer[string]
			first := "refused"
			user.Store(&first)
			login := nats.UserInfoHandler(func() (string, string) {
				name := *user.Load()
				return name, name
			})
			dial := func() (*nats.Conn, error) { return nats.Connect(server.URL(), login, nats.NoReconnect()) }
			if row.dialed {
				dial = func() (*nats.Conn, error) {
					return Dial("callback-login", []string{server.URL()}, noEnvironment, WithCredential(login, nil))
				}
			}
			conn, err := dial()
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)
			answerOn(t, server.AdminURL, subject)
			if row.changed {
				next := "allowed"
				user.Store(&next)
			}
			_, err = RequestConfirmedOnConn(testwait.Context(t), conn, subject, nil)
			if !row.changed {
				if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
					t.Fatalf("the request that the connection's user may not send says %v, want ErrPublishDenied from a repeat with the login the connection gave", err)
				}
				return
			}
			if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrUnanswered) {
				t.Fatalf("the request that the connection's user may not send says %v, want ErrPublishUncertain: a repeat would log in as the user the callback gives now, so no repeat can give the verdict", err)
			}
		})
	}
}

func TestARepeatForADefiniteRefusalGivesNoVerdictOnceItsSendsConnectionLoggedInAgain(t *testing.T) {
	t.Parallel()
	const subject = "logins.asked"
	refused, allowed := loginGrants(subject)
	for _, row := range []struct {
		name        string
		reconnected bool
	}{
		{"a connection that logged in again as another user since the send", true},
		{"a connection still on the link that carried the send", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := testnats.StartGranted(t, testnats.GrantedUser{User: "refused", Password: "refused", Grant: refused},
				testnats.GrantedUser{User: "allowed", Password: "allowed", Grant: allowed})
			var user atomic.Pointer[string]
			first := "allowed"
			user.Store(&first)
			login := nats.UserInfoHandler(func() (string, string) {
				name := *user.Load()
				return name, name
			})
			conn, err := Dial("relogin", []string{server.URL()}, noEnvironment, WithCredential(login, nil))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)
			answerOn(t, server.AdminURL, subject)
			sent := sendLink{conn: conn, reconnects: conn.Stats().Reconnects}
			if row.reconnected {
				next := "refused"
				user.Store(&next)
				if err := conn.ForceReconnect(); err != nil {
					t.Fatalf("reconnect: %v", err)
				}
				testwait.Until(t, "the connection to log in again", func() (string, bool) {
					reconnects := conn.Stats().Reconnects
					return fmt.Sprintf("%d reconnects, connected %t", reconnects, conn.IsConnected()), reconnects > sent.reconnects && conn.IsConnected()
				})
			}
			uncertain := &publishUncertain{subject: subject, violation: fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject), sent: sent}
			_, definite, verdict := definiteRepeat(testwait.Context(t), definiteOwner(nil, conn), uncertain, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
				return askDefinitely(ctx, nc, &nats.Msg{Subject: subject}, nil)
			})
			if row.reconnected {
				if definite {
					t.Fatalf("the repeat of a send that went out as allowed, on a connection that has logged in as refused since, gave the verdict %v, want no verdict: the repeat would log in as refused", verdict)
				}
				return
			}
			if !definite || verdict != nil {
				t.Fatalf("the repeat of a send on the link that carried it gave definite=%t and %v, want the answer to a repeat as the user that sent it", definite, verdict)
			}
		})
	}
}

func loginGrants(subject string) (refused, allowed testnats.Grant) {
	everything := testnats.GrantRules{Allow: []string{">"}}
	refused = testnats.Grant{Publish: testnats.GrantRules{Allow: []string{"_INBOX.>"}}, Subscribe: everything}
	allowed = testnats.Grant{Publish: testnats.GrantRules{Allow: []string{"_INBOX.>", subject}}, Subscribe: everything}
	return refused, allowed
}

func loginURL(t *testing.T, server, user string) string {
	t.Helper()
	login, err := url.Parse(server)
	if err != nil {
		t.Fatalf("parse the server's URL %s: %v", server, err)
	}
	login.User = url.UserPassword(user, user)
	return login.String()
}

func loginOf(t *testing.T, server string) string {
	t.Helper()
	parsed, err := url.Parse(server)
	if err != nil {
		t.Fatalf("parse the connected URL: %v", err)
	}
	return parsed.User.Username()
}

func answerOn(t *testing.T, admin, subject string) {
	t.Helper()
	responder := testnats.Connect(t, admin)
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) { _ = msg.Respond([]byte("answered")) }); err != nil {
		t.Fatalf("answer %s: %v", subject, err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the answer's subscription: %v", err)
	}
}

func bucketOn(t *testing.T, ctx context.Context, conn *nats.Conn, bucket string) KeyValue {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("the JetStream context of the connection: %v", err)
	}
	kv, err := EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	return kv
}
