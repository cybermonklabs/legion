//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

func TestTheServiceReplacesOnlyItsEndedPinnedClient(t *testing.T) {
	service, proxy, _ := newPinnedLifecycleService(t)
	startCtx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	if err := service.Start(startCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	original, err := catchup.PinnedForTest(service)
	if err != nil || original == nil {
		t.Fatalf("the started service has pinned client %p, error %v", original, err)
	}
	if got := proxy.Relayed(); got != 1 {
		t.Fatalf("startup relayed %d pinned connections, want 1", got)
	}
	// Before it serves, the pinned client reads what the start check needs of the bucket: it opens the
	// bucket and reads served at the stream's leader, then the stream's recovery records. Its one write
	// at the start is its store of served: the guard's read of the bucket's stream, then the create.
	// Beside them each try of the confirmation record's writer reads ENVOY_CONTROL's identity and then
	// its newest record; the writer tries at its start and again once the replica's first read of the
	// copies starts it under ENVOY_CONTROL's identity, so how many tries reach the proxy before Start
	// returns is the writer's timing. Nothing reads ENVOY_NOTIFICATIONS.
	info := "$JS.API.STREAM.INFO." + catchuptest.ContextRecordsStream
	bucket := []string{info, info, "$JS.API.STREAM.MSG.GET." + catchuptest.ContextRecordsStream, info, info, servedKeySubject}
	identity, newest := "$JS.API.STREAM.INFO."+native.ControlStream, "$JS.API.STREAM.MSG.GET."+native.ControlStream
	subjects := proxy.TakeSubjects(t)
	var stores []string
	identities, newests, unpaired := 0, 0, false
	for _, subject := range subjects {
		switch subject {
		case identity:
			identities++
		case newest:
			newests++
			unpaired = unpaired || newests > identities
		default:
			stores = append(stores, subject)
		}
	}
	if !slices.Equal(stores, bucket) || newests == 0 || unpaired {
		t.Fatalf("the idle pinned client published on %v, want its start check and its store of served %v and the confirmation writer's tries, each a read of %s and then of %s, and no stream-subject read", subjects, bucket, identity, newest)
	}

	proxy.Cut()
	health := waitPinnedUnavailable(t, service)
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusOK)
	if _, err := original.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the old pinned client after the cut answered %v, want ErrConnectionEnded", err)
	}

	proxy.Restore()
	replacement := testwait.Until(t, "the replacement pinned connection", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(service)
		return client, err == nil && client != original
	})
	requireHealthAnswers(t, service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusOK)
	if replacement == nil || replacement == original {
		t.Fatalf("replacement pinned client %p, original %p", replacement, original)
	}
	if got := proxy.Relayed(); got != 2 {
		t.Fatalf("restoring the pinned link relayed %d connections, want exactly 2", got)
	}
	if _, err := replacement.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); err != nil {
		t.Fatalf("the replacement cannot read as the storage identity: %v", err)
	}
	if original.Connected() {
		t.Fatal("the old pinned client reconnected after restore")
	}
	if _, err := original.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the old pinned client after restore answered %v, want ErrConnectionEnded", err)
	}
	if got := proxy.Relayed(); got != 2 {
		t.Fatalf("calling the old client relayed another connection: %d, want 2", got)
	}

	if err := service.Stop(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	requirePinnedWatcherEnded(t, service)
	if replacement.Connected() {
		t.Fatal("Stop left the latest pinned client connected")
	}
	if _, err := replacement.StreamStatus(testwait.Context(t), "KV_"+native.ContextRecordsBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the latest pinned client after Stop answered %v, want ErrConnectionEnded", err)
	}
	proxy.Cut()
	proxy.Restore()
	if got := proxy.Relayed(); got != 2 {
		t.Fatalf("the joined watcher or stopped client dialled after restore: relayed %d, want 2", got)
	}
}

