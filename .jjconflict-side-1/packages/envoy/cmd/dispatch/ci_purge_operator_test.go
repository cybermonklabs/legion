package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
)

// The accounts and platform tokens of the hub these tests run: the operator and Dispatch as a
// deployment's BROKER_NATS_SERVICES lists them, and an account no entry lists. The auth service
// names a connection it admits by its entry (config.NATSService.Name), and the server keeps that
// name as the connection's user, which every JetStream API audit names.
const (
	purgeOperatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
	purgeOperatorUser    = "operator/" + purgeOperatorAccount
	purgeDispatchMachine = "example-dispatch"
	purgeDispatchAccount = "system:serviceaccount:dispatch:dispatch"
	purgeUnlistedAccount = "system:serviceaccount:intruder:intruder"
	purgeOperatorToken   = "operator-platform-token"
	purgeDispatchToken   = "dispatch-platform-token"
	purgeUnlistedToken   = "unlisted-platform-token"
	purgeUnknownToken    = "a-token-no-issuer-signed"
	purgeCheckRun        = "notifications.github.o.r.ci.check_run.completed"
	purgeConnectionName  = "envoy-dispatch-ci-purge"
)

// verifyPurgeToken is the broker's verifier in the test's place: each token of the three accounts
// names its account, issued now and living 50 minutes, and every other token is refused.
func verifyPurgeToken(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
	account, known := map[string]string{
		purgeOperatorToken: purgeOperatorAccount,
		purgeDispatchToken: purgeDispatchAccount,
		purgeUnlistedToken: purgeUnlistedAccount,
	}[raw]
	if !known {
		return "", false, time.Time{}, time.Time{}, errors.New("no issuer signed this test token")
	}
	now := time.Now()
	return account, false, now, now.Add(50 * time.Minute), nil
}

// purgeHub is a hub whose real auth service (testnatscallout) lists the operator and Dispatch,
// holding ENVOY_NOTIFICATIONS, dispatch-ci over the check runs, and three check-run copies
// dispatch-ci has not acknowledged, at sequences 1 to 3; options set the writer hold
// (testnatscallout.Held). audits receives every JetStream API audit the server publishes after the
// fixture is made.
type purgeHub struct {
	hub    *testnatscallout.Hub
	admin  *nats.Conn
	js     nats.JetStreamContext
	audits *nats.Subscription
}

func startPurgeHub(t *testing.T, options ...testnatscallout.Option) purgeHub {
	t.Helper()
	hub := testnatscallout.Start(t,
		"operator/-/*="+purgeOperatorAccount+" dispatch/"+purgeDispatchMachine+"/*="+purgeDispatchAccount,
		verifyPurgeToken, options...)
	admin := hub.Admin(t)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "dispatch-ci", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "notifications.github.*.*.ci.check_run.>"}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := js.Publish(purgeCheckRun, []byte("event")); err != nil {
			t.Fatal(err)
		}
	}
	audits, err := admin.SubscribeSync("$JS.EVENT.ADVISORY.API")
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return purgeHub{hub: hub, admin: admin, js: js, audits: audits}
}

// apiAudit is the part of nats-server's JetStream API audit (server.JSAPIAudit) these tests read:
// the connection that sent the request, by the user the server knows it as and the name it gave,
// the request's subject, and the server's answer.
type apiAudit struct {
	Client struct {
		User string `json:"user"`
		Name string `json:"name"`
	} `json:"client"`
	Subject  string `json:"subject"`
	Request  string `json:"request"`
	Response string `json:"response"`
}

func (h purgeHub) nextAudit(t *testing.T) apiAudit {
	t.Helper()
	msg, err := h.audits.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("the hub's next JetStream API audit: %v", err)
	}
	var audit apiAudit
	if err := json.Unmarshal(msg.Data, &audit); err != nil {
		t.Fatalf("a JetStream API audit %s: %v", msg.Data, err)
	}
	return audit
}

// commandAudits reads the audits of the command's requests, those of the connection it names
// (purgeConnectionName), until each of want has been audited, and returns them all. nats-server
// v2.15.4 audits every JetStream API answer but a stored-message get that found its message
// (jetstream_api.go, jsMsgGetRequest, "Don't send response through API layer"), so want names no
// such get.
func (h purgeHub) commandAudits(t *testing.T, want ...string) []apiAudit {
	t.Helper()
	var audits []apiAudit
	for slices.ContainsFunc(want, func(subject string) bool {
		return !slices.ContainsFunc(audits, func(audit apiAudit) bool { return audit.Subject == subject })
	}) {
		if audit := h.nextAudit(t); audit.Client.Name == purgeConnectionName {
			audits = append(audits, audit)
		}
	}
	return audits
}

