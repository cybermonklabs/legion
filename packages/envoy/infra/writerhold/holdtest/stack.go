package holdtest

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// The probe, measurement, topology and listener accounts the stack's auth service lists, as
// BROKER_NATS_SERVICES writes each one. The caller supplies the operator account through StackDeps.
const (
	ProbeAccount = "system:serviceaccount:envoy-operator:envoy-hold-probe"
	// ProbeAudience is the audience the stack's probe tokens are minted for, as a projected token's
	// is the broker's BROKER_NATS_K8S_AUDIENCE.
	ProbeAudience = "envoy-nats"
	// MeasureAccount is the measurement job's, which runs `envoy-infra streams check`.
	MeasureAccount = "system:serviceaccount:envoy:envoy-measure"
	// TopologyAccount is the topology service's, which runs `envoy-infra topology apply`.
	TopologyAccount = "system:serviceaccount:envoy-operator:envoy-topology"
	// listenerAccountPrefix, followed by a machine id of ListenerMachines, is that listener entry's
	// account.
	listenerAccountPrefix = "system:serviceaccount:holdtest:listener-"
)

// ListenerMachines are the machine ids of the listener entries the stack's auth service lists; a
// test connects a listener of each with ListenerCredential.
var ListenerMachines = []string{"hub-a", "hub-b", "hub-c"}

// StackDeps supplies the broker, probe issuer and operations the stack uses.
type StackDeps[B any, I any] struct {
	Broker          B
	Pool            *pgxpool.Pool
	VerifyKey       ed25519.PublicKey
	HoldView        func(bool) *natscallout.HoldView
	Client          func(testing.TB) *holdrecord.Client
	OperatorAccount string
	OperatorToken   string
	ProbeIssuer     I
	MintProbe       func(subject string, audience []string, expiry time.Time) string
}

// Stack is the writer hold's whole surrounding, real but for the platform tokens: a test Postgres
// schema with the broker's migrations, the broker's own /v1/nats-hold routes on it
// supplied by the caller, a cluster of nats-servers whose every client is decided by the NATS auth
// service (testnats.StartClusterWithCallout), and that auth service itself (natscallout.Start),
// reading the hold row from the schema at every decision, so it refuses every client but the
// operator while the row holds held. Its hold row starts as the bootstrap leaves it: released at
// gen 1, signed by Broker.SigningKey.
//
// The caller supplies the broker and probe issuer through StackDeps.
type Stack[B any, I any] struct {
	Cluster *testnats.Cluster
	Keys    testnats.CalloutKeys
	Broker  B
	// Records is the operator's client of Broker's routes, signing with Broker.SigningKey.
	Records *holdrecord.Client
	// Auth is the auth service, started with the stack and closed when the test ends.
	Auth *natscallout.Service
	// Kube is the clustered hub's Kubernetes objects over Cluster, with the chart's render
	// (InstallRender): what the hold reads and evicts.
	Kube *Kube
	// ProbeIssuer is the platform issuer that signs the stack's probe tokens: it serves a
	// discovery document and a key set, as a cluster's OIDC issuer does, which the hold's probe
	// check reads to verify a rewritten token.
	ProbeIssuer I

	t             testing.TB
	tokens        *tokenTable
	pool          *pgxpool.Pool
	verifyKey     ed25519.PublicKey
	operatorToken string
	mintProbe     func(subject string, audience []string, expiry time.Time) string
	probeToken    string
	// services are the accounts every auth service of the stack lists (BROKER_NATS_SERVICES), and
	// schema the test schema the broker's tables are in: each computed once, in StartWith.
	services []config.NATSService
	schema   string
}

// tokenTable is the stack's platform tokens: each raw token the hub's clients present, the account
// it names, and how long a token lives from its issue (TokenLife).
type tokenTable struct {
	mu       sync.Mutex
	accounts map[string]string
	life     time.Duration
}

// verify answers a stack's raw token as the in-cluster account the table names for it, issued five
// seconds ago and living tt.life.
func (tt *tokenTable) verify(_ context.Context, raw string) (identity.Caller, error) {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	account, ok := tt.accounts[raw]
	if !ok {
		return identity.Caller{}, fmt.Errorf("holdtest: %q is no token of the stack", raw)
	}
	issued := time.Now().Add(-5 * time.Second)
	return identity.Caller{Account: identity.Account{Kind: kubernetes.Kind, Address: account}, IssuedAt: issued, Expiry: issued.Add(tt.life)}, nil
}

// The raw tokens of the stack's measurement job and listeners. The operator's is the broker's,
// and the probe's is signed by the stack's ProbeIssuer (MintProbeToken), as a projected token is,
// since `hold set` records the identity it names and each later dial verifies a rewritten one
// against that issuer's keys. The stack's auth service admits every token by its raw string alone.
//
// MeasureToken is the measurement job's platform token, which `envoy-infra streams check` presents
// as user `service`.
const MeasureToken = "holdtest-measure-token"

