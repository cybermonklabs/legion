package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const daemonAccount = "system:serviceaccount:example-ns:example-daemon"

type armedAtCall struct {
	fake    *clocktest.Fake
	mu      sync.Mutex
	decided []time.Time
}

func (a *armedAtCall) record() {
	if a.fake == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.decided = a.fake.Armed()
}

func (a *armedAtCall) lastDecision() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.decided
}

type introspection struct {
	armedAtCall
	broker *ciphertokentest.TradeBroker
}

func (i *introspection) introspect(ctx context.Context, token string) (oauthwire.Introspection, error) {
	i.record()
	return i.broker.Introspect(ctx, token)
}

func platformToken(account string, at time.Time, life time.Duration) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": at.Unix(), "exp": at.Add(life).Unix()}) + ".unsigned"
}

type serviceTokens struct{ armedAtCall }

func (s *serviceTokens) read(ctx context.Context, raw string) (identity.Caller, error) {
	s.record()
	return serviceToken(ctx, raw)
}

func serviceToken(_ context.Context, raw string) (identity.Caller, error) {
	parts := strings.Split(raw, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return identity.Caller{}, err
	}
	var claims struct {
		Sub      string
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return identity.Caller{}, err
	}
	account, err := config.ParseAccount("the platform token", claims.Sub, claims.Sub)
	if err != nil {
		return identity.Caller{}, err
	}
	return identity.Caller{Account: account, IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
}

func TestNatsprobeSaysWhatTheHubAnswered(t *testing.T) {
	at := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	fake := clocktest.New(at)
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	stub := ciphertokentest.NewTradeBroker(t, fake)
	introspections := &introspection{armedAtCall{fake: fake}, stub}
	tokens := &serviceTokens{armedAtCall{fake: fake}}
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	services, err := config.ParseNATSServices("daemon/-/*="+daemonAccount, boot.Settings{})
	require.NoError(t, err)
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"fixture-listener"})
	require.NoError(t, err)
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services,
		Protected: protected,
	}, natscallout.Deps{Introspect: introspections.introspect, ServiceToken: tokens.read, Now: fake.Now, Clock: fake, Log: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testwait.Context(t)))

	environment := map[string]string{
		cipherclient.BrokerURLVar:        stub.Server.URL,
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: write("pod-token", "pod-token"),
		cipherclient.SessionVar:          "ses_a",
	}
	getenv := func(name string) string { return environment[name] }
	serviceFile := write("service-token", platformToken(daemonAccount, at, time.Hour))
	const wait = time.Second
	for _, row := range []struct {
		name    string
		args    []string
		exit    int
		output  []string
		decided func() []time.Time
	}{
		{"a session's own channel", []string{"--subscribe", "notifications.envoy.deliver.ses_a"}, exitServed,
			[]string{"connected as session/ses_a", "served notifications.envoy.deliver.ses_a"}, introspections.lastDecision},
		{"another session's channel", []string{"--subscribe", "notifications.envoy.deliver.ses_b"}, exitRefused,
			[]string{"connected as session/ses_a", `refused: Permissions Violation for Subscription to "notifications.envoy.deliver.ses_b"`}, nil},
		{"no credential", []string{"--no-credential", "--subscribe", "notifications.envoy.deliver.ses_a"}, exitNotAdmitted,
			[]string{"not admitted: Authorization Violation"}, nil},
		{"a service's grant", []string{"--service-token-file", serviceFile, "--subscribe", "_INBOX.probe"}, exitServed,
			[]string{"connected as service " + daemonAccount, "served _INBOX.probe"}, tokens.lastDecision},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, variant := range []struct {
				name   string
				hooked bool
				delay  time.Duration
			}{{"with the flush hook", true, wait}, {"with no hook", false, wait}, {"at the flush reply", false, 0}} {
				hooked := variant.hooked
				t.Run(variant.name, func(t *testing.T) {
					// Distinct start times expose a budget armed from the service's start.
					// Keep the whole suite below the live hub's authorization window.
					fake.Advance(100 * time.Millisecond)
					start := fake.Now()
					probeFake := clocktest.New(start)
					flushedErr := make(chan error, 1)
					var flushed func(error)
					if hooked {
						flushed = func(err error) { flushedErr <- err }
					}
					var stdout, stderr bytes.Buffer
					done := make(chan int, 1)
					go func() {
						done <- run(probeFake, flushed, append([]string{"--servers", url, "--wait", variant.delay.String()}, row.args...), getenv, &stdout, &stderr)
					}()
					exit, exited := 0, false
					if row.exit == exitServed && variant.delay > 0 {
						waitAt := start.Add(wait)
						testwait.Until(t, "the probe's --wait armed for "+waitAt.Format(time.RFC3339Nano)+", or its exit", func() (string, bool) {
							select {
							case exit = <-done:
								exited = true
								return "the probe exited", true
							default:
							}
							armed := probeFake.Armed()
							return fmt.Sprintf("the probe fake holds timers due at %v", armed), slices.ContainsFunc(armed, waitAt.Equal)
						})
						if !exited {
							if hooked {
								require.NoError(t, testwait.Receive(t, "the probe's flush of its subscribe", flushedErr),
									"the connection had recorded an error when its subscribe was flushed")
							}
							probeFake.Set(waitAt)
						}
					}
					if !exited {
						exit = testwait.Receive(t, "the probe's exit", done)
					}
					require.Equal(t, row.exit, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
					if row.exit != exitServed || variant.delay == 0 {
						require.Equal(t, start, probeFake.Now(), "the probe's clock moved, so the answer may have come at the wait's end")
					}
					for _, line := range row.output {
						require.Contains(t, stdout.String(), line)
					}
					require.NotContains(t, stdout.String()+stderr.String(), "tok-")
					if row.decided != nil {
						budget := start.Add(1500 * time.Millisecond)
						require.True(t, slices.ContainsFunc(row.decided(), budget.Equal),
							"the auth service's clock held %v during the decision, want the request's budget armed at %s", row.decided(), budget)
					}
				})
			}
		})
	}
}

