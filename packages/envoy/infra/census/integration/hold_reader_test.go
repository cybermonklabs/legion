//go:build censusautomation

package integration_test

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsholdwire"
	"github.com/sjawhar/envoy/testpool"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

type holdAnswer struct {
	status int
	body   []byte
	err    error
}

type observedHoldHandler struct {
	handler http.Handler
	mutate  func(map[string]json.RawMessage)
	mu      sync.Mutex
	answers []holdAnswer
}

func (h *observedHoldHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	recorder := httptest.NewRecorder()
	h.handler.ServeHTTP(recorder, r)
	body := bytes.Clone(recorder.Body.Bytes())
	var mutationErr error
	if h.mutate != nil && recorder.Code == http.StatusOK {
		var fields map[string]json.RawMessage
		if mutationErr = json.Unmarshal(body, &fields); mutationErr == nil {
			h.mutate(fields)
			body, mutationErr = json.Marshal(fields)
		}
	}
	h.mu.Lock()
	h.answers = append(h.answers, holdAnswer{status: recorder.Code, body: bytes.Clone(recorder.Body.Bytes()), err: mutationErr})
	h.mu.Unlock()
	if mutationErr != nil {
		http.Error(w, "fixture could not alter the real handler response", http.StatusInternalServerError)
		return
	}
	for name, values := range recorder.Header() {
		w.Header()[name] = slices.Clone(values)
	}
	w.WriteHeader(recorder.Code)
	_, _ = w.Write(body)
}

func (h *observedHoldHandler) responses() []holdAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.answers)
}

func integrationCLI(t *testing.T, flags ...string) string {
	t.Helper()
	require.NotEmpty(t, os.Getenv("ENVOY_TEST_BINARIES"), "this integration requires declared prebuilt CLI runfiles, not a runtime build")
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: "../../cmd/envoy-infra", Flags: flags})
}

