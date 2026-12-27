//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const readinessSubject = "$KV." + fanoutready.Bucket + "." + fanoutready.Key

// startDispatch is a fake Dispatch of the start check's rows: it answers each GET with the /healthz
// body the test set, or, while silent, holds each request with no answer until its client gives up.
type startDispatch struct {
	server *httptest.Server
	mu     sync.Mutex
	body   []byte
	silent bool
}

func newStartDispatch(t *testing.T, body []byte) *startDispatch {
	t.Helper()
	d := &startDispatch{body: body}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		body, silent := d.body, d.silent
		d.mu.Unlock()
		if silent {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(d.server.Close)
	return d
}

func (d *startDispatch) answer(body []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.body, d.silent = body, false
}

func (d *startDispatch) silence() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.silent = true
}

// startClock is a replica's clock, ahead of the test's by what the test sets.
type startClock struct{ ahead atomic.Int64 }

func (c *startClock) now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

type refusedOwnership struct{ reader *bus.Client }

func (o refusedOwnership) Owned(ctx context.Context) (bool, string) {
	ownership, err := fanoutready.Read(ctx, o.reader, time.Now())
	if err != nil {
		return false, err.Error()
	}
	return ownership.Owned, ownership.Reason
}

// startConfig is what a replica of the start check's rows reads: Dispatch's /healthz at dispatch,
// with its address unset where dispatch is nil; fan-out's ownership through ownership, the
// program's reader (one fanoutready.Reader on its storage connection) where nil; and its clock.
type startConfig struct {
	dispatch  *startDispatch
	ownership catchup.PartitionOwnership
	clock     *startClock
}

// checkedReplica is a replica started with the program's start check, and its log.
type checkedReplica struct {
	*replica
	logs *logtest.Buffer
}

// newStartRig is a rig whose cluster also holds fan-out's bucket envoy_fanout.
func newStartRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, rigConfig{daemonTokens: startCallers.daemonTokens, dispatchIdentities: append([]string{"readiness-refused"}, startCallers.dispatchIdentities...)})
	catchuptest.Create(t, r.cluster, testnats.CatchupFanoutStore())
	return r
}

// startChecked starts a replica on config whose connections reach member 0 through proxies that
// record each publish, as rig.start does, and returns once Start returns, whether the replica then
// serves or waits at its start check.
func (r *rig) startChecked(t *testing.T, config startConfig) *checkedReplica {
	t.Helper()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	pinned := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	logs := &logtest.Buffer{}
	env := []string{catchup.NATSURLsSetting + "=" + proxy.URL()}
	if config.dispatch != nil {
		env = append(env, catchup.DispatchHealthURLSetting+"="+config.dispatch.server.URL)
	}
	slotRun := catchuptest.NewRunClock()
	service := catchuptest.NewWith(t, r.cluster, func(c *catchup.Config) {
		c.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		if config.clock != nil {
			c.Now = config.clock.now
		}
		c.Step, c.Ownership = nil, config.ownership
		if config.dispatch == nil {
			c.Settings.DispatchHealthURL = ""
		}
		catchup.SetHooks(c, catchup.Hooks{PinnedURLs: []string{pinned.URL()}})
		catchup.SetSlotHooks(c, catchup.SlotHooks{Clock: slotRun.Clock(1)})
	}, env...)
	if err := service.Start(testnats.Context(t)); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	return &checkedReplica{replica: &replica{name: "checked", proxy: proxy, pinned: pinned, service: service, slotRun: slotRun}, logs: logs}
}

// facts counts the start checks whose line named fact.
func (c *checkedReplica) facts(fact string) int {
	return strings.Count(c.logs.Lines(`"fact":"`+fact+`"`), "\n")
}

// catchupSubscriptions is each subscription of the store account on member that only a catch-up
// replica makes, one on an endpoint's subject (catchuptest.EndpointSubjects), on a stored-read
// subject (catchuptest.StoredReadSubjects) or under $SRV., as the member's monitoring endpoint
// lists them (subsz).
func catchupSubscriptions(t *testing.T, cluster *testnats.CatchupCluster, member int) []string {
	t.Helper()
	endpoints := map[string]bool{}
	for _, subject := range slices.Concat(catchuptest.EndpointSubjects(), catchuptest.StoredReadSubjects()) {
		endpoints[subject] = true
	}
	var catchups []string
	for _, sub := range listedSubscriptions(t, cluster, member) {
		if endpoints[sub.Subject] || strings.HasPrefix(sub.Subject, "$SRV.") {
			catchups = append(catchups, sub.Subject)
		}
	}
	return catchups
}

