package core_test

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

// Three servers, of which one has taken the file with the accounts and two have not: a sign-in goes
// to the global account at a server without that file. At the server with it, a sign-in goes to its
// kind's own account once the setting names the kind, and to the global account before that. A store
// account's operator has a place in a layout alone and is refused at a server without the file, and
// the hold's census user sits in the system account at each. The diagnostic readers' one entry
// admits service where their kind has not changed over and refuses each store account's reader
// there; where it has, each reader sits in its own account and service is refused.
func TestASignInGoesToItsAccountWhileTheServersTakeTheFile(t *testing.T) {
	t.Parallel()
	step := natslayout.StepSession
	for name, changed := range map[string][]string{"none-named": nil, "every-kind-named": everyKind(step)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			h.changed = changed
			with := h.text(t, h.layout(t, nil))
			before := h.auth
			before.Layout = natslayout.StepNone
			without, err := before.Render(nil)
			require.NoError(t, err)
			c := startRigCluster(t, with, without, without)
			callout := h.startCallout(t, c.urls(), "held")
			for i, s := range c.servers {
				asService := reviewed.Placement{Occupant: reviewed.Occupant{Kind: natsgrant.KindJSRead, User: natscred.ServiceUser}}
				for _, p := range append(reviewed.Placements(string(step)), asService) {
					signIn := h.signIn(callout, p.Occupant)
					if signIn == nil {
						continue
					}
					changedOver := i == 0 && slices.Contains(changed, p.Kind)
					want := natslayout.GlobalAccount
					if i == 0 && p.Always || changedOver || p.Account == natslayout.SystemAccount {
						want = p.Account
					}
					refused := i > 0 && p.Always && p.Kind != natslayout.KindStatic && p.Account != natslayout.SystemAccount
					if p.Kind == natsgrant.KindJSRead {
						refused = changedOver == (p.User == natscred.ServiceUser)
					}
					t.Run(c.names[i]+"/"+p.Kind+"/"+p.User, func(t *testing.T) {
						conn, err := signIn(t, s.url)
						if refused {
							requireAuthorizationViolation(t, err, p.User+" at "+c.names[i])
							return
						}
						require.NoError(t, err)
						require.Equal(t, want, s.account(t, conn.Conn))
					})
				}
			}
		})
	}
}

func (h *rigHub) signIn(callout *rigCallout, o reviewed.Occupant) func(t *testing.T, url string) (*rigClient, error) {
	switch {
	case o.Kind == natslayout.KindStatic:
		return func(t *testing.T, url string) (*rigClient, error) {
			return static(t, url, rigListener, h.seeds[rigListener]), nil
		}
	case o.Kind == natslayout.KindSession:
		return func(t *testing.T, url string) (*rigClient, error) { return callout.sessionClient(t, url, "s1") }
	case o.Kind == natsgrant.KindClickHouse:
		return func(t *testing.T, url string) (*rigClient, error) { return callout.clickHouseClient(t, url) }
	case !slices.ContainsFunc(rigServices, func(s rigServiceEntry) bool { return s.kind == o.Kind }):
		return nil
	}
	inbox := ""
	if o.User == natscred.HoldCensusUser {
		inbox = natsgrant.HoldCensusInbox
	}
	return func(t *testing.T, url string) (*rigClient, error) { return service(t, url, o.Kind, o.User, inbox) }
}

type unstoredCount struct {
	mu    sync.Mutex
	heard map[string]map[string]int
}