func TestTheServiceStaysStartingUntilItsPinnedConnectionExists(t *testing.T) {
	service, proxy, logs := newPinnedLifecycleService(t)
	proxy.Cut()
	started := make(chan error, 1)
	go func() { started <- service.Start(testwait.Context(t)) }()
	health := testwait.Until(t, "startup to wait for the pinned connection", func() (listenerwire.Health, bool) {
		health := service.Health()
		return health, health.Status != listenerwire.HealthStarting || health.Error == "waiting for the pinned connection to NATS"
	})
	if health.Status != listenerwire.HealthStarting {
		t.Fatalf("startup with the pinned link cut reports %+v, want starting", health)
	}
	requireHealthAnswers(t, service, health, http.StatusOK, http.StatusServiceUnavailable)
	if client, err := catchup.PinnedForTest(service); client != nil || catchup.PinnedRefusalCodeForTest(err) != listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("startup has pinned client %p, error %v, want unavailable", client, err)
	}
	testwait.Until(t, "a foreground pinned dial to fail while startup keeps waiting", func() (int, bool) {
		records := logs.Records()
		for _, record := range records {
			if record.Message == "catch-up waits for the pinned connection to NATS" {
				return len(records), true
			}
		}
		return len(records), false
	})
	proxy.Restore()
	if err := testwait.Receive(t, "startup after the pinned link is restored", started); err != nil {
		t.Fatal(err)
	}
	if got := proxy.Relayed(); got != 1 {
		t.Fatalf("startup relayed %d pinned connections, want 1", got)
	}
	if health := service.Health(); health.Status != listenerwire.HealthHealthy {
		t.Fatalf("startup after restore reports %+v, want healthy", health)
	}
}

func TestStopJoinsThePinnedWatcherWhileItsConnectionIsUnavailable(t *testing.T) {
	service, proxy, _ := newPinnedLifecycleService(t)
	if err := service.Start(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	proxy.Cut()
	waitPinnedUnavailable(t, service)
	if err := service.Stop(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	requirePinnedWatcherEnded(t, service)
	before := proxy.Relayed()
	proxy.Restore()
	if client, err := catchup.PinnedForTest(service); client != nil || catchup.PinnedRefusalCodeForTest(err) != listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("Stop left pinned client %p, error %v, want unavailable", client, err)
	}
	if got := proxy.Relayed(); got != before {
		t.Fatalf("the joined watcher dialled after restore: relayed %d, want %d", got, before)
	}
}

func TestStopBoundsThePinnedWatcherJoinAndClosesALateDial(t *testing.T) {
	service, proxy, _ := newPinnedLifecycleService(t)
	proxy.Freeze()
	defer proxy.Restore()
	started := make(chan error, 1)
	go func() { started <- service.Start(testwait.Context(t)) }()
	testwait.Until(t, "the foreground pinned handshake to reach the frozen proxy", func() (int, bool) {
		relayed := proxy.Relayed()
		return relayed, relayed > 0
	})
	stopCtx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	if err := service.Stop(stopCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop with an ended context answered %v, want context.Canceled", err)
	}
	if err := testwait.Receive(t, "Start to end before the frozen dial answers", started); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start after Stop answered %v, want context.Canceled", err)
	}
	proxy.Restore()
	testwait.Receive(t, "the watcher to close the connection dialled after Stop", catchup.PinnedWatcherForTest(service))
	if client := catchup.PinnedClientForTest(service); client != nil {
		t.Fatalf("a dial that finished after Stop installed client %p", client)
	}
}

func newPinnedLifecycleService(t *testing.T) (*catchup.Service, *testnats.Proxy, *logtest.Recorder) {
	t.Helper()
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	logs := &logtest.Recorder{}
	service := catchuptest.NewWith(t, cluster, func(config *catchup.Config) {
		config.Logger = slog.New(logs)
		catchup.SetHooks(config, catchup.Hooks{PinnedURLs: []string{proxy.URL()}})
	})
	return service, proxy, logs
}

// pinnedTokenRig is a started replica whose pinned connection reaches member 0 of cluster through
// proxy, with hooks beside the proxy's, logging to logs.
type pinnedTokenRig struct {
	cluster *testnats.CatchupCluster
	proxy   *testnats.Proxy
	service *catchup.Service
	logs    *logtest.Recorder
}

