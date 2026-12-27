//go:build unix

// Package catchuptest is the test support of the catch-up service: a catch-up cluster whose callout
// gives catch-up's kinds Cipher's own grants (StartCatchupCluster), the stores the service reads,
// made on it from their declarations, the subjects
// of its endpoints as listenerwire names them, the program's environment for the cluster, and a
// service started on it. The service's own tests take it, and so does any other test that starts
// the service.
package catchuptest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

// ContextCap is the context cap of the program's environment Environ writes.
const ContextCap = 4

// Stores are the declarations of every store the catch-up service reads at start, in the order it
// reads them, as fresh values a test may change before it makes them (Create):
//
//   - ENVOY_MAILBOXES, a test fixture of fan-out's stream: the settings the parent design names, no
//     age limit, per-message TTLs, every subject under notifications.envoy.mailbox., and its
//     identity under the metadata key envoy_stream_id.
//   - ENVOY_NOTIFICATIONS, a test fixture of the listener's stream: the subjects the stream carries
//     today (bus.StreamCarriedSubjects), the per-session lanes its row captures beside them (the
//     secrets broker's wake lane and the notice lane, which a held streams update adds and no
//     listener carries), and the native families the parent design stores in it (context,
//     authority and dead-letter records, the copy fences, the agent-input cut and the partition
//     owners' retirement requests), kept for 72 hours, with its identity under the same key, and no
//     max_msg_size, so its source limit is the server's max_payload; and its durable
//     catchup-retirements, as topology declares it and storage provisions it. None of its
//     subjects falls under notifications.envoy.control., which ENVOY_CONTROL captures.
//   - ENVOY_CONTROL, a test fixture of fan-out's control store: every subject under
//     notifications.envoy.control., the leading copies of the pass records and catch-up's
//     confirmation record and witness among them, kept for 48 hours, with no per-message TTL,
//     deletes and purges denied, new messages discarded once full, and its identity under the same
//     key.
//   - envoy_context_records, a test fixture of storage's bucket: one version for each key, no age
//     limit and per-message TTLs for its deletion markers, as nats.go makes a bucket's stream, its
//     identity under the same key, and atomic batches allowed (allowAtomicPublish, which Create
//     sets once the bucket's stream exists); its head keys and h.sync reach ENVOY_NOTIFICATIONS
//     through the source of epoch 1 (HeadSource), which Create attaches then.
//   - ENVOY_CATCHUP_REQUESTS and its durable, as topology declares them for two replicas.
//   - envoy_transfers, a test fixture of the move tool's bucket: one version for each key, and no
//     age limit.
//   - envoy_session_positions and envoy_sender_budget, as topology declares them.
func Stores() []topology.Store {
	notifications := append(bus.StreamCarriedSubjects(),
		native.BrokerWakePrefix+">",
		native.NoticePrefix+">",
		native.ContextPrefix+">",
		native.AuthorityRecordPrefix+">",
		native.AuthorityPassSubject,
		authorityIndexSubject,
		native.CopyFencePrefix+">",
		native.DeadLetterPrefix+">",
		native.AgentInputCutSubject,
		topology.CatchupRetirementsSubjects,
	)
	return []topology.Store{
		{
			Stream: &natsgo.StreamConfig{
				Name:        native.MailboxStream,
				Subjects:    []string{native.SessionMailboxPrefix + ">", native.RoleMailboxPrefix + ">", native.MailboxFencePrefix + ">"},
				Retention:   natsgo.LimitsPolicy,
				MaxAge:      0,
				AllowMsgTTL: true,
				Storage:     natsgo.FileStorage,
				Replicas:    3,
				Metadata:    map[string]string{consumernames.StreamIdentityMetadataKey: id.New()},
			},
			Owner:  "test fixture",
			Source: "the parent design's settings of fan-out's ENVOY_MAILBOXES: no age limit, per-message TTLs, the mailbox subjects and the stream's identity",
		},
		{
			Stream: &natsgo.StreamConfig{
				Name:      bus.Stream,
				Subjects:  notifications,
				Retention: natsgo.LimitsPolicy,
				MaxAge:    72 * time.Hour,
				Storage:   natsgo.FileStorage,
				Replicas:  3,
				Metadata:  map[string]string{bus.StreamIDMetadataKey: id.New()},
			},
			Consumers: []topology.Consumer{topology.CatchupRetirementsFixedSettings()},
			Owner:     "test fixture",
			Source:    "internal/bus StreamCarriedSubjects, with the native families the parent design stores in ENVOY_NOTIFICATIONS; its durable from topology",
		},
		{
			Stream: &natsgo.StreamConfig{
				Name:       native.ControlStream,
				Subjects:   slices.Clone(topology.ControlSubjects),
				Retention:  natsgo.LimitsPolicy,
				MaxAge:     48 * time.Hour,
				Discard:    natsgo.DiscardNew,
				DenyDelete: true,
				DenyPurge:  true,
				Storage:    natsgo.FileStorage,
				Replicas:   3,
				Metadata:   map[string]string{bus.StreamIDMetadataKey: id.New()},
			},
			Owner:  "test fixture",
			Source: "INFRA-8633's spec v18, \"The control store\": ENVOY_CONTROL captures notifications.envoy.control.>, keeps each message 48 hours, allows no per-message TTL, denies deletes and purges, discards new messages once full, and names its identity",
		},
		{
			Stream: &natsgo.StreamConfig{
				Name:              ContextRecordsStream,
				Subjects:          []string{"$KV." + native.ContextRecordsBucket + ".>"},
				Retention:         natsgo.LimitsPolicy,
				MaxMsgsPerSubject: 1,
				MaxMsgs:           -1,
				MaxBytes:          -1,
				MaxMsgSize:        -1,
				Discard:           natsgo.DiscardNew,
				AllowRollup:       true,
				DenyDelete:        true,
				AllowDirect:       true,
				AllowMsgTTL:       true,
				Duplicates:        2 * time.Minute,
				Storage:           natsgo.FileStorage,
				Replicas:          3,
				Metadata:          map[string]string{consumernames.StreamIdentityMetadataKey: id.New()},
			},
			Owner:  "test fixture",
			Source: "the parent design's envoy_context_records: one version for each key, no age expiry, message TTLs for deletion markers, 30-second holds and six-hour context byte budgets, and the stream's identity",
		},
		topology.CatchupRequestsFixedSettings(2),
		{
			Bucket: &natsgo.KeyValueConfig{
				Bucket:   native.TransfersBucket,
				History:  1,
				Storage:  natsgo.FileStorage,
				Replicas: 3,
			},
			Owner:  "test fixture",
			Source: "the parent design's envoy_transfers: no age limit and one version for each key",
		},
		topology.SessionPositionsFixedSettings(),
		topology.SenderBudgetFixedSettings(),
	}
}

