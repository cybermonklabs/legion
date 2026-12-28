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
	iamcredentials "google.golang.org/api/iamcredentials/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/signedrecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	readerAudience    = "https://broker.example/census"
	reader            = "census-reader@example.iam.gserviceaccount.com"
	natsAudience      = "envoy-nats"
	operatorNamespace = "operators"
	operatorName      = "envoy-operator"
	runID             = "9007199254740993"
	attempt           = "2"
)

var commit = strings.Repeat("a", 40)

var t0 = time.Now().UTC()

type holdAnswer struct {
	status         int
	body           []byte
	err            error
	requestVersion []string
	ack            []string
}

type observedHoldHandler struct {
	handler http.Handler
	mutate  func(map[string]json.RawMessage)
	mu      sync.Mutex
	answers []holdAnswer
	rewrite func(int, *httptest.ResponseRecorder)
}

func (h *observedHoldHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	recorder := httptest.NewRecorder()
	h.handler.ServeHTTP(recorder, r)
	ack := slices.Clone(recorder.Header().Values(natsholdwire.SnapshotHeader))
	body := bytes.Clone(recorder.Body.Bytes())
	productionBody := bytes.Clone(body)
	productionStatus := recorder.Code
	var mutationErr error
	if h.mutate != nil && recorder.Code == http.StatusOK {
		var fields map[string]json.RawMessage
		if mutationErr = json.Unmarshal(body, &fields); mutationErr == nil {
			h.mutate(fields)
			body, mutationErr = json.Marshal(fields)
		}
	}
	h.mu.Lock()
	read := len(h.answers) + 1
	h.mu.Unlock()
	if h.rewrite != nil {
		h.rewrite(read, recorder)
		body = bytes.Clone(recorder.Body.Bytes())
	}
	h.mu.Lock()
	h.answers = append(h.answers, holdAnswer{status: productionStatus, body: productionBody, err: mutationErr, requestVersion: slices.Clone(r.Header.Values(natsholdwire.SnapshotHeader)), ack: ack})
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
	return integrationBinary(t, cmdtest.Command{Name: "envoy-infra", Dir: "../../cmd/envoy-infra", Flags: flags})
}

func integrationBinary(t *testing.T, command cmdtest.Command) string {
	t.Helper()
	require.NotEmpty(t, os.Getenv("ENVOY_TEST_BINARIES"), "this integration requires declared prebuilt CLI runfiles, not a runtime build")
	return cmdtest.BuildCommand(t, command)
}

type rig struct {
	pool          *pgxpool.Pool
	schema, table string
	holdPublic    ed25519.PublicKey
	holdKey       ed25519.PrivateKey
	googleIssuer  *oidctest.Issuer
	googleKey     *oidctest.Key
	cluster       *oidctest.Issuer
	clusterKey    *oidctest.Key
	apiCallers    []identity.CallerVerifier
	googleNATS    identity.CallerVerifier
	natsTokens    natscallout.PlatformTokens
	operator      config.NATSService
	readers       []identity.Account
	verifyKeys    []ed25519.PublicKey
}