func startPinnedTokenRig(t *testing.T, config testnats.CatchupClusterConfig, hooks catchup.Hooks) pinnedTokenRig {
	t.Helper()
	config.ResponseThreshold = responseThreshold
	cluster := catchuptest.StartCatchupCluster(t, config)
	catchuptest.CreateStores(t, cluster)
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	hooks.PinnedURLs = []string{proxy.URL()}
	logs := &logtest.Recorder{}
	service := catchuptest.StartWith(t, cluster, func(c *catchup.Config) {
		c.Logger = slog.New(logs)
		catchup.SetHooks(c, hooks)
	})
	return pinnedTokenRig{cluster: cluster, proxy: proxy, service: service, logs: logs}
}

// pinnedName is the start of the name each pinned connection gives the server.
const pinnedName = catchup.ServiceName + "-pinned"

// liveToken is the token the rig's token file holds now.
func (r pinnedTokenRig) liveToken(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(r.cluster.TokenFile())
	if err != nil {
		t.Fatalf("read the cluster's token: %v", err)
	}
	return strings.TrimSpace(string(raw))
}

// firstPinnedClosed is member 0's record of the first pinned connection the replica made, once
// the member holds it closed.
func (r pinnedTokenRig) firstPinnedClosed(t *testing.T) *natsserver.ConnInfo {
	t.Helper()
	return testwait.Until(t, "member 0 to hold the first pinned connection closed", func() (*natsserver.ConnInfo, bool) {
		var first *natsserver.ConnInfo
		for _, conn := range r.cluster.Servers[0].Connections(t) {
			if strings.HasPrefix(conn.Name, pinnedName) && (first == nil || conn.Cid < first.Cid) {
				first = conn
			}
		}
		return first, first != nil && first.Stop != nil
	})
}

// replaced waits for the replica's pinned client to stand on a second relayed connection, and
// returns it.
func (r pinnedTokenRig) replaced(t *testing.T) *bus.Client {
	t.Helper()
	return testwait.Until(t, "a second pinned connection to stand", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(r.service)
		return client, r.proxy.Relayed() >= 2 && err == nil && client.Connected()
	})
}

// pinnedDials yields each request of a pinned dial that the callout reads from now on, until the
// test ends.
func (r pinnedTokenRig) pinnedDials(t *testing.T) <-chan testnats.CatchupCalloutRequest {
	t.Helper()
	requests := r.cluster.Callout().Watch()
	dials := make(chan testnats.CatchupCalloutRequest, 8)
	go func() {
		for {
			select {
			case request := <-requests:
				if strings.HasPrefix(request.Name, pinnedName) {
					select {
					case dials <- request:
					default:
					}
				}
			case <-t.Context().Done():
				return
			}
		}
	}()
	return dials
}

// pinnedEnded waits for client, a pinned client of the replica's, to end.
func pinnedEnded(t *testing.T, client *bus.Client) time.Time {
	t.Helper()
	return testwait.Until(t, "the first pinned connection to end", func() (time.Time, bool) {
		return time.Now(), !client.Connected()
	})
}

// The replica ends its pinned connection 8 minutes (pinnedRenewLead) before the token it
// presented lapses (here Hooks.PinnedRenewBefore, 35 seconds, of a token of 50 seconds), before
// the server would end it at that expiry, so member 0 records the connection closed by its client
// and not as an authentication expiry. The token file holds a later token by then, as the kubelet
// rewrites a projected token at 80% of its life, so one new pinned dial follows that end.
func TestThePinnedConnectionEndsBeforeItsTokenLapsesThenDialsItsReplacement(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 50 * time.Second}, catchup.Hooks{PinnedRenewBefore: 35 * time.Second})
	expiry, err := natscred.Expiry(r.liveToken(t))
	if err != nil {
		t.Fatalf("read the cluster's token's expiry: %v", err)
	}
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	r.cluster.RenewToken(t)
	if endedAt := pinnedEnded(t, original); !endedAt.Before(expiry) {
		t.Fatalf("the first pinned connection ended at %s, not before its token's expiry %s", endedAt.Format(time.RFC3339Nano), expiry.Format(time.RFC3339Nano))
	}
	if closed := r.firstPinnedClosed(t); closed.Reason != natsserver.ClientClosed.String() {
		t.Fatalf("member 0 records the first pinned connection closed for %q, want %q: its replica ended it before its token lapsed", closed.Reason, natsserver.ClientClosed.String())
	}
	if replacement := r.replaced(t); replacement == original || r.proxy.Relayed() != 2 {
		t.Fatalf("after the first pinned connection ended the replica stands on client %p (the first was %p), over %d relayed connections; want one new dial", replacement, original, r.proxy.Relayed())
	}
}

