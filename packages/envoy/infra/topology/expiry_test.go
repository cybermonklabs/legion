//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const oldMailboxSubject = "notifications.envoy.mailbox.session.legacy.probe"

func retirementInput(t *testing.T, hold string) command.Fixture {
	t.Helper()
	denyInput(t, hold)
	t.Setenv("ENVOY_TOPOLOGY_AUTH_SWITCH", "")
	t.Setenv("ENVOY_TOPOLOGY_STAND_UP", "")
	t.Setenv("ENVOY_TOPOLOGY_SETUP", "")
	t.Setenv("ENVOY_TOPOLOGY_AUTH_CONF_FILE", "")
	return denyFixture(nil)
}

func mailboxArgs() []string {
	return []string{"--fixture-capacity", topology.MailboxStream + "=1048576", "--fixture-msg-size", topology.MailboxStream + "=1048576"}
}

func startRetirementHub(t *testing.T) *commandHub {
	t.Helper()
	h := startHubOn(t, calloutBinary(t), startServer, false)
	_, err := reconcile.Apply(testwait.Context(t), h.adminConn, h.declared(), reconcile.Options{})
	require.NoError(t, err)
	return h
}

func makeRetirementMailbox(t *testing.T, h *commandHub, narrow bool) {
	t.Helper()
	store := rowOf(t, topology.MailboxStream)
	stream := *store.Stream
	stream.MaxBytes, stream.MaxMsgSize = 1<<20, 1<<20
	store.Stream, store.MaxMsgSizeOwed = &stream, nil
	if h.adminConn.ConnectedClusterName() == "" {
		reconcile.CapReplicas([]topology.Store{store}, 1)
	}
	_, err := reconcile.Apply(testwait.Context(t), h.adminConn, []topology.Store{store}, reconcile.Options{Hold: true, BeforeCut: true})
	require.NoError(t, err)
	if narrow {
		narrowRetirementMailbox(t, h)
	}
}

func narrowRetirementMailbox(t *testing.T, h *commandHub) {
	t.Helper()
	h.update(t, topology.MailboxStream, func(stream *nats.StreamConfig) {
		stream.Subjects = []string{"notifications.envoy.mailbox.session.already.>"}
	})
}

func removeRetirementMailbox(t *testing.T, h *commandHub) {
	t.Helper()
	if _, there := h.streamOf(t, topology.MailboxStream); there {
		h.delete(t, topology.MailboxStream)
	}
}

func ownReleaseRetirementInput(t *testing.T, fixture *command.Fixture, setup string) {
	t.Helper()
	render := fixture.ConfigMaps["envoy/envoy-nats-config"].Data["auth.conf"]
	unsetenv(t, "ENVOY_TOPOLOGY_AUTH_CONF")
	t.Setenv("ENVOY_TOPOLOGY_SETUP", setup)
	t.Setenv("ENVOY_TOPOLOGY_DENIED_FAMILIES", "own-release")
	t.Setenv("ENVOY_TOPOLOGY_AUTH_CONF_FILE", writeFile(t, t.TempDir(), "rendered.conf", render))
}

func runRetirementCommand(t *testing.T, h *commandHub, fixture command.Fixture, fake *admissionClock, word string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := fixture.CommandWithClock(testwait.Context(t), h.args(word, mailboxArgs()...), &stdout, &stderr, fake)
	return code, stdout.String(), stderr.String()
}

