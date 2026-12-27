//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	testListenerFloorMarker      = "listener-protocol@1"
	testListenerAboveFloorMarker = "listener-protocol@2"
	testListenerBelowFloorMarker = "listener-protocol@0"
	testListenerFloorLabel       = "listener_protocol_floor"
	testNonListenerFloorLabel    = "non_listener_protocol_floor"
	testListenerFloorReason      = "listener protocol floor: connection must name listener-protocol@1 or newer"
	testNonListenerFloorReason   = "non-listener protocol floor: connection names a marker below listener-protocol@1"
)

func startFloorHub(t *testing.T, keys testnats.CalloutKeys, private bool, static ...testnats.StaticUser) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys, static...)
	cfg := testnats.CalloutConfig(keys, static...)
	if private {
		cfg += fmt.Sprintf("\nserver_tags: [%q]\n", natsgrant.PrivateProjectsServerTag)
	}
	server.Restart(t, withDebug(cfg))
	return server, url
}

func allKindServices(now time.Time) ([]config.NATSService, map[string]platformToken, map[config.NATSServiceKind]config.NATSService) {
	kinds := config.NATSServiceKinds()
	services := make([]config.NATSService, 0, len(kinds))
	tokens := make(map[string]platformToken, len(kinds))
	byKind := make(map[config.NATSServiceKind]config.NATSService, len(kinds))
	for _, kind := range kinds {
		account := "system:serviceaccount:example-ns:floor-" + string(kind)
		entry := config.NATSService{
			Kind:    kind,
			Account: inCluster(account),
		}
		switch kind {
		case config.NATSDispatch, config.NATSListener, config.NATSWebhookListener:
			entry.MachineID = "example-" + string(kind)
			entry.AllProjects = true
		case config.NATSEdgeListener:
			entry.MachineID = "example-edge"
			entry.Projects = []string{"PRIV"}
		case config.NATSProofFrontier:
			entry.Projects = []string{"EXAMPLE"}
		default:
			entry.AllProjects = true
		}
		services = append(services, entry)
		byKind[kind] = entry
		tokens["token-"+string(kind)] = platformToken{account: account, issued: now, expiry: now.Add(time.Hour)}
	}
	return services, tokens, byKind
}

