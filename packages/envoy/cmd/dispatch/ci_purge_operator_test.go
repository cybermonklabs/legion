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

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/testnatsstream"
)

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
	purgeCopySubject     = "envoy.ci.copies.o.r.check_run.completed"
	purgeNotification    = "notifications.github.o.r.pr.updated"
	purgeCopyStream      = "ENVOY_CI_COPIES"
	purgeCopySubjects    = "envoy.ci.copies.>"
	purgeCopyDurable     = "dispatch-ci"
	purgeCopyInfo        = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	purgeCopyConsumer    = "$JS.API.CONSUMER.INFO.ENVOY_CI_COPIES.dispatch-ci"
	purgeCopyGet         = "$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES"
	purgeCopyRequest     = "$JS.API.STREAM.PURGE.ENVOY_CI_COPIES"
	purgeNotificationAPI = "$JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS"
	purgeConnectionName  = "envoy-dispatch-ci-purge"
)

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
	if _, err := js.AddStream(&nats.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(purgeNotification, []byte("unrelated notification")); err != nil {
		t.Fatal(err)
	}
	addPurgeCopyStream(t, js, false)
	addPurgeCopyConsumer(t, js)
	for range 3 {
		if _, err := js.Publish(purgeCopySubject, []byte("event")); err != nil {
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

const purgeSentinel = `{"subjects_filter":"ci-purge-test.sentinel"}`

func (h purgeHub) commandAuditsBefore(t *testing.T) []apiAudit {
	t.Helper()
	if _, err := h.admin.RequestWithContext(testnats.Context(t), purgeCopyInfo, []byte(purgeSentinel)); err != nil {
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

func TestCIPurgeRunsAsTheOperatorThroughTheAuthService(t *testing.T) {
	type outcome struct {
		code       int
		stderr     string
		messages   uint64
		firstSeq   uint64
		refusedFor string
	}
	for _, row := range []struct {
		name        string
		token       string
		released    bool
		refuseGaps  bool
		wantSuccess bool
		want        outcome
	}{
		{name: "the operator under a writer hold", token: purgeOperatorToken, wantSuccess: true,
			want: outcome{code: 0, messages: 1, firstSeq: 3}},
		{name: "the operator outside a writer hold", token: purgeOperatorToken, released: true,
			want: outcome{code: 1, stderr: `Permissions Violation for Publish to "` + purgeCopyGet + `"`, messages: 3, firstSeq: 1}},
		{name: "the operator whose gap commit Postgres refuses", token: purgeOperatorToken, refuseGaps: true,
			want: outcome{code: 1, stderr: "ci-purge: commit gaps:", messages: 3, firstSeq: 1}},
		{name: "Dispatch's user under a writer hold", token: purgeDispatchToken,
			want: outcome{code: 1, stderr: "connect operator: nats: authorization violation", messages: 3, firstSeq: 1, refusedFor: "held"}},
		{name: "Dispatch's user outside a writer hold", token: purgeDispatchToken, released: true,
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
			info, err := h.js.StreamInfo(purgeCopyStream)
			if err != nil {
				t.Fatal(err)
			}
			epoch := info.Created.UnixMicro()
			if row.refuseGaps {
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

			after, err := h.js.StreamInfo(purgeCopyStream)
			if err != nil {
				t.Fatal(err)
			}
			if after.State.Msgs != row.want.messages || after.State.FirstSeq != row.want.firstSeq {
				t.Fatalf("the stream holds %d messages from sequence %d, want %d from %d", after.State.Msgs, after.State.FirstSeq, row.want.messages, row.want.firstSeq)
			}
			h.requireNotification(t)

			if row.wantSuccess {
				audits := h.commandAudits(t, purgeCopyInfo, purgeCopyConsumer, purgeCopyRequest)
				for _, audit := range audits {
					if audit.Client.User != purgeOperatorUser {
						t.Errorf("the command's %s was sent as %q, want the operator, %q", audit.Subject, audit.Client.User, purgeOperatorUser)
					}
					if audit.Subject == purgeCopyRequest {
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
				if audit.Subject == purgeCopyRequest || audit.Subject == purgeNotificationAPI {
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

func TestDispatchsUserIsRefusedTheStreamPurgeAndTheCIDurablesDelete(t *testing.T) {
	h := startPurgeHub(t)
	conn, violations := connectService(t, h, "Dispatch", purgeDispatchToken)
	answersStreamInfo(t, conn, "Dispatch")
	for _, subject := range []string{
		purgeCopyRequest,
		purgeNotificationAPI,
		"$JS.API.CONSUMER.DELETE.ENVOY_CI_COPIES.dispatch-ci",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.dispatch-ci",
	} {
		refusal := refusedRequest(t, conn, violations, subject)
		if !strings.Contains(refusal.Error(), `Permissions Violation for Publish to "`+subject+`"`) {
			t.Fatalf("the refusal of %s is %v, which names another subject", subject, refusal)
		}
	}
	h.requireWhole(t)
	if _, err := h.js.ConsumerInfo(purgeCopyStream, purgeCopyDurable); err != nil {
		t.Fatalf("dispatch-ci after Dispatch's refused delete: %v", err)
	}
}

func TestTheOperatorOutsideAWriterHoldIsRefusedTheStreamPurge(t *testing.T) {
	h := startPurgeHub(t)
	conn, violations := connectService(t, h, "the operator", purgeOperatorToken, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	answersStreamInfo(t, conn, "the operator")
	refusal := refusedRequest(t, conn, violations, purgeCopyRequest)
	if !strings.Contains(refusal.Error(), `Permissions Violation for Publish to "`+purgeCopyRequest+`"`) {
		t.Fatalf("the refusal of %s is %v, which names another subject", purgeCopyRequest, refusal)
	}
	h.requireWhole(t)
}

func TestTheOperatorUnderAWriterHoldCannotPurgeNotifications(t *testing.T) {
	h := startPurgeHub(t, testnatscallout.Held())
	conn, violations := connectService(t, h, "the operator", purgeOperatorToken, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	answersStreamInfo(t, conn, "the operator")
	refusal := refusedRequest(t, conn, violations, purgeNotificationAPI)
	if !strings.Contains(refusal.Error(), `Permissions Violation for Publish to "`+purgeNotificationAPI+`"`) {
		t.Fatalf("the refusal of %s is %v, which names another subject", purgeNotificationAPI, refusal)
	}
	h.requireNotification(t)
}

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

func answersStreamInfo(t *testing.T, conn *nats.Conn, who string) {
	t.Helper()
	info, err := conn.RequestWithContext(testnats.Context(t), purgeCopyInfo, nil)
	if err != nil {
		t.Fatalf("%s's stream info: %v", who, err)
	}
	var answered struct {
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
	}
	if err := json.Unmarshal(info.Data, &answered); err != nil || answered.Config.Name != purgeCopyStream {
		t.Fatalf("%s's stream info answered %s (%v), want %s's info", who, info.Data, err, purgeCopyStream)
	}
}

func (h purgeHub) requireWhole(t *testing.T) {
	t.Helper()
	after, err := h.js.StreamInfo(purgeCopyStream)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.Msgs != 3 || after.State.FirstSeq != 1 {
		t.Fatalf("the stream holds %d messages from sequence %d after a refused purge, want 3 from 1", after.State.Msgs, after.State.FirstSeq)
	}
}

func (h purgeHub) requireNotification(t *testing.T) {
	t.Helper()
	message, err := h.js.GetMsg(testnatsstream.NotificationsStream, 1)
	if err != nil || message.Subject != purgeNotification || string(message.Data) != "unrelated notification" {
		t.Fatalf("notification sequence 1 must survive: %v, err=%v", message, err)
	}
}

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