// Create makes store on cluster as CreateAll does.
func Create(t testing.TB, cluster *testnats.CatchupCluster, store topology.Store) {
	t.Helper()
	CreateAll(t, cluster, store)
}

// CreateAll makes each of stores on cluster as its operator. Every stream's create goes at once;
// then each create's answer is checked, and each stream waited for until every member applies it
// and one leads it (AwaitStreamApplied), before any consumer is made, the consumers at once too,
// each answer checked before CreateAll returns.
//
// The meta leader places a stream's copies only on members whose JetStream statistics it holds,
// and a route's registration between two members forgets them until that member's next STATSZ.
// testnats.Cluster.AwaitReady waits until every member holds its whole pool of routes to every
// other member and the meta leader holds every running member's statistics, and those routes keep
// them for a later create unless every pool connection between two members drops. So the creates
// go once AwaitReady returns, and one that the meta leader refuses all the same for a peer it holds
// offline (placementRefused) goes again alone once AwaitReady returns again: a refused create made
// nothing.
func CreateAll(t testing.TB, cluster *testnats.CatchupCluster, stores ...topology.Store) {
	t.Helper()
	admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	ctx := testnats.Context(t)
	configs := make([]natsgo.StreamConfig, len(stores))
	made := make([]error, len(stores))
	cluster.AwaitReady(t)
	var wg sync.WaitGroup
	for i, store := range stores {
		configs[i] = store.Config()
		wg.Go(func() { _, made[i] = admin.AddStream(&configs[i], natsgo.Context(ctx)) })
	}
	wg.Wait()
	for i, config := range configs {
		if placementRefused(made[i]) {
			testwait.Until(t, "the meta leader to place "+config.Name+" once every member holds every member's statistics", func() (error, bool) {
				cluster.AwaitReady(t)
				_, made[i] = admin.AddStream(&config, natsgo.Context(ctx))
				return made[i], !placementRefused(made[i])
			})
		}
		if made[i] != nil {
			t.Fatalf("make %s: %v", config.Name, made[i])
		}
		cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, config.Name)
	}
	type durable struct {
		stream string
		config natsgo.ConsumerConfig
	}
	var durables []durable
	for i, store := range stores {
		for _, consumer := range store.Consumers {
			durables = append(durables, durable{configs[i].Name, consumer.Config})
		}
	}
	refused := make([]error, len(durables))
	for i := range durables {
		wg.Go(func() {
			_, refused[i] = admin.AddConsumer(durables[i].stream, &durables[i].config, natsgo.Context(ctx))
		})
	}
	wg.Wait()
	for i, err := range refused {
		if err != nil {
			t.Fatalf("make the durable %s of %s: %v", durables[i].config.Durable, durables[i].stream, err)
		}
	}
	if slices.ContainsFunc(configs, func(config natsgo.StreamConfig) bool { return config.Name == ContextRecordsStream }) {
		allowAtomicPublish(t, cluster)
		AttachHeadSource(t, cluster, 1, 1)
	}
}