// After the replica ends its pinned connection before the token it presented lapses, it dials no
// replacement while the token file still holds that token, as it does until the kubelet rewrites
// the file: a connection made with that token could not end before the token lapses. The pin
// refuses as unavailable, and readiness is degraded, while the replica waits.
func TestAPinnedConnectionIsNotDialedAgainWithTheTokenItEndedBefore(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 50 * time.Second}, catchup.Hooks{PinnedRenewBefore: 35 * time.Second})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	dials := r.pinnedDials(t)
	pinnedEnded(t, original)
	testwait.Quiet(t, "a pinned dial while the token file holds the token the ended connection presented", dials, 3*time.Second,
		"the replica reads the token file again every second (storeRetryWait), and a replica that dials with whatever token the file holds dials at once; nothing records a dial the replica decided against")
	waitPinnedUnavailable(t, r.service)
	if relayed := r.proxy.Relayed(); relayed != 1 {
		t.Fatalf("while the token file holds the ended connection's token the replica made %d pinned connections, want its first alone", relayed)
	}
}

// lateRewriteBound is how soon after the token file takes a later token the replica that waits
// for one dials its pinned connection with it: it reads the file every second (storeRetryWait),
// and the rest of the bound is room for a loaded machine.
const lateRewriteBound = 10 * time.Second

// Where the kubelet rewrites the token file late, after the replica ended its pinned connection
// and read the file holding the ended connection's token, the replica reads the later token
// within lateRewriteBound and dials one replacement with it, and stands on that connection. The
// test rewrites the file once the replica has logged that it waits for a later token, which is
// the replica's own record of that read.
func TestAPinnedConnectionEndedBeforeALateTokenRewriteIsReplacedWithTheLaterToken(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 50 * time.Second}, catchup.Hooks{PinnedRenewBefore: 35 * time.Second})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	pinnedEnded(t, original)
	waits := testwait.Until(t, "the replica to log that it waits for a later token, or a second pinned connection", func() (bool, bool) {
		if r.proxy.Relayed() > 1 {
			return false, true
		}
		for _, record := range r.logs.Records() {
			if record.Message != "catch-up waits for the pinned connection to NATS" {
				continue
			}
			found := false
			record.Attrs(func(attr slog.Attr) bool {
				found = attr.Key == "error" && strings.Contains(attr.Value.String(), "later token")
				return !found
			})
			if found {
				return true, true
			}
		}
		return false, false
	})
	if !waits {
		t.Fatalf("after the first pinned connection ended the replica dialed it again over %d relayed connections before the token file took a later token, want it waiting for one", r.proxy.Relayed())
	}
	rewrote := time.Now()
	r.cluster.RenewToken(t)
	later := r.liveToken(t)
	dial := testwait.Until(t, "a pinned dial presenting the later token, or the end of lateRewriteBound", func() (*testnats.CatchupCalloutRequest, bool) {
		for _, request := range r.cluster.Callout().Requests() {
			if strings.HasPrefix(request.Name, pinnedName) && request.Token == later && request.Admitted {
				return &request, true
			}
		}
		return nil, time.Since(rewrote) > lateRewriteBound
	})
	if dial == nil {
		t.Fatalf("no pinned dial presented the token the file took after the first pinned connection ended within %s of the rewrite, want one: the replica reads the file again every second", lateRewriteBound)
	}
	if replacement := r.replaced(t); replacement == original || r.proxy.Relayed() != 2 {
		t.Fatalf("after the late rewrite the replica stands on client %p (the first was %p), over %d relayed connections; want one new dial", replacement, original, r.proxy.Relayed())
	}
}

