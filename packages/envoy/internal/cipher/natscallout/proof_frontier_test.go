//go:build unix

package natscallout

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestFixedWakeRetirementThroughTheHub(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:retire-daemon"
	const otherAccount = "system:serviceaccount:example-ns:other-daemon"
	const audience = "envoy-nats"
	const deletePrefix = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."
	const own = "legion-go-ACME-wake-project"
	const alternate = "legion-go-ACME-wake-project%2"
	for _, row := range []struct {
		name, mode, client, subject, issuer, mutation string
		projects                                      []string
		authorizes, rejects                           bool
	}{
		{name: "base and alternate", mode: "fixed", authorizes: true},
		{name: "missing or fresh mode", client: "fixed-looking"},
		{name: "fresh physical generation", client: "legion-go-ACME-wake-project/0123456789abcdefghijkl"},
		{name: "fixed grant on generation connection", mode: "fixed", client: "legion-go-ACME-wake-project/0123456789abcdefghijkl"},
		{name: "unscoped entry with an otherwise matching retirement row", mode: "unscoped"},
		{name: "unscoped entry with injected wake delete", mode: "unscoped", mutation: "inject unscoped", rejects: true},
		{name: "remove exchange authority", mode: "fixed", mutation: "no exchange", rejects: true},
		{name: "multiple exchange projects", mode: "fixed", projects: []string{"ACME", "PEER"}},
		{name: "swap exchange project", mode: "fixed", projects: []string{"PEER"}},
		{name: "second account for the project", mode: "fixed", subject: otherAccount},
		{name: "wrong verified issuer", mode: "fixed", issuer: "second"},
		{name: "plant foreign allow", mode: "fixed", mutation: "foreign", rejects: true},
		{name: "replace literal with wildcard", mode: "fixed", mutation: "wildcard", rejects: true},
		{name: "plant wildcard in the expected deletes", mode: "fixed", mutation: "expected wildcard", rejects: true},
		{name: "plant peer wake in the expected deletes", mode: "fixed", mutation: "expected peer", rejects: true},
		{name: "plant own wake with multiple projects", mode: "fixed", mutation: "expected own", projects: []string{"ACME", "PEER"}, rejects: true},
		{name: "plant a wake pair without eligibility", mutation: "expected pair", rejects: true},
		{name: "plant a wake pair with the wrong issuer", mode: "fixed", issuer: "second", mutation: "expected pair", rejects: true},
		{name: "omit the generation expectation and add cleanup", client: "legion-go-ACME-wake-project/0123456789abcdefghijkl", mutation: "missing generation check", rejects: true},
		{name: "plant old cleanup allow on a generation", client: "legion-go-ACME-wake-project/0123456789abcdefghijkl", mutation: "generation cleanup", rejects: true},
		{name: "drop alternate", mode: "fixed", mutation: "drop alternate", rejects: true},
		{name: "remove own exception", mode: "fixed", mutation: "drop base", rejects: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first, second := oidctest.New(t), oidctest.New(t)
			firstKey, secondKey := first.PublishKey(t, "first-key"), second.PublishKey(t, "second-key")
			provider, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{
				{Name: "first", URL: first.URL()}, {Name: "second", URL: second.URL()},
			}})
			require.NoError(t, err)
			tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{audience})}}
			keys := testnats.NewCalloutKeys(t)
			adminSeed, adminKey := testnats.User(t)
			staticSeed, staticKey := testnats.User(t)
			controlSeed, controlKey := testnats.User(t)
			base := natsgrant.Daemon()
			_, url := testnats.StartWithCalloutServer(t, keys,
				testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
				testnats.StaticUser{NKey: staticKey, Publish: base.Publish, Subscribe: base.Subscribe},
				testnats.StaticUser{NKey: controlKey, Publish: append(slices.Clone(base.Publish), deletePrefix+own), Subscribe: base.Subscribe})
			admin, err := testnats.ConnectSeed(t, url, adminSeed)
			require.NoError(t, err)
			t.Cleanup(admin.Close)
			testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
			js, err := jetstream.New(admin)
			require.NoError(t, err)
			names := []string{own, alternate, "legion-go-PEER-wake-project", "legion-go-PEER-wake-project%2", "legion-go-ACME-wake"}
			for _, name := range names {
				_, err := js.CreateConsumer(t.Context(), bus.Stream, jetstream.ConsumerConfig{
					Durable: name, FilterSubject: "notifications.legion.acme.wake", AckPolicy: jetstream.AckExplicitPolicy,
				})
				require.NoError(t, err)
			}
			unchanged := func(name string) {
				t.Helper()
				_, err := js.Consumer(t.Context(), bus.Stream, name)
				require.NoError(t, err, "%s was deleted", name)
			}
			settings := serviceSettings(t, url, keys)
			for _, subject := range []string{account, otherAccount} {
				service := config.NATSService{
					Kind: config.NATSDaemon, Account: identity.Account{Kind: kubernetes.Kind, Address: subject},
					Issuers: []string{"first", "second"}, AllProjects: row.mode == "unscoped",
				}
				if (row.mode == "fixed" || row.mode == "unscoped") && subject == account {
					// The config loader refuses an unscoped entry with this row.
					// Supply it directly here to test the issuer's independent check.
					service.WakeRetirement = config.FixedWakeRetirement{Project: "ACME", Issuer: "first"}
				}
				settings.Services = append(settings.Services, service)
			}
			projects := row.projects
			if projects == nil {
				projects = []string{"ACME"}
			}
			deps := Deps{ServiceToken: tokens.Verify, DaemonProjects: func(string) ([]string, bool) {
				return projects, row.mutation != "no exchange"
			}}
			decide := func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
				d, err := Decide(ctx, deps, services, req)
				switch row.mutation {
				case "foreign":
					d.Grant.Publish = append(d.Grant.Publish, deletePrefix+"legion-go-PEER-wake-project")
				case "wildcard":
					d.Grant.Publish = append(d.Grant.Publish, deletePrefix+"*")
				case "inject unscoped":
					d.Grant.Publish = append(d.Grant.Publish, deletePrefix+own)
				case "expected pair":
					d.Grant.Publish = append(d.Grant.Publish, deletePrefix+own, deletePrefix+alternate)
					d.scopedDaemonDeletes = append(d.scopedDaemonDeletes, deletePrefix+own, deletePrefix+alternate)
				case "expected wildcard", "expected peer", "expected own":
					name := "*"
					if row.mutation == "expected peer" {
						name = "legion-go-PEER-wake-project"
					} else if row.mutation == "expected own" {
						name = own
					}
					d.Grant.Publish = append(d.Grant.Publish, deletePrefix+name)
					d.scopedDaemonDeletes = append(d.scopedDaemonDeletes, deletePrefix+name)
				case "missing generation check":
					d.scopedDaemonDeletes = nil
					d.Grant.Publish = append(d.Grant.Publish, deletePrefix+"legion-go-ACME-dispatch-server")
				case "generation cleanup":
					d.Grant.Publish = append(d.Grant.Publish, deletePrefix+"legion-go-ACME-dispatch-server")
				case "drop alternate", "drop base":
					bad := deletePrefix + alternate
					if row.mutation == "drop base" {
						bad = deletePrefix + own
					}
					d.Grant.Publish = slices.DeleteFunc(d.Grant.Publish, func(s string) bool { return s == bad })
				}
				return d, err
			}
			startServiceWith(t, settings, deps, decide)
			subject := row.subject
			if subject == "" {
				subject = account
			}
			signer, key := first, firstKey
			if row.issuer == "second" {
				signer, key = second, secondKey
			}
			claims := signer.Claims(subject, audience)
			claims["exp"] = time.Now().Add(30 * time.Minute).Unix()
			raw := signer.Mint(t, key, claims)
			inbox := natsgrant.InboxPrefix(subject)
			options := func(opts *nats.Options) error {
				opts.Name = row.client
				return nats.UserInfo(natscred.ServiceUser, raw)(opts)
			}
			if row.rejects {
				_, err := nats.Connect(url, options, nats.NoReconnect(), nats.Timeout(5*time.Second))
				require.ErrorIs(t, err, nats.ErrAuthorization)
				for _, name := range names {
					unchanged(name)
				}
				return
			}
			daemon := connectWith(t, url, options, inbox)
			if row.authorizes {
				staticKeyPair, err := nkeys.FromSeed([]byte(staticSeed))
				require.NoError(t, err)
				defer staticKeyPair.Wipe()
				static := connectWith(t, url, nats.Nkey(staticKey, staticKeyPair.Sign), "")
				for _, name := range names[:2] {
					static.refused(t, deletePrefix+name, nil)
					unchanged(name)
					for _, op := range []string{"PAUSE", "RESET"} {
						daemon.refused(t, "$JS.API.CONSUMER."+op+".ENVOY_NOTIFICATIONS."+name, nil)
						unchanged(name)
					}
					scoped, err := jetstream.New(daemon.Conn)
					require.NoError(t, err)
					require.NoError(t, scoped.DeleteConsumer(t.Context(), bus.Stream, name))
					_, err = js.Consumer(t.Context(), bus.Stream, name)
					require.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
				}
				_, err = js.CreateConsumer(t.Context(), bus.Stream, jetstream.ConsumerConfig{
					Durable: own, FilterSubject: "notifications.legion.acme.wake", AckPolicy: jetstream.AckExplicitPolicy,
				})
				require.NoError(t, err)
				controlUser, err := nkeys.FromSeed([]byte(controlSeed))
				require.NoError(t, err)
				defer controlUser.Wipe()
				control := connectWith(t, url, nats.Nkey(controlKey, controlUser.Sign), "")
				widened, err := jetstream.New(control.Conn)
				require.NoError(t, err)
				require.NoError(t, widened.DeleteConsumer(t.Context(), bus.Stream, own))
				_, err = js.Consumer(t.Context(), bus.Stream, own)
				require.ErrorIs(t, err, jetstream.ErrConsumerNotFound, "an injected static allow defeats the deletion refusal")
				names = names[2:]
			}
			for _, name := range names {
				daemon.refused(t, deletePrefix+name, nil)
				unchanged(name)
			}
		})
	}
}