// allowAtomicPublish lets the stream of envoy_context_records take atomic batches (allow_atomic),
// which a slot record's batch and a topic text's batch with its index keys write. nats.go's legacy
// StreamConfig, which topology declares each store in, has no field for it, so it is set through
// the JetStream API on the stream once made.
func allowAtomicPublish(t testing.TB, cluster *testnats.CatchupCluster) {
	t.Helper()
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Operator), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(t), ContextRecordsStream)
	if err != nil {
		t.Fatalf("read %s: %v", ContextRecordsStream, err)
	}
	config := stream.CachedInfo().Config
	config.AllowAtomicPublish = true
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("let %s take atomic batches: %v", ContextRecordsStream, err)
	}
	cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, ContextRecordsStream)
}

// placementRefused reports whether err is the meta leader's refusal of a create for a peer it
// holds no statistics of, or holds offline: nats-server v2.15.1's JSClusterNoPeersErrF (10005) for
// a selectPeerError of offline, "no suitable peers for placement, peer offline"
// (server/jetstream_cluster.go:10763-10767 and 10866-10872).
func placementRefused(err error) bool {
	var refusal *natsgo.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == 10005 && strings.Contains(refusal.Description, "peer offline")
}

// CreateStores makes each of Stores on cluster, then fan-out's bucket envoy_fanout
// (testnats.CatchupFanoutStore), whose readiness entry the start check reads (FanoutOwned) and
// which the service does not wait for, since its start check reads a missing bucket as not owned.
func CreateStores(t testing.TB, cluster *testnats.CatchupCluster) {
	t.Helper()
	CreateAll(t, cluster, append(Stores(), testnats.CatchupFanoutStore())...)
}

// RoleLeasesBucket is the role service's bucket of role leases: a store of the hub beside the
// catch-up service's stores, which the service holds no grant on and never reads or writes.
const RoleLeasesBucket = "envoy_role_leases"

// RoleLeases is a test fixture of RoleLeasesBucket: one version for each key, and no age limit.
func RoleLeases() topology.Store {
	return topology.Store{
		Bucket: &natsgo.KeyValueConfig{Bucket: RoleLeasesBucket, History: 1, Storage: natsgo.FileStorage, Replicas: 3},
		Owner:  "test fixture",
		Source: "the role service's bucket of role leases, which catch-up holds no grant on",
	}
}

// EndpointSubjects are the subjects the catch-up endpoints take requests on, each as the wildcard
// subject an endpoint subscribes to, built from listenerwire's names and not the service's: one for
// each verb of listenerwire.AllCatchupVerbs but read under the session account's import,
// envoy.catchup.v1.<verb>.session.*.*; the operator's replay, envoy.catchup.v1.replay.operator.*;
// and Dispatch's removal of a session's follow, envoy.catchup.v1.unfollow.dispatch.*, and its read
// of a topic's followers, envoy.catchup.v1.follows.dispatch.*. The stored reads are no endpoint's
// (StoredReadSubjects).
func EndpointSubjects() []string {
	var subjects []string
	for _, verb := range listenerwire.AllCatchupVerbs {
		if verb != listenerwire.CatchupVerbRead {
			subjects = append(subjects, native.CatchupPrefix+string(verb)+".session.*.*")
		}
	}
	return append(subjects,
		native.CatchupPrefix+listenerwire.CatchupReplayVerb+"."+listenerwire.CatchupOperatorKind+".*",
		listenerwire.CatchupDispatchUnfollowPattern,
		listenerwire.CatchupDispatchFollowsPattern,
	)
}