func newRig(t *testing.T) *rig {
	t.Helper()
	require.NotEmpty(t, os.Getenv(storetest.DatabaseURLEnv), "the real-handler integration requires its isolated PostgreSQL service; a skipped database test is not evidence")
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	pool, err := testpool.NewPool(testwait.Context(t), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	schema := parsed.Query().Get("search_path")
	require.NotEmpty(t, schema)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	googleIssuer := oidctest.New(t)
	googleKey := googleIssuer.PublishKey(t, "census-reader")
	keys, err := oidc.NewKeys(testwait.Context(t), googleIssuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	require.NoError(t, err)
	googleProvider, err := google.New(google.Config{Issuer: googleIssuer.URL(), Keys: keys, Audience: readerAudience})
	require.NoError(t, err)
	readerTokens := googleProvider.CallerVerifier([]string{readerAudience})
	require.NotNil(t, readerTokens)

	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster")
	pods, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: cluster.URL()}}, WaitArm: testwait.BoundArm(t)})
	require.NoError(t, err)
	operatorTokens := pods.CallerVerifier([]string{natsAudience})
	require.NotNil(t, operatorTokens)
	services, err := config.ParseNATSServices("operator/-/*=system:serviceaccount:"+operatorNamespace+":"+operatorName, boot.Settings{})
	require.NoError(t, err)
	entry := slices.IndexFunc(services, func(service config.NATSService) bool { return service.Kind == config.NATSOperator })
	require.GreaterOrEqual(t, entry, 0, "BROKER_NATS_SERVICES lists no operator entry")

	return &rig{
		pool: pool, schema: schema, table: pgx.Identifier{schema, "nats_hold"}.Sanitize(),
		holdPublic: public, holdKey: private,
		googleIssuer: googleIssuer, googleKey: googleKey, cluster: cluster, clusterKey: clusterKey,
		apiCallers: []identity.CallerVerifier{readerTokens},
		googleNATS: googleProvider.CallerVerifier([]string{natsAudience}),
		readers:    []identity.Account{{Kind: google.Kind, Address: reader}}, verifyKeys: []ed25519.PublicKey{public},
		natsTokens: natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{operatorTokens}},
		operator:   services[entry],
	}
}

func (r *rig) broker(t *testing.T, holdRead bool, mutate func(map[string]json.RawMessage)) (*observedHoldHandler, string) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, api.Deps{Callers: r.apiCallers, NATSHold: api.NATSHold{
		Store: natshold.Store{Pool: r.pool, Schema: r.schema}, Keys: r.verifyKeys,
		Readers: r.readers, HoldRead: holdRead,
		ReaderToken:   natscallout.PlatformTokens{Verifiers: r.apiCallers}.Verify,
		OperatorToken: r.natsTokens.Verify, OperatorAccount: r.operator.Account, OperatorIssuers: r.operator.Issuers,
	}})
	handler := &observedHoldHandler{handler: answer.Middleware(mux, nil), mutate: mutate}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return handler, server.URL
}

type storedRow struct {
	phase, signature    string
	updatedAt, signedAt time.Time
}

func (r *rig) clearRows(t *testing.T) {
	t.Helper()
	_, err := r.pool.Exec(testwait.Context(t), "delete from "+r.table)
	require.NoError(t, err)
}

func (r *rig) storeRow(t *testing.T, phase string, age time.Duration, key ed25519.PrivateKey) storedRow {
	t.Helper()
	r.clearRows(t)
	row := storedRow{phase: phase}
	require.NoError(t, r.pool.QueryRow(testwait.Context(t), "select now()").Scan(&row.signedAt))
	row.signedAt = row.signedAt.UTC().Truncate(time.Microsecond)
	var err error
	row.signature, err = signedrecord.Sign(key, signedrecord.HoldRow(7, phase, "previous-hold", row.signedAt))
	require.NoError(t, err)
	require.NoError(t, r.pool.QueryRow(testwait.Context(t), "insert into "+r.table+` (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 7, $1, 'previous-hold', 'ordinary release', now() - ($2::bigint * interval '1 microsecond'), 'operator', $3, $4) returning updated_at`,
		phase, age.Microseconds(), row.signedAt, row.signature).Scan(&row.updatedAt))
	return row
}

func (r *rig) fixture(t *testing.T, spoil func(map[string]any)) *censusfixturetest.Fixture {
	t.Helper()
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(fixture.Close)
	fixture.BrokerAudience = readerAudience
	require.Equal(t, reader, fixture.ReaderServiceAccount)
	fixture.SetClock(func() time.Time { return t0 })
	fixture.SetIDTokenSigner(func(claims map[string]any) string {
		claims["iss"] = r.googleIssuer.URL()
		if spoil != nil {
			spoil(claims)
		}
		return r.googleIssuer.Mint(t, r.googleKey, claims)
	})
	fixture.SetServiceAccountTokenSigner(func(claims map[string]any) string {
		claims["iss"] = r.cluster.URL()
		return r.cluster.Mint(t, r.clusterKey, claims)
	})
	connections := json.RawMessage(fmt.Sprintf(`[{"cid":"9007199254740993","state":"open","authorizedUser":"daemon/system:serviceaccount:example:daemon","class":"auth-service","kind":"daemon","user":"","lang":"go","type":"CLIENT","start":%q,"stop":"","reason":""}]`, t0.Add(-time.Hour).Format(time.RFC3339Nano)))
	require.NoError(t, fixture.SetConnectionsJSON(connections))
	return fixture
}

