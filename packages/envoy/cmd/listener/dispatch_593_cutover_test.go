//go:build testhooks && dispatch_593_cutover

package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const dispatch593PublishRoute = "/v1/messages/publish"

const dispatch593Revision = "aa4eb952116edd592e90481a8c79e8a7d04e64ee"

type observedDispatch593Send struct {
	route      string
	send       listenerwire.SendRequest
	publish    listenerwire.PublishRequest
	record     *httptest.ResponseRecorder
	requestErr error
}

type dispatch593IntentSnapshot struct {
	id          string
	key         string
	state       string
	attempt     string
	tries       int
	failure     *string
	nextAttempt *time.Time
	settledAt   *time.Time
	hasClass    bool
}

// TestDispatch593ClasslessSendSurvivesTheListenerSwap runs the released API and
// worker on an empty database, then migrates that database and starts the new
// worker. Both workers authenticate as the same Dispatch principal.
func TestDispatch593ClasslessSendSurvivesTheListenerSwap(t *testing.T) {
	t.Run("direct_send", func(t *testing.T) { dispatch593ListenerSwap(t, false) })
	t.Run("role_publish", func(t *testing.T) { dispatch593ListenerSwap(t, true) })
}

func dispatch593ListenerSwap(t *testing.T, vacantRole bool) {
	t.Helper()
	const recipient = "ses_legacy_cutover"
	const role = "legion-infra-infra-204-reviewer"
	const body = "The released Dispatch API's queued request"
	ctx := testwait.Context(t)
	binary := dispatch593Binary(t)
	rig := newIssuedDispatchRig(t)
	holder := rig.register(t, recipient, "Controller during the listener swap")
	target, route := "session:"+recipient, sendRoute
	if vacantRole {
		withAuditHandoff(t, rig.cold)
		target, route = "role:"+role, dispatch593PublishRoute
	} else {
		rig.claim(t, recipient, "legion-test-controller")
	}
	tokenFile := accountTokenFile(t, rig.issuer.token(t, rigDispatchPrincipal))

	seen := make(chan observedDispatch593Send, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != sendRoute && r.URL.Path != dispatch593PublishRoute {
			rig.listener.ServeHTTP(w, r)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		observed := observedDispatch593Send{route: r.URL.Path, record: httptest.NewRecorder()}
		if r.URL.Path == dispatch593PublishRoute {
			observed.requestErr = json.Unmarshal(data, &observed.publish)
		} else {
			observed.requestErr = json.Unmarshal(data, &observed.send)
		}
		rig.listener.ServeHTTP(observed.record, r)
		select {
		case seen <- observed:
		default:
		}
		for key, values := range observed.record.Header() {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(observed.record.Code)
		_, _ = w.Write(observed.record.Body.Bytes())
	}))
	t.Cleanup(front.Close)

	databaseURL := dispatchstoretest.Empty(t)
	old, oldURL := startDispatch593(t, binary, databaseURL, rig.nats, front.URL, tokenFile)
	database, err := dispatchstore.Open(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(database.Pool.Close)
	var version int64
	require.NoError(t, database.Pool.QueryRow(ctx, `select max(version) from schema_migrations`).Scan(&version))
	require.EqualValues(t, 20261228183200, version, "database must still hold the released schema before the swap")
	legacy := &dispatchRig{database: database, dispatch: &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(oldURL)
	}}}
	issue := legacy.issueKey(t, "Deliberate mail during the swap")
	created := legacy.asHuman(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
		"target": target, "delivery": "aside", "body": body,
	})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	message := decodeRigBody[rigMessage](t, created)
	require.NotEmpty(t, message.ID)
	observed := testwait.Receive(t, "Dispatch 59.3.0 to send its first listener request", seen)
	require.NoError(t, observed.requestErr)
	require.Equal(t, route, observed.route)
	var key string
	if vacantRole {
		require.Equal(t, "dispatch", observed.publish.Source)
		require.Equal(t, contracts.RoleTopicPrefix+role, observed.publish.Topic)
		require.Empty(t, observed.publish.ControllerDelivery)
		require.NotNil(t, observed.publish.DispatchPost)
		require.Equal(t, message.ID, observed.publish.DispatchPost.ID)
		key = observed.publish.IdempotencyKey
	} else {
		require.Equal(t, recipient, observed.send.TargetSession)
		require.Equal(t, "dispatch", observed.send.Source)
		require.Empty(t, observed.send.ControllerDelivery)
		require.False(t, observed.send.SearchIntake)
		key = observed.send.IdempotencyKey
	}
	require.Equal(t, message.ID+":aside", key)

	readIntent := func() dispatch593IntentSnapshot {
		t.Helper()
		var snapshot dispatch593IntentSnapshot
		require.NoError(t, database.Pool.QueryRow(ctx, `
			select i.id::text, i.dedupe_id, i.state, d.state, i.attempt_count, i.last_error, i.next_attempt_at, i.settled_at,
			       to_jsonb(i) ? 'controller_delivery'
			from delivery_intents i join message_deliveries d on d.message_id = i.post_id and d.attempt = i.attempt
			where i.post_id = $1 and i.attempt = 1
		`, message.ID).Scan(&snapshot.id, &snapshot.key, &snapshot.state, &snapshot.attempt, &snapshot.tries,
			&snapshot.failure, &snapshot.nextAttempt, &snapshot.settledAt, &snapshot.hasClass))
		return snapshot
	}
	before := testwait.Until(t, "Dispatch 59.3.0 to record the listener's answer", func() (dispatch593IntentSnapshot, bool) {
		snapshot := readIntent()
		return snapshot, snapshot.tries != 0 || snapshot.settledAt != nil
	})
	t.Logf("Dispatch 59.3.0 listener route=%s status=%d intent=%s attempt=%s post=%s key=%s", observed.route, observed.record.Code, before.state, before.attempt, message.ID, before.key)
	requireDispatchClassRetry(t, "Dispatch 59.3.0's classless "+route, observed.record)
	require.Equal(t, "pending", before.state)
	require.Equal(t, "pending", before.attempt)
	require.Positive(t, before.tries)
	require.NotNil(t, before.failure)
	require.Contains(t, *before.failure, "listener returned 503")
	require.NotNil(t, before.nextAttempt)
	require.Nil(t, before.settledAt)
	require.False(t, before.hasClass)
	require.Equal(t, key, before.key)

	old.Terminate(t)
	old.WaitExit(t, "the old worker stopped before the handoff")
	require.True(t, old.Cmd.ProcessState.Success(), old.Output.String())
	require.Empty(t, rig.heard(t, holder, nil, body)[body])
	if vacantRole {
		assertNothingKept(t, rig.warm.client, role)
		rig.claim(t, recipient, role)
	}
	require.NoError(t, database.Migrate(ctx))
	_, broker, background := dispatchMux(t, database, rig.url, rig.warm.client, nil, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, tokenFile)
	})
	relayIntentsBeside(t, database, broker, background)
	upgraded := testwait.Until(t, "the new worker to settle the original intent", func() (dispatch593IntentSnapshot, bool) {
		snapshot := readIntent()
		return snapshot, snapshot.settledAt != nil
	})
	require.Equal(t, before.id, upgraded.id)
	require.Equal(t, before.key, upgraded.key)
	require.Equal(t, "sent", upgraded.state)
	require.Equal(t, "sent", upgraded.attempt)
	answers := rig.sends.answered()
	require.Len(t, answers, 1)
	require.Equal(t, http.StatusOK, answers[0].status, answers[0].body)
	frames := rig.heard(t, holder, []string{body})
	require.Len(t, frames[body], 1)
	frame := frames[body][0].item
	require.Equal(t, contracts.ControllerDeliveryDeliberate, frame.DispatchDeliveryClass())
	require.Equal(t, contracts.AgentSendDedupeKey(recipient, before.key), frame.DedupeKey)
	t.Logf("new worker delivered original intent %s once with class %s and key %s from %s", upgraded.id, frame.DispatchDeliveryClass(), before.key, route)
}