func TestFixedWakeRetirementEndsAtAModeOrBindingChange(t *testing.T) {
	t.Parallel()
	const (
		owner      = "system:serviceaccount:example-ns:retire-daemon"
		mover      = "system:serviceaccount:example-ns:moved-daemon"
		audience   = "envoy-nats"
		deletes    = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."
		own        = "legion-go-ACME-wake-project"
		alternate  = "legion-go-ACME-wake-project%2"
		generation = own + "/0123456789abcdefghijkl"
		wake       = "notifications.legion.acme.wake"
	)
	for _, row := range []struct{ name, next, eligible string }{
		{name: "fixed to fresh mode", next: owner},
		{name: "binding moves to another ServiceAccount", next: mover, eligible: mover},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "first-key")
			provider, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{Name: "first", URL: issuer.URL()}}})
			require.NoError(t, err)
			tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{audience})}}
			keys := testnats.NewCalloutKeys(t)
			adminSeed, adminKey := testnats.User(t)
			server, url := testnats.StartWithCalloutServer(t, keys,
				testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
			admin, err := testnats.ConnectSeed(t, url, adminSeed)
			require.NoError(t, err)
			t.Cleanup(admin.Close)
			testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
			js, err := jetstream.New(admin)
			require.NoError(t, err)
			create := func(on *nats.Conn, name string) {
				t.Helper()
				creator, err := jetstream.New(on)
				require.NoError(t, err)
				_, err = creator.CreateConsumer(t.Context(), bus.Stream, jetstream.ConsumerConfig{
					Durable: name, FilterSubject: wake, AckPolicy: jetstream.AckExplicitPolicy,
				})
				require.NoError(t, err, "create %s", name)
			}
			deleted := func(by *operatorConn, name string) {
				t.Helper()
				scoped, err := jetstream.New(by.Conn)
				require.NoError(t, err)
				require.NoError(t, scoped.DeleteConsumer(t.Context(), bus.Stream, name))
				_, err = js.Consumer(t.Context(), bus.Stream, name)
				require.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
			}
			neither := func(by *operatorConn) {
				t.Helper()
				for _, name := range []string{own, alternate} {
					by.refused(t, deletes+name, nil)
					_, err := js.Consumer(t.Context(), bus.Stream, name)
					require.NoError(t, err, "%s was deleted", name)
				}
			}

			deps := Deps{ServiceToken: tokens.Verify, DaemonProjects: func(account string) ([]string, bool) {
				return []string{"ACME"}, account == owner || account == mover
			}}
			retires := config.FixedWakeRetirement{Project: "ACME", Issuer: "first"}
			replicas := make([]*Service, 2)
			// A replica reads its daemon entries only at its start, as a broker pod reads its environment.
			restart := func(eligible string) {
				t.Helper()
				for i := range replicas {
					if replicas[i] != nil {
						replicas[i].Close()
					}
					settings := serviceSettings(t, url, keys)
					settings.Services = nil
					for _, account := range []string{owner, mover} {
						entry := config.NATSService{Kind: config.NATSDaemon, Account: identity.Account{Kind: kubernetes.Kind, Address: account}, Issuers: []string{"first"}}
						if account == eligible {
							entry.WakeRetirement = retires
						}
						settings.Services = append(settings.Services, entry)
					}
					replicas[i] = startServiceWith(t, settings, deps, Decide)
				}
			}
			readBack := func(eligible string) {
				t.Helper()
				want := map[string]config.FixedWakeRetirement{owner: {}, mover: {}}
				if eligible != "" {
					want[eligible] = retires
				}
				for i, replica := range replicas {
					got := map[string]config.FixedWakeRetirement{}
					for _, entry := range replica.answer.services {
						got[entry.Account.Address] = entry.WakeRetirement
					}
					require.Equal(t, want, got, "replica %d's daemon wake retirement", i)
				}
			}
			connect := func(account, name string) *operatorConn {
				t.Helper()
				claims := issuer.Claims(account, audience)
				claims["exp"] = time.Now().Add(30 * time.Minute).Unix()
				raw := issuer.Mint(t, key, claims)
				return connectWith(t, url, func(opts *nats.Options) error {
					opts.Name = name
					return nats.UserInfo(natscred.ServiceUser, raw)(opts)
				}, natsgrant.InboxPrefix(account))
			}
			open := func(cid uint64) bool {
				t.Helper()
				connz, err := server.Connz()
				require.NoError(t, err)
				for _, conn := range connz.Conns {
					if conn.Cid == cid {
						return true
					}
				}
				return false
			}
			// The callout fixes a connection's permissions at its admission, so only the
			// connection's end takes away a DELETE it was given.
			end := func(conn *operatorConn) {
				t.Helper()
				cid, err := conn.GetClientID()
				require.NoError(t, err)
				require.True(t, open(cid), "the hub does not list connection %d before its end", cid)
				conn.reconnect(t)
				testwait.Eventually(t, "the hub to close the earlier connection", func() bool { return !open(cid) })
			}

			restart(owner)
			earlier := connect(owner, "")
			for _, name := range []string{own, alternate} {
				create(admin, name)
				deleted(earlier, name)
			}

			restart("")
			end(earlier)
			readBack("")
			if row.eligible != "" {
				restart(row.eligible)
				readBack(row.eligible)
			}
			next := connect(row.next, own)
			create(next.Conn, own)
			create(admin, alternate)

			neither(earlier)
			if row.eligible == "" {
				neither(next)
				neither(connect(owner, generation))
				return
			}
			neither(connect(owner, own))
			for _, name := range []string{own, alternate} {
				deleted(next, name)
			}
		})
	}
}