// listedSubscription is one subscription a member's subsz lists: its subject, its queue group, ""
// for none, the messages the member delivered to it, and the id of the client connection that
// holds it.
type listedSubscription struct {
	Subject string `json:"subject"`
	Queue   string `json:"qgroup"`
	Msgs    int64  `json:"msgs"`
	Cid     uint64 `json:"cid"`
}

// listedSubscriptions is each subscription of the store account's clients on member, as the
// member's monitoring endpoint lists them (subsz).
func listedSubscriptions(t *testing.T, cluster *testnats.CatchupCluster, member int) []listedSubscription {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, cluster.Servers[member].MonitorURL()+"/subsz?subs=1&limit=100000&acc="+testnats.CatchupStoreAccount, nil)
	if err != nil {
		t.Fatalf("the subsz request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read member %s's subsz: %v", cluster.Name(member), err)
	}
	defer func() { _ = response.Body.Close() }()
	var listed struct {
		Subscriptions []listedSubscription `json:"subscriptions_list"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listed); err != nil {
		t.Fatalf("decode member %s's subsz: %v", cluster.Name(member), err)
	}
	return listed.Subscriptions
}

// startWrites are the publishes among subjects that a replica serving nothing makes none of: a key
// or record write, an acknowledgement, a frame, an answer, and a pull of the queue or of the owner
// retirements, which takes work it would then act on.
func startWrites(subjects []string) []string {
	var writes []string
	for _, subject := range subjects {
		for _, prefix := range []string{"$KV.", "notifications.", "$JS.ACK.", native.SessionLivePrefix, "_R_.", "_INBOX_envoy.", "$JS.API.CONSUMER.MSG.NEXT."} {
			if strings.HasPrefix(subject, prefix) {
				writes = append(writes, subject)
				break
			}
		}
	}
	return writes
}

// requireServesNothing waits for two start checks of the replica that name fact, a whole check
// period of its wait, or for member 0, the member its connections reach, to list a subscription of
// its endpoints, the reading of a replica that serves, and fails the test unless it serves nothing
// and waits as the start check's rule says: member 0 lists no subscription of its endpoints or
// under $SRV.; $SRV.PING.envoy-catchup and a request of each type that catch-up answers have no
// responder; its connections published no write; /healthz and /readyz each answer 200 healthy; and
// envoy_catchup_start_waiting is 1 only for Dispatch's step or fan-out's ownership.
func (c *checkedReplica) requireServesNothing(t *testing.T, r *rig, fact string) {
	t.Helper()
	testwait.Until(t, "two start checks of the replica to name "+fact+", or the replica to subscribe to its endpoints", func() (string, bool) {
		return c.logs.String(), c.facts(fact) >= 2 || len(catchupSubscriptions(t, r.cluster, 0)) > 0
	})
	if subs := catchupSubscriptions(t, r.cluster, 0); len(subs) > 0 {
		t.Errorf("while the replica waits at its start, member %s lists its subscriptions %v, want none of catch-up's", r.cluster.Name(0), subs)
	}
	if answer, err := r.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Errorf("while the replica waits at its start, $SRV.PING.%s answered %v (%v), want no responder", catchup.ServiceName, answer, err)
	}
	answersNoRequest(t, r, "while the replica waits at its start")
	if err := catchup.FlushForTest(testwait.Context(t), c.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}
	if writes := startWrites(slices.Concat(c.subjects(t), c.pinnedSubjects(t))); len(writes) > 0 {
		t.Errorf("while the replica waits at its start, its connections published %v, want no write", writes)
	}
	requireHealthAnswers(t, c.service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusOK)
	var want int64 = 1
	if fact == catchup.FactBucketRecovery {
		want = 0
	}
	if got := scrape(t, c.service).values[catchup.StartWaitingSeries]; got != want {
		t.Errorf("while the replica waits on %s, %s is %d, want %d", fact, catchup.StartWaitingSeries, got, want)
	}
	if got := counter(t, c.service, catchup.SlotsHeldSeries); got != 0 {
		t.Errorf("while the replica waits on %s, %s is %d, want 0", fact, catchup.SlotsHeldSeries, got)
	}
}

func putReadiness(t *testing.T, r *rig, data []byte) {
	t.Helper()
	if _, err := r.js.Publish(testnats.Context(t), readinessSubject, data); err != nil {
		t.Fatalf("store fan-out's readiness entry: %v", err)
	}
	awaitReadinessCopies(t, r)
}

func removeReadiness(t *testing.T, r *rig) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), "KV_"+fanoutready.Bucket)
	if err != nil {
		t.Fatalf("open fan-out's bucket: %v", err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(readinessSubject)); err != nil {
		t.Fatalf("purge fan-out's readiness entry: %v", err)
	}
	awaitReadinessCopies(t, r)
}

func awaitReadinessCopies(t *testing.T, r *rig) {
	t.Helper()
	js, err := r.operator.JetStream()
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	// A direct get may read any replica, so none may retain the previous row's entry.
	testnats.AwaitSettledStream(t, js, "KV_"+fanoutready.Bucket)
}

// readinessOf is fan-out's readiness body of partitions partitions whose OwnerPhases lists slots, in
// that order, each in phase active.
func readinessOf(partitions int, slots ...string) listenerwire.Health {
	body := catchuptest.FanoutReadiness()
	body.Partitions = partitions
	body.OwnerPhases = nil
	for _, slot := range slots {
		body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: slot, Phase: listenerwire.FanoutReadinessActive})
	}
	return body
}

// partitionSlots are the slots of partitions 0 to partitions-1.
func partitionSlots(partitions int) []string {
	slots := make([]string, partitions)
	for p := range partitions {
		slots[p] = strconv.Itoa(p)
	}
	return slots
}

// readinessWith is fan-out's readiness body of four partitions, each owner active but partition 2,
// whose owner is in phase.
func readinessWith(phase string) listenerwire.Health {
	body := readinessOf(4, partitionSlots(4)...)
	body.OwnerPhases[2].Phase = phase
	return body
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart1Of10(t *testing.T) {
	startCheckPart(t, 1)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart2Of10(t *testing.T) {
	startCheckPart(t, 2)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart3Of10(t *testing.T) {
	startCheckPart(t, 3)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart4Of10(t *testing.T) {
	startCheckPart(t, 4)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart5Of10(t *testing.T) {
	startCheckPart(t, 5)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart6Of10(t *testing.T) {
	startCheckPart(t, 6)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart7Of10(t *testing.T) {
	startCheckPart(t, 7)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart8Of10(t *testing.T) {
	startCheckPart(t, 8)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart9Of10(t *testing.T) {
	startCheckPart(t, 9)
}

func TestCatchUpServesOnlyOnceDispatchReportsTheStepOnPart10Of10(t *testing.T) {
	startCheckPart(t, 10)
}

const startCheckParts = 10

func startCheckPart(t *testing.T, part int) {
	r := newStartRig(t)
	for i, row := range startCheckRows() {
		if i%startCheckParts == part-1 {
			t.Run(row.name, func(t *testing.T) { row.run(t, r.on(t)) })
		}
	}
}

type startCheckRow struct {
	name string
	run  func(t *testing.T, r *rig)
}

func stepOn(t *testing.T) *startDispatch {
	return newStartDispatch(t, catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
}

func waitsOnDispatch(state catchuptest.DispatchState) func(*testing.T, *rig) {
	return func(t *testing.T, r *rig) {
		catchuptest.FanoutOwned(t, r.cluster)
		c := r.startChecked(t, startConfig{dispatch: newStartDispatch(t, catchuptest.DispatchHealthz(t, state))})
		c.requireServesNothing(t, r, catchup.FactDispatchStep)
	}
}

func waitsOnEntry(body listenerwire.Health) func(*testing.T, *rig) {
	return func(t *testing.T, r *rig) {
		catchuptest.PutFanoutReadiness(t, r.cluster, body)
		c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
		c.requireServesNothing(t, r, catchup.FactFanoutOwnership)
	}
}

func servesAtOnce(body listenerwire.Health) func(*testing.T, *rig) {
	return func(t *testing.T, r *rig) {
		catchuptest.PutFanoutReadiness(t, r.cluster, body)
		c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
		c.requireServesAtOnce(t, r)
	}
}

func noStartedAt() listenerwire.CatchupBucketRecoveryRecord {
	return listenerwire.CatchupBucketRecoveryRecord{ReplacedStreamID: "test-written-replaced-bucket"}
}

func noStreamID() listenerwire.CatchupBucketRecoveryRecord {
	return listenerwire.CatchupBucketRecoveryRecord{StartedAt: time.Now().UTC()}
}

func chainCut() listenerwire.CatchupBucketRecoveryRecord {
	return listenerwire.CatchupBucketRecoveryRecord{StartedAt: time.Now().UTC(), ChainCut: new(true)}
}

func newForm() listenerwire.CatchupBucketRecoveryRecord {
	return listenerwire.CatchupBucketRecoveryRecord{ReplacedStreamID: "test-written-replaced-bucket", StartedAt: time.Now().UTC()}
}

func bucketRestores(t *testing.T, r *rig, restores ...listenerwire.CatchupBucketRecoveryRecord) []listenerwire.CatchupBucketRecoveryRecord {
	t.Helper()
	epoch := nextHeadEpoch(t, r.streamInfo(bus.Stream).Config.Sources)
	through := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	identity := r.writer.ContextRecordsIdentity()
	records := slices.Clone(restores)
	for i := range records {
		records[i].RecoveryID, records[i].RestoredThrough = "test-written-bucket-recovery", through
		records[i].Epoch = epoch + uint64(i)
		records[i].PreviousStreamID, records[i].StreamID = identity, "test-written-bucket-epoch-"+strconv.FormatUint(records[i].Epoch, 10)
		identity = records[i].StreamID
	}
	writeBucketRecords(t, r, records...)
	catchuptest.AttachHeadSource(t, r.cluster, records[len(records)-1].Epoch, through+1)
	return records
}

func unservedRestores(t *testing.T, r *rig, restores ...listenerwire.CatchupBucketRecoveryRecord) []listenerwire.CatchupBucketRecoveryRecord {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatalf("open %s: %v", catchuptest.ContextRecordsStream, err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(servedKeySubject)); err != nil {
		t.Fatalf("purge the served key: %v", err)
	}
	before := r.streamInfo(catchuptest.ContextRecordsStream).Config.Metadata
	t.Cleanup(func() {
		config := r.streamInfo(catchuptest.ContextRecordsStream).Config
		config.Metadata = before
		if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
			t.Errorf("take the test-written recovery records off %s: %v", catchuptest.ContextRecordsStream, err)
		}
	})
	catchuptest.FanoutOwned(t, r.cluster)
	return bucketRestores(t, r, restores...)
}

func waitsOnRecord(held int, restores ...listenerwire.CatchupBucketRecoveryRecord) func(*testing.T, *rig) {
	return func(t *testing.T, r *rig) {
		records := unservedRestores(t, r, restores...)
		c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
		c.requireWaitsOnRecord(t, r, records[held])
	}
}

func servesAfterRestores(restores ...listenerwire.CatchupBucketRecoveryRecord) func(*testing.T, *rig) {
	return func(t *testing.T, r *rig) {
		unservedRestores(t, r, restores...)
		c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
		c.requireServesAtOnce(t, r)
	}
}

func recoveryRecordAttribute(record listenerwire.CatchupBucketRecoveryRecord) string {
	return `"record":"` + listenerwire.CatchupRecoveryMetadataPrefix + record.StreamID + `"`
}

func passLeavesTheRetiredHead(t *testing.T, r *rig, service *catchup.Service, record listenerwire.CatchupBucketRecoveryRecord) {
	t.Helper()
	const refreshAge, deleteAge = time.Second, 2 * time.Second
	c, retired := collectableRetirement(t, r)
	untilWallClock(t, time.Now().Add(deleteAge))
	collector := catchup.NewCollectorForTest(service, catchup.CollectionAges{Refresh: refreshAge, Delete: deleteAge})
	if err := collector.Pass(testnats.Context(t)); err != nil {
		t.Logf("the pass that met the record %s: %v", record.StreamID, err)
	}
	leftWhole(t, r, c, retired, "the pass that met the record "+record.StreamID)
	record.StartedAt = time.Now().UTC()
	writeBucketRecords(t, r, record)
	collectionPass(t, collector)
	collectedRetirement(t, r, c, "72h")
}

func startCheckRows() []startCheckRow {
	otherService := catchuptest.FanoutReadiness()
	otherService.Service = "envoy-listener"
	routerAcquiring := readinessOf(4, append(partitionSlots(4), listenerwire.FanoutRouterSlot)...)
	routerAcquiring.OwnerPhases[4].Phase = "acquiring"
	return []startCheckRow{
		{"step_off", waitsOnDispatch(catchuptest.DispatchStepOffState)},
		{"turn_on_pending", waitsOnDispatch(catchuptest.DispatchTurnOnPendingState)},
		{"no_step_report", waitsOnDispatch(catchuptest.DispatchNoNativeRemovalState)},
		{"entry_older", func(t *testing.T, r *rig) {
			catchuptest.FanoutOwned(t, r.cluster)
			clock := &startClock{}
			clock.ahead.Store(int64(fanoutready.Freshness + time.Second))
			c := r.startChecked(t, startConfig{dispatch: stepOn(t), clock: clock})
			c.requireServesNothing(t, r, catchup.FactFanoutOwnership)
		}},
		{"address_unset", func(t *testing.T, r *rig) {
			catchuptest.FanoutOwned(t, r.cluster)
			c := r.startChecked(t, startConfig{})
			c.requireServesNothing(t, r, catchup.FactDispatchStep)
		}},
		{"entry_missing", func(t *testing.T, r *rig) {
			removeReadiness(t, r)
			c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
			c.requireServesNothing(t, r, catchup.FactFanoutOwnership)
		}},
		{"healthz_silent", func(t *testing.T, r *rig) {
			catchuptest.FanoutOwned(t, r.cluster)
			dispatch := newStartDispatch(t, nil)
			dispatch.silence()
			c := r.startChecked(t, startConfig{dispatch: dispatch})
			c.requireServesNothing(t, r, catchup.FactDispatchStep)
		}},
		{"entry_not_found", func(t *testing.T, r *rig) {
			if err := r.js.DeleteStream(testnats.Context(t), "KV_"+fanoutready.Bucket); err != nil {
				t.Fatalf("delete fan-out's bucket: %v", err)
			}
			r.cluster.AwaitMetaApplied(t)
			t.Cleanup(func() { catchuptest.Create(t, r.cluster, testnats.CatchupFanoutStore()) })
			c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
			c.requireServesNothing(t, r, catchup.FactFanoutOwnership)
		}},
		{"entry_read_refused", func(t *testing.T, r *rig) {
			catchuptest.FanoutOwned(t, r.cluster)
			denied := &bus.Client{Conn: r.cluster.Connect(t, 1, r.cluster.Dispatch(t, "readiness-refused"))}
			c := r.startChecked(t, startConfig{dispatch: stepOn(t), ownership: refusedOwnership{reader: denied}})
			c.requireServesNothing(t, r, catchup.FactFanoutOwnership)
		}},
		{"entry_undecodable", func(t *testing.T, r *rig) {
			putReadiness(t, r, []byte("fan-out owns its partitions"))
			c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
			c.requireServesNothing(t, r, catchup.FactFanoutOwnership)
		}},
		{"entry_other_service", waitsOnEntry(otherService)},
		{"entry_acquiring", waitsOnEntry(readinessWith("acquiring"))},
		{"entry_partition_missing", waitsOnEntry(readinessOf(4, "0", "1", "3"))},
		{"entry_no_list", waitsOnEntry(readinessOf(4))},
		{"entry_no_partitions", waitsOnEntry(readinessOf(0, partitionSlots(4)...))},
		{"entry_router_acquiring", waitsOnEntry(routerAcquiring)},
		{"entry_damaged", waitsOnEntry(readinessWith("damaged"))},
		{"entry_retiring", waitsOnEntry(readinessWith("retiring"))},
		{"entry_duplicate_leaves_one_out", waitsOnEntry(readinessOf(4, "0", "1", "1", "3"))},
		{"row06_both_late_in_process", func(t *testing.T, r *rig) {
			removeReadiness(t, r)
			dispatch := newStartDispatch(t, catchuptest.DispatchHealthz(t, catchuptest.DispatchTurnOnPendingState))
			c := r.startChecked(t, startConfig{dispatch: dispatch})
			testwait.Until(t, "a start check to name Dispatch's step and fan-out's ownership", func() (string, bool) {
				return c.logs.String(), c.facts(catchup.FactDispatchStep) >= 1 && c.facts(catchup.FactFanoutOwnership) >= 1
			})
			if got := scrape(t, c.service).values[catchup.StartWaitingSeries]; got != 1 {
				t.Errorf("while the replica waits at its start, %s is %d, want 1", catchup.StartWaitingSeries, got)
			}

			dispatch.answer(catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
			catchuptest.FanoutOwned(t, r.cluster)
			c.requireServesWithinThreeChecks(t, r, "Dispatch reported the step on and fan-out's entry showed its partitions owned")
		}},
		{"entry_second_active_entry", waitsOnEntry(readinessOf(4, "0", "1", "2", "3", "1"))},
		{"entry_slot_p", waitsOnEntry(readinessOf(4, "0", "1", "2", "3", "4"))},
		{"entry_partitions_257", waitsOnEntry(readinessOf(257, partitionSlots(257)...))},
		{"entry_older_than_an_earlier_read", func(t *testing.T, r *rig) {
			admin, err := r.operator.JetStream()
			if err != nil {
				t.Fatalf("open the operator's JetStream: %v", err)
			}
			config := testnats.CatchupFanoutStore().Config()
			config.AllowDirect = false
			if _, err := admin.UpdateStream(&config, natsgo.Context(testnats.Context(t))); err != nil {
				t.Fatalf("leave direct answers to the lagging replica: %v", err)
			}
			r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, config.Name)
			t.Cleanup(func() {
				config.AllowDirect = true
				if _, err := admin.UpdateStream(&config, natsgo.Context(testnats.Context(t))); err != nil {
					t.Errorf("restore direct gets: %v", err)
				}
				r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, config.Name)
			})
			newer, err := json.Marshal(otherService)
			if err != nil {
				t.Fatalf("encode the newer entry: %v", err)
			}
			older, err := json.Marshal(readinessOf(4, partitionSlots(4)...))
			if err != nil {
				t.Fatalf("encode the older entry: %v", err)
			}
			direct := "$JS.API.DIRECT.GET." + config.Name + "." + readinessSubject
			var answers atomic.Int64
			lagging := r.cluster.Connect(t, 2, r.cluster.Operator)
			sub, err := lagging.Subscribe(direct, func(msg *natsgo.Msg) {
				reply := natsgo.NewMsg(msg.Reply)
				reply.Header.Set(natsgo.JSStream, config.Name)
				reply.Header.Set(natsgo.JSSubject, readinessSubject)
				reply.Header.Set(natsgo.JSTimeStamp, time.Now().UTC().Format(time.RFC3339Nano))
				reply.Header.Set(natsgo.JSSequence, "3")
				reply.Data = newer
				if answers.Add(1) > 1 {
					reply.Header.Set(natsgo.JSSequence, "2")
					reply.Data = older
				}
				_ = msg.RespondMsg(reply)
			})
			if err != nil {
				t.Fatalf("subscribe the lagging replica: %v", err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if err := lagging.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the lagging replica's subscription: %v", err)
			}
			r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, direct)
			c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
			c.requireServesNothing(t, r, catchup.FactFanoutOwnership)
			if n := answers.Load(); n < 2 {
				t.Errorf("the lagging replica answered %d direct gets, want one for each of the two start checks at least", n)
			}
		}},
		{"step_on_and_owned", servesAtOnce(readinessOf(4, partitionSlots(4)...))},
		{"max_partitions_read_once", servesAtOnce(readinessOf(256, append(partitionSlots(256), listenerwire.FanoutRouterSlot)...))},
		{"row16_new_form_in_process", servesAfterRestores(newForm())},
		{"row14_no_started_at_in_process", func(t *testing.T, r *rig) {
			records := unservedRestores(t, r, noStartedAt())
			c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
			c.requireWaitsOnRecord(t, r, records[0])
			bucketRestores(t, r, chainCut())
			c.requireServesWithinThreeChecks(t, r, "a restore that marks a cut wrote its record above the one the start check named")
		}},
		{"row14_no_stream_id_in_process", waitsOnRecord(0, noStreamID())},
		{"row14_above_a_cut_in_process", waitsOnRecord(1, chainCut(), noStartedAt())},
		{"row14_between_cuts_in_process", servesAfterRestores(chainCut(), noStartedAt(), chainCut())},
		{"row15_below_a_cut_in_process", servesAfterRestores(noStartedAt(), chainCut())},
		{"row17_served_exists_in_process", func(t *testing.T, r *rig) {
			records := unservedRestores(t, r, noStartedAt())
			revision, err := operatorKV(t, r).Create(listenerwire.CatchupServedKey, marker(t))
			if err != nil {
				t.Fatalf("store catch-up's marker as another replica: %v", err)
			}
			c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
			c.requireServesAtOnce(t, r)
			if msg := servedRecord(t, r); msg == nil || msg.Sequence != revision {
				t.Errorf("the served key holds %+v, want catch-up's marker at %d", msg, revision)
			}
			passLeavesTheRetiredHead(t, r, c.service, records[0])
		}},
		{"old_form_record_under_a_planted_served_record", func(t *testing.T, r *rig) {
			unservedRestores(t, r, noStartedAt())
			planted := testnats.ServerWritesKey(t, r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, testnats.StreamInfo(catchuptest.ContextRecordsStream), nil)
			c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
			c.requireServesNothing(t, r, catchup.FactBucketRecovery)
			if msg := servedRecord(t, r); msg == nil || msg.Sequence != planted {
				t.Errorf("while the replica waits at its start, the served key holds %+v, want the server's record at %d", msg, planted)
			}
		}},
	}
}

func TestCatchUpKeepsServingWhenDispatchAndFanoutGoSilent(t *testing.T) {
	r := newStartRig(t)
	catchuptest.FanoutOwned(t, r.cluster)
	dispatch := stepOn(t)
	clock := &startClock{}
	c := r.startChecked(t, startConfig{dispatch: dispatch, clock: clock})
	c.requireServing(t, r)

	dispatch.silence()
	clock.ahead.Store(int64(fanoutready.Freshness + time.Minute))
	store := catchup.StoreClientForTest(c.service)
	dropped := store.Connection()
	store.Sever()
	testwait.Until(t, "the storage client to connect again", func() (bool, bool) {
		again := store.Connected() && store.Connection() != dropped
		return again, again
	})
	held := time.Now().Add(3 * catchup.StartCheckEvery)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(held) {
		if subs := catchupSubscriptions(t, r.cluster, 0); len(subs) == 0 {
			t.Fatalf("after its storage connection dropped and connected again, the replica holds no endpoint subscription on member %s, logging:\n%s", r.cluster.Name(0), c.logs.String())
		}
		<-ticker.C
	}
	c.requireServing(t, r)
}

// requireServesAtOnce fails the test unless a replica whose start check reads every fact holding
// serves with no wait: it waits for member 0 to list a subscription of the replica's endpoints, or
// for a start check to name a failing fact, fails the test at such a line, and then requires the
// replica serving (requireServing).
func (c *checkedReplica) requireServesAtOnce(t *testing.T, r *rig) {
	t.Helper()
	testwait.Until(t, "the replica to subscribe to its endpoints, or a start check to name a failing fact", func() (string, bool) {
		return c.logs.String(), len(catchupSubscriptions(t, r.cluster, 0)) > 0 || c.logs.Lines(`"fact":"`) != ""
	})
	if waits := c.logs.Lines(`"fact":"`); waits != "" {
		t.Fatalf("where every fact of its start check holds, the replica waits at its start, logging:\n%s", waits)
	}
	c.requireServing(t, r)
}