func TestNatsprobeNamesTheCredentialsAHubWithNoAuthServiceTakes(t *testing.T) {
	_, url := testnats.Start(t)
	stub := ciphertokentest.NewTradeBroker(t, clock.Real())
	pod := filepath.Join(t.TempDir(), "pod-token")
	require.NoError(t, os.WriteFile(pod, []byte("pod-token"), 0o600))
	environment := map[string]string{
		cipherclient.BrokerURLVar:        stub.Server.URL,
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: pod,
		cipherclient.SessionVar:          "ses_a",
	}
	var stdout, stderr bytes.Buffer
	exit := run(clock.Real(), nil, []string{"--servers", url, "--wait", "1s", "--subscribe", "notifications.envoy.deliver.ses_a"},
		func(name string) string { return environment[name] }, &stdout, &stderr)
	require.Equal(t, exitFailed, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	require.Empty(t, stdout.String(), "the probe reported an answer of a hub it never sent a CONNECT")
	require.Contains(t, stderr.String(), "the NATS server sent no nonce to sign, so it runs no auth service and takes no session's broker token")
	require.Contains(t, stderr.String(), "name the credential it does take: --no-credential, --service-token-file or --service-google-audience")
	require.NotContains(t, stderr.String(), "tok-")
}

func TestAnUnreachableHubIsNoRefusal(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exit := run(clock.Real(), nil, []string{"--servers", "nats://" + testport.Refused(t), "--wait", "1s", "--no-credential",
		"--subscribe", "notifications.envoy.deliver.ses_a"}, func(string) string { return "" }, &stdout, &stderr)
	require.Equal(t, exitFailed, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	require.Empty(t, stdout.String(), "the probe reported an answer of a hub it never reached")
	require.Contains(t, stderr.String(), "natsprobe: connect: ")
}

func TestAnUnreachableHubsErrorPrintsNoPieceOfASplitCredential(t *testing.T) {
	const digits = "8472915603918274"
	split := "nats://127.0.0.1:" + digits + ",nats://madeUpProbeTail@" + "127.0.0.1:99999"
	for range 10 {
		var stdout, stderr bytes.Buffer
		exit := run(clock.Real(), nil, []string{"--servers", split, "--wait", "1s", "--no-credential",
			"--subscribe", "notifications.envoy.deliver.ses_a"}, func(string) string { return "" }, &stdout, &stderr)
		printed := stdout.String() + stderr.String()
		for i := 0; i+10 <= len(digits); i++ {
			require.NotContains(t, printed, digits[i:i+10], "the probe prints a run of the made-up password")
		}
		assert.Equal(t, exitFailed, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		assert.Contains(t, stderr.String(), "natsprobe: connect: the server's address is no host and port the system can dial (tried the 2 servers --servers names)")
	}
}

func TestTheProbeRefusesAServerURLItCannotReadPrintingNoneOfIt(t *testing.T) {
	const madeUp = "madeUpProbePassword"
	var stdout, stderr bytes.Buffer
	exit := run(clock.Real(), nil, []string{"--servers", "nats://" + testport.Refused(t) + ",nats://legion:" + madeUp + "/rest@127.0.0.1:1", "--wait", "1s", "--no-credential",
		"--subscribe", "notifications.envoy.deliver.ses_a"}, func(string) string { return "" }, &stdout, &stderr)
	require.Equal(t, exitUsage, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "natsprobe: --servers: NATS server URL 2 of 2 cannot be read")
	require.NotContains(t, stderr.String(), madeUp, "the refusal quotes the password")
}

func TestTheProbeRefusesAWebsocketListsLaterURLAfterAnEmptyEntry(t *testing.T) {
	const madeUp = "madeUpProbeQueryToken0123"
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	var stdout, stderr bytes.Buffer
	exit := run(clock.Real(), nil, []string{"--servers", ",ws://127.0.0.1:1," + listener.Addr().String() + "/%25zz?token=" + madeUp, "--wait", "1s", "--no-credential",
		"--subscribe", "notifications.envoy.deliver.ses_a"}, func(string) string { return "" }, &stdout, &stderr)
	require.Equal(t, exitUsage, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	require.Contains(t, stderr.String(), "natsprobe: --servers: NATS server URL 3 of 3 cannot be read: its path does not parse once decoded")
	require.NotContains(t, stderr.String(), madeUp, "the refusal quotes the token")
}

// The runbook's read of a stored controller feed receipt: the topology service's login
// (natsgrant.Topology), the one operator login with that read, reads it by its subject and by its
// sequence through the auth service. The JetStream reader (natsgrant.JSRead), which a Legion pod
// signs in with, and the measurement login, which reads other stored messages, are refused the same
// read, and the topology login is refused a delete of the receipt and a purge of the stream, which
// leave it stored.
func TestNatsprobeReadsAStoredReceiptAsTheTopologyLogin(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminPublic := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminPublic, Publish: []string{">"}, Subscribe: []string{">"}})
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	const (
		readerAccount  = "system:serviceaccount:example-ns:envoy-topology"
		jsreadAccount  = "system:serviceaccount:example-ns:example-reader"
		measureAccount = "system:serviceaccount:example-ns:example-measure"
	)
	services, err := config.ParseNATSServices("topology/-/*="+readerAccount+" jsread/-/*="+jsreadAccount+" measure/-/*="+measureAccount, boot.Settings{})
	require.NoError(t, err)
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"fixture-listener"})
	require.NoError(t, err)
	stub := ciphertokentest.NewTradeBroker(t, clock.Real())
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services,
		Protected: protected,
	}, natscallout.Deps{Introspect: stub.Introspect, ServiceToken: serviceToken, Now: time.Now, Clock: clock.Real(), Log: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testwait.Context(t)))

	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	var receipts nats.StreamConfig
	for _, store := range topology.Declared() {
		if store.Name() == topology.ControllerFeedReceiptsStream {
			receipts = *store.Stream
		}
	}
	require.Equal(t, topology.ControllerFeedReceiptsStream, receipts.Name, "topology declares the receipts stream")
	receipts.Replicas = 1
	_, err = js.AddStream(&receipts)
	require.NoError(t, err)
	receipt, body := topology.ControllerFeedReceiptPrefix+"example-feed", `{"feed":"example-feed"}`
	stored, err := js.Publish(receipt, []byte(body))
	require.NoError(t, err)

	now := time.Now()
	reader := []string{"--service-token-file", write("reader-token", platformToken(readerAccount, now, time.Hour)), "--inbox-prefix", natsgrant.TopologyInbox}
	jsread := []string{"--service-token-file", write("jsread-token", platformToken(jsreadAccount, now, time.Hour)), "--inbox-prefix", natsgrant.JSReadInbox}
	measure := []string{"--service-token-file", write("measure-token", platformToken(measureAccount, now, time.Hour)), "--inbox-prefix", natsgrant.MeasureInbox}
	get := "$JS.API.STREAM.MSG.GET." + topology.ControllerFeedReceiptsStream
	probe := func(t *testing.T, args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		exit := run(clock.Real(), nil, append([]string{"--servers", url, "--wait", "10s"}, args...), func(string) string { return "" }, &stdout, &stderr)
		require.NotContains(t, stdout.String()+stderr.String(), ".unsigned", "the probe prints its token")
		return exit, stdout.String() + stderr.String()
	}
	for _, row := range []struct{ name, data string }{
		{"by its subject", `{"last_by_subj":"` + receipt + `"}`},
		{"by its sequence", fmt.Sprintf(`{"seq":%d}`, stored.Sequence)},
	} {
		t.Run("the topology login reads the receipt "+row.name, func(t *testing.T) {
			exit, out := probe(t, append(slices.Clone(reader), "--request", get, "--data", row.data)...)
			require.Equal(t, exitServed, exit, out)
			require.Contains(t, out, "connected as service "+readerAccount)
			prefix := "reply to " + get + ": "
			at := strings.Index(out, prefix)
			require.GreaterOrEqual(t, at, 0, out)
			line, _, _ := strings.Cut(out[at+len(prefix):], "\n")
			var answer struct {
				Message *struct {
					Subject string `json:"subject"`
					Seq     uint64 `json:"seq"`
					Data    []byte `json:"data"`
				} `json:"message"`
			}
			require.NoError(t, json.Unmarshal([]byte(line), &answer), line)
			require.NotNil(t, answer.Message, line)
			require.Equal(t, receipt, answer.Message.Subject)
			require.Equal(t, stored.Sequence, answer.Message.Seq)
			require.Equal(t, body, string(answer.Message.Data))
		})
	}
	t.Run("the topology login's read of a receipt that is not stored exits with the error", func(t *testing.T) {
		exit, out := probe(t, append(slices.Clone(reader), "--request", get, "--data", `{"last_by_subj":"`+topology.ControllerFeedReceiptPrefix+`absent-feed"}`)...)
		require.Equal(t, exitErrorReply, exit, out)
		require.Contains(t, out, "answered with an error: 404 (")
	})
	t.Run("the topology login without its inbox prefix is refused the inbox and sends no request", func(t *testing.T) {
		heard, err := admin.SubscribeSync("_INBOX.>")
		require.NoError(t, err)
		t.Cleanup(func() { _ = heard.Unsubscribe() })
		require.NoError(t, admin.Flush())
		bare := []string{"--service-token-file", write("reader-token-bare", platformToken(readerAccount, now, time.Hour))}
		exit, out := probe(t, append(bare, "--request", get, "--data", `{"last_by_subj":"`+receipt+`"}`)...)
		require.Equal(t, exitRefused, exit, out)
		require.Contains(t, out, "refused: Permissions Violation for Subscription to ")
		reply, err := heard.NextMsg(2 * time.Second)
		require.ErrorIs(t, err, nats.ErrTimeout, "the request went out after the hub refused its inbox, and its answer went to %v", reply)
	})
	for _, row := range []struct {
		name, account string
		login         []string
	}{
		{"the JetStream reader", jsreadAccount, jsread},
		{"control: the measurement login", measureAccount, measure},
	} {
		t.Run(row.name+", without the read, is refused it", func(t *testing.T) {
			exit, out := probe(t, append(slices.Clone(row.login), "--request", get, "--data", `{"last_by_subj":"`+receipt+`"}`)...)
			require.Equal(t, exitRefused, exit, out)
			require.Contains(t, out, "connected as service "+row.account)
			require.Contains(t, out, `refused: Permissions Violation for Publish to "`+get+`"`)
		})
	}
	for _, row := range []struct{ name, subject, data string }{
		{"a delete of the receipt", "$JS.API.STREAM.MSG.DELETE." + topology.ControllerFeedReceiptsStream, fmt.Sprintf(`{"seq":%d}`, stored.Sequence)},
		{"a purge of the stream", "$JS.API.STREAM.PURGE." + topology.ControllerFeedReceiptsStream, `{"filter":"` + receipt + `"}`},
	} {
		t.Run("the topology login is refused "+row.name, func(t *testing.T) {
			exit, out := probe(t, append(slices.Clone(reader), "--request", row.subject, "--data", row.data)...)
			require.Equal(t, exitRefused, exit, out)
			require.Contains(t, out, `refused: Permissions Violation for Publish to "`+row.subject+`"`)
		})
	}
	kept, err := js.GetLastMsg(topology.ControllerFeedReceiptsStream, receipt)
	require.NoError(t, err, "the receipt is stored after the refused delete and purge")
	assert.Equal(t, body, string(kept.Data))
}