func TestProofFrontierServicePullsAndAcknowledgesItsNamedDispatchDurable(t *testing.T) {
	t.Parallel()
	const (
		audience        = "envoy-nats"
		otherStream     = "PROOF_FRONTIER_OTHER"
		otherSubject    = "example.frontier.other"
		dispatchDurable = "proof-frontier-dispatch-EXAMPLE"
		dispatchFilter  = contracts.DispatchIssueTopicPrefix + "EXAMPLE.>"
		payload         = "inert fixture"
	)
	dispatchSubject := contracts.DispatchIssueSubject("EXAMPLE", "EXAMPLE-1", "comment.created")
	services, err := config.ParseNATSServices("proof-frontier/-/EXAMPLE="+proofFrontierAccount, boot.Settings{})
	require.NoError(t, err)

	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "proof-frontier-test")
	provider, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: issuer.URL()}}})
	require.NoError(t, err)
	tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{audience})}}
	mint := func(t *testing.T, aud string) string {
		t.Helper()
		claims := issuer.Claims(proofFrontierAccount, aud)
		claims["exp"] = time.Now().Add(30 * time.Minute).Unix()
		return issuer.Mint(t, signing, claims)
	}

	calloutKeys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	server, url := testnats.StartWithCalloutServer(t, calloutKeys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: otherStream, Subjects: []string{otherSubject}, Storage: nats.MemoryStorage})
	adminJS, err := jetstream.New(admin)
	require.NoError(t, err)
	provision := func(stream, durable, filter string) jetstream.ConsumerConfig {
		t.Helper()
		consumer, err := adminJS.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{
			Durable: durable, FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy,
		})
		require.NoError(t, err)
		return consumer.CachedInfo().Config
	}
	dispatchConfig := provision(bus.Stream, dispatchDurable, dispatchFilter)
	_, err = adminJS.Publish(t.Context(), dispatchSubject, []byte(payload))
	require.NoError(t, err)
	denied := []struct{ stream, durable, filter string }{
		{bus.Stream, "proof-frontier-status-export", "notifications.example.status-export"},
		{bus.Stream, "proof-frontier-checker-main", "notifications.example.checker-main"},
		{bus.Stream, "proof-frontier-dispatch-OTHER", contracts.DispatchIssueTopicPrefix + "OTHER.>"},
		{bus.Stream, "proof-frontier-dispatch-example", "notifications.example.lowercase"},
		{bus.Stream, "example-third-consumer", "notifications.example.third"},
		{otherStream, dispatchDurable, otherSubject},
	}
	for _, fixture := range denied {
		provision(fixture.stream, fixture.durable, fixture.filter)
	}

	settings := serviceSettings(t, url, calloutKeys)
	settings.Services = services
	startServiceWith(t, settings, Deps{ServiceToken: tokens.Verify}, Decide)
	reader := connectWith(t, url, nats.UserInfo(natscred.ServiceUser, mint(t, audience)), natsgrant.ProofFrontierInbox)
	cid, err := reader.GetClientID()
	require.NoError(t, err)
	require.Equal(t, "proof-frontier/"+proofFrontierAccount, authorizedUser(t, server, cid))
	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	t.Run(dispatchDurable, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		consumer, err := js.Consumer(ctx, bus.Stream, dispatchDurable)
		require.NoError(t, err)
		info := consumer.CachedInfo()
		require.Equal(t, dispatchFilter, info.Config.FilterSubject)
		require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy)
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		msgs := batch.Messages()
		msg, ok := <-msgs
		require.True(t, ok, "no message: %v", batch.Error())
		require.Equal(t, dispatchSubject, msg.Subject())
		require.Equal(t, payload, string(msg.Data()))
		<-msgs
		require.NoError(t, batch.Error())
		require.NoError(t, msg.DoubleAck(ctx))
	})

	t.Run("refused JetStream requests", func(t *testing.T) {
		pull := map[string]int{"batch": 1}
		for _, fixture := range denied {
			name := fixture.stream + "." + fixture.durable
			for _, attempt := range []struct {
				subject string
				body    any
			}{
				{"$JS.API.CONSUMER.INFO." + name, nil},
				{"$JS.API.CONSUMER.MSG.NEXT." + name, pull},
				{"$JS.ACK." + name + ".1.1.1.123.0", nil},
			} {
				t.Run(attempt.subject, func(t *testing.T) {
					t.Parallel()
					reader.refused(t, attempt.subject, attempt.body)
				})
			}
		}
		t.Run("consumer update", func(t *testing.T) {
			dispatchConfig.MaxAckPending++
			reader.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+dispatchDurable,
				map[string]any{"stream_name": bus.Stream, "config": dispatchConfig, "action": "update"})
		})
	})
	t.Run("refused topic publish", func(t *testing.T) {
		require.NoError(t, reader.Publish(dispatchSubject, []byte(payload)))
		require.NoError(t, reader.Flush())
		want := `Permissions Violation for Publish to "` + dispatchSubject + `"`
		testwait.Eventually(t, want, func() bool { return reader.errs.seen(want) })
	})
	t.Run("refused subscriptions", func(t *testing.T) {
		for _, subject := range []string{"_INBOX.>", natsgrant.JSReadInbox + ".other.*", "notifications.>", dispatchSubject} {
			_, err := reader.SubscribeSync(subject)
			require.NoError(t, err)
			require.NoError(t, reader.Flush())
			want := `Permissions Violation for Subscription to "` + subject + `"`
			testwait.Eventually(t, want, func() bool { return reader.errs.seen(want) })
		}
	})
	t.Run("refused token for another audience", func(t *testing.T) {
		_, err := connectWithServiceToken(t, url, mint(t, "other-audience"))
		require.ErrorIs(t, err, nats.ErrAuthorization)
	})
}

func TestAProofFrontierTokenIsTakenFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"of-first":  {account: proofFrontierAccount, issuer: "first", issued: now, expiry: now.Add(time.Hour)},
		"of-second": {account: proofFrontierAccount, issuer: "second", issued: now, expiry: now.Add(time.Hour)},
	})}
	want, err := natsgrant.ProofFrontier([]string{"EXAMPLE", "SECOND"})
	require.NoError(t, err)
	for _, row := range []struct {
		name, entry, taken, refused string
	}{
		{"an entry that names the second issuer", "proof-frontier/-/SECOND,EXAMPLE=" + proofFrontierAccount + "=second", "of-second", "of-first"},
		{"an entry that names no issuer", "proof-frontier/-/SECOND,EXAMPLE=" + proofFrontierAccount, "of-first", "of-second"},
	} {
		t.Run(row.name, func(t *testing.T) {
			services, err := config.ParseNATSServices(row.entry, namedIssuers(t))
			require.NoError(t, err)
			decision, err := Decide(t.Context(), deps, services, serviceRequest(row.taken))
			require.NoError(t, err)
			require.Equal(t, Decision{Name: "proof-frontier/" + proofFrontierAccount, Grant: want, Expires: now.Add(time.Hour)}, decision)
			_, err = Decide(t.Context(), deps, services, serviceRequest(row.refused))
			requireNotListed(t, err, "service not listed: "+proofFrontierAccount)
		})
	}
}