func TestTopologyApplyWaitsOnlyForNewProtectedCapture(t *testing.T) {
	standalone := startRetirementHub(t)
	cluster := startHub(t, calloutBinary(t), true)
	start := time.Date(2026, time.December, 20, 12, 0, 0, 123456789, time.UTC)
	for _, row := range []struct {
		name, shape, setup string
		cluster            bool
		want               time.Duration
	}{
		{name: "first install", want: 20 * time.Minute},
		{name: "widening", shape: "narrow", want: 20 * time.Minute},
		{name: "two new captures wait once", shape: "two", want: 20 * time.Minute},
		{name: "no new capture", shape: "complete"},
		{name: "held stream adds no capture", shape: "held narrow"},
		{name: "Compose first install", setup: "compose", want: 20 * time.Minute},
		{name: "Compose no new capture", setup: "compose", shape: "complete"},
		{name: "AWS first install", setup: "aws", want: 20 * time.Minute},
		{name: "AWS no new capture", setup: "aws", shape: "complete"},
		{name: "cluster first install", cluster: true, want: 20 * time.Minute},
		{name: "cluster no new capture", cluster: true, shape: "complete"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := standalone
			if row.cluster {
				h = cluster
			}
			removeRetirementMailbox(t, h)
			if row.shape == "two" {
				h.delete(t, topology.Stream)
				t.Cleanup(func() {
					store := rowOf(t, topology.Stream)
					reconcile.CapReplicas([]topology.Store{store}, 1)
					h.makeReserved(t, store)
				})
			}
			hold := "reserved"
			if row.shape == "narrow" || row.shape == "complete" {
				hold = "off"
			}
			if row.shape != "" && row.shape != "two" {
				makeRetirementMailbox(t, h, row.shape != "complete")
			}
			fixture := retirementInput(t, hold)
			if row.setup != "" {
				ownReleaseRetirementInput(t, &fixture, row.setup)
			}
			fake := &admissionClock{Fake: clocktest.New(start)}
			var stdout, stderrOutput bytes.Buffer
			args := mailboxArgs()
			if row.shape == "two" {
				args = append(args, fixtureMsgSizeArgs()...)
			}
			code := fixture.CommandWithClock(testwait.Context(t), h.args("apply", args...), &stdout, &stderrOutput, fake)
			stderr := stderrOutput.String()
			require.Equal(t, 0, code, stderr)
			require.Equal(t, row.want, fake.Now().Sub(start), "retirement must use fifteen minutes of grant life plus five minutes of issued-grant skew")
			if row.want == 0 {
				require.Empty(t, fake.waits)
			} else {
				require.Equal(t, []time.Duration{row.want}, fake.waits, "a run waits at most once, not once per family or stream")
			}
			stream, there := h.streamOf(t, topology.MailboxStream)
			require.True(t, there)
			wantSubjects := []string{"notifications.envoy.mailbox.>"}
			if row.shape == "held narrow" {
				wantSubjects = []string{"notifications.envoy.mailbox.session.already.>"}
			}
			require.Equal(t, wantSubjects, stream.Subjects)
			wantReplicas := 1
			if row.cluster {
				wantReplicas = 3
			}
			require.Equal(t, wantReplicas, stream.Replicas)
			require.Equal(t, 2, fixture.ConfigMaps["envoy/envoy-topology-report"].Writes)
			wantResult := "passed"
			if row.shape == "held narrow" {
				wantResult = "refused"
			}
			require.Equal(t, wantResult, readRecordOf(t, fixture.ConfigMaps["envoy/envoy-topology-report"]).result)
		})
	}
}

func TestTopologyApplyCountsAdmissionTimeTowardGrantRetirement(t *testing.T) {
	h := startRetirementHub(t)
	fixture := retirementInput(t, "reserved")
	dir := t.TempDir()
	token := writeFile(t, dir, "token", unlistedToken)
	start := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	fake := &admissionClock{Fake: clocktest.New(start)}
	fake.onWait = func(_ context.Context, wait int) {
		if wait == 1 {
			writeFile(t, dir, "token", listedToken)
		}
	}
	args := append([]string{"apply", "--servers", h.url, "--token-file", token, "--admit-wait", "1m"}, mailboxArgs()...)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, fixture.CommandWithClock(testwait.Context(t), args, &stdout, &stderr, fake), stderr.String())
	require.Equal(t, []time.Duration{10 * time.Second, 19*time.Minute + 50*time.Second}, fake.waits)
	require.Equal(t, 20*time.Minute, fake.Now().Sub(start))
	_, there := h.streamOf(t, topology.MailboxStream)
	require.True(t, there)
}