// purgeSentinel is the request body of the admin's stream info that ends commandAuditsBefore's
// read, which no other request sends.
const purgeSentinel = `{"subjects_filter":"ci-purge-test.sentinel"}`

// commandAuditsBefore reads the audits of the command's requests up to a stream info the admin
// sends now with purgeSentinel, and returns them. The server queues every audit on one queue, in
// order, so the sentinel's audit arrives after every audit queued before its request; an audit that
// request overtook is not read, so a test reads the stream's state rather than trust an absent
// audit.
func (h purgeHub) commandAuditsBefore(t *testing.T) []apiAudit {
	t.Helper()
	if _, err := h.admin.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+bus.Stream, []byte(purgeSentinel)); err != nil {
		t.Fatal(err)
	}
	var audits []apiAudit
	for {
		audit := h.nextAudit(t)
		if audit.Request == purgeSentinel && slices.Contains(h.hub.StaticKeys(), audit.Client.User) {
			return audits
		}
		if audit.Client.Name == purgeConnectionName {
			audits = append(audits, audit)
		}
	}
}

// envoy-dispatch ci-purge, run with the operator's platform token under a writer hold, is
// admitted by the hub's real auth service as the operator and holds the held operator's grant
// (natsgrant.Operator of held): its stream info, dispatch-ci's info and the purge are each audited
// under the operator's user; its stored-message gets, which nats-server does not audit, found the
// two copies dispatch-ci has not acknowledged below --seq 3, since the gap row names them; and the
// purge removes those two after the command committed their gap row. Each other row is refused
// without a purge: the operator outside a writer hold holds released's grant, which refuses the
// stream's stored-message get the command sends before the purge; a token no issuer signed and a
// token of an account no entry lists are refused by the auth service at the connect; Dispatch's
// token is admitted with Dispatch's grant, which may not subscribe the operator's inbox prefix, so
// the command's first request fails with the server's refusal; and the operator whose gap commit
// Postgres refuses never purges. A refused row writes no gap row, reports no purge and leaves the
// three copies stored. TestTheOperatorOutsideAWriterHoldIsRefusedTheStreamPurge sends released's
// operator the purge itself.
//
// Breaks it catches: natsgrant.Operator of held without the notification stream's purge or its
// stored-message get (the held operator row fails with the server's permissions violation);
// released's grant holding the stored-message get (the released row reaches the purge's refusal
// instead, and fails on stderr); a connection that presents another credential than
// --token-file's or another inbox prefix than natsgrant.OperatorInbox (the held operator row is
// refused); a purge sent before the gap transaction commits (the commit row finds the copies
// purged).
func TestCIPurgeRunsAsTheOperatorThroughTheAuthService(t *testing.T) {
	type outcome struct {
		code       int
		stderr     string // a part of stderr naming the failure's cause; "" for success
		messages   uint64
		firstSeq   uint64
		refusedFor string // the auth service's refusal label the connect must be counted under
	}
	for _, row := range []struct {
		name        string
		token       string
		released    bool // the hub sets no writer hold; every other row's hub sets it
		refuseGaps  bool
		wantSuccess bool
		want        outcome
	}{
		{name: "the operator under a writer hold", token: purgeOperatorToken, wantSuccess: true,
			want: outcome{code: 0, messages: 1, firstSeq: 3}},
		{name: "the operator outside a writer hold", token: purgeOperatorToken, released: true,
			want: outcome{code: 1, stderr: `Permissions Violation for Publish to "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"`, messages: 3, firstSeq: 1}},
		{name: "the operator whose gap commit Postgres refuses", token: purgeOperatorToken, refuseGaps: true,
			want: outcome{code: 1, stderr: "ci-purge: commit gaps:", messages: 3, firstSeq: 1}},
		{name: "Dispatch's user", token: purgeDispatchToken,
			want: outcome{code: 1, stderr: `Permissions Violation for Subscription to "_INBOX_envoy._operator.`, messages: 3, firstSeq: 1}},
		{name: "an unlisted account", token: purgeUnlistedToken,
			want: outcome{code: 1, stderr: "connect operator: nats: authorization violation", messages: 3, firstSeq: 1, refusedFor: "service_not_listed"}},
		{name: "a token no issuer signed", token: purgeUnknownToken,
			want: outcome{code: 1, stderr: "connect operator: nats: authorization violation", messages: 3, firstSeq: 1, refusedFor: "service_token_not_verified"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := storetest.Open(t)
			var options []testnatscallout.Option
			if !row.released {
				options = append(options, testnatscallout.Held())
			}
			h := startPurgeHub(t, options...)
			info, err := h.js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			epoch := info.Created.UnixMicro()
			if row.refuseGaps {
				// A deferred constraint trigger raises at the commit, after the insert succeeded.
				_, err := db.Pool.Exec(context.Background(), `create function reject_ci_purge_commit() returns trigger language plpgsql as $$ begin raise exception 'gap commit rejected'; end $$;
					create constraint trigger reject_ci_purge_commit after insert on ci_event_gaps deferrable initially deferred for each row execute function reject_ci_purge_commit()`)
				if err != nil {
					t.Fatal(err)
				}
			}
			tokenFile := filepath.Join(t.TempDir(), "operator-token")
			if err := os.WriteFile(tokenFile, []byte(row.token+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": h.hub.URL(), "XDG_CONFIG_HOME": t.TempDir()})
			var out, errOut bytes.Buffer
			code := runSubcommand(context.Background(), []string{"ci-purge", "--seq", "3", "--token-file", tokenFile}, env, &out, &errOut)
			if code != row.want.code {
				t.Fatalf("code %d, want %d; stdout %q, stderr %q; the auth service logged:\n%s", code, row.want.code, &out, &errOut, h.hub.ServiceLog())
			}
			if row.want.stderr != "" && !strings.Contains(strings.ToLower(errOut.String()), strings.ToLower(row.want.stderr)) {
				t.Fatalf("stderr %q does not name %q", &errOut, row.want.stderr)
			}
			if purged := strings.Contains(out.String(), "purged stream messages"); purged != row.wantSuccess {
				t.Fatalf("stdout %q reports a purge: %t, want %t", &out, purged, row.wantSuccess)
			}

			rows, err := db.Pool.Query(context.Background(), `select stream_epoch, first_seq, last_seq from ci_event_gaps order by first_seq`)
			if err != nil {
				t.Fatal(err)
			}
			var gaps [][3]int64
			for rows.Next() {
				var gap [3]int64
				if err := rows.Scan(&gap[0], &gap[1], &gap[2]); err != nil {
					t.Fatal(err)
				}
				gaps = append(gaps, gap)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			wantGaps := [][3]int64(nil)
			if row.wantSuccess {
				wantGaps = [][3]int64{{epoch, 1, 2}}
			}
			if !slices.Equal(gaps, wantGaps) {
				t.Fatalf("gap rows (epoch, first, last) %v, want %v", gaps, wantGaps)
			}

			after, err := h.js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if after.State.Msgs != row.want.messages || after.State.FirstSeq != row.want.firstSeq {
				t.Fatalf("the stream holds %d messages from sequence %d, want %d from %d", after.State.Msgs, after.State.FirstSeq, row.want.messages, row.want.firstSeq)
			}

			if row.wantSuccess {
				purge := "$JS.API.STREAM.PURGE." + bus.Stream
				audits := h.commandAudits(t, "$JS.API.STREAM.INFO."+bus.Stream, "$JS.API.CONSUMER.INFO."+bus.Stream+".dispatch-ci", purge)
				for _, audit := range audits {
					if audit.Client.User != purgeOperatorUser {
						t.Errorf("the command's %s was sent as %q, want the operator, %q", audit.Subject, audit.Client.User, purgeOperatorUser)
					}
					if audit.Subject == purge {
						var answer struct {
							Success bool   `json:"success"`
							Purged  uint64 `json:"purged"`
						}
						if err := json.Unmarshal([]byte(audit.Response), &answer); err != nil || !answer.Success || answer.Purged != 2 {
							t.Errorf("the purge's answer %s (%v), want success purging 2", audit.Response, err)
						}
					}
				}
				return
			}
			for _, audit := range h.commandAuditsBefore(t) {
				if audit.Subject == "$JS.API.STREAM.PURGE."+bus.Stream {
					t.Errorf("the refused command sent the purge as %q: %s", audit.Client.User, audit.Response)
				}
			}
			if row.want.refusedFor != "" {
				testwait.Eventually(t, "the auth service's "+row.want.refusedFor+" refusal of the command's connect", func() bool {
					return h.hub.Refused(t, row.want.refusedFor) >= 1
				})
			}
		})
	}
}

// Dispatch's own user, admitted by the hub's real auth service with natsgrant.Dispatch, is refused
// the notification stream's purge and dispatch-ci's delete: the server reports a permissions
// violation naming each subject, and the stream keeps its three copies and dispatch-ci stays.
// The stream info Dispatch's grant holds is answered on the same connection first, so a refusal
// below is the grant's and not a connection that reaches nothing.
//
// Breaks it catches: natsgrant.Dispatch holding $JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS or
// $JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.dispatch-ci (the server answers the request, and
// the test fails naming it).
func TestDispatchsUserIsRefusedTheStreamPurgeAndTheCIDurablesDelete(t *testing.T) {
	h := startPurgeHub(t)
	conn, violations := connectService(t, h, "Dispatch", purgeDispatchToken)
	answersStreamInfo(t, conn, "Dispatch")
	for _, subject := range []string{"$JS.API.STREAM.PURGE." + bus.Stream, "$JS.API.CONSUMER.DELETE." + bus.Stream + ".dispatch-ci"} {
		refusal := refusedRequest(t, conn, violations, subject)
		if !strings.Contains(refusal.Error(), `Permissions Violation for Publish to "`+subject+`"`) {
			t.Fatalf("the refusal of %s is %v, which names another subject", subject, refusal)
		}
	}
	h.requireWhole(t)
	if _, err := h.js.ConsumerInfo(bus.Stream, "dispatch-ci"); err != nil {
		t.Fatalf("dispatch-ci after Dispatch's refused delete: %v", err)
	}
}

// The operator outside a writer hold, admitted by the hub's real auth service with
// natsgrant.Operator of released, is refused the notification stream's purge: the server reports a
// permissions violation naming it, and the stream keeps its three copies. The stream info released
// holds is answered on the same connection first, under the operator's inbox prefix, so the
// refusal is the grant's.
//
// Breaks it catches: released's grant holding $JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS (the server
// answers the purge, and the test fails naming it).
func TestTheOperatorOutsideAWriterHoldIsRefusedTheStreamPurge(t *testing.T) {
	h := startPurgeHub(t)
	conn, violations := connectService(t, h, "the operator", purgeOperatorToken, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	answersStreamInfo(t, conn, "the operator")
	purge := "$JS.API.STREAM.PURGE." + bus.Stream
	refusal := refusedRequest(t, conn, violations, purge)
	if !strings.Contains(refusal.Error(), `Permissions Violation for Publish to "`+purge+`"`) {
		t.Fatalf("the refusal of %s is %v, which names another subject", purge, refusal)
	}
	h.requireWhole(t)
}

// connectService connects to h as the service whose platform token is token, through the auth
// service, with options after its own, and returns the connection with the permissions violations
// the server reports on it.
func connectService(t *testing.T, h purgeHub, who, token string, options ...nats.Option) (*nats.Conn, <-chan error) {
	t.Helper()
	violations := make(chan error, 8)
	options = append([]nats.Option{nats.UserInfo(natscred.ServiceUser, token), nats.Name(who),
		nats.NoReconnect(), nats.Timeout(10 * time.Second),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				violations <- err
			}
		})}, options...)
	conn, err := nats.Connect(h.hub.URL(), options...)
	if err != nil {
		t.Fatalf("connect as %s: %v; the auth service logged:\n%s", who, err, h.hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	return conn, violations
}

// answersStreamInfo requires the notification stream's info answered on conn, who's connection.
func answersStreamInfo(t *testing.T, conn *nats.Conn, who string) {
	t.Helper()
	info, err := conn.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+bus.Stream, nil)
	if err != nil {
		t.Fatalf("%s's stream info: %v", who, err)
	}
	var answered struct {
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
	}
	if err := json.Unmarshal(info.Data, &answered); err != nil || answered.Config.Name != bus.Stream {
		t.Fatalf("%s's stream info answered %s (%v), want %s's info", who, info.Data, err, bus.Stream)
	}
}

// requireWhole requires the stream to hold its three copies from sequence 1.
func (h purgeHub) requireWhole(t *testing.T) {
	t.Helper()
	after, err := h.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.Msgs != 3 || after.State.FirstSeq != 1 {
		t.Fatalf("the stream holds %d messages from sequence %d after a refused purge, want 3 from 1", after.State.Msgs, after.State.FirstSeq)
	}
}

// refusedRequest sends subject an empty request on conn and returns the permissions violation the
// server reports for it, failing t when the server answers the request instead. A request the
// grant refuses draws the violation and no answer, so the request is cut short once the violation
// arrives.
func refusedRequest(t *testing.T, conn *nats.Conn, violations <-chan error, subject string) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	type answer struct {
		msg *nats.Msg
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		msg, err := conn.RequestWithContext(ctx, subject, nil)
		answers <- answer{msg, err}
	}()
	select {
	case violation := <-violations:
		cancel()
		<-answers
		return violation
	case got := <-answers:
		if got.err != nil {
			t.Fatalf("%s failed with %v before the server reported a permissions violation", subject, got.err)
		}
		t.Fatalf("the server answered %s: %s", subject, got.msg.Data)
	}
	return nil
}