// A writer hold shorter than the storage connection's first reconnect try, which begins and ends
// while the replica waits, after its pinned connection's planned end, for the token file to take a
// later token, meets no pinned dial and refuses no connect; it still ends the storage connection,
// and that connection event starts the confirmation's writer again before the replacement is
// installed, so no read made before the hold counts toward a record after it. The test makes the
// hold by ending the connections the callout admitted while the callout goes on admitting the
// token, so the storage connection's first reconnect is admitted, and then renews the token.
func TestAHoldShorterThanAReconnectWhileThePinnedReplacementWaitsStartsTheWriterAgain(t *testing.T) {
	var ends recorder[authHoldEnd]
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 50 * time.Second}, catchup.Hooks{
		PinnedRenewBefore: 35 * time.Second,
		PinnedEnded:       func(cause string) { ends.add(authHoldEnd{cause: cause, at: time.Now()}) },
	})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	pinnedEnded(t, original)
	before := len(r.cluster.Callout().Requests())
	held := time.Now()
	for member := len(r.cluster.Servers) - 1; member >= 0; member-- {
		if err := r.cluster.ReloadCallout(t, member); err != nil {
			t.Fatalf("reload member %d to end the connections its callout admitted: %v", member, err)
		}
	}
	testwait.Until(t, "the storage connection's reconnect after the hold to be admitted", func() (bool, bool) {
		for _, request := range r.cluster.Callout().Requests()[before:] {
			if request.Admitted && strings.HasPrefix(request.Name, catchup.ServiceName+"-store") {
				return true, true
			}
		}
		return false, false
	})
	for _, request := range r.cluster.Callout().Requests()[before:] {
		if !request.Admitted {
			t.Fatalf("the callout refused %s during a hold that was to refuse nothing", request.Name)
		}
	}
	if relayed := r.proxy.Relayed(); relayed != 1 {
		t.Fatalf("the replica made %d pinned connections by the hold's end, want its first alone: the hold was to meet no pinned dial", relayed)
	}
	r.cluster.RenewToken(t)
	r.replaced(t)
	installed := time.Now()
	if !slices.ContainsFunc(ends.all(), func(end authHoldEnd) bool {
		return end.cause == "storage_connection_changed" && !end.at.Before(held) && end.at.Before(installed)
	}) {
		t.Fatalf("the hold during the pinned replacement's wait did not start the confirmation's writer again before the replacement stood: the writer was told %+v", ends.all())
	}
}

// keptReadsMargin is the test's M where a planned redial must fall inside the writer's wait: long
// enough that the record of a copy read at the rig's start falls due after the pinned
// connection's planned end, 20 seconds in.
const keptReadsMargin = 20 * time.Second