// TopologyToken is the topology service's platform token, which `envoy-infra topology apply`
// presents as user `service` (TopologyCredential).
const TopologyToken = "holdtest-topology-token"

// ProbeToken is the stack's probe's platform token, which the stack's auth service admits as the
// probe account.
func (s *Stack[B, I]) ProbeToken() string { return s.probeToken }

// MintProbeToken is a token the stack's ProbeIssuer signs with the key the probe's token is signed
// with, for subject and audience, issued a minute ago and lapsing at expiry: the probe's token
// rewritten, as the kubelet rewrites a projected token before it lapses, or one of another
// identity. The stack's auth service admits it only once AdmitToken names it.
func (s *Stack[B, I]) MintProbeToken(subject string, audience []string, expiry time.Time) string {
	s.t.Helper()
	return s.mintProbe(subject, audience, expiry)
}

// AdmitToken has the stack's auth service admit raw as account's platform token, as a real one
// admits a rewritten projected token of an account it lists.
func (s *Stack[B, I]) AdmitToken(raw, account string) {
	s.tokens.mu.Lock()
	defer s.tokens.mu.Unlock()
	s.tokens.accounts[raw] = account
}

// PlatformIssuer is the issuer every PlatformToken names, an issuer no stack serves.
const PlatformIssuer = "https://kubernetes.default.svc.holdtest"

// PlatformToken is a token shaped as a platform identity token and signed by no one: an unsigned
// JWT whose claims name its issuer (PlatformIssuer), subject, audience and expiry. The stack's auth
// service admits a token by its raw string alone, so one it does not list is refused for its own
// reason, the credential's, whatever its claims say.
func PlatformToken(subject string, audience []string, expiry time.Time) string {
	part := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return part(map[string]string{"alg": "none", "typ": "JWT"}) + "." +
		part(map[string]any{"iss": PlatformIssuer, "sub": subject, "aud": audience, "exp": expiry.Unix()}) + ".x"
}

func listenerToken(machine string) string { return "holdtest-listener-" + machine + "-token" }

// Options change what Start runs.
type Options struct {
	// NoHoldRead starts the auth service as a broker whose BROKER_NATS_HOLD_READ is false: it reads
	// no hold row and decides every client as if the row held released, the control that shows
	// what the hold rule refuses.
	NoHoldRead bool
	// StreamsNotOperatorMade starts the auth service as a broker whose
	// BROKER_NATS_STREAMS_OPERATOR_MADE is false: it answers each client's grant whole, its
	// stream creates and updates included, as a hub does before every program reads its streams
	// made, so the topology service's grant (natsgrant.Topology) can change a protected bucket's
	// stream before a hold. No serving grant, a listener's among them, holds such a change.
	StreamsNotOperatorMade bool
	// RequireSelectionTTL starts the auth service as a broker whose
	// BROKER_NATS_REQUIRE_SELECTION_TTL is true: a connection whose grant writes a key of the session
	// consumers' selection bucket, the operator's while the row holds held among them, is refused
	// unless its client name holds the word selection-ttl after its first word. The stack's operator
	// connections (OperatorCredential, ConnectOperator) present the hold's own operator name
	// (operatorname.Name), which holds the word, so they are admitted under held as the hold's
	// commands are.
	RequireSelectionTTL bool
}

// Start runs the stack, stopped when t ends.
func Start[B any, I any](t testing.TB, deps StackDeps[B, I]) *Stack[B, I] {
	t.Helper()
	return StartWith(t, deps, Options{})
}

