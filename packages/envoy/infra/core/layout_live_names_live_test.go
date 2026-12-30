package core_test

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// A host reads its own store of interests directly and names a session's live subject, or one of
// its two answer addresses, as the reply address. The answer comes to that address in the host's
// account, and reaches no session, whether the host sits in the global account or in CLIENTS and
// wherever of three servers the host and the session are, with the store on one of them and on all.
// The role service's push from CLIENTS on the same address does reach the session. as-streams: with
// the three subjects as stream crossings, the answers do reach sessions, so the test hears what it
// looks for.
func TestAHostsReadAimedAtASessionReachesNoSession(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name      string
		replicas  int
		asStreams bool
	}{
		{"declared/one-replica", 1, false},
		{"declared/three-replicas", 3, false},
		{"as-streams/one-replica", 1, true},
		{"as-streams/three-replicas", 3, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepSession)
			l := h.layout(t, nil)
			if run.asStreams {
				sessionServicesAsStreams(t, &l)
			}
			addresses := []string{natslayout.LiveSubjects, native.SessionInboxPrefix + ">"}
			changedHost := todaySwitched(t, rigHost, core.KindHost, false)
			admin := adminIn(natslayout.GlobalAccount)
			hears := func(name, account string) *rigStatic {
				return &rigStatic{name: "fixture-" + name, account: account, grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: addresses}}
			}
			inGlobal, inClients, session := hears("global-tap", natslayout.GlobalAccount), hears("clients-tap", natslayout.ClientsAccount), hears("session", natslayout.SessionAccount)
			pusher := &rigStatic{name: "fixture-role-service", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: addresses, Subscribe: []string{"_INBOX.>"}}}
			c := startRigCluster(t, withStatic(t, h.text(t, l), changedHost, admin, inGlobal, inClients, session, pusher))
			c.awaitMetaLeader(t)

			interests := kvStream(bus.InterestBucket)
			key := "$KV." + bus.InterestBucket + ".layout"
			store := static(t, c.servers[0].url, admin.name, admin.seed)
			_, err := rigJetStream(t, store.Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
				Name: interests, Subjects: []string{"$KV." + bus.InterestBucket + ".>"}, Storage: jetstream.MemoryStorage, AllowDirect: true, MaxMsgsPerSubject: 1, Replicas: run.replicas,
			})
			require.NoError(t, err)
			storeOn(t, store.Conn, key, "interest")

			places := []struct {
				account    string
				host, tap  *rigStatic
				hosts      []*rigClient
				tapsByHost []*rigClient
			}{
				{account: natslayout.GlobalAccount, host: &rigStatic{name: rigHost, seed: h.seeds[rigHost]}, tap: inGlobal},
				{account: natslayout.ClientsAccount, host: changedHost, tap: inClients},
			}
			var sessions, pushers []*rigClient
			for _, s := range c.servers {
				for i := range places {
					p := &places[i]
					p.hosts = append(p.hosts, static(t, s.url, p.host.name, p.host.seed))
					p.tapsByHost = append(p.tapsByHost, static(t, s.url, p.tap.name, p.tap.seed))
				}
				sessions = append(sessions, static(t, s.url, session.name, session.seed))
				pushers = append(pushers, static(t, s.url, pusher.name, pusher.seed))
			}

			type try struct {
				name, address string
				host, pusher  *rigClient
				tapped, in    *natsgo.Subscription
				ofClients     bool
			}
			var tries []try
			for _, p := range places {
				for from := range c.servers {
					for to := range c.servers {
						token := fmt.Sprintf("%s-%d-%d", map[bool]string{true: "clients", false: "global"}[p.account == natslayout.ClientsAccount], from+1, to+1)
						live, err := native.SessionLiveSubject("s1", token)
						require.NoError(t, err)
						inbox := native.SessionInboxPrefix + "s1." + token + "."
						for _, address := range []string{live, inbox + native.CatchupReplyToken + ".r1", inbox + native.RoleReplyToken + ".r1"} {
							in, err := sessions[to].SubscribeSync(address)
							require.NoError(t, err)
							tapped, err := p.tapsByHost[from].SubscribeSync(address)
							require.NoError(t, err)
							tries = append(tries, try{
								name: "host in " + p.account + " on " + c.names[from] + ", session on " + c.names[to] + ", " + address, address: address,
								host: p.hosts[from], pusher: pushers[from], tapped: tapped, in: in,
								ofClients: p.account == natslayout.ClientsAccount,
							})
						}
					}
				}
			}
			for _, conn := range slices.Concat(sessions, places[0].tapsByHost, places[1].tapsByHost) {
				require.NoError(t, conn.Flush())
				require.NoError(t, conn.LastError())
			}
			pushed := func(i int) string { return "pushed " + strconv.Itoa(i) }
			for i, try := range tries {
				testwait.Until(t, try.name+": the session hears the role service's push", func() (int, bool) {
					require.NoError(t, try.pusher.Publish(try.address, []byte(pushed(i))))
					require.NoError(t, try.pusher.Flush())
					n, _, err := try.in.Pending()
					require.NoError(t, err)
					return n, n > 0
				})
			}
			for _, try := range tries {
				require.NoError(t, try.host.PublishRequest("$JS.API.DIRECT.GET."+interests+"."+key, try.address, nil))
				require.NoError(t, try.host.Flush())
				require.NoError(t, try.host.LastError(), "%s: the server refused the host's read", try.name)
			}
			readAnswer := func(m *natsgo.Msg) bool { return m.Header.Get(jetstream.StreamHeader) == interests }
			for _, try := range tries {
				for {
					m, err := try.tapped.NextMsg(testwait.UntilGiveUp(t))
					require.NoError(t, err, "%s: the read's answer did not come to the address in the host's account", try.name)
					if readAnswer(m) {
						break
					}
				}
			}
			testwait.Span(t, noAnswer, "an answer that reaches a session comes as fast as the one the tap heard, and one that never does gives no sign")
			var reached []string
			for _, try := range tries {
				n, _, err := try.in.Pending()
				require.NoError(t, err)
				for range n {
					m, err := try.in.NextMsg(testwait.UntilGiveUp(t))
					require.NoError(t, err)
					if readAnswer(m) {
						reached = append(reached, try.name)
						require.True(t, try.ofClients, "%s: the answer crossed from the global account", try.name)
					}
				}
			}
			if run.asStreams {
				t.Logf("%d of %d answers reached a session: %v", len(reached), len(tries), reached)
				require.NotEmpty(t, reached, "no answer reached a session over a stream crossing, so none over a service crossing shows nothing")
				return
			}
			require.Empty(t, reached, "answers of a host's read reached a session")
		})
	}
}

// sessionServicesAsStreams turns the three services that the sessions' account offers CLIENTS into
// streams that CLIENTS offers the sessions' account.
func sessionServicesAsStreams(t *testing.T, l *natslayout.Layout) {
	t.Helper()
	clients, sessions := layoutAccount(t, l, natslayout.ClientsAccount), layoutAccount(t, l, natslayout.SessionAccount)
	require.Len(t, sessions.ServiceExports, len(natslayout.SessionServices()))
	sessions.ServiceExports = nil
	clients.ServiceImports = slices.DeleteFunc(clients.ServiceImports, func(i natslayout.ServiceImport) bool { return i.From == natslayout.SessionAccount })
	for _, subject := range natslayout.SessionServices() {
		layoutStreamImport(t, l, natslayout.SessionAccount, natslayout.ClientsAccount, subject, natslayout.SameName())
	}
}