// A storage reconnect before the pinned connection's planned end, as the storage client's keeper
// makes when it moves to the later token ahead of the pin, keeps the confirmation writer's reads
// across the planned redial, since the storage connection's current connection began before that
// end and stays up until the replacement is installed: the writer is told only the planned end,
// and its record of a copy read before the end lands within L + M + 10 s of that read. The keeper
// first presents the later token on a probe connection of another name, which is no such reconnect.
func TestAStorageReconnectBeforeThePinnedEndKeepsTheWritersReads(t *testing.T) {
	var ends recorder[authHoldEnd]
	log := &confirmationLog{}
	h := log.hooks(catchup.Hooks{
		PinnedRenewBefore: 30 * time.Second,
		PinnedEnded:       func(cause string) { ends.add(authHoldEnd{cause: cause, at: time.Now()}) },
	})
	h.ConfirmMargin = keptReadsMargin
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{TokenLife: 50 * time.Second, ResponseThreshold: responseThreshold})
	cluster.Callout().SetSendingLife(confirmationLife)
	catchuptest.CreateStores(t, cluster)
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	h.PinnedURLs = []string{proxy.URL()}
	service := catchuptest.StartWith(t, cluster, func(c *catchup.Config) { catchup.SetHooks(c, h) })
	r := pinnedTokenRig{cluster: cluster, proxy: proxy, service: service, logs: &logtest.Recorder{}}
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	writer := catchuptest.NewWriter(t, r.cluster)
	writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	seq, identity := writer.LastCopy(), writer.ControlIdentity()
	read := log.read(t, identity, seq)
	// The later token lives minutes, so the replacement's own planned end comes long after the
	// record is due, and the storage client's keeper moves to it at once, before the planned end.
	store := catchup.StoreClientForTest(r.service)
	socket := store.Connection()
	reconnects := socket.Stats().Reconnects
	renewed := time.Now().Add(5 * time.Minute)
	r.cluster.WriteToken(t, testnats.CatchupToken(t, renewed), renewed)
	later := r.liveToken(t)
	testwait.Until(t, "the storage connection to reconnect with the later token", func() (uint64, bool) {
		admitted := slices.ContainsFunc(r.cluster.Callout().Requests(), func(request testnats.CatchupCalloutRequest) bool {
			return request.Admitted && request.Token == later && request.Name == socket.Opts.Name
		})
		now := socket.Stats().Reconnects
		return now, admitted && now > reconnects && store.Connected()
	})
	if !original.Connected() {
		t.Fatal("the pinned connection ended before the storage connection reconnected: the reconnect was to come before the planned end")
	}
	pinnedEnded(t, original)
	r.replaced(t)
	stored := log.confirmed(t, identity, seq)
	if bound := confirmationLife + keptReadsMargin + 10*time.Second; stored.acked.Sub(read.at) > bound {
		t.Errorf("the record of copy %d landed %s after its read, past L + M + 10 s, %s: the writer did not keep its reads across the planned redial", seq, stored.acked.Sub(read.at), bound)
	}
	for _, end := range ends.all() {
		if end.cause != "planned" {
			t.Errorf("the writer was told %q across a planned redial whose storage connection began before the planned end and stayed up: %+v", end.cause, ends.all())
		}
	}
}

// pinnedEndBound is how soon after the callout admits its CONNECT a pinned connection ends that
// has no end to wait for, or whose end has already come: at once, and the rest of the bound is room
// for a loaded machine.
const pinnedEndBound = 10 * time.Second

// presentAtNextDial ends the replica's first pinned connection and has its next dial present
// token, which the callout admits until expiry: the token reaches the file after the replica read
// the file to dial (connectPinned) and before the dial's CONNECT. It freezes the proxy, so the
// first connection's silent-cut detection ends it and the next dial, made with the file still
// holding the first token, reaches the proxy and waits there for the server's INFO; it then writes
// token and restores the proxy, and the CONNECT reads the file afresh. It returns when the callout
// admitted that CONNECT.
func (r pinnedTokenRig) presentAtNextDial(t *testing.T, token string, expiry time.Time) time.Time {
	t.Helper()
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	r.proxy.Freeze()
	pinnedEnded(t, original)
	testwait.Until(t, "the replica's next pinned dial to reach the frozen proxy", func() (int, bool) {
		relayed := r.proxy.Relayed()
		return relayed, relayed >= 2
	})
	r.cluster.WriteToken(t, token, expiry)
	restored := time.Now()
	r.proxy.Restore()
	if dial := r.admittedPinnedDial(t, token, restored, lateRewriteBound); dial == nil {
		t.Fatalf("no pinned dial presented the token written while the dial waited at the proxy within %s of the proxy's restore, want the waiting dial's CONNECT", lateRewriteBound)
	}
	return time.Now()
}

// admittedPinnedDial is the callout's record of an admitted pinned dial presenting token, or nil
// once bound has passed since since with none.
func (r pinnedTokenRig) admittedPinnedDial(t *testing.T, token string, since time.Time, bound time.Duration) *testnats.CatchupCalloutRequest {
	t.Helper()
	return testwait.Until(t, "an admitted pinned dial presenting the token, or the end of its bound", func() (*testnats.CatchupCalloutRequest, bool) {
		for _, request := range r.cluster.Callout().Requests() {
			if strings.HasPrefix(request.Name, pinnedName) && request.Token == token && request.Admitted {
				return &request, true
			}
		}
		return nil, time.Since(since) > bound
	})
}

