//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

const (
	wireFlushAccount = "system:serviceaccount:linux-analysis:linux-podless-flush"
	wireJobAccount   = "system:serviceaccount:linux-analysis:linux-podless-flush-consumers"
	wireListener     = "system:serviceaccount:example-ns:proof-listener"
	wireUnlisted     = "system:serviceaccount:linux-analysis:unlisted"
	wireFlushInbox   = "_INBOX_linux_flush"
	wireJobInbox     = "_INBOX_linux_flush_consumers"
	wireFlushDurable = "linux-podless-flush"
	wireOtherDurable = "live-proof-other"
	wireStreamInfo   = "$JS.API.STREAM.INFO." + bus.Stream
	wireStoredGet    = "$JS.API.STREAM.MSG.GET." + bus.Stream
	wirePrivatePush  = "notifications.github.example-private.private-project.push.branch.main"
)

func wireConsumer(verb, durable string) string {
	return "$JS.API.CONSUMER." + verb + "." + bus.Stream + "." + durable
}

func wireInfo(t *testing.T, conn *nats.Conn, durable string) jetstream.ConsumerInfo {
	t.Helper()
	var info jetstream.ConsumerInfo
	require.NoError(t, json.Unmarshal(succeeds(t, conn, wireConsumer("INFO", durable), nil).raw, &info))
	return info
}

func wireDenied(t *testing.T, label string, conn *operatorConn, subject string, data any) {
	t.Helper()
	require.NoError(t, conn.outcome(t, subject, data), label)
	for _, line := range strings.Split(conn.errs.String(), "\n") {
		if strings.Contains(line, `"`+subject+`"`) {
			t.Logf("RAN %s: %s", label, line)
			return
		}
	}
	t.Fatal("the denied subject has no server error")
}

func wirePull(t *testing.T, flush *operatorConn, want []string, wantSeq uint64) []*nats.Msg {
	t.Helper()
	inbox := flush.NewInbox()
	require.True(t, strings.HasPrefix(inbox, wireFlushInbox+"."), inbox)
	sub, err := flush.SubscribeSync(inbox)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	const expires = 250 * time.Millisecond
	request := map[string]any{"batch": len(want) + 1, "expires": expires.Nanoseconds()}
	require.NoError(t, flush.PublishRequest(wireConsumer("MSG.NEXT", wireFlushDurable), inbox, encoded(t, request)))
	ctx := testwait.Context(t)
	var received []*nats.Msg
	for _, subject := range want {
		msg, err := sub.NextMsgWithContext(ctx)
		require.NoError(t, err)
		require.Equal(t, subject, msg.Subject)
		require.Equal(t, "proof "+subject, string(msg.Data))
		metadata, err := msg.Metadata()
		require.NoError(t, err)
		require.Equal(t, wireFlushDurable, metadata.Consumer)
		require.Equal(t, wantSeq, metadata.Sequence.Stream)
		t.Logf("RAN pull message: subject=%s stream_seq=%d reply=%s", msg.Subject, metadata.Sequence.Stream, msg.Reply)
		wantSeq++
		received = append(received, msg)
	}
	finished, err := sub.NextMsgWithContext(ctx)
	require.NoError(t, err, "the server must answer expiry on the inbox")
	require.Equal(t, inbox, finished.Subject, "an extra stream message arrived")
	require.Equal(t, "408", finished.Header.Get("Status"))
	t.Logf("RAN pull expiry: batch=%d received=%d expires=%s status=%s description=%q", request["batch"], len(received), expires, finished.Header.Get("Status"), finished.Header.Get("Description"))
	return received
}