func TestStartConsumesVerifiedHoldHandler(t *testing.T) {
	t.Parallel()
	tagged := integrationCLI(t, "-tags", "hubruletest")
	untagged := integrationCLI(t)
	r := newRig(t)
	gate := gateServer(t)
	for _, tc := range []struct {
		name         string
		noRow        bool
		phase        string
		holdRead     bool
		age          time.Duration
		claims       func(map[string]any)
		readerFlag   string
		audienceFlag string
		statefulSet  int
		mutate       func(map[string]json.RawMessage)
		recentClock  bool
		untagged     bool
		wantReason   string
		wantMessage  string
		wantStatus   int
		wantRefusal  string
		wantReads    int
		wantJobs     int
	}{
		{name: "released row yields the observed reading", age: 2 * time.Hour, holdRead: true, wantStatus: http.StatusOK, wantReads: 2, wantJobs: 1},
		{name: "no row without callout reads yields a reading", noRow: true, wantStatus: http.StatusNotFound, wantReads: 2, wantJobs: 1},
		{name: "no row with callout reads yields no reading", noRow: true, holdRead: true, wantReason: "hold_unreadable", wantMessage: "broker no_row does not explicitly disable hold reads", wantStatus: http.StatusNotFound, wantReads: 1},
		{name: "unlisted verified Google reader yields no reading", age: 2 * time.Hour, claims: func(claims map[string]any) { claims["email"] = "foreign-reader@example.iam.gserviceaccount.com" }, wantReason: "hold_unreadable", wantMessage: "broker hold read was refused with HTTP 403", wantStatus: http.StatusForbidden, wantRefusal: "not_operator", wantReads: 1},
		{name: "token for another audience yields no reading", age: 2 * time.Hour, audienceFlag: "https://another.example", wantReason: "hold_unreadable", wantMessage: "broker hold read was refused with HTTP 403", wantStatus: http.StatusForbidden, wantRefusal: "not_operator", wantReads: 1},
		{name: "unverified Google email yields no reading", age: 2 * time.Hour, claims: func(claims map[string]any) { claims["email_verified"] = false }, wantReason: "hold_unreadable", wantMessage: "broker hold read was refused with HTTP 403", wantStatus: http.StatusForbidden, wantRefusal: "not_operator", wantReads: 1},
		{name: "reader account the workload may not impersonate yields no reading", age: 2 * time.Hour, readerFlag: "foreign-reader@example.iam.gserviceaccount.com", wantReason: "token_mint", wantMessage: "IAM credential mint was refused with HTTP 403"},
		{name: "held row yields no reading", phase: "held", age: 30 * time.Second, wantReason: "hold_active", wantMessage: "broker hold is active for another caller", wantStatus: http.StatusOK, wantReads: 1},
		{name: "unreadable hub StatefulSet yields no reading", age: 2 * time.Hour, statefulSet: http.StatusInternalServerError, wantReason: "read_failed", wantMessage: "cannot read declared hub StatefulSet", wantStatus: http.StatusOK, wantReads: 1},
		{name: "database release thirty seconds old yields no reading", age: 30 * time.Second, wantReason: "hold_recent_release", wantMessage: "broker hold was released less than one database minute before its read", wantStatus: http.StatusOK, wantReads: 1},
		{name: "future stored release yields no reading", age: -10 * time.Minute, wantReason: "hold_unreadable", wantMessage: "broker hold update is later than its database transaction clock", wantStatus: http.StatusOK, wantReads: 1},
		{name: "fixture database clock overrides local release age", age: 2 * time.Hour, recentClock: true, wantReason: "hold_recent_release", wantMessage: "broker hold was released less than one database minute before its read", wantStatus: http.StatusOK, wantReads: 1},
		{name: "missing handler clock yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { delete(fields, "now") }, wantReason: "hold_unreadable", wantMessage: "broker hold answer is invalid", wantStatus: http.StatusOK, wantReads: 1},
		{name: "malformed handler clock yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["now"] = json.RawMessage(`"not-a-time"`) }, wantReason: "hold_unreadable", wantMessage: "broker hold answer has no database transaction clock", wantStatus: http.StatusOK, wantReads: 1},
		{name: "handler-only clock field rename yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["database_now"] = fields["now"]; delete(fields, "now") }, wantReason: "hold_unreadable", wantMessage: "broker hold answer is invalid", wantStatus: http.StatusOK, wantReads: 1},
		{name: "inconsistent handler effective phase yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["effective_phase"] = json.RawMessage(`"held"`) }, wantReason: "hold_unreadable", wantMessage: "broker effective hold metadata is inconsistent with the stored row", wantStatus: http.StatusOK, wantReads: 1},
		{name: "malformed handler effective timestamp yields no reading", age: 2 * time.Hour, mutate: func(fields map[string]json.RawMessage) { fields["effective_at"] = json.RawMessage(`"not-a-time"`) }, wantReason: "hold_unreadable", wantMessage: "broker effective hold metadata is inconsistent with the stored row", wantStatus: http.StatusOK, wantReads: 1},
		{name: "release CLI ignores synthetic marked build environment", age: 2 * time.Hour, untagged: true, wantReason: "server_build", wantMessage: "does not carry fix-closed-client-teardown", wantStatus: http.StatusOK, wantReads: 2, wantJobs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var row storedRow
			if tc.noRow {
				r.clearRows(t)
			} else {
				phase := tc.phase
				if phase == "" {
					phase = "released"
				}
				row = r.storeRow(t, phase, tc.age, r.holdKey)
			}
			fixture := r.fixture(t, tc.claims)
			if tc.statefulSet != 0 {
				fixture.SetKubernetesReadStatus("statefulset", tc.statefulSet)
			}
			mutation := tc.mutate
			if tc.recentClock {
				mutation = func(fields map[string]json.RawMessage) {
					fields["now"] = json.RawMessage(strconv.Quote(row.updatedAt.Add(30 * time.Second).UTC().Format(time.RFC3339Nano)))
				}
			}
			handler, brokerURL := r.broker(t, tc.holdRead, mutation)
			before := databaseNow(t, r.pool)
			binary := tagged
			if tc.untagged {
				binary = untagged
			}
			readerAccount, audience := fixture.ReaderServiceAccount, fixture.BrokerAudience
			if tc.readerFlag != "" {
				readerAccount = tc.readerFlag
			}
			if tc.audienceFlag != "" {
				audience = tc.audienceFlag
			}
			stdout := readCensus(t, binary, fixture, brokerURL, readerAccount, audience)
			after := databaseNow(t, r.pool)
			answers := handler.responses()

			requireRouteAnswer(t, answers, tc.wantReads, tc.wantStatus, tc.wantRefusal)
			reason := requireCensusReason(t, stdout, tc.wantReason, tc.wantMessage)
			requireCLIOutputConsumers(t, gate, tc.name, stdout, reason)

			require.Len(t, answers, tc.wantReads)
			for _, answer := range answers {
				require.NoError(t, answer.err)
				require.Equal(t, tc.wantStatus, answer.status, "%s", answer.body)
				switch answer.status {
				case http.StatusOK:
					requireStoredWire(t, answer.body, row, before, after)
				case http.StatusNotFound:
					absent, err := natsholdwire.DecodeNoRow(answer.body)
					require.NoError(t, err, "%s", answer.body)
					require.Equal(t, "no_row", absent.Error)
					require.NotNil(t, absent.HoldRead)
					require.Len(t, absent.AnswerID, 32, "production middleware supplies refusal metadata")
					require.Equal(t, tc.holdRead, *absent.HoldRead)
				default:
					var fields map[string]json.RawMessage
					require.NoError(t, json.Unmarshal(answer.body, &fields))
					require.NotContains(t, fields, "gen")
					require.NotContains(t, fields, "current")
				}
			}
			require.Equal(t, censusfixturetest.Effects{Jobs: tc.wantJobs, Mints: tc.wantReads, Deletes: tc.wantJobs}, fixture.Effects())
			for _, token := range fixture.MintedTokens() {
				require.NotContains(t, string(stdout), token)
			}
		})
	}
}

func TestTheRouteRefusesAReaderTokenMintedWithoutItsEmail(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	row := r.storeRow(t, "released", 2*time.Hour, r.holdKey)
	for _, tc := range []struct {
		name         string
		includeEmail bool
		wantStatus   int
		wantRefusal  string
	}{
		{name: "minted with includeEmail", includeEmail: true, wantStatus: http.StatusOK},
		{name: "minted without includeEmail", includeEmail: false, wantStatus: http.StatusForbidden, wantRefusal: "not_operator"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := r.fixture(t, nil)
			_, brokerURL := r.broker(t, true, nil)
			token := mintReaderToken(t, fixture, iamcredentials.GenerateIdTokenRequest{Audience: readerAudience, IncludeEmail: tc.includeEmail})
			require.Equal(t, censusfixturetest.Effects{Mints: 1}, fixture.Effects(), "the fixture IAM mints the token the request asks for")
			before := databaseNow(t, r.pool)
			status, body := readHoldRoute(t, brokerURL, token)
			after := databaseNow(t, r.pool)
			requireRouteAnswer(t, []holdAnswer{{status: status, body: body}}, 1, tc.wantStatus, tc.wantRefusal)
			if tc.wantStatus == http.StatusOK {
				requireStoredWire(t, body, row, before, after)
			}
		})
	}
}

func mintReaderToken(t *testing.T, fixture *censusfixturetest.Fixture, request iamcredentials.GenerateIdTokenRequest) string {
	t.Helper()
	var credentials struct {
		TokenURL         string `json:"token_url"`
		CredentialSource struct {
			File string `json:"file"`
		} `json:"credential_source"`
	}
	raw, err := os.ReadFile(fixture.CredentialsFile)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &credentials))
	subject, err := os.ReadFile(credentials.CredentialSource.File)
	require.NoError(t, err)
	response, err := fixture.Client().PostForm(credentials.TokenURL, url.Values{"subject_token": {string(subject)}})
	require.NoError(t, err)
	var exchanged struct {
		AccessToken string `json:"access_token"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&exchanged))
	require.NoError(t, response.Body.Close())
	body, err := json.Marshal(request)
	require.NoError(t, err)
	mint, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"+fixture.ReaderServiceAccount+":generateIdToken", bytes.NewReader(body))
	require.NoError(t, err)
	mint.Header.Set("Authorization", "Bearer "+exchanged.AccessToken)
	mint.Header.Set("Content-Type", "application/json")
	response, err = fixture.Client().Do(mint)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	var minted struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&minted))
	require.NotEmpty(t, minted.Token)
	return minted.Token
}

func readHoldRoute(t *testing.T, brokerURL, token string) (int, []byte) {
	t.Helper()
	return requestHoldRoute(t, brokerURL, token, http.Header{natsholdwire.SnapshotHeader: {natsholdwire.SnapshotVersion}})
}

func requestHoldRoute(t *testing.T, brokerURL, token string, headers http.Header) (int, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, brokerURL+"/v1/nats-hold", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	for name, values := range headers {
		request.Header[name] = slices.Clone(values)
	}
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, body
}

func databaseNow(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	require.NoError(t, pool.QueryRow(testwait.Context(t), "select now()").Scan(&now))
	return now
}

func requireRouteAnswer(t *testing.T, answers []holdAnswer, reads, status int, refusal string) {
	t.Helper()
	if reads == 0 {
		require.Empty(t, answers, "the census reached the hold route")
		return
	}
	require.NotEmpty(t, answers, "the census never reached the hold route")
	for _, answer := range answers {
		if answer.requestVersion != nil {
			require.Equal(t, []string{natsholdwire.SnapshotVersion}, answer.requestVersion, "each census read requests verified snapshots")
			if answer.status == http.StatusOK || answer.status == http.StatusNotFound {
				require.Equal(t, []string{natsholdwire.SnapshotVersion}, answer.ack, "accepted decision acknowledges through production middleware")
			} else {
				require.Empty(t, answer.ack, "refused decisions never acknowledge")
			}
		}
	}
	first := answers[0]
	require.Equal(t, status, first.status, "the real hold route answered %s", first.body)
	if refusal != "" {
		var fields struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(first.body, &fields), "%s", first.body)
		require.Equal(t, refusal, fields.Error, "the real hold route answered %s", first.body)
	}
}

func requireStoredWire(t *testing.T, body []byte, row storedRow, before, after time.Time) {
	t.Helper()
	decoded, effective, err := natsholdwire.DecodeRead(body)
	require.NoError(t, err, "%s", body)
	require.True(t, effective, "%s", body)
	require.EqualValues(t, 7, decoded.Gen)
	require.Equal(t, row.phase, decoded.Row.Phase)
	require.Equal(t, "previous-hold", decoded.HoldID)
	require.Equal(t, "ordinary release", decoded.Row.Reason)
	require.Equal(t, "operator", decoded.UpdatedBy)
	require.Equal(t, row.updatedAt.UTC().Format(time.RFC3339Nano), decoded.UpdatedAt)
	require.Equal(t, row.signedAt.UTC().Format(time.RFC3339Nano), decoded.SignedAt)
	require.Equal(t, row.signature, decoded.Sig)
	require.Equal(t, row.phase, decoded.Effective.Phase)
	require.Empty(t, decoded.Effective.Reason)
	require.Equal(t, decoded.UpdatedAt, decoded.Effective.At)
	now, err := time.Parse(time.RFC3339Nano, decoded.Now)
	require.NoError(t, err)
	require.False(t, now.Before(before), "handler clock %s precedes DB bracket %s", now, before)
	require.False(t, now.After(after), "handler clock %s follows DB bracket %s", now, after)
}

type censusReason struct{ Code, Message string }

func requireCensusReason(t *testing.T, stdout []byte, code, message string) censusReason {
	t.Helper()
	var envelope struct {
		Reading json.RawMessage `json:"reading"`
		Reason  *censusReason   `json:"reason"`
	}
	require.NoError(t, json.Unmarshal(stdout, &envelope), "%s", stdout)
	var reason censusReason
	if envelope.Reason != nil {
		reason = *envelope.Reason
	}
	require.Equal(t, code, reason.Code, "the census answered %s", stdout)
	if code == "" {
		requireObservedConnection(t, envelope.Reading)
		return reason
	}
	require.Equal(t, "null", string(envelope.Reading), "unsafe handler answer produced a reading: %s", stdout)
	require.Contains(t, reason.Message, message)
	return reason
}

func readCensus(t *testing.T, binary string, fixture *censusfixturetest.Fixture, brokerURL, readerAccount, audience string) []byte {
	t.Helper()
	command := exec.CommandContext(testwait.Context(t), binary, "census", "read",
		"--kubeconfig", fixture.KubeconfigFile, "--hub-namespace", "hub", "--census-namespace", "census", "--statefulset", "hub",
		"--broker-url", brokerURL, "--credentials-file", fixture.CredentialsFile, "--reader-service-account", readerAccount,
		"--broker-audience", audience, "--run-id", runID, "--attempt", attempt, "--commit", commit)
	command.Env = childEnvironment(fixture.Env())
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	require.NoError(t, command.Run(), "stdout %s\nstderr %s", stdout.String(), stderr.String())
	for _, token := range fixture.MintedTokens() {
		require.NotContains(t, stderr.String(), token)
	}
	return stdout.Bytes()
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