func TestTopologyDenyCheckDoesNotWaitForGrantRetirement(t *testing.T) {
	h := startRetirementHub(t)
	fixture := retirementInput(t, "reserved")
	watch := h.watchWrites(t)
	fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
	code, _, stderr := runRetirementCommand(t, h, fixture, fake, "deny-check")
	require.Equal(t, 0, code, stderr)
	require.Empty(t, fake.waits)
	require.Empty(t, watch.take(t))
	require.Zero(t, fixture.ConfigMaps["envoy/envoy-topology-report"].Writes)
	_, there := h.streamOf(t, topology.MailboxStream)
	require.False(t, there)
}

func TestTopologyApplyOwnReleaseRefusalStillAppliesUnprotectedStores(t *testing.T) {
	h := startRetirementHub(t)
	for _, setup := range []string{"compose", "aws"} {
		for _, row := range []struct {
			name, layout, cause string
		}{
			{"unreadable render", "", "no such file or directory"},
			{"undeclared layout", "accounts { EXTRA {} }\n", "accounts.EXTRA"},
		} {
			t.Run(setup+"/"+row.name, func(t *testing.T) {
				removeRetirementMailbox(t, h)
				if _, there := h.streamOf(t, topology.MeasureStream); there {
					h.delete(t, topology.MeasureStream)
				}
				fixture := retirementInput(t, "reserved")
				ownReleaseRetirementInput(t, &fixture, setup)
				path := os.Getenv("ENVOY_TOPOLOGY_AUTH_CONF_FILE")
				if row.layout == "" {
					require.NoError(t, os.Remove(path))
				} else {
					render := fixture.ConfigMaps["envoy/envoy-nats-config"].Data["auth.conf"]
					require.NoError(t, os.WriteFile(path, []byte(render+row.layout), 0o600))
				}
				watch := h.watchWrites(t)
				fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
				code, _, stderr := runRetirementCommand(t, h, fixture, fake, "apply")
				require.Equal(t, 1, code, stderr)
				require.Empty(t, fake.waits, "wholly refused captures need no grant-retirement wait")
				_, there := h.streamOf(t, topology.MailboxStream)
				require.False(t, there, "the refused protected capture was created")
				_, there = h.streamOf(t, topology.MeasureStream)
				require.True(t, there, "refusing a protected capture must not leave an unrelated store unmade: %s", stderr)
				writes := watch.take(t)
				require.Contains(t, writes, "$JS.API.STREAM.CREATE."+topology.MeasureStream)
				require.NotContains(t, writes, "$JS.API.STREAM.CREATE."+topology.MailboxStream)
				require.NotContains(t, writes, "$JS.API.STREAM.UPDATE."+topology.MailboxStream)
				require.Contains(t, stderr, topology.MailboxStream)
				require.Contains(t, stderr, "ENVOY_TOPOLOGY_AUTH_CONF_FILE")
				require.Contains(t, stderr, row.cause)
			})
		}
	}
}

func TestTopologyDenyCheckOwnReleaseIgnoresUnreadableRenderWithoutProtectedAdditions(t *testing.T) {
	h := startRetirementHub(t)
	makeRetirementMailbox(t, h, false)
	h.delete(t, topology.MeasureStream)
	for _, setup := range []string{"compose", "aws"} {
		t.Run(setup, func(t *testing.T) {
			fixture := retirementInput(t, "reserved")
			ownReleaseRetirementInput(t, &fixture, setup)
			require.NoError(t, os.Remove(os.Getenv("ENVOY_TOPOLOGY_AUTH_CONF_FILE")))
			watch := h.watchWrites(t)
			fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
			code, stdout, stderr := runRetirementCommand(t, h, fixture, fake, "deny-check")
			require.Equal(t, 0, code, stderr)
			require.Contains(t, lines(stdout), "the run adds no capture of a protected family")
			require.Empty(t, stderr)
			require.Empty(t, fake.waits)
			require.Empty(t, watch.take(t), "deny-check sent a write")
			require.Zero(t, fixture.ConfigMaps["envoy/envoy-topology-report"].Writes)
			_, there := h.streamOf(t, topology.MeasureStream)
			require.False(t, there, "deny-check created an unrelated store")
		})
	}
}