func dispatch593Binary(t *testing.T) string {
	t.Helper()
	path := os.Getenv("DISPATCH_593_BINARY")
	require.True(t, filepath.IsAbs(path), "DISPATCH_593_BINARY must name the released executable by absolute path")
	build, err := buildinfo.ReadFile(path)
	require.NoError(t, err)
	settings := make(map[string]string, len(build.Settings))
	for _, setting := range build.Settings {
		settings[setting.Key] = setting.Value
	}
	require.Equal(t, dispatch593Revision, settings["vcs.revision"])
	require.Equal(t, "false", settings["vcs.modified"])
	return path
}

func startDispatch593(t *testing.T, binary, database, nats, listener, token string) (*cmdtest.Process, *url.URL) {
	t.Helper()
	home := t.TempDir()
	port := cmdtest.HoldPort(t)
	address, err := url.Parse("http://" + port.Addr)
	require.NoError(t, err)
	child := exec.Command(binary)
	child.Dir = home
	child.Env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + database, "NATS_URLS=" + nats,
		"ENVOY_URL=" + listener, "ENVOY_ACCOUNT_TOKEN_FILE=" + token,
		"DISPATCH_WEB_DIST=" + home, "DISPATCH_AGENT_TOKEN=" + rigAgentToken,
		"DISPATCH_SIGNING_KEY=dispatch593-fixture-signing-key",
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_SERVER_URL=" + address.String(), "DISPATCH_ROLES=api,worker", "GOMAXPROCS=2",
	}
	migration := exec.CommandContext(testwait.Context(t), binary, "migrate")
	migration.Dir, migration.Env = child.Dir, child.Env
	output, err := migration.CombinedOutput()
	require.NoError(t, err, "migrate the database with Dispatch 59.3.0:\n%s", output)
	port.Pass(child, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, fmt.Sprintf("Dispatch 59.3.0 on %s", port.Addr), child)
	process.WaitForOutput(t, `msg="dispatch outbox: took the publisher hold"`)
	return process, address
}
