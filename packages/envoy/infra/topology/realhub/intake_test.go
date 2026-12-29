//go:build natslive

package realhub_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	platformidentity "github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	intakeStream   = "ENVOY_INTAKE_DELIVERIES"
	bodyBucket     = "envoy_intake_bodies"
	bodyStream     = "OBJ_" + bodyBucket
	githubDurable  = "envoy-intake-github"
	slackDurable   = "envoy-intake-slack"
	intakeAudience = "https://nats.example.invalid/topology"
	googleWriter   = "topology@example-project.iam.gserviceaccount.com"
	googleReceiver = "receiver@example-project.iam.gserviceaccount.com"
	googleUnlisted = "unlisted@example-project.iam.gserviceaccount.com"
)

func TestGoogleTopologyApplyAndReceiverOnARealHub(t *testing.T) {
	t.Parallel()
	h := newHub(t, binaries{server: bazelBinary(t, "nats-server", *serverPath), infra: bazelBinary(t, "envoy-infra", *infraPath)}, false)
	receiver := bazelBinary(t, "envoy-intake-receiver", *receiverPath)
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "platform-key")
	otherSigning := oidctest.NewKey(t, "platform-key")
	keys, err := oidc.NewKeys(t.Context(), issuer.URL())
	require.NoError(t, err)
	provider, err := google.New(google.Config{Issuer: issuer.URL(), Keys: keys})
	require.NoError(t, err)
	tokens := natscallout.PlatformTokens{Verifiers: []platformidentity.CallerVerifier{provider.CallerVerifier([]string{intakeAudience})}}
	services, err := config.ParseNATSServices("topology/-/*=google:"+googleWriter+" intake-receiver/-/*=google:"+googleReceiver, boot.Settings{})
	require.NoError(t, err)
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"fixture-listener"})
	require.NoError(t, err)
	callout, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: h.urls[:1], SeedFile: filepath.Join(h.keys, "service.seed"),
		IssuerSeedFile: filepath.Join(h.keys, "issuer.seed"), XKeySeedFile: filepath.Join(h.keys, "xkey.seed"), Services: services,
		Protected: protected,
	}, natscallout.Deps{ServiceToken: tokens.Verify, Log: slog.Default()})
	require.NoError(t, err)
	t.Cleanup(callout.Close)
	require.NoError(t, callout.Ready(testwait.Context(t)))

	mint := func(email, audience string, key *oidctest.Key) string {
		claims := issuer.Claims("123456789012345678901", audience)
		claims["email"], claims["email_verified"] = email, true
		claims["exp"] = time.Now().Add(30 * time.Minute).Unix()
		return issuer.Mint(t, key, claims)
	}
	writerToken := mint(googleWriter, intakeAudience, signing)
	receiverToken := mint(googleReceiver, intakeAudience, signing)
	apply := func(token string) result {
		env := append(cleanEnvironment(), googleMetadataSetting(t, token))
		args := []string{"topology", "apply", "--servers", h.urls[0], "--google-audience", intakeAudience, "--placement-wait", "40s"}
		return runCommand(t, h.bin.infra, args, env, nil)
	}
	admin := h.open(t, user("admin")).conn
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	writes := make(chan *nats.Msg, 64)
	for _, subject := range []string{"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>"} {
		_, err := admin.ChanSubscribe(subject, writes)
		require.NoError(t, err)
	}
	require.NoError(t, admin.Flush())
	const probe = "$JS.API.STREAM.CREATE." + topology.CIEventsStream
	takeWrites := func(t *testing.T) []string {
		t.Helper()
		require.NoError(t, admin.Flush())
		var subjects []string
		for len(writes) > 0 {
			if msg := <-writes; msg.Subject != probe || json.Valid(msg.Data) {
				subjects = append(subjects, msg.Subject)
			}
		}
		return subjects
	}
	noWrites := func(t *testing.T) {
		t.Helper()
		require.Empty(t, takeWrites(t))
	}
	for _, row := range []struct{ name, token, refusal string }{
		{"unlisted identity", mint(googleUnlisted, intakeAudience, signing), "Authorization Violation"},
		{"wrong audience", mint(googleWriter, "https://wrong.example.invalid", signing), "Authorization Violation"},
		{"invalid signature", mint(googleWriter, intakeAudience, otherSigning), "Authorization Violation"},
		{"receiver grant", receiverToken, "Permissions Violation"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := apply(row.token)
			got.want(t, 1)
			require.Contains(t, got.stderr, row.refusal)
			noWrites(t)
			for _, stream := range []string{intakeStream, bodyStream} {
				_, err := js.StreamInfo(stream)
				require.ErrorIs(t, err, nats.ErrStreamNotFound)
			}
		})
	}
	apply(writerToken).wantWithheld(t, madeLines()...)
	h.settle(t)
	require.Len(t, takeWrites(t), len(madeLines()), "watch must see the first apply's writes")
	apply(writerToken).wantWithheld(t)
	noWrites(t)

	applied, err := js.StreamInfo(bodyStream)
	require.NoError(t, err)
	require.Equal(t, []string{"$O.envoy_intake_bodies.C.>", "$O.envoy_intake_bodies.M.>"}, applied.Config.Subjects)
	require.Equal(t, nats.DiscardNew, applied.Config.Discard)
	require.True(t, applied.Config.AllowRollup)
	require.True(t, applied.Config.AllowDirect)
	require.NoError(t, js.DeleteStream(bodyStream))
	_, err = js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: bodyBucket, Storage: nats.FileStorage, Replicas: 3, MaxBytes: topology.IntakeBodiesBytes})
	require.NoError(t, err)
	clientMade, err := js.StreamInfo(bodyStream)
	require.NoError(t, err)
	appliedConfig := applied.Config
	appliedConfig.Metadata = maps.Clone(applied.Config.Metadata)
	delete(appliedConfig.Metadata, topology.VersionMetadataKey)
	delete(appliedConfig.Metadata, topology.InputsMetadataKey)
	require.Regexp(t, "^[0-9a-f]{32}$", appliedConfig.Metadata[topology.StreamIDMetadataKey], "the identity apply gives a stream it makes")
	delete(appliedConfig.Metadata, topology.StreamIDMetadataKey)
	require.Equal(t, clientMade.Config, appliedConfig)
	require.NoError(t, js.DeleteStream(bodyStream))
	apply(writerToken).wantWithheld(t, "made stream "+bodyStream)
	testnats.AwaitSettledStream(t, js, bodyStream)

	t.Run("receiver sees clean topology and stores a large body", func(t *testing.T) {
		public, obs := startIntakeReceiver(t, receiver, h.urls[0], receiverToken)
		require.NotContains(t, scrapeMetrics(t, obs), "envoy_intake_store_differences_total{")
		large := bytes.Repeat([]byte("x"), 600<<10)
		request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "topology-body", large, nil)
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, response.StatusCode, "%s", answer)
		messages := intaketest.Take(t, js, delivery.GitHub, 1)
		require.Len(t, messages, 1)
		conn, err := nats.Connect(h.urls[0], nats.UserInfo(natscred.ServiceUser, receiverToken), nats.CustomInboxPrefix("_INBOX_envoy._intake_receiver"))
		require.NoError(t, err)
		defer conn.Close()
		receiverJS, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		objects, err := js.ObjectStore(bodyBucket)
		require.NoError(t, err)
		got, err := delivery.Read(testwait.Context(t), messages[0], objects)
		require.NoError(t, err)
		require.NotEmpty(t, got.Object)
		require.Equal(t, large, got.Body)
		stream, err := js.StreamInfo(bodyStream)
		require.NoError(t, err)
		require.Greater(t, stream.State.Msgs, uint64(2))
		var fromReceiverGrant []byte
		for seq := stream.State.FirstSeq; seq <= stream.State.LastSeq; seq++ {
			chunk, err := receiverJS.GetMsg(bodyStream, seq)
			require.NoError(t, err)
			if strings.HasPrefix(chunk.Subject, "$O."+bodyBucket+".C.") {
				fromReceiverGrant = append(fromReceiverGrant, chunk.Data...)
			}
		}
		require.Equal(t, large, fromReceiverGrant)
	})

	t.Run("receiver counts a changed durable and refuses an absent durable", func(t *testing.T) {
		info, err := js.ConsumerInfo(intakeStream, slackDurable)
		require.NoError(t, err)
		changed := info.Config
		changed.MaxAckPending--
		_, err = js.UpdateConsumer(intakeStream, &changed)
		require.NoError(t, err)
		testwait.Until(t, "the changed acknowledgement bound to be readable", func() (int, bool) {
			held, err := js.ConsumerInfo(intakeStream, slackDurable)
			if err != nil {
				return 0, false
			}
			return held.Config.MaxAckPending, held.Config.MaxAckPending == changed.MaxAckPending
		})
		t.Run("changed", func(t *testing.T) {
			_, obs := startIntakeReceiver(t, receiver, h.urls[0], receiverToken)
			require.Contains(t, scrapeMetrics(t, obs), `envoy_intake_store_differences_total{store="envoy-intake-slack",setting="max_ack_pending"} 1`)
		})
		require.NoError(t, js.DeleteConsumer(intakeStream, slackDurable))
		testwait.Until(t, "every member to drop the deleted durable "+slackDurable, func() (string, bool) {
			for i := range h.monitors {
				held, err := h.consumersHeld(i, intakeStream)
				if err != nil || slices.Contains(held, slackDurable) {
					return fmt.Sprintf("member n%d holds %v, %v", i+1, held, err), false
				}
			}
			return "no member holds it", true
		})
		host, ports, err := testport.LoopbackPorts(2)
		require.NoError(t, err)
		public, obs := net.JoinHostPort(host, strconv.Itoa(ports[0])), net.JoinHostPort(host, strconv.Itoa(ports[1]))
		got := runCommand(t, receiver, nil, receiverEnvironment(t, h.urls[0], receiverToken, public, obs), nil)
		got.want(t, 1)
		require.Contains(t, got.stderr, "envoy-intake-slack is absent")
		_, err = js.ConsumerInfo(intakeStream, slackDurable)
		require.ErrorIs(t, err, nats.ErrConsumerNotFound)
	})
}