func (c *checkedReplica) requireServesWithinThreeChecks(t *testing.T, r *rig, after string) {
	t.Helper()
	due := time.Now().Add(3 * catchup.StartCheckEvery)
	served := testwait.Until(t, "the replica to serve, or a reading past "+due.Format(time.RFC3339Nano), func() (bool, bool) {
		readAt := time.Now()
		serving := len(catchupSubscriptions(t, r.cluster, 0)) > 0
		return serving, serving || readAt.After(due)
	})
	if !served {
		t.Fatalf("the replica serves nothing %s after %s, logging:\n%s", 3*catchup.StartCheckEvery, after, c.logs.String())
	}
	c.requireServing(t, r)
}

func (c *checkedReplica) requireWaitsOnRecord(t *testing.T, r *rig, record listenerwire.CatchupBucketRecoveryRecord) {
	t.Helper()
	c.requireServesNothing(t, r, catchup.FactBucketRecovery)
	lines := c.logs.Lines(`"fact":"` + catchup.FactBucketRecovery + `"`)
	if named := strings.Count(lines, recoveryRecordAttribute(record)); named != strings.Count(lines, "\n") {
		t.Errorf("%d of the replica's start-check lines on the bucket's recovery records name %s, want each:\n%s", named, record.StreamID, lines)
	}
	if msg := servedRecord(t, r); msg != nil {
		t.Errorf("while the replica waits at its start, the served key holds a message at %d", msg.Sequence)
	}
}