func TestLinuxFlushCalloutWireProof(t *testing.T) {
	const listed = "linux-flush/-/*=" + wireFlushAccount + " linux-flush-consumers/-/*=" + wireJobAccount
	t.Setenv("BROKER_NATS_SERVICES", listed)
	for _, level := range []int{9, 8} {
		t.Run(fmt.Sprintf("level-%d", level), func(t *testing.T) {
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "scratch-cluster")
			const audience = "wire-proof-nats"
			provider, err := kubernetes.New(kubernetes.Config{
				Issuers: []oidc.NamedIssuer{{URL: issuer.URL()}},
				WaitArm: testwait.BoundArm(t),
			})
			require.NoError(t, err)
			mint := func(account, aud string) string {
				claims := issuer.Claims(account, aud)
				claims["exp"] = time.Now().Add(15 * time.Minute).Unix()
				claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "b4ab1a33-1d21-458b-943a-8d29d06f03b0"}}
				return issuer.Mint(t, key, claims)
			}
			keys := testnats.NewCalloutKeys(t)
			adminSeed, adminKey := testnats.User(t)
			hubConfig := testnats.CalloutConfig(keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
			queue := natslevel.Queue(level)
			hubConfig = strings.Replace(hubConfig, `"$SYS.REQ.USER.AUTH"`, fmt.Sprintf("%q", "$SYS.REQ.USER.AUTH "+queue), 1)
			hubConfig += fmt.Sprintf("server_metadata: {\"envoy-login-level\": %q}\n", fmt.Sprint(level))
			server, url := testnats.StartConfig(t, hubConfig, []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
			admin := connectWith(t, url, testnats.SeedOption(t, adminSeed), "")
			testnats.CreateStreamOn(t, admin.Conn, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
			adminJS, err := admin.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			filters := linuxFlushFilters()
			before, err := adminJS.Publish(filters[0], []byte("published before create"))
			require.NoError(t, err)
			_, err = adminJS.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: wireOtherDurable, AckPolicy: nats.AckExplicitPolicy})
			require.NoError(t, err)
			control := admin.outcome(t, wireStoredGet, map[string]any{"seq": before.Sequence})
			require.ErrorContains(t, control, "was answered:")
			require.ErrorContains(t, control, `"seq":1`)
			t.Logf("RAN negative control: denial checker rejected permitted administrator STREAM.MSG.GET: %v", control)

			settings := serviceSettings(t, url, keys)
			settings.Services, err = config.ParseNATSServices(os.Getenv("BROKER_NATS_SERVICES")+" listener/example-hub/*="+wireListener, boot.Settings{})
			require.NoError(t, err)
			registry := metrics.New()
			service, err := Start(t.Context(), settings, Deps{
				ServiceToken: provider.CallerVerifier([]string{audience}).VerifyCaller,
				Metrics:      NewMetrics(registry),
			})
			require.NoError(t, err)
			t.Cleanup(service.Close)
			requireLoginLevel(t, service, level)
			t.Logf("RAN hub login level: server=%s selected=%d auth_queue=%s", admin.ConnectedServerVersion(), service.LoginState().Level, queue)
			connect := func(t *testing.T, account, inbox, name string) *operatorConn {
				t.Helper()
				conn := connectWith(t, url, nats.UserInfo("service", mint(account, audience)), inbox)
				cid, err := conn.GetClientID()
				require.NoError(t, err)
				user := authorizedUser(t, server, cid)
				require.Equal(t, name, user)
				t.Logf("RAN login: authorized_user=%s inbox_prefix=%q", user, inbox)
				return conn
			}
			t.Run("login-refusals", func(t *testing.T) {
				for _, row := range []struct{ label, account, aud, reason string }{
					{"unlisted account", wireUnlisted, audience, labelServiceNotListed},
					{"wrong audience", wireFlushAccount, "wire-proof-wrong-audience", labelServiceToken},
				} {
					conn, err := nats.Connect(url, nats.UserInfo("service", mint(row.account, row.aud)), nats.CustomInboxPrefix(wireFlushInbox), nats.NoReconnect(), nats.Timeout(testwait.UntilGiveUp(t)))
					if conn != nil {
						conn.Close()
					}
					require.ErrorIs(t, err, nats.ErrAuthorization, row.label)
					count := testwait.Until(t, row.reason, func() (int, bool) {
						count := refusedFor(t, registry, row.reason)
						return count, count == 1
					})
					t.Logf("RAN login refused: case=%q client=%q broker_reason=%s count=%d", row.label, err, row.reason, count)
				}
			})

			job := connect(t, wireJobAccount, wireJobInbox, "linux-flush-consumers/"+wireJobAccount)
			cfg := jetstream.ConsumerConfig{
				Durable: wireFlushDurable, FilterSubjects: filters, DeliverPolicy: jetstream.DeliverNewPolicy,
				AckPolicy: jetstream.AckExplicitPolicy, AckWait: 240 * time.Second, MaxDeliver: -1,
				ReplayPolicy: jetstream.ReplayInstantPolicy, MaxAckPending: -1,
			}
			create := map[string]any{"stream_name": bus.Stream, "config": cfg}
			first := succeeds(t, job.Conn, wireConsumer("CREATE", wireFlushDurable), create)
			var created jetstream.ConsumerInfo
			require.NoError(t, json.Unmarshal(first.raw, &created))
			info := wireInfo(t, job.Conn, wireFlushDurable)
			require.Equal(t, bus.Stream, info.Stream)
			require.Equal(t, wireFlushDurable, info.Name)
			require.Equal(t, cfg.Durable, info.Config.Durable)
			require.Equal(t, cfg.FilterSubjects, info.Config.FilterSubjects)
			require.Equal(t, cfg.DeliverPolicy, info.Config.DeliverPolicy)
			require.Equal(t, cfg.AckPolicy, info.Config.AckPolicy)
			require.Equal(t, cfg.AckWait, info.Config.AckWait)
			require.Equal(t, cfg.MaxDeliver, info.Config.MaxDeliver)
			require.Equal(t, cfg.ReplayPolicy, info.Config.ReplayPolicy)
			require.Equal(t, cfg.MaxAckPending, info.Config.MaxAckPending)
			require.Zero(t, info.Config.InactiveThreshold)
			t.Logf("RAN create and consumer info: %s", first.raw)
			var recreated jetstream.ConsumerInfo
			require.NoError(t, json.Unmarshal(succeeds(t, job.Conn, wireConsumer("CREATE", wireFlushDurable), create).raw, &recreated))
			require.Equal(t, created.Created, recreated.Created)
			require.Equal(t, created.Name, recreated.Name)
			require.Equal(t, created.Config, recreated.Config)
			require.Equal(t, created.Delivered, recreated.Delivered)
			require.Equal(t, created.AckFloor, recreated.AckFloor)
			t.Logf("RAN idempotent create: same created=%s, config, delivery cursor and ack floor", recreated.Created.Format(time.RFC3339Nano))

			flush := connect(t, wireFlushAccount, wireFlushInbox, "linux-flush/"+wireFlushAccount)
			var stream jetstream.StreamInfo
			require.NoError(t, json.Unmarshal(succeeds(t, flush.Conn, wireStreamInfo, nil).raw, &stream))
			require.Equal(t, uint64(1), stream.State.FirstSeq)
			require.Equal(t, uint64(1), stream.State.Msgs)
			info = wireInfo(t, flush.Conn, wireFlushDurable)
			require.Zero(t, info.NumPending)
			t.Logf("RAN flush info: stream.first_seq=%d stream.msgs=%d consumer=%s num_pending=%d num_ack_pending=%d", stream.State.FirstSeq, stream.State.Msgs, info.Name, info.NumPending, info.NumAckPending)
			wirePull(t, flush, nil, 0)

			for _, subject := range []string{wirePrivatePush, wirePrivatePush, filters[4], filters[5]} {
				_, err := adminJS.Publish(subject, []byte("proof "+subject))
				require.NoError(t, err)
			}
			messages := wirePull(t, flush, filters[4:], 4)
			info = wireInfo(t, flush.Conn, wireFlushDurable)
			require.Equal(t, 2, info.NumAckPending)
			t.Logf("RAN ack positive control: before ack num_ack_pending=%d", info.NumAckPending)
			for _, msg := range messages {
				var reply *nats.Msg
				flush.answers(t, msg.Reply, func(ctx context.Context) (err error) {
					reply, err = flush.RequestWithContext(ctx, msg.Reply, []byte("+ACK"))
					return err
				})
				require.Empty(t, reply.Data)
				t.Logf("RAN ack: subject=%s confirmed=true", msg.Reply)
			}
			info = wireInfo(t, flush.Conn, wireFlushDurable)
			require.Zero(t, info.NumPending)
			require.Zero(t, info.NumAckPending)
			t.Logf("RAN ack completion: num_pending=%d num_ack_pending=%d", info.NumPending, info.NumAckPending)

			t.Run("accepted-stream-info-risk", func(t *testing.T) {
				answer := succeeds(t, flush.Conn, wireStreamInfo, map[string]string{"subjects_filter": "notifications.>"})
				var acrossProjects jetstream.StreamInfo
				require.NoError(t, json.Unmarshal(answer.raw, &acrossProjects))
				require.Equal(t, map[string]uint64{wirePrivatePush: 2, filters[0]: 1, filters[4]: 1, filters[5]: 1}, acrossProjects.State.Subjects)
				counts := encoded(t, acrossProjects.State.Subjects)
				t.Logf("RAN accepted risk: STREAM.INFO subjects_filter=notifications.> state.subjects=%s", counts)
			})

			for _, row := range []struct {
				name, subject string
				data          any
			}{
				{"flush-create", wireConsumer("CREATE", wireFlushDurable), create},
				{"flush-delete", wireConsumer("DELETE", wireFlushDurable), nil},
				{"flush-other-pull", wireConsumer("MSG.NEXT", wireOtherDurable), []byte(noWaitPull)},
				{"flush-stored-get", wireStoredGet, map[string]any{"seq": before.Sequence}},
			} {
				t.Run(row.name, func(t *testing.T) { wireDenied(t, row.name, flush, row.subject, row.data) })
			}
			t.Run("flush-foreign-subscribe", func(t *testing.T) {
				const foreign = wireJobInbox + ".probe"
				sub, err := flush.SubscribeSync(foreign)
				require.NoError(t, err)
				defer sub.Unsubscribe()
				flush.errs.await(t, `Permissions Violation for Subscription to "`+foreign+`"`)
				t.Logf("RAN flush-foreign-subscribe: %s", flush.errs)
			})

			listener := connect(t, wireListener, "", "listener/example-hub")
			succeeds(t, listener.Conn, wireConsumer("INFO", wireOtherDurable), nil)
			t.Logf("RAN listener control: consumer info for %s answered", wireOtherDurable)
			for _, row := range []struct {
				verb string
				data any
			}{
				{"CREATE", create}, {"MSG.NEXT", []byte(noWaitPull)}, {"DELETE", nil}, {"PAUSE", nil}, {"RESET", nil},
			} {
				t.Run("listener-"+row.verb, func(t *testing.T) {
					wireDenied(t, "listener-"+row.verb, listener, wireConsumer(row.verb, wireFlushDurable), row.data)
				})
			}
			t.Run("listener-ack", func(t *testing.T) {
				wireDenied(t, "listener-ack", listener, messages[0].Reply, []byte("+ACK"))
			})
			info = wireInfo(t, flush.Conn, wireFlushDurable)
			require.Equal(t, created.Created, info.Created)
			require.Equal(t, cfg.FilterSubjects, info.Config.FilterSubjects)
			t.Logf("RAN post-denial state: original durable and six filters preserved")
		})
	}
}
