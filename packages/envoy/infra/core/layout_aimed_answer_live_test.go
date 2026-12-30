package core_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/verify"
)

// An account's reads of the notification stream change no store, whichever of its imports each
// read names as the reply address. Three servers hold every declared store with the subjects it
// captures and a message; a client in each account that imports from a store account sends the
// account info, two gets, a direct get by subject and a pull from each server, once with a subject
// of each import as the reply address. The server refuses an address of the JetStream API and no
// other, and each store keeps its messages, its last sequence and its consumers. one-exact-name:
// with the shared wake imported by its own name in place of the pattern, an answer aimed at it is
// stored, so the test sees what it looks for.
func TestAnAnswerAimedAtAnImportChangesNoStore(t *testing.T) {
	t.Parallel()
	for name, exact := range map[string]bool{"declared": false, "one-exact-name": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepSession)
			l := h.layout(t, nil)
			if exact {
				importByName(t, &l, natslayout.SharedWakeCrossing, bus.LegionWakeTopic)
			}
			type asker struct {
				*rigStatic
				targets []string
			}
			var streams []string
			for _, a := range l.StoreAccounts() {
				streams = append(streams, a.JetStream.Streams...)
			}
			sides, added := storeSides(t, l, streams...)
			var askers []asker
			for _, a := range l.Accounts {
				one := asker{rigStatic: &rigStatic{name: "fixture-asker-" + strings.ToLower(a.Name), account: a.Name, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}}}
				for _, i := range a.ServiceImports {
					if from := layoutAccount(t, &l, i.From); from.JetStream != nil {
						one.targets = append(one.targets, instance(i.Subject))
					}
				}
				if len(one.targets) > 0 {
					askers, added = append(askers, one), append(added, one.rigStatic)
				}
			}
			require.NotEmpty(t, askers, "no account imports from a store account")
			c := startRigCluster(t, withStatic(t, h.text(t, l), added...))
			c.awaitMetaLeader(t)

			const messages, pull = 200, "layout-aimed"
			captures := verify.InputFor(l, nil).Captures
			conns, held := map[string]*rigClient{}, map[string]jetstream.Stream{}
			for _, stream := range streams {
				side := sides[stream]
				if conns[side.name] == nil {
					conns[side.name] = static(t, c.servers[0].url, side.name, side.seed)
				}
				subjects := captures[stream]
				switch {
				case stream == native.MailboxStream:
					subjects = []string{mailboxTestFamily}
				case len(subjects) == 0:
					subjects = []string{"layout.import." + stream + ".>"}
				}
				held[stream] = createIn(t, conns[side.name].Conn, stream, subjects...)
				storeOn(t, conns[side.name].Conn, instance(subjects[0]), "kept")
			}
			log := conns[sides[bus.Stream].name]
			for i := range messages {
				storeOn(t, log.Conn, "notifications.agent.p1.m"+strconv.Itoa(i), "read")
			}
			_, err := rigJetStream(t, log.Conn).CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: pull, AckPolicy: jetstream.AckNonePolicy})
			require.NoError(t, err)

			type state struct {
				messages, last uint64
				consumers      int
			}
			states := func() map[string]state {
				got := map[string]state{}
				for stream, s := range held {
					info, err := s.Info(rigContext(t))
					require.NoError(t, err)
					got[stream] = state{info.State.Msgs, info.State.LastSeq, info.State.Consumers}
				}
				return got
			}
			before := states()
			asks := []struct{ subject, body string }{
				{"$JS.API.INFO", ""},
				{"$JS.API.STREAM.MSG.GET." + bus.Stream, `{"seq":2}`},
				{"$JS.API.DIRECT.GET." + bus.Stream, `{"seq":2}`},
				{"$JS.API.DIRECT.GET." + bus.Stream + ".notifications.agent.p1.m0", ""},
				{"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + pull, `{"batch":1,"no_wait":true}`},
			}
			for _, one := range askers {
				for i, s := range c.servers {
					conn := static(t, s.url, one.name, one.seed)
					var refused []string
					for _, target := range one.targets {
						for _, ask := range asks {
							require.NoError(t, conn.PublishRequest(ask.subject, target, []byte(ask.body)))
							if strings.HasPrefix(target, "$JS.") {
								refused = append(refused, target)
							}
						}
					}
					require.NoError(t, conn.Flush())
					got := testwait.Until(t, one.account+"'s refusals", func() ([]string, bool) {
						var got []string
						for _, m := range replySubjectViolation.FindAllStringSubmatch(conn.errs.String(), -1) {
							got = append(got, m[1])
						}
						return got, len(got) >= len(refused)
					})
					require.ElementsMatch(t, refused, got, "the reply addresses that %s refused %s", c.names[i], one.account)
				}
			}
			testwait.Span(t, noAnswer, "a store takes an aimed answer after the asker's last word, and one that it never takes gives no sign")
			after := states()
			if exact {
				require.Greater(t, after[bus.Stream].messages, before[bus.Stream].messages, "no answer aimed at an exact name was stored, so equal states show nothing")
				t.Logf("%d answers aimed at %s were stored", after[bus.Stream].messages-before[bus.Stream].messages, bus.LegionWakeTopic)
				return
			}
			require.Equal(t, before, after, "a read with an aimed reply address changed a store")
		})
	}
}

// importByName replaces each import and export of the service pattern in l by the one subject name.
func importByName(t *testing.T, l *natslayout.Layout, pattern, name string) {
	t.Helper()
	imports := 0
	for i := range l.Accounts {
		a := &l.Accounts[i]
		for k := range a.ServiceExports {
			if a.ServiceExports[k].Subject == pattern {
				a.ServiceExports[k].Subject = name
			}
		}
		for k := range a.ServiceImports {
			if a.ServiceImports[k].Subject == pattern {
				a.ServiceImports[k].Subject = name
				imports++
			}
		}
	}
	require.NotZero(t, imports, "the declaration imports no %s", pattern)
}