func TestStartConsumesVerifiedHoldHandler(t *testing.T) {
	tagged := integrationCLI(t, "-tags", "hubruletest")
	untagged := integrationCLI(t)
	require.NotEmpty(t, os.Getenv(storetest.DatabaseURLEnv), "the real-handler integration requires its isolated PostgreSQL service; a skipped database test is not evidence")
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	pool, err := testpool.NewPool(testwait.Context(t), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	schema := parsed.Query().Get("search_path")
	require.NotEmpty(t, schema)
	table := pgx.Identifier{schema, "nats_hold"}.Sanitize()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	issuer := oidctest.New(t)
	tokenKey := issuer.PublishKey(t, "census-reader")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	require.NoError(t, err)
	const audience = "https://broker.example/census"
	const reader = "census-reader@example.iam.gserviceaccount.com"
	provider, err := google.New(google.Config{Issuer: issuer.URL(), Keys: keys, Audience: audience})
	require.NoError(t, err)
	verifier := provider.CallerVerifier([]string{audience})
	require.NotNil(t, verifier)

	for _, tc := range []struct {
		name         string
		noRow        bool
		holdRead     bool
		age          time.Duration
		claims       func(map[string]any)
		badSignature bool
		mutate       func(map[string]json.RawMessage)
		recentClock  bool
		untagged     bool
		wantReason   string
		wantStatus   int
		wantReads    int
		wantJobs     int
	}{
		{name: "released row yields the observed reading", age: 2 * time.Hour, holdRead: true, wantStatus: http.StatusOK, wantReads: 2, wantJobs: 1},
		{name: "no row without callout reads yields a reading", noRow: true, wantStatus: http.StatusNotFound, wantReads: 2, wantJobs: 1},
		{name: "no row with callout reads yields no reading", noRow: true, holdRead: true, wantReason: "hold_unreadable", wantStatus: http.StatusNotFound, wantReads: 1},
		{name: "unlisted verified Google reader yields no reading", age: 2 * time.Hour, claims: func(claims map[string]any) { claims["email"] = "foreign-reader@example.iam.gserviceaccount.com" }, wantReason: "hold_unreadable", wantStatus: http.StatusForbidden, wantReads: 1},
		{name: "wrong token audience yields no reading", age: 2 * time.Hour, claims: func(claims map[string]any) { claims["aud"] = "https://another.example" }, wantReason: "hold_unreadable", wantStatus: http.StatusForbidden, wantReads: 1},
		{name: "unverified Google email yields no reading", age: 2 * time.Hour, claims: func(claims map[string]any) { claims["email_verified"] = false }, wantReason: "hold_unreadable", wantStatus: http.StatusForbidden, wantReads: 1},
		{name: "unverified stored signature yields no reading", age: 2 * time.Hour, badSignature: true, wantReason: "hold_unreadable", wantStatus: http.StatusConflict, wantReads: 1},
		{name: "database release thirty seconds old yields no reading", age: 30 * time.Second, wantReason: "hold_recent_release", wantStatus: http.StatusOK, wantReads: 1},
		{name: "future stored release yields no reading", age: -10 * time.Minute, wantReason: "hold_unreadable", wantStatus: http.StatusOK, wantReads: 1},
		{name: "fixture database clock overrides local release age", age: 2 * time.Hour, recentClock: true, wantReason: "hold_recent_release", wantStatus: http.StatusOK, wantReads: 1},
		{name: "missing handler clock yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { delete(fields, "now") }, wantReason: "hold_unreadable", wantStatus: http.StatusOK, wantReads: 1},
		{name: "malformed handler clock yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["now"] = json.RawMessage(`"not-a-time"`) }, wantReason: "hold_unreadable", wantStatus: http.StatusOK, wantReads: 1},
		{name: "handler-only clock field rename yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["database_now"] = fields["now"]; delete(fields, "now") }, wantReason: "hold_unreadable", wantStatus: http.StatusOK, wantReads: 1},
		{name: "inconsistent handler effective phase yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["effective_phase"] = json.RawMessage(`"held"`) }, wantReason: "hold_unreadable", wantStatus: http.StatusOK, wantReads: 1},
		{name: "malformed handler effective timestamp yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["effective_at"] = json.RawMessage(`"not-a-time"`) }, wantReason: "hold_unreadable", wantStatus: http.StatusOK, wantReads: 1},
		{name: "release CLI ignores synthetic marked build environment", age: 2 * time.Hour, untagged: true, wantReason: "server_build", wantStatus: http.StatusOK, wantReads: 2, wantJobs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(testwait.Context(t), "delete from "+table)
			require.NoError(t, err)
			var storedAt, signedAt time.Time
			var signature string
			if !tc.noRow {
				require.NoError(t, pool.QueryRow(testwait.Context(t), "select now()").Scan(&signedAt))
				signedAt = signedAt.UTC().Truncate(time.Microsecond)
				signature, err = signedrecord.Sign(private, signedrecord.HoldRow(7, "released", "previous-hold", signedAt))
				require.NoError(t, err)
				if tc.badSignature {
					signature = "unverified-signature"
				}
				err = pool.QueryRow(testwait.Context(t), "insert into "+table+` (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
					values (1, 7, 'released', 'previous-hold', 'ordinary release', now() - ($1::bigint * interval '1 microsecond'), 'operator', $2, $3) returning updated_at`, tc.age.Microseconds(), signedAt, signature).Scan(&storedAt)
				require.NoError(t, err)
			}

			fixture, err := censusfixturetest.New(t.TempDir())
			require.NoError(t, err)
			t.Cleanup(fixture.Close)
			fixture.BrokerAudience = audience
			require.Equal(t, reader, fixture.ReaderServiceAccount)
			claims := issuer.Claims("1234567890", audience)
			claims["email"], claims["email_verified"] = reader, true
			claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(50*time.Minute).Unix()
			if tc.claims != nil {
				tc.claims(claims)
			}
			token := issuer.Mint(t, tokenKey, claims)
			fixture.SetIDToken(token)
			connections := json.RawMessage(fmt.Sprintf(`[{"cid":"9007199254740993","state":"open","authorizedUser":"daemon/system:serviceaccount:example:daemon","class":"auth-service","kind":"daemon","user":"","lang":"go","type":"CLIENT","start":%q,"stop":"","reason":""}]`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)))
			require.NoError(t, fixture.SetConnectionsJSON(connections))

			mux := http.NewServeMux()
			api.Register(mux, api.Deps{Callers: []identity.CallerVerifier{verifier}, NATSHold: api.NATSHold{
				Store: natshold.Store{Pool: pool, Schema: schema}, Keys: []ed25519.PublicKey{public},
				Readers: []identity.Account{{Kind: google.Kind, Address: reader}}, ReaderToken: verifier.VerifyCaller, HoldRead: tc.holdRead,
			}})
			mutation := tc.mutate
			if tc.recentClock {
				mutation = func(fields map[string]json.RawMessage) {
					fields["now"] = json.RawMessage(strconv.Quote(storedAt.Add(30 * time.Second).UTC().Format(time.RFC3339Nano)))
				}
			}
			handler := &observedHoldHandler{handler: mux, mutate: mutation}
			broker := httptest.NewServer(handler)
			t.Cleanup(broker.Close)
			before := databaseNow(t, pool)
			binary := tagged
			if tc.untagged {
				binary = untagged
			}
			envelope, stdout, stderr := readCensus(t, binary, fixture, broker.URL)
			after := databaseNow(t, pool)
			require.NotContains(t, stdout+stderr, token)
			if tc.wantReason == "" {
				require.Equal(t, "null", string(envelope["reason"]), "consumer refused real handler response: %s", stdout)
				require.NotEqual(t, "null", string(envelope["reading"]))
				requireObservedConnection(t, envelope["reading"])
			} else {
				require.Equal(t, "null", string(envelope["reading"]), "unsafe handler answer produced a reading: %s", stdout)
				var reason struct{ Code, Message string }
				require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
				require.Equal(t, tc.wantReason, reason.Code)
				require.NotEmpty(t, reason.Message)
			}
			require.Equal(t, censusfixturetest.Effects{Jobs: tc.wantJobs, Mints: tc.wantReads, Deletes: tc.wantJobs}, fixture.Effects())
			answers := handler.responses()
			require.Len(t, answers, tc.wantReads)
			for _, answer := range answers {
				require.NoError(t, answer.err)
				require.Equal(t, tc.wantStatus, answer.status, "%s", answer.body)
				if answer.status == http.StatusOK {
					requireReleasedWire(t, answer.body, storedAt, signedAt, signature, before, after)
				} else if answer.status == http.StatusNotFound {
					var fields map[string]json.RawMessage
					require.NoError(t, json.Unmarshal(answer.body, &fields))
					require.Equal(t, `"no_row"`, string(fields["error"]))
					require.Equal(t, strconv.FormatBool(tc.holdRead), string(fields["hold_read"]))
					var decoded natsholdwire.NoRow
					require.NoError(t, json.Unmarshal(answer.body, &decoded))
					require.NotNil(t, decoded.HoldRead)
					require.Equal(t, tc.holdRead, *decoded.HoldRead)
				} else {
					var fields map[string]json.RawMessage
					require.NoError(t, json.Unmarshal(answer.body, &fields))
					require.NotContains(t, fields, "gen")
					require.NotContains(t, fields, "current")
				}
			}
		})
	}
}

func databaseNow(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	require.NoError(t, pool.QueryRow(testwait.Context(t), "select now()").Scan(&now))
	return now
}

func requireReleasedWire(t *testing.T, body []byte, updatedAt, signedAt time.Time, signature string, before, after time.Time) {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &fields))
	require.ElementsMatch(t, []string{"gen", "phase", "hold_id", "reason", "updated_at", "updated_by", "signed_at", "sig", "now", "effective_phase", "effective_reason", "effective_at"}, slices.Collect(maps.Keys(fields)))
	require.Equal(t, "7", string(fields["gen"]))
	require.Equal(t, `"released"`, string(fields["phase"]))
	require.Equal(t, `"previous-hold"`, string(fields["hold_id"]))
	require.Equal(t, `"ordinary release"`, string(fields["reason"]))
	require.Equal(t, `"operator"`, string(fields["updated_by"]))
	require.Equal(t, `"released"`, string(fields["effective_phase"]))
	require.Equal(t, `""`, string(fields["effective_reason"]))
	require.Equal(t, string(fields["updated_at"]), string(fields["effective_at"]))
	var decoded natsholdwire.Read
	require.NoError(t, json.Unmarshal(body, &decoded))
	require.EqualValues(t, 7, decoded.Gen)
	require.Equal(t, "released", decoded.Row.Phase)
	require.Equal(t, "released", decoded.Effective.Phase)
	require.Equal(t, updatedAt.UTC().Format(time.RFC3339Nano), decoded.UpdatedAt)
	require.Equal(t, signedAt.UTC().Format(time.RFC3339Nano), decoded.SignedAt)
	require.Equal(t, signature, decoded.Sig)
	now, err := time.Parse(time.RFC3339Nano, decoded.Now)
	require.NoError(t, err)
	require.False(t, now.Before(before), "handler clock %s precedes DB bracket %s", now, before)
	require.False(t, now.After(after), "handler clock %s follows DB bracket %s", now, after)
}

func readCensus(t *testing.T, binary string, fixture *censusfixturetest.Fixture, brokerURL string) (map[string]json.RawMessage, string, string) {
	t.Helper()
	command := exec.CommandContext(testwait.Context(t), binary, "census", "read",
		"--kubeconfig", fixture.KubeconfigFile, "--hub-namespace", "hub", "--census-namespace", "census", "--statefulset", "hub",
		"--broker-url", brokerURL, "--credentials-file", fixture.CredentialsFile, "--reader-service-account", fixture.ReaderServiceAccount,
		"--broker-audience", fixture.BrokerAudience, "--run-id", "9007199254740993", "--attempt", "2", "--commit", strings.Repeat("a", 40))
	command.Env = childEnvironment(fixture.Env())
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	require.NoError(t, command.Run(), "stdout %s\nstderr %s", stdout.String(), stderr.String())
	decoder := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	var envelope map[string]json.RawMessage
	require.NoError(t, decoder.Decode(&envelope), "%s", stdout.String())
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF)
	require.ElementsMatch(t, []string{"schemaVersion", "runId", "attempt", "commit", "reading", "reason"}, slices.Collect(maps.Keys(envelope)))
	require.Equal(t, "1", string(envelope["schemaVersion"]))
	require.Equal(t, `"9007199254740993"`, string(envelope["runId"]))
	require.Equal(t, `"2"`, string(envelope["attempt"]))
	require.Equal(t, strconv.Quote(strings.Repeat("a", 40)), string(envelope["commit"]))
	require.Equal(t, 1, bytes.Count(stdout.Bytes(), []byte("\n")))
	require.NotEqual(t, string(envelope["reading"]) == "null", string(envelope["reason"]) == "null")
	return envelope, stdout.String(), stderr.String()
}

func requireObservedConnection(t *testing.T, encoded json.RawMessage) {
	t.Helper()
	var transport struct{ Encoding, Data string }
	require.NoError(t, json.Unmarshal(encoded, &transport))
	require.Equal(t, "gzip+base64", transport.Encoding)
	compressed, err := base64.StdEncoding.DecodeString(transport.Data)
	require.NoError(t, err)
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	require.NoError(t, err)
	payload, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	var reading struct {
		Servers []struct {
			Name, ID    string
			Connections []struct{ CID, State, AuthorizedUser, Class, Kind, User, Lang, Type string }
		}
	}
	require.NoError(t, json.Unmarshal(payload, &reading))
	require.Len(t, reading.Servers, 1)
	server := reading.Servers[0]
	require.Equal(t, "hub-2", server.Name)
	require.Equal(t, "SERVER2", server.ID)
	require.Len(t, server.Connections, 1)
	connection := server.Connections[0]
	require.Equal(t, "9007199254740993", connection.CID)
	require.Equal(t, "open", connection.State)
	require.Equal(t, "daemon/system:serviceaccount:example:daemon", connection.AuthorizedUser)
	require.Equal(t, "auth-service", connection.Class)
	require.Equal(t, "daemon", connection.Kind)
	require.Empty(t, connection.User)
	require.Equal(t, "go", connection.Lang)
	require.Equal(t, "CLIENT", connection.Type)
}

func childEnvironment(overrides []string) []string {
	environment := make(map[string]string)
	for _, entries := range [][]string{os.Environ(), overrides} {
		for _, entry := range entries {
			key, value, found := strings.Cut(entry, "=")
			if found {
				environment[key] = value
			}
		}
	}
	keys := slices.Sorted(maps.Keys(environment))
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, fmt.Sprintf("%s=%s", key, environment[key]))
	}
	return result
}