// requireServing fails the test unless the replica serves: every member holds the interest of each
// of its endpoints, $SRV.PING.envoy-catchup is answered, a request of each type that catch-up
// answers, the stored reads among them, gets its result, and envoy_catchup_start_waiting is 0.
func (c *checkedReplica) requireServing(t *testing.T, r *rig) {
	t.Helper()
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
	ping, err := r.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil)
	if err != nil {
		t.Fatalf("$SRV.PING.%s: %v", catchup.ServiceName, err)
	}
	var pong micro.Ping
	if err := json.Unmarshal(ping.Data, &pong); err != nil || pong.Name != catchup.ServiceName {
		t.Errorf("$SRV.PING.%s answered %s (%v), want the service's ping", catchup.ServiceName, ping.Data, err)
	}
	r.on(t).cover(c.replica)
	answersEachRequest(t, r, true)
	if got := scrape(t, c.service).values[catchup.StartWaitingSeries]; got != 0 {
		t.Errorf("while the replica serves, %s is %d, want 0", catchup.StartWaitingSeries, got)
	}
}

func TestABadConfirmationRecordDoesNotSuppressTheNoSlotAlertDuringTheStartWait(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.launch("waiting", 0, replicaConfig{
		step: confirmationStepOff{},
		hooks: catchup.Hooks{WriterTurn: func(ctx context.Context) {
			<-ctx.Done()
		}},
	})
	if got := counter(t, a.service, catchup.StartWaitingSeries); got != 1 {
		t.Fatalf("a healthy replica waiting for Dispatch reports start_waiting %d, want 1", got)
	}
	if _, err := r.js.Publish(testnats.Context(t), native.CatchupVisibilitySubject, []byte(`{"form":4,"stream_id":"control","confirmed":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), a.service); err != nil {
		t.Fatal(err)
	}
	if got := counter(t, a.service, catchup.RecordFormRefusedSeries); got != 1 {
		t.Fatalf("the replica counted %d bad confirmation records, want 1", got)
	}
	if got := counter(t, a.service, catchup.StartWaitingSeries); got != 0 {
		t.Fatalf("after reading a bad confirmation record during the start wait, start_waiting is %d, want 0 so the no-slot alert is not suppressed", got)
	}
}

func TestAFailedRecoveryReadExportsNoSlotAndNoSuppressedStartWait(t *testing.T) {
	r := newStartRig(t)
	catchuptest.FanoutOwned(t, r.cluster)
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+"unreadable"] = "{"
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	c := r.startChecked(t, startConfig{dispatch: stepOn(t)})
	c.requireServesNothing(t, r, catchup.FactBucketRecovery)
	if lines := c.logs.Lines(`"fact":"bucket_recovery"`); !strings.Contains(lines, `"error":`) {
		t.Fatalf("the failed recovery read did not log its error:\n%s", lines)
	}
}