func connectNamedService(t *testing.T, url, user, token, name string) (*nats.Conn, error) {
	t.Helper()
	options := []nats.Option{
		nats.UserInfo(user, token),
		nats.Timeout(10 * time.Second),
		nats.NoReconnect(),
	}
	if name != "" {
		options = append(options, nats.Name(name))
	}
	nc, err := nats.Connect(url, options...)
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

func connectNamedSession(t *testing.T, url string, s *session, name string) (*nats.Conn, error) {
	t.Helper()
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(s.key, s.token, string(nonce))
		return []byte(proof), err
	}
	options := []nats.Option{
		nats.UserJWT(func() (string, error) { return "-", nil }, sign),
		nats.Token(s.token),
		nats.Timeout(10 * time.Second),
		nats.NoReconnect(),
	}
	if name != "" {
		options = append(options, nats.Name(name))
	}
	nc, err := nats.Connect(url, options...)
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

func TestListenerFloorOnRealHubs(t *testing.T) {
	t.Parallel()
	const (
		oldCommit    = "legion@1111111111111111111111111111111111111111"
		branchCommit = "legion@2222222222222222222222222222222222222222"
		baseCommit   = "legion@aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		laterCommit  = "legion@bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	listenerKinds := []config.NATSServiceKind{
		config.NATSListener,
		config.NATSWebhookListener,
		config.NATSEdgeListener,
	}

	for _, hubRow := range []struct {
		name    string
		private bool
	}{
		{"hub with privateProjects", true},
		{"hub without privateProjects", false},
	} {
		t.Run(hubRow.name, func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			var staticUsers []testnats.StaticUser
			var staticListenerSeed string
			if !hubRow.private {
				seed, pub := testnats.User(t)
				staticListenerSeed = seed
				grant := natsgrant.Listener("static-listener")
				staticUsers = append(staticUsers, testnats.StaticUser{
					NKey:      pub,
					Publish:   grant.Publish,
					Subscribe: grant.Subscribe,
				})
			}
			server, url := startFloorHub(t, keys, hubRow.private, staticUsers...)

			now := time.Now().Truncate(time.Second)
			services, tokens, byKind := allKindServices(now)
			sess := newSession(t, "ses_floor", 15*time.Minute)
			chIssuer, chIssuerPublic := newIssuer(t)
			chJWT, _ := clickHouseJWT(t, chIssuer, now, now.Add(24*time.Hour))

			registry := metrics.New()
			settings := serviceSettings(t, url, keys)
			settings.Services = services
			startServiceWith(t, settings, Deps{
				Introspect:       introspector(sess),
				ServiceToken:     serviceTokens(tokens),
				ClickHouseIssuer: chIssuerPublic,
				Metrics:          NewMetrics(registry),
			}, Decide)

			requireRefused := func(t *testing.T, label, otherLabel, wantReason string, connect func() (*nats.Conn, error)) {
				t.Helper()
				beforeLog := len(server.Log())
				beforeLabel := refusedFor(t, registry, label)
				beforeOther := refusedFor(t, registry, otherLabel)
				nc, err := connect()
				if err == nil {
					nc.Close()
				}
				require.ErrorIs(t, err, nats.ErrAuthorization, "connection was admitted, want refusal %s", label)
				testwait.Until(t, "decision metric "+label+" to increment", func() (int, bool) {
					got := refusedFor(t, registry, label)
					return got, got == beforeLabel+1
				})
				require.Equal(t, beforeOther, refusedFor(t, registry, otherLabel), "other floor refusal label %s changed unexpectedly", otherLabel)
				read := testwait.Until(t, "the hub to log the refusal reason", func() (int, bool) {
					since := server.Log()[beforeLog:]
					return hubReadRefusalsIn(since, wantReason), hubReadRefusalsIn(since, "") > 0
				})
				require.Equal(t, 1, read, "hub logged %q, want reason %q", hubReadLinesIn(server.Log()[beforeLog:]), wantReason)
			}

			anchor, err := connectNamedService(t, url, natscred.ServiceUser, "token-"+string(config.NATSListener),
				"envoy-listener anchor "+testListenerFloorMarker+" "+baseCommit)
			require.NoError(t, err, "marked listener anchor must be admitted")

			for _, kind := range listenerKinds {
				entry := byKind[kind]
				token := "token-" + string(kind)

				for _, bad := range []struct {
					desc string
					name string
				}{
					{"empty name", ""},
					{"older unmarked build", "envoy-listener pod-1 " + oldCommit},
					{"hand-built unmarked branch", "envoy-listener pod-1 " + branchCommit},
					{"below-floor marker", "envoy-listener pod-1 " + testListenerBelowFloorMarker + " " + baseCommit},
					{"malformed marker", "envoy-listener pod-1 listener-protocol@bad " + baseCommit},
					{"duplicate markers", "envoy-listener pod-1 " + testListenerBelowFloorMarker + " " + testListenerFloorMarker},
					{"control character in name", "envoy-listener pod-1\t" + testListenerFloorMarker},
					{"UTF-8 replacement rune in name", "envoy-listener \ufffd " + testListenerFloorMarker},
				} {
					t.Run(string(kind)+"/refuses/"+bad.desc, func(t *testing.T) {
						requireRefused(t, testListenerFloorLabel, testNonListenerFloorLabel, testListenerFloorReason, func() (*nats.Conn, error) {
							return connectNamedService(t, url, entry.User(), token, bad.name)
						})
					})
				}

				for _, good := range []struct {
					desc string
					name string
				}{
					{"marked base commit", "envoy-listener pod-1 " + testListenerFloorMarker + " " + baseCommit},
					{"marked later commit", "envoy-listener pod-1 " + testListenerFloorMarker + " " + laterCommit},
					{"marked higher protocol version", "envoy-listener pod-1 " + testListenerAboveFloorMarker + " " + laterCommit},
					{"marked without build", "envoy-listener pod-1 " + testListenerFloorMarker},
					{"marked with build and privacy-required", "envoy-listener pod-1 " + testListenerFloorMarker + " " + baseCommit + bus.PrivacyRequiredSuffix},
					{"marked without build and privacy-required", "envoy-listener pod-1 " + testListenerFloorMarker + bus.PrivacyRequiredSuffix},
				} {
					t.Run(string(kind)+"/admits/"+good.desc, func(t *testing.T) {
						nc, err := connectNamedService(t, url, entry.User(), token, good.name)
						require.NoError(t, err, "%s %q was refused", kind, good.name)
						nc.Close()
					})
				}
			}

			for _, kind := range config.NATSServiceKinds() {
				if slices.Contains(listenerKinds, kind) {
					continue
				}
				entry := byKind[kind]
				token := "token-" + string(kind)
				t.Run("unmarked/"+string(kind), func(t *testing.T) {
					nc, err := connectNamedService(t, url, entry.User(), token, "")
					require.NoError(t, err, "unmarked %s with empty name was refused", kind)
					nc.Close()
					nc, err = connectNamedService(t, url, entry.User(), token, string(kind)+" "+baseCommit)
					require.NoError(t, err, "unmarked %s with build was refused", kind)
					nc.Close()
				})
			}

			t.Run("unmarked/session", func(t *testing.T) {
				nc, err := connectNamedSession(t, url, sess, "omp-ses_floor "+baseCommit)
				require.NoError(t, err, "unmarked session was refused")
				nc.Close()
			})

			t.Run("unmarked/clickhouse", func(t *testing.T) {
				nc, err := connectNamedService(t, url, natscred.ClickHouseUser, chJWT, "clickhouse "+baseCommit)
				require.NoError(t, err, "unmarked clickhouse was refused")
				nc.Close()
			})

			t.Run("below-floor/dispatch-probe", func(t *testing.T) {
				requireRefused(t, testNonListenerFloorLabel, testListenerFloorLabel, testNonListenerFloorReason, func() (*nats.Conn, error) {
					return connectNamedService(t, url, natscred.ServiceUser, "token-"+string(config.NATSDispatch),
						"dispatch-floor-probe "+testListenerBelowFloorMarker+" "+baseCommit)
				})
				requireRefused(t, testNonListenerFloorLabel, testListenerFloorLabel, testNonListenerFloorReason, func() (*nats.Conn, error) {
					return connectNamedService(t, url, natscred.ServiceUser, "token-"+string(config.NATSDispatch),
						"dispatch-floor-probe "+testListenerBelowFloorMarker)
				})
			})

			t.Run("at-floor/dispatch", func(t *testing.T) {
				nc, err := connectNamedService(t, url, natscred.ServiceUser, "token-"+string(config.NATSDispatch),
					"dispatch "+testListenerFloorMarker+" "+baseCommit)
				require.NoError(t, err, "dispatch with at-floor marker was refused")
				nc.Close()
			})

			for _, row := range []struct {
				desc string
				name string
			}{
				{"malformed marker", "dispatch listener-protocol@bad " + baseCommit},
				{"repeated markers", "dispatch " + testListenerBelowFloorMarker + " " + testListenerFloorMarker + " " + baseCommit},
				{"control character", "dispatch\t" + testListenerBelowFloorMarker + " " + baseCommit},
				{"replacement rune", "dispatch \ufffd " + testListenerBelowFloorMarker + " " + baseCommit},
			} {
				t.Run("unreadable/dispatch/"+row.desc, func(t *testing.T) {
					beforeListener := refusedFor(t, registry, testListenerFloorLabel)
					beforeNonListener := refusedFor(t, registry, testNonListenerFloorLabel)
					nc, err := connectNamedService(t, url, natscred.ServiceUser, "token-"+string(config.NATSDispatch), row.name)
					require.NoError(t, err, "dispatch with %s was refused", row.desc)
					nc.Close()
					require.Equal(t, beforeListener, refusedFor(t, registry, testListenerFloorLabel))
					require.Equal(t, beforeNonListener, refusedFor(t, registry, testNonListenerFloorLabel))
				})
			}

			t.Run("below-floor/daemon", func(t *testing.T) {
				requireRefused(t, testNonListenerFloorLabel, testListenerFloorLabel, testNonListenerFloorReason, func() (*nats.Conn, error) {
					return connectNamedService(t, url, natscred.ServiceUser, "token-"+string(config.NATSDaemon),
						"legion-daemon "+testListenerBelowFloorMarker)
				})
			})

			t.Run("below-floor/session", func(t *testing.T) {
				requireRefused(t, testNonListenerFloorLabel, testListenerFloorLabel, testNonListenerFloorReason, func() (*nats.Conn, error) {
					return connectNamedSession(t, url, sess, "omp-ses_floor "+testListenerBelowFloorMarker)
				})
			})

			t.Run("below-floor/clickhouse", func(t *testing.T) {
				requireRefused(t, testNonListenerFloorLabel, testListenerFloorLabel, testNonListenerFloorReason, func() (*nats.Conn, error) {
					return connectNamedService(t, url, natscred.ClickHouseUser, chJWT, "clickhouse "+testListenerBelowFloorMarker)
				})
			})

			if !hubRow.private {
				t.Run("static-user-listener", func(t *testing.T) {
					beforeListener := refusedFor(t, registry, testListenerFloorLabel)
					beforeNonListener := refusedFor(t, registry, testNonListenerFloorLabel)
					nc, err := testnats.ConnectSeed(t, url, staticListenerSeed, nats.Name("envoy-listener legacy "+oldCommit))
					require.NoError(t, err, "static-user listener must connect without passing the callout")
					require.NoError(t, nc.FlushWithContext(testnats.Context(t)))
					nc.Close()
					require.Equal(t, beforeListener, refusedFor(t, registry, testListenerFloorLabel))
					require.Equal(t, beforeNonListener, refusedFor(t, registry, testNonListenerFloorLabel))
				})
			}

			require.True(t, anchor.IsConnected(), "admitted anchor listener lost its connection during refusals")
			require.NoError(t, anchor.FlushWithContext(testnats.Context(t)), "admitted anchor listener stopped serving after refusals")
		})
	}
}

func TestCalloutRequestCarriesConnectionNameAndServerTags(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{true, false} {
		t.Run(fmt.Sprintf("privateProjects=%t", private), func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			_, url := startFloorHub(t, keys, private)
			now := time.Now()
			services, tokens, _ := allKindServices(now)
			requests := make(chan Request, 1)
			settings := serviceSettings(t, url, keys)
			settings.Services = services
			startServiceWith(t, settings, Deps{ServiceToken: serviceTokens(tokens)}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
				requests <- req
				return Decide(ctx, deps, services, req)
			})
			const name = "envoy-listener plumbing listener-protocol@1 legion@aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa privacy-required"
			nc, err := connectNamedService(t, url, natscred.ServiceUser, "token-"+string(config.NATSListener), name)
			require.NoError(t, err)
			defer nc.Close()
			req := testwait.Receive(t, "the marked listener's authorization request", requests)
			require.Equal(t, name, req.Name)
			if private {
				require.Equal(t, []string{natsgrant.PrivateProjectsServerTag}, req.ServerTags)
			} else {
				require.Empty(t, req.ServerTags)
			}
		})
	}
}