func TestTopologyOwnReleaseRefusesClusterBeforeAndAfterRetirement(t *testing.T) {
	h := startHub(t, calloutBinary(t), true)
	start := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	for _, setup := range []string{"compose", "aws"} {
		for _, word := range []string{"apply", "deny-check"} {
			t.Run(setup+" own-release "+word, func(t *testing.T) {
				fixture := retirementInput(t, "reserved")
				ownReleaseRetirementInput(t, &fixture, setup)
				watch := h.watchWrites(t)
				fake := &admissionClock{Fake: clocktest.New(start)}
				code, _, stderr := runRetirementCommand(t, h, fixture, fake, word)
				require.Equal(t, 1, code, stderr)
				require.Empty(t, fake.waits)
				require.Empty(t, watch.take(t))
				require.Zero(t, fixture.ConfigMaps["envoy/envoy-topology-report"].Writes)
			})
		}
	}
	t.Run("own-release refuses a cluster reached after retirement", func(t *testing.T) {
		standalone := startRetirementHub(t)
		fixture := retirementInput(t, "reserved")
		ownReleaseRetirementInput(t, &fixture, "compose")
		first, second := testnats.StartProxy(t, standalone.url), testnats.StartProxy(t, h.url)
		second.Cut()
		fake := &admissionClock{Fake: clocktest.New(start)}
		fake.onWait = func(context.Context, int) {
			first.Cut()
			second.Restore()
		}
		watch := h.watchWrites(t)
		args := append([]string{"apply", "--servers", first.URL() + "," + second.URL(), "--token-file", standalone.tokenFile}, mailboxArgs()...)
		var stdout, stderr bytes.Buffer
		require.Equal(t, 1, fixture.CommandWithClock(testwait.Context(t), args, &stdout, &stderr, fake), stderr.String())
		require.Equal(t, []time.Duration{20 * time.Minute}, fake.waits)
		require.Empty(t, watch.take(t))
		require.Zero(t, fixture.ConfigMaps["envoy/envoy-topology-report"].Writes)
		_, there := h.streamOf(t, topology.MailboxStream)
		require.False(t, there)
	})
}

func TestTopologyApplyRereadsAdmissionAfterRetirement(t *testing.T) {
	h := startRetirementHub(t)
	start := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	for _, change := range []string{"token", "ConfigMap", "render", "grant"} {
		t.Run(change, func(t *testing.T) {
			fixture := retirementInput(t, "reserved")
			dir := t.TempDir()
			token := writeFile(t, dir, "token", listedToken)
			seed := writeFile(t, dir, "topology.seed", h.seed)
			if change == "render" {
				ownReleaseRetirementInput(t, &fixture, "compose")
			}
			fake := &admissionClock{Fake: clocktest.New(start)}
			fake.onWait = func(_ context.Context, _ int) {
				switch change {
				case "token":
					writeFile(t, dir, "token", unlistedToken)
				case "ConfigMap":
					fixture.ConfigMaps["envoy/envoy-nats-config"].Data["auth.conf"] = "authorization { users: [\n# unsafe\n{user: unsafe, password: fixture, permissions: {publish: {allow: [\"notifications.envoy.mailbox.>\"]}, subscribe: {allow: [\"_INBOX.>\"]}}}\n] }"
				case "render":
					require.NoError(t, os.WriteFile(os.Getenv("ENVOY_TOPOLOGY_AUTH_CONF_FILE"), nil, 0o600))
				case "grant":
					raw, err := os.ReadFile(h.postCutSeedFile)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(seed, raw, 0o600))
				}
			}
			args := append([]string{"apply", "--servers", h.url, "--token-file", token}, mailboxArgs()...)
			if change == "grant" {
				args = append([]string{"apply", "--servers", h.url, "--seed-file", seed}, mailboxArgs()...)
			}
			watch := h.watchWrites(t)
			var stdout, stderr bytes.Buffer
			require.Equal(t, 1, fixture.CommandWithClock(testwait.Context(t), args, &stdout, &stderr, fake), stderr.String())
			require.Equal(t, []time.Duration{20 * time.Minute}, fake.waits)
			_, there := h.streamOf(t, topology.MailboxStream)
			require.False(t, there, "capture used admission evidence from before the wait")
			require.Empty(t, watch.take(t))
		})
	}
}