// StoredReadSubjects are the subjects a replica serves the stored reads on, each as the wildcard
// subject its queue subscriptions take, one of each for every rate slot it covers: the session's
// stored read under the session account's import, envoy.catchup.v1.read.session.*.*; the Legion
// daemon's trusted read, envoy.catchup.v1.read.daemon.*; and the read of any other caller kind,
// envoy.catchup.v1.read.>, which no account imports.
func StoredReadSubjects() []string {
	read := native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + "."
	return []string{read + string(listenerwire.CatchupStoredReadSession) + ".*.*", read + listenerwire.CatchupDaemonReadKind + ".*", read + ">"}
}

// StartCatchupCluster is testnats.StartCatchupCluster with catch-up's two kinds given Cipher's own
// grants (testnats.UseCatchupKindGrants of StorageGrant and AnswerGrant), so the server refuses
// each call of the service that those grants refuse, as a production hub does.
func StartCatchupCluster(t testing.TB, config testnats.CatchupClusterConfig) *testnats.CatchupCluster {
	t.Helper()
	testnats.UseCatchupKindGrants(StorageGrant(), AnswerGrant(t))
	config.DispatchTransferReads = natsgrant.DispatchTransferReads()
	return testnats.StartCatchupCluster(t, config)
}

// StorageGrant is natsgrant.CatchupStore(), the grant Cipher gives the storage kind, as the catch-up
// cluster's callout signs it.
func StorageGrant() testnats.Grant {
	return calloutGrant(natsgrant.CatchupStore())
}

// AnswerGrant is natsgrant.CatchupAnswer for testnats.CatchupIdentity, the grant Cipher gives the
// answering kind of the identity Environ names, as the catch-up cluster's callout signs it.
func AnswerGrant(t testing.TB) testnats.Grant {
	t.Helper()
	grant, err := natsgrant.CatchupAnswer(testnats.CatchupIdentity)
	if err != nil {
		t.Fatalf("the answering grant of %s: %v", testnats.CatchupIdentity, err)
	}
	return calloutGrant(grant)
}

func calloutGrant(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

// Environ is the catch-up program's environment for cluster: the URL of each of its members, the
// catch-up identity its answering grant names (testnats.CatchupIdentity), the file holding the
// cluster's token, which its callout admits as either catch-up kind
// (testnats.CatchupCluster.TokenFile), the context cap ContextCap, and the /healthz address of a
// fake Dispatch that reports the native removal step on (DispatchStepOn), then each name=value of
// extra, whose entry for a name wins over one before it (catchup.ReadSettings).
func Environ(t testing.TB, cluster *testnats.CatchupCluster, extra ...string) []string {
	t.Helper()
	environ := []string{
		catchup.NATSURLsSetting + "=" + cluster.URL(),
		catchup.IdentitySetting + "=" + testnats.CatchupIdentity,
		catchup.NATSTokenFileSetting + "=" + cluster.TokenFile(),
		catchup.ContextCapSetting + "=" + strconv.Itoa(ContextCap),
		catchup.DispatchHealthURLSetting + "=" + DispatchStepOn(t).URL,
	}
	return append(environ, extra...)
}

// New is a catch-up service of the program's settings for cluster (Environ, with extra), not yet
// started, which is stopped when the test ends.
func New(t testing.TB, cluster *testnats.CatchupCluster, extra ...string) *catchup.Service {
	t.Helper()
	return NewWith(t, cluster, nil, extra...)
}

// NewWith is New, with configure, when it is not nil, given the service's Config to change before
// the service is made of it: a test gives the service a clock or a ProfileHistory of its own there,
// and a test of the catch-up package its hooks. The Config's ProfileHistory is a fresh Histories,
// its Step StepOn, its Ownership Owned and its HubGate HubGate(t) until configure sets others; a
// test of the start check sets Step and Ownership to nil for the program's own readers, and a test
// of the hub check sets a gate of its own rule (HubGateWith).
func NewWith(t testing.TB, cluster *testnats.CatchupCluster, configure func(*catchup.Config), extra ...string) *catchup.Service {
	t.Helper()
	values, err := catchup.ReadSettings(Environ(t, cluster, extra...))
	if err != nil {
		t.Fatalf("the catch-up settings for the cluster: %v", err)
	}
	config := catchup.Config{Settings: values, ProfileHistory: NewHistories(), Chain: NewChains(), Step: StepOn{}, Ownership: Owned{}, HubGate: HubGate(t)}
	if configure != nil {
		configure(&config)
	}
	service, err := catchup.New(config)
	if err != nil {
		t.Fatalf("make the catch-up service: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), values.DrainLimit)
		defer cancel()
		if err := service.Stop(ctx); err != nil {
			t.Errorf("stop the catch-up service: %v", err)
		}
	})
	return service
}

// HubGate is the hub gate maker of a service a test runs in its own process: a gate of t's under
// natsversion.HubRule{}, a rule that checks no service (bus.NewHubGateForTest), so the service
// serves on any test server whatever hub rule the test binary takes.
func HubGate(t testing.TB) bus.HubGateMaker {
	return HubGateWith(t, natsversion.HubRule{})
}

// HubGateWith is HubGate under rule.
func HubGateWith(t testing.TB, rule natsversion.HubRule) bus.HubGateMaker {
	return func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		return bus.NewHubGateForTest(t, service, rule, clients...)
	}
}