// secondPinnedClosed is member 0's record of the second pinned connection the replica made, once
// the member holds it closed, or nil once pinnedEndBound has passed since admitted with that
// connection still open.
func (r pinnedTokenRig) secondPinnedClosed(t *testing.T, admitted time.Time) *natsserver.ConnInfo {
	t.Helper()
	return testwait.Until(t, "member 0 to hold the second pinned connection closed, or the end of pinnedEndBound", func() (*natsserver.ConnInfo, bool) {
		var pinned []*natsserver.ConnInfo
		for _, conn := range r.cluster.Servers[0].Connections(t) {
			if strings.HasPrefix(conn.Name, pinnedName) {
				pinned = append(pinned, conn)
			}
		}
		slices.SortFunc(pinned, func(a, b *natsserver.ConnInfo) int { return cmp.Compare(a.Cid, b.Cid) })
		if len(pinned) >= 2 && pinned[1].Stop != nil {
			return pinned[1], true
		}
		return nil, time.Since(admitted) > pinnedEndBound
	})
}

// A pinned connection whose CONNECT presented a token whose expiry cannot be read has no end to
// wait for, so the replica ends it at once, and member 0 records it closed by its client. While the
// token file holds that token the replica dials no other pinned connection, since one made with it
// could not end before the server ends it; once the file holds a readable token, it dials with that
// one within lateRewriteBound.
func TestAPinnedConnectionPresentingATokenWhoseExpiryCannotBeReadEndsAndIsNotDialedAgain(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{}, catchup.Hooks{PinnedRenewBefore: time.Minute})
	const unreadable = "a-token-that-is-no-jwt"
	if _, err := natscred.Expiry(unreadable); err == nil {
		t.Fatalf("natscred reads an expiry from %q, the token whose expiry cannot be read", unreadable)
	}
	admitted := r.presentAtNextDial(t, unreadable, time.Now().Add(time.Hour))
	dials := r.pinnedDials(t)
	closed := r.secondPinnedClosed(t, admitted)
	if closed == nil {
		t.Fatalf("the pinned connection that presented a token whose expiry cannot be read still stands %s after the callout admitted it, want it ended at once", pinnedEndBound)
	}
	if closed.Reason != natsserver.ClientClosed.String() {
		t.Fatalf("member 0 records the pinned connection that presented a token whose expiry cannot be read closed for %q, want %q: its replica ends it", closed.Reason, natsserver.ClientClosed.String())
	}
	testwait.Quiet(t, "a pinned dial while the token file holds a token whose expiry cannot be read", dials, 3*time.Second,
		"the replica reads the token file again every second (storeRetryWait), and a replica that dials with a token whose expiry it cannot read dials at once; nothing records a dial the replica decided against")
	waitPinnedUnavailable(t, r.service)
	rewrote := time.Now()
	r.cluster.RenewToken(t)
	if dial := r.admittedPinnedDial(t, r.liveToken(t), rewrote, lateRewriteBound); dial == nil {
		t.Fatalf("no pinned dial presented the readable token the file took within %s of the rewrite, want one: the replica reads the file again every second", lateRewriteBound)
	}
}

// A pinned connection whose CONNECT presented a token whose end, 8 minutes (pinnedRenewLead)
// before its expiry (here Hooks.PinnedRenewBefore, a minute), had already come ends at once, at
// that end, before the server would end it at the token's expiry 45 seconds on, so member 0
// records it closed by its client.
func TestAPinnedConnectionPresentingATokenWhoseEndHasComeEndsAtOnce(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{}, catchup.Hooks{PinnedRenewBefore: time.Minute})
	expiry := time.Now().Add(45 * time.Second)
	admitted := r.presentAtNextDial(t, testnats.CatchupToken(t, expiry), expiry)
	closed := r.secondPinnedClosed(t, admitted)
	if closed == nil {
		t.Fatalf("the pinned connection that presented a token whose end had come still stands %s after the callout admitted it, want it ended at once", pinnedEndBound)
	}
	if closed.Reason != natsserver.ClientClosed.String() {
		t.Fatalf("member 0 records the pinned connection that presented a token whose end had come closed for %q, want %q: its replica ends it before the token's expiry", closed.Reason, natsserver.ClientClosed.String())
	}
}