func TestTopologyApplyHonorsCancellationDuringGrantRetirement(t *testing.T) {
	h := startRetirementHub(t)
	fixture := retirementInput(t, "reserved")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
	fake.onWait = func(context.Context, int) { cancel() }
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, fixture.CommandWithClock(ctx, h.args("apply", mailboxArgs()...), &stdout, &stderr, fake), stderr.String())
	require.Equal(t, []time.Duration{20 * time.Minute}, fake.waits)
	require.Empty(t, watch.take(t))
	_, there := h.streamOf(t, topology.MailboxStream)
	require.False(t, there)
}

func TestTopologyApplyRechecksCaptureAtWriteBoundary(t *testing.T) {
	h := startRetirementHub(t)
	makeRetirementMailbox(t, h, false)
	fixture := retirementInput(t, "off")
	record := fixture.ConfigMaps["envoy/envoy-topology-report"]
	record.BeforeWrite = func(_ *command.FakeRecord, attempt int) {
		if attempt == 1 {
			narrowRetirementMailbox(t, h)
		}
	}
	fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
	code, _, stderr := runRetirementCommand(t, h, fixture, fake, "apply")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, []time.Duration{20 * time.Minute}, fake.waits)
	stream, there := h.streamOf(t, topology.MailboxStream)
	require.True(t, there)
	require.Equal(t, []string{"notifications.envoy.mailbox.>"}, stream.Subjects)
	require.Equal(t, 2, record.Writes)
	require.Equal(t, "passed", readRecordOf(t, record).result)
}

func startOldGrantHub(t *testing.T) (*commandHub, *testnats.Server, func() (*nats.Conn, <-chan struct{})) {
	t.Helper()
	todaysApply(t)
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminPublic := testnats.User(t)
	configText := fmt.Sprintf("jetstream { max_file_store: %d }\n", int64(testnats.LargeFileStoreLimit)) +
		testnats.CalloutAuthorization(keys, testnats.StaticUser{NKey: adminPublic, Publish: []string{">"}, Subscribe: []string{">"}})
	server, url := testnats.StartConfig(t, configText, []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
	admin, err := testnats.ConnectSeed(t, url, adminSeed, nats.Name("retirement-admin"))
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(dir))
	var oldGranted atomic.Bool
	service, err := natscallout.StartDeciding(testwait.Context(t), natscallout.Settings{
		URLs: []string{url}, SeedFile: dir + "/service.seed", IssuerSeedFile: dir + "/issuer.seed", XKeySeedFile: dir + "/xkey.seed",
	}, natscallout.Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, func(_ context.Context, _ natscallout.Deps, _ []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
		switch request.Password {
		case listedToken:
			return natscallout.Decision{Name: "topology/retirement", Grant: natsgrant.Topology(), Expires: time.Now().Add(time.Minute)}, nil
		case "old-writer-token":
			if !oldGranted.CompareAndSwap(false, true) {
				return natscallout.Decision{}, errors.New("the old broker no longer issues this grant")
			}
			return natscallout.Decision{Name: "old-writer", Grant: natsgrant.Permissions{Publish: []string{oldMailboxSubject}, Subscribe: []string{"_INBOX.>"}}, Expires: time.Now().Add(5 * time.Second)}, nil
		default:
			return natscallout.Decision{}, errors.New("fixture token is not admitted")
		}
	})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testwait.Context(t)))
	h := &commandHub{url: url, adminConn: admin, admin: js, tokenFile: writeFile(t, dir, "topology-token", listedToken)}
	h.makeHeld(t)
	_, err = reconcile.Apply(testwait.Context(t), admin, h.declared(), reconcile.Options{})
	require.NoError(t, err)
	return h, server, func() (*nats.Conn, <-chan struct{}) {
		closed := make(chan struct{})
		conn, err := nats.Connect(url, nats.UserInfo("service", "old-writer-token"), nats.Name("pre-deny-writer"), nats.NoReconnect(), nats.ClosedHandler(func(*nats.Conn) { close(closed) }))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn, closed
	}
}