// Cover advances the replica's rate-slot clock until it covers slots, then gives its initially
// empty read buckets one second to refill. It also waits for every member to hold the stored-read
// interest, so the test's first read reaches a holder rather than racing route propagation.
func Cover(t testing.TB, cluster *testnats.CatchupCluster, service *catchup.Service, run *RunClock) {
	t.Helper()
	const bound = 3 * time.Minute
	until := run.Now() + bound
	for slotsHeld(t, service) == 0 {
		if run.Now() >= until {
			t.Fatalf("after %s on its slot clock the replica covers no rate slot", bound)
		}
		run.Step(t, time.Second)
	}
	run.Step(t, time.Second)
	interest := strings.NewReplacer("*", "interest", ">", "interest")
	for _, subject := range StoredReadSubjects() {
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, interest.Replace(subject))
	}
}

// slotsHeld is the envoy_catchup_slots_held that service's /metrics serves.
func slotsHeld(t testing.TB, service *catchup.Service) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), catchup.SlotsHeldSeries+" "); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return n
		}
	}
	t.Fatalf("the replica's /metrics serves no %s", catchup.SlotsHeldSeries)
	return 0
}

// Histories is a test reader of the sessions' verified transition histories
// (catchup.ProfileHistory), test-written from the transition contract's current-profile result,
// which no reader of this module serves yet: it answers each session the reading a test set for it
// (Set) or the error it set (Fail), and any other session as one created native, whose verified
// history holds no transition of it under the native baseline (CreatedNative).
type Histories struct {
	mu       sync.Mutex
	readings map[string]catchup.ProfileReading
	failures map[string]error
	reads    map[string]int
}

// NewHistories is a Histories that answers every session as one created native.
func NewHistories() *Histories {
	return &Histories{readings: map[string]catchup.ProfileReading{}, failures: map[string]error{}, reads: map[string]int{}}
}

// HistoryHead is the verified head every reading CreatedNative builds names.
const HistoryHead = "verified-head-of-the-test-chain"

// CreatedNative is the reading of a session created native: no transition holds it, and its
// verified baseline profile is native.
func CreatedNative() catchup.ProfileReading {
	return catchup.ProfileReading{Head: HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileNative, Version: "1"}}
}

// Set makes h answer reading for session sid from now on.
func (h *Histories) Set(sid string, reading catchup.ProfileReading) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.failures, sid)
	h.readings[sid] = reading
}

// Fail makes every read of session sid fail with err from now on.
func (h *Histories) Fail(sid string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.readings, sid)
	h.failures[sid] = err
}

// Reading is the reading h answers for session sid: the one a test set, or CreatedNative's where none
// is set or every read fails. It counts no read.
func (h *Histories) Reading(sid string) catchup.ProfileReading {
	h.mu.Lock()
	defer h.mu.Unlock()
	if reading, ok := h.readings[sid]; ok {
		return reading
	}
	return CreatedNative()
}

// Reads is how many times a service has read session sid's history from h (ReadProfile).
func (h *Histories) Reads(sid string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads[sid]
}

// ReadProfile answers session sid's reading, or its error.
func (h *Histories) ReadProfile(_ context.Context, sid string) (catchup.ProfileReading, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads[sid]++
	if err, ok := h.failures[sid]; ok {
		return catchup.ProfileReading{}, err
	}
	if reading, ok := h.readings[sid]; ok {
		return reading, nil
	}
	return CreatedNative(), nil
}
