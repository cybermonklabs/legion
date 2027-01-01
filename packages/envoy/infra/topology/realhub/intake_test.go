//go:build natslive

package realhub_test

import (
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	intakeStream   = "ENVOY_INTAKE_DELIVERIES"
	bodyBucket     = "envoy_intake_bodies"
	bodyStream     = "OBJ_" + bodyBucket
	githubDurable  = "envoy-intake-github"
	slackDurable   = "envoy-intake-slack"
	handledStream  = "KV_envoy_webhook_handled"
	intakeAudience = "https://nats.example.invalid/topology"
	googleWriter   = "topology@example-project.iam.gserviceaccount.com"
	googleReceiver = "receiver@example-project.iam.gserviceaccount.com"
	googleUnlisted = "unlisted@example-project.iam.gserviceaccount.com"
)

func TestGoogleTopologyApplyOnARealHub(t *testing.T) {
	t.Parallel()
	h := newHub(t, binaries{server: bazelBinary(t, "nats-server", *serverPath), infra: bazelBinary(t, "envoy-infra", *infraPath)}, false)
	h.makeReserved(t)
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
	apply := func(token string, extra ...string) result {
		env := append(cleanEnvironment(), googleMetadataSetting(t, token))
		args := []string{"topology", "apply", "--set", "one", "--servers", h.urls[0], "--google-audience", intakeAudience, "--placement-wait", "40s"}
		return runCommand(t, h.bin.infra, append(args, extra...), env, nil)
	}
	admin := h.open(t, user("admin")).conn
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	writes := make(chan *nats.Msg, 64)
	for _, subject := range []string{
		"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>",
		"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>", "$JS.API.CONSUMER.DELETE.>",
	} {
		_, err := admin.ChanSubscribe(subject, writes)
		require.NoError(t, err)
	}
	require.NoError(t, admin.Flush())
	takeWrites := func(t *testing.T) []string {
		t.Helper()
		require.NoError(t, admin.Flush())
		var subjects []string
		for len(writes) > 0 {
			subjects = append(subjects, (<-writes).Subject)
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
			got := apply(row.token, "--webhook-intake")
			got.want(t, 1)
			require.Contains(t, got.stderr, row.refusal)
			noWrites(t)
			for _, stream := range []string{"ENVOY_CI_EVENTS", intakeStream, bodyStream, handledStream} {
				_, err := js.StreamInfo(stream)
				require.ErrorIs(t, err, nats.ErrStreamNotFound)
			}
		})
	}
	made := slices.Concat(reservedConsumerLines(), madeLines())
	apply(writerToken).wantBesideOwed(t, 0, append(firstHeldLines(), made...)...)
	h.settle(t)
	require.Len(t, takeWrites(t), len(made), "watch must see the first apply's writes")
	_, err = js.StreamInfo(handledStream)
	require.ErrorIs(t, err, nats.ErrStreamNotFound)
	apply(writerToken).wantBesideOwed(t, 0, heldLines()...)
	noWrites(t)

	apply(writerToken, "--webhook-intake").wantBesideOwed(t, 0, append(heldLines(), "made stream "+handledStream)...)
	handled := testnats.AwaitStreamCopies(t, js, handledStream, len(h.members))
	require.Equal(t, int64(25<<30), handled.Config.MaxBytes)
	require.Equal(t, 72*time.Hour, handled.Config.MaxAge)
	require.NoError(t, admin.Flush())
	require.Len(t, writes, 1)
	require.Equal(t, "$JS.API.STREAM.CREATE."+handledStream, (<-writes).Subject)
	apply(writerToken, "--webhook-intake").wantBesideOwed(t, 0, heldLines()...)
	noWrites(t)

	const eventSubject = "notifications.ci.example.widgets.workflow_job"
	payload := []byte(`{"action":"completed"}`)
	ack, err := js.Publish(eventSubject, payload, nats.ExpectStream("ENVOY_CI_EVENTS"), nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	stored, err := js.GetMsg(ack.Stream, ack.Sequence, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Equal(t, payload, stored.Data)
	testnats.AwaitStreamCopies(t, js, ack.Stream, len(h.members))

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
	apply(writerToken).wantBesideOwed(t, 0, append(heldLines(), "made stream "+bodyStream)...)
	testnats.AwaitSettledStream(t, js, bodyStream)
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