func (u *unstoredCount) hear(t *testing.T, name string, conn *rigClient, subject string) {
	t.Helper()
	_, err := conn.Subscribe(subject, func(m *natsgo.Msg) {
		u.mu.Lock()
		defer u.mu.Unlock()
		round, key, _ := strings.Cut(string(m.Data), " ")
		if u.heard[round] == nil {
			u.heard[round] = map[string]int{}
		}
		u.heard[round][name+" heard "+m.Subject+" "+key]++
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
}

func (u *unstoredCount) of(round string) map[string]int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return maps.Clone(u.heard[round])
}

// Each message that no store keeps arrives once at each program that hears it, whichever of the two
// programs has changed over: a delivery and its receipt between a listener or Dispatch and a
// session, and the control and the frames of an agent's live view between Dispatch and a session.
// Every program has a client on each of three servers, so each message is sent beside its hearer
// and from the two other servers. The mixes are those that the setting takes, which refuses a
// listener and Dispatch without the sessions.
//
// A daemon pulls its wakes, which the notification stream keeps, from both of its places. It hears
// a webhook listener's notice of a changed repository once in each mix but one: a daemon that has
// changed over hears nothing of a listener that has not, though the stream keeps the notice. A test
// user in the daemon's account hears for it, since the daemon's own grant does not hold the notice.
func TestAMessageThatNoStoreKeepsArrivesOnceInEachMixOfPlaces(t *testing.T) {
	t.Parallel()
	const cacheNotice = contracts.GithubTopicPrefix + "repository_cache"
	sessions := []string{natslayout.KindSession}
	listeners := append(slices.Clone(sessions), natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener)
	for _, mix := range []struct {
		name    string
		changed []string
	}{
		{"no-kind-changed", nil},
		{"sessions-changed", sessions},
		{"daemons-changed", []string{natsgrant.KindDaemon}},
		{"listeners-changed", listeners},
		{"dispatch-changed", append(slices.Clone(sessions), natsgrant.KindDispatch)},
		{"listeners-and-daemons-changed", append(slices.Clone(listeners), natsgrant.KindDaemon)},
		{"every-kind-changed", everyKind(natslayout.StepSession)},
	} {
		t.Run(mix.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepSession)
			h.changed = mix.changed
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, bus.Stream)
			daemonAccount := natslayout.GlobalAccount
			if slices.Contains(mix.changed, natsgrant.KindDaemon) {
				daemonAccount = natslayout.ClientsAccount
			}
			noticed := &rigStatic{name: "fixture-daemon", account: daemonAccount, grant: natsgrant.Daemon()}
			noticed.grant.Subscribe = append(slices.Clone(noticed.grant.Subscribe), cacheNotice)
			c := startRigCluster(t, withStatic(t, h.text(t, l), append(added, noticed)...))
			c.awaitMetaLeader(t)
			callout := h.startCallout(t, c.urls(), "")
			notifications := createIn(t, static(t, c.servers[0].url, sides[bus.Stream].name, sides[bus.Stream].seed).Conn, bus.Stream, bus.StreamCarriedSubjects()...)
			count := &unstoredCount{heard: map[string]map[string]int{}}
			type send struct {
				from          *rigClient
				subject, text string
			}
			var sends []send
			want := map[string]int{}
			type client struct {
				name string
				conn *rigClient
			}
			var hosts, webhooks, dispatches, daemons, hearers []client
			sessionConns := map[string]*rigClient{}
			for i, s := range c.servers {
				at := "@" + strconv.Itoa(i+1)
				for kind, list := range map[string]*[]client{natsgrant.KindListener: &hosts, natsgrant.KindWebhookListener: &webhooks, natsgrant.KindDispatch: &dispatches, natsgrant.KindDaemon: &daemons} {
					*list = append(*list, client{kind + at, mustService(t, s.url, kind)})
				}
				require.Equal(t, daemonAccount, s.account(t, daemons[i].conn.Conn), "the daemon's account")
				hearers = append(hearers, client{noticed.name + at, static(t, s.url, noticed.name, noticed.seed)})
				id := "s" + strconv.Itoa(i+1)
				conn, err := callout.sessionClient(t, s.url, id)
				require.NoError(t, err, "the callout refused session %s", id)
				sessionConns[id] = conn
			}
			expect := func(from client, subject string, hearers ...string) {
				text := "from " + from.name
				sends = append(sends, send{from.conn, subject, text})
				for _, hearer := range hearers {
					want[hearer+" heard "+subject+" "+text] = 1
				}
			}
			for id, conn := range sessionConns {
				count.hear(t, id, conn, bus.DeliverSubject(id))
				count.hear(t, id, conn, contracts.AgentStreamControlSubject(id))
				for _, sender := range slices.Concat(hosts, dispatches) {
					expect(sender, bus.DeliverSubject(id), id)
				}
				for _, dispatch := range dispatches {
					expect(dispatch, contracts.AgentStreamControlSubject(id), id)
				}
			}
			for n, hearer := range slices.Concat(hosts, dispatches) {
				inbox := natsgo.InboxPrefix + "layout" + strconv.Itoa(n) + "."
				count.hear(t, hearer.name, hearer.conn, inbox+">")
				for id, conn := range sessionConns {
					expect(client{id, conn}, inbox+id+".receipt", hearer.name)
				}
			}
			var viewers, reached []string
			for _, dispatch := range dispatches {
				count.hear(t, dispatch.name, dispatch.conn, contracts.AgentStreamFramesSubject("*"))
				viewers = append(viewers, dispatch.name)
			}
			for id, conn := range sessionConns {
				expect(client{id, conn}, contracts.AgentStreamFramesSubject(id), viewers...)
			}
			unheard := daemonAccount == natslayout.ClientsAccount && !slices.Contains(mix.changed, natsgrant.KindWebhookListener)
			for _, hearer := range hearers {
				count.hear(t, hearer.name, hearer.conn, cacheNotice)
				if !unheard {
					reached = append(reached, hearer.name)
				}
			}
			for _, webhook := range webhooks {
				expect(webhook, cacheNotice, reached...)
			}

			round := func(name string) {
				for _, s := range sends {
					require.NoError(t, s.from.Publish(s.subject, []byte(name+" "+s.text)))
				}
				for _, s := range sends {
					require.NoError(t, s.from.Flush())
					require.NoError(t, s.from.LastError())
				}
			}
			arrived := func(name string) []string {
				heard := count.of(name)
				return slices.DeleteFunc(slices.Sorted(maps.Keys(want)), func(key string) bool { return heard[key] > 0 })
			}
			testwait.Until(t, "each hearer known on the server of each sender, so that it has heard a try", func() (string, bool) {
				missing := arrived("try")
				if len(missing) > 0 {
					round("try")
				}
				return fmt.Sprintf("%d of %d not heard, the first: %v", len(missing), len(want), missing[:min(3, len(missing))]), len(missing) == 0
			})
			round("counted")
			testwait.Until(t, "every counted message", func() ([]string, bool) { missing := arrived("counted"); return missing, len(missing) == 0 })
			testwait.Span(t, noAnswer, "a second arrival comes as fast as the first, so the test listens for the wait before it counts")
			require.Equal(t, want, count.of("counted"))
			info, err := notifications.Info(rigContext(t), jetstream.WithSubjectFilter(cacheNotice))
			require.NoError(t, err)
			require.GreaterOrEqual(t, info.State.Subjects[cacheNotice], uint64(len(webhooks)), "the stream keeps no notice of each webhook listener")

			for i, daemon := range daemons {
				project := "p" + strconv.Itoa(i+1)
				wake := contracts.LegionWakeSubject(project)
				consumer, err := rigJetStream(t, daemon.conn.Conn).CreateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{
					Durable: "legion-go-" + project + "-wake", FilterSubject: wake, AckPolicy: jetstream.AckExplicitPolicy,
				})
				require.NoError(t, err, "%s's durable", daemon.name)
				var sent, got []string
				for _, host := range hosts {
					sent = append(sent, "wake from "+host.name)
					storeOn(t, host.conn.Conn, wake, "wake from "+host.name)
				}
				batch, err := consumer.Fetch(len(sent), jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
				require.NoError(t, err)
				for msg := range batch.Messages() {
					got = append(got, string(msg.Data()))
					require.NoError(t, msg.DoubleAck(rigContext(t)))
				}
				require.NoError(t, batch.Error())
				require.Equal(t, sent, got, "the wakes that %s pulled", daemon.name)
				left, err := consumer.Info(rigContext(t))
				require.NoError(t, err)
				require.Zero(t, left.NumPending+uint64(left.NumAckPending), "wakes that %s has not taken", daemon.name)
			}
		})
	}
}