func TestTopologyApplyRetiresConnectedOldGrantBeforeCaptureStoresAPublish(t *testing.T) {
	for _, shape := range []string{"first reserved creation", "allowed widening"} {
		t.Run(shape, func(t *testing.T) {
			for _, wait := range []bool{false, true} {
				t.Run(fmt.Sprintf("real-expiry=%t", wait), func(t *testing.T) {
					h, server, connectOld := startOldGrantHub(t)
					hold := "reserved"
					if shape == "allowed widening" {
						makeRetirementMailbox(t, h, true)
						hold = "off"
					}
					fixture := retirementInput(t, hold)
					start := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
					old, expired := connectOld()
					require.NoError(t, old.FlushWithContext(testwait.Context(t)))
					require.True(t, old.IsConnected(), "the old grant must already be admitted when apply begins")
					fake := &admissionClock{Fake: clocktest.New(start)}
					fake.onWait = func(_ context.Context, _ int) {
						connections := testwait.Until(t, "the command closes its pre-wait connection", func() (int, bool) {
							found := 0
							for _, connection := range server.Connections(t) {
								if connection.Name == "envoy-infra-topology" {
									found++
									if connection.Stop == nil {
										return found, false
									}
								}
							}
							return found, found > 0
						})
						require.Equal(t, 1, connections)
						stream, there := h.streamOf(t, topology.MailboxStream)
						if shape == "first reserved creation" {
							require.False(t, there, "the capture was created before retirement")
						} else {
							require.Equal(t, []string{"notifications.envoy.mailbox.session.already.>"}, stream.Subjects)
						}
						if wait {
							testwait.Receive(t, "the broker expires the already admitted old grant", expired)
						}
					}
					code, _, stderr := runRetirementCommand(t, h, fixture, fake, "apply")
					require.Equal(t, 0, code, stderr)
					if !wait {
						require.True(t, old.IsConnected(), "the no-wall-wait control must still hold the pre-deny grant")
					}
					publishErr := old.Publish(oldMailboxSubject, []byte("pre-deny writer"))
					if publishErr == nil {
						publishErr = old.FlushWithContext(testwait.Context(t))
					}
					info, err := h.admin.StreamInfo(topology.MailboxStream, nats.Context(testwait.Context(t)))
					require.NoError(t, err)
					if wait {
						require.Zero(t, info.State.Msgs, "an expired pre-deny grant stored a mailbox message")
						require.ErrorIs(t, publishErr, nats.ErrConnectionClosed)
						require.True(t, old.IsClosed(), "retirement ended before the hub expired its old admitted user")
					} else {
						require.NoError(t, publishErr)
						require.EqualValues(t, 1, info.State.Msgs, "the no-wall-wait control must cross the real publish/store boundary")
						stored, err := h.admin.GetMsg(topology.MailboxStream, info.State.LastSeq, nats.Context(testwait.Context(t)))
						require.NoError(t, err)
						require.Equal(t, oldMailboxSubject, stored.Subject)
						require.Equal(t, []byte("pre-deny writer"), stored.Data)
					}
					require.Equal(t, []time.Duration{20 * time.Minute}, fake.waits)
					connections := 0
					for _, connection := range server.Connections(t) {
						if connection.Name == "envoy-infra-topology" {
							connections++
						}
					}
					require.Equal(t, 1+len(fake.waits), connections, "the command must redial after retirement")
				})
			}
		})
	}
}