// The pinned connection runs no token keeper: once the token file holds a later token, the
// storage and the answering connections' keepers present it on reconnects in place, while the
// pinned client stays on the connection it made, and no dial of it presents the later token.
// The token lives five minutes, under natscred.ServiceRenewBefore, so a keeper moves to the
// later token as soon as it can read it; the pinned connection's own lead is a minute, which
// leaves its end four minutes off.
func TestThePinnedConnectionRunsNoTokenKeeper(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{TokenLife: 5 * time.Minute}, catchup.Hooks{PinnedRenewBefore: time.Minute})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	pinnedDials := r.pinnedDials(t)
	r.cluster.RenewToken(t)
	later := r.liveToken(t)
	testwait.Until(t, "the storage and the answering connections to present the later token", func() ([]string, bool) {
		var kept []string
		for _, request := range r.cluster.Callout().Requests() {
			if request.Token == later && request.Admitted && !slices.Contains(kept, request.User) {
				kept = append(kept, request.User)
			}
		}
		return kept, slices.Contains(kept, natscred.CatchupStoreUser) && slices.Contains(kept, natscred.CatchupAnswerUser)
	})
	testwait.Quiet(t, "a dial of the pinned connection once the token file took a later token", pinnedDials, 3*time.Second,
		"a keeper asks its reader for a later token every second (natscred's servicePoll), so one on the pinned connection would present it within a second of the others; nothing records a keeper that never ran")
	if client, err := catchup.PinnedForTest(r.service); err != nil || client != original || !original.Connected() || r.proxy.Relayed() != 1 {
		t.Errorf("after the token file took a later token the pinned client is %p (%v), the first %p connected %t, over %d relayed connections; want the first, on its one connection", client, err, original, original.Connected(), r.proxy.Relayed())
	}
}

// A hub reload that changes what the auth callout decides on, here one more static user, closes
// every connection the callout admitted on that member, the pinned connection among them: member
// 0 records the first pinned connection closed, and the replica dials one replacement, a client
// of its own and not the first one reconnected in place.
func TestAHubReloadThatClosesThePinnedConnectionDialsOneReplacement(t *testing.T) {
	r := startPinnedTokenRig(t, testnats.CatchupClusterConfig{}, catchup.Hooks{})
	original, err := catchup.PinnedForTest(r.service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	if err := r.cluster.ReloadCallout(t, 0); err != nil {
		t.Fatalf("reload member 0 with one more static user: %v", err)
	}
	r.firstPinnedClosed(t)
	if replacement := r.replaced(t); replacement == original || r.proxy.Relayed() != 2 {
		t.Errorf("after the reload closed the first pinned connection the replica stands on client %p (the first was %p), over %d relayed connections; want one new client of its own dial", replacement, original, r.proxy.Relayed())
	}
}

// waitPinnedUnavailable waits until service has no standing pinned client, so a request that needs
// one answers unavailable, and answers its health then: healthy, since a closed pinned connection
// leaves readiness as it leaves the hub check, until its new dial.
func waitPinnedUnavailable(t *testing.T, service *catchup.Service) listenerwire.Health {
	t.Helper()
	return testwait.Until(t, "the service to have no standing pinned client", func() (listenerwire.Health, bool) {
		health := service.Health()
		client, err := catchup.PinnedForTest(service)
		return health, health.Status == listenerwire.HealthHealthy && client == nil && catchup.PinnedRefusalCodeForTest(err) == listenerwire.CatchupRefusalUnavailable
	})
}

func requirePinnedWatcherEnded(t *testing.T, service *catchup.Service) {
	t.Helper()
	select {
	case <-catchup.PinnedWatcherForTest(service):
	default:
		t.Fatal("Stop returned before the pinned watcher ended")
	}
}