func googleMetadataSetting(t *testing.T, token string) string {
	t.Helper()
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" ||
			r.Header.Get("Metadata-Flavor") != "Google" || r.URL.Query().Get("audience") != intakeAudience || r.URL.Query().Get("format") != "full" {
			http.Error(w, "wrong Google metadata request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		_, _ = io.WriteString(w, token)
	}))
	t.Cleanup(metadata.Close)
	return "GCE_METADATA_HOST=" + strings.TrimPrefix(metadata.URL, "http://")
}

func receiverEnvironment(t *testing.T, server, token, public, observations string) []string {
	t.Helper()
	return []string{
		googleMetadataSetting(t, token), "NATS_URLS=" + server, "NATS_SERVICE_GOOGLE_AUDIENCE=" + intakeAudience,
		"ENVOY_GITHUB_WEBHOOK_SECRET=" + intaketest.GitHubSecret, "ENVOY_SLACK_SIGNING_SECRET=" + intaketest.SlackSecret,
		"ENVOY_INTAKE_LISTEN=" + public, "ENVOY_INTAKE_METRICS_LISTEN=" + observations,
	}
}

func startIntakeReceiver(t *testing.T, binary, server, token string) (public, obs string) {
	t.Helper()
	require.NoError(t, testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		public, obs = net.JoinHostPort(host, strconv.Itoa(ports[0])), net.JoinHostPort(host, strconv.Itoa(ports[1]))
		cmd := exec.Command(binary)
		cmd.Env = receiverEnvironment(t, server, token, public, obs)
		proc := cmdtest.Start(t, "intake receiver", cmd)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("receiver output:\n%s", proc.Output.String())
			}
		})
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+obs+"/readyz", nil)
		if err != nil {
			return err
		}
		return testwait.Until(t, "receiver to report ready or exit", func() (error, bool) {
			select {
			case <-proc.Exited:
				return fmt.Errorf("receiver exited: %s", proc.Output.String()), true
			default:
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				return nil, false
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			return nil, response.StatusCode == http.StatusOK
		})
	}))
	return "http://" + public, "http://" + obs
}

func scrapeMetrics(t *testing.T, base string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+"/metrics", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return string(raw)
}