// StartWith runs the stack with opts, stopped when t ends.
func StartWith[B any, I any](t testing.TB, deps StackDeps[B, I], opts Options) *Stack[B, I] {
	t.Helper()
	if deps.OperatorAccount == "" {
		t.Fatalf("holdtest: StackDeps.OperatorAccount is empty")
	}
	var schema string
	if err := deps.Pool.QueryRow(context.Background(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("holdtest: read the test schema's name: %v", err)
	}
	probe := deps.MintProbe(ProbeAccount, []string{ProbeAudience}, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	tokens := &tokenTable{accounts: map[string]string{
		deps.OperatorToken: deps.OperatorAccount,
		probe:              ProbeAccount,
		MeasureToken:       MeasureAccount,
		TopologyToken:      TopologyAccount,
	}, life: 50 * time.Minute}
	entries := []string{"operator/-/*=" + deps.OperatorAccount, "probe/-/*=" + ProbeAccount, "measure/-/*=" + MeasureAccount, "topology/-/*=" + TopologyAccount}
	for _, machine := range ListenerMachines {
		account := listenerAccountPrefix + machine
		tokens.accounts[listenerToken(machine)] = account
		entries = append(entries, "listener/"+machine+"/*="+account)
	}
	services, err := config.ParseNATSServices(strings.Join(entries, " "), boot.Settings{})
	if err != nil {
		t.Fatalf("holdtest: the stack's services: %v", err)
	}

	keys := testnats.NewCalloutKeys(t)
	// Each member's file store holds ENVOY_CI_REVISIONS' byte limit, which `streams update` makes
	// at three copies: by default a member takes 75% of the machine's free disk, and nats-server
	// places no stream on a member that lacks room for its byte limit.
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, keys)
	s := &Stack[B, I]{Cluster: cluster, Keys: keys, Broker: deps.Broker, ProbeIssuer: deps.ProbeIssuer, t: t, tokens: tokens,
		pool: deps.Pool, verifyKey: deps.VerifyKey, operatorToken: deps.OperatorToken, mintProbe: deps.MintProbe, probeToken: probe,
		services: services, schema: schema}
	// The auth service's hold view reads the broker's tables and shares the first broker process's
	// floor of the row with its routes, as cmd/cipherd wires one process (deps.HoldView);
	// with the hold read off it reads nothing. Its broker is one a hold runs beside, whose
	// BROKER_NATS_STREAMS_OPERATOR_MADE is on unless opts turn it off: on, it answers every client
	// but the operator without a stream create, update, delete or restore.
	var hold *natscallout.HoldView
	if !opts.NoHoldRead {
		hold = deps.HoldView(false)
	}
	s.Auth = s.startAuth(t, "the auth service", natscallout.Deps{ServiceToken: tokens.verify, Hold: hold, StreamsOperatorMade: !opts.StreamsNotOperatorMade,
		RequireSelectionTTL: opts.RequireSelectionTTL})

	s.Records = deps.Client(t)
	if err := s.Records.Bootstrap(context.Background()); err != nil {
		t.Fatalf("holdtest: bootstrap the hold row: %v", err)
	}
	s.Kube = NewKube(t, cluster)
	s.Kube.InstallRender(t, keys)
	return s
}

// startAuth starts an auth service on the stack's hub with deps: the stack's keys as seed files and
// its services, closed when t ends, and returns it once its subscription reaches the hub. what
// names it in a failure.
func (s *Stack[B, I]) startAuth(t testing.TB, what string, deps natscallout.Deps) *natscallout.Service {
	t.Helper()
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatalf("holdtest: write %s: %v", name, err)
		}
		return path
	}
	service, err := natscallout.Start(context.Background(), natscallout.Settings{
		URLs:           s.Cluster.URLs(),
		SeedFile:       write("service.seed", s.Keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", s.Keys.IssuerSeed),
		XKeySeedFile:   write("xkey.seed", s.Keys.XKeySeed),
		Services:       s.services,
	}, deps)
	if err != nil {
		t.Fatalf("holdtest: start %s: %v", what, err)
	}
	t.Cleanup(service.Close)
	ready, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := service.Ready(ready); err != nil {
		t.Fatalf("holdtest: %s's subscription never reached the hub: %v", what, err)
	}
	return service
}

// SetTokenLife sets how long every platform token the stack verifies from now on lives from its
// issue: a test of an expiry shortens it. The auth service answers a service's user with its
// token's expiry, and the operator's with at most 10 minutes past its decision.
func (s *Stack[B, I]) SetTokenLife(life time.Duration) {
	s.tokens.mu.Lock()
	defer s.tokens.mu.Unlock()
	s.tokens.life = life
}

// OperatorCredential is the operator's CONNECT, user "service" with the operator's platform
// token, as natscred.Service sends it, the operator's inbox prefix, and the client name
// writerhold.ConnectOperator presents (operatorname.Name), so no test connects as the operator
// under a name the hold's commands do not send.
func (s *Stack[B, I]) OperatorCredential() []nats.Option {
	return []nats.Option{nats.UserInfo("service", s.operatorToken), nats.CustomInboxPrefix(natsgrant.OperatorInbox),
		nats.Name(operatorname.Name())}
}

// ProbeCredential is the hold probe's CONNECT.
func (s *Stack[B, I]) ProbeCredential() nats.Option { return nats.UserInfo("service", s.probeToken) }

// TopologyCredential is the topology service's CONNECT, user "service" with its platform token, as
// natscred.Service sends it, and its inbox prefix, the one its grant subscribes.
func (s *Stack[B, I]) TopologyCredential() []nats.Option {
	return []nats.Option{nats.UserInfo("service", TopologyToken), nats.CustomInboxPrefix(natsgrant.TopologyInbox)}
}

// ListenerCredential is the CONNECT of the listener entry of machine, one of ListenerMachines.
func (s *Stack[B, I]) ListenerCredential(machine string) nats.Option {
	return nats.UserInfo("service", listenerToken(machine))
}

// Connect connects to url with opts, its connect bounded, closed when the test ends, and answers
// the server's refusal as the error.
func (s *Stack[B, I]) Connect(url string, opts ...nats.Option) (*nats.Conn, error) {
	s.t.Helper()
	nc, err := nats.Connect(url, append([]nats.Option{nats.Timeout(10 * time.Second)}, opts...)...)
	if err == nil {
		s.t.Cleanup(nc.Close)
	}
	return nc, err
}
