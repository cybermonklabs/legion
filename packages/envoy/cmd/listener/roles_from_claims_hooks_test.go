//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestARecreatedRoleBucketIsNeverAnsweredAsAHolderWithoutItsRole(t *testing.T) {
	t.Parallel()
	const (
		holder  = "ses_recreated_roles_holder"
		filler  = "ses_recreated_roles_filler"
		target  = "ses_recreated_roles_target"
		claims  = 3000
		entries = claims + 2
	)
	client := setupPublishTestClient(t)
	seeding, sessions := setupSessionsTest(t,
		map[string][]string{holder: nil, target: nil},
		[]string{holder, target})
	seeding.EndWatch(testwait.Context(t))
	rewatchConn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(rewatchConn.Close)
	applies := newApplyHolds(t, 1, entries-1)
	reads, idleWaits := &kvwatchtest.Waits{}, &watcherWaits{}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1),
		store.WithRoleClaimWatch(kvwatchtest.WithoutStreamProbe(), kvwatch.WithAfterFunc(reads.After),
			kvwatch.WithScanIdleAfterFunc(idleWaits.after), kvwatch.WithBeforeApply(applies.before)), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	claimRoles(t, registry, holder, "reviewer", "planner")
	claimRoles(t, registry, target, "architect")
	state := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, privateProjects: listedCopy()})

	js := client.JS()
	old, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	oldArchitect, err := old.Get("architect")
	if err != nil {
		t.Fatalf("read architect's claim: %v", err)
	}
	admin := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	roleStream := "KV_" + bus.RoleClaimBucket
	watcherConsumer := cacheWatcherConsumer(t, adminJS, roleStream)
	lookups := testwait.Context(t)
	testwait.Until(t, "the role claim watcher's consumer "+watcherConsumer+" to report every record of "+roleStream+" delivered", func() (string, bool) {
		stream, err := adminJS.Stream(lookups, roleStream)
		if err != nil {
			t.Fatalf("read stream %s: %v", roleStream, err)
		}
		last := stream.CachedInfo().State.LastSeq
		for _, consumer := range streamConsumerInfos(t, adminJS, roleStream) {
			if consumer.Name == watcherConsumer {
				return fmt.Sprintf("delivered through stream sequence %d of %d, %d pending", consumer.Delivered.Stream, last, consumer.NumPending),
					consumer.Delivered.Stream == last && consumer.NumPending == 0
			}
		}
		t.Fatalf("%s no longer carries the role claim watcher's consumer %s", roleStream, watcherConsumer)
		return "", false
	})
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the registry's connection: %v", err)
	}
	hold := testnats.HoldConsumerLost(t, admin, roleStream, watcherConsumer)
	if err := js.DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("delete the role bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	put := func(role, session string) uint64 {
		revision, err := recreated.Put(role, storedClaim(t, session))
		if err != nil {
			t.Fatalf("store %s's claim: %v", role, err)
		}
		return revision
	}
	if revision := put("architect", target); revision >= oldArchitect.Revision() {
		t.Fatalf("the new bucket's architect claim is at revision %d, the old one's at %d; the test needs the new one lower", revision, oldArchitect.Revision())
	}
	burst, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	fillerClaim := storedClaim(t, filler)
	acks := make([]natsgo.PubAckFuture, 0, claims)
	for i := range claims {
		ack, err := burst.PublishAsync(fmt.Sprintf("$KV.%s.filler-%04d", bus.RoleClaimBucket, i), fillerClaim)
		if err != nil {
			t.Fatalf("store filler claim %d: %v", i, err)
		}
		acks = append(acks, ack)
	}
	burstAcks(t, burst, fmt.Sprintf("the stream's acknowledgement of the %d filler claims", claims), acks)
	put("reviewer", holder)

	want := []string{"reviewer"}
	kept := []string{"planner", "reviewer"}
	entryRoles := func(body []byte) []string {
		var info listenerwire.SessionInfo
		if err := json.Unmarshal(body, &info); err != nil {
			t.Fatalf("decode GET /v1/registry/%s: %v", holder, err)
		}
		return info.Roles
	}
	listedRoles := func(body []byte) []string {
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("decode GET /v1/sessions: %v", err)
		}
		for _, row := range rows {
			if row.SessionID == holder {
				return row.Roles
			}
		}
		t.Fatalf("GET /v1/sessions answered 200 without %s: %s", holder, body)
		return nil
	}
	ask := func() bool {
		entry := sessionEntryRoute(t, state, holder)
		entryAnswered := requireRolesOrUnanswered(t, "GET /v1/registry/"+holder, entry, want, kept, entryRoles)
		list := httptest.NewRecorder()
		sessionsHandler(clock.Real(), registry, sessions, nil, nil).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
		listAnswered := requireRolesOrUnanswered(t, "GET /v1/sessions", list, want, kept, listedRoles)
		return entryAnswered && listAnswered
	}

	completed := registry.RoleClaimRepair().Completed
	creates := testnats.FollowConsumerCreates(t, admin, roleStream)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		ownCreate, resets := false, 0
		for _, create := range creates.Take(t) {
			switch {
			case create.DeliverPolicy == "last_per_subject":
				ownCreate = true
			case ownCreate && create.DeliverPolicy == "by_start_sequence":
				resets++
				t.Logf("nats.go replaced the consumer of the read of the new bucket: %s, by start sequence at %d, filter %q", create.Subject, create.OptStartSeq, create.FilterSubject)
			}
		}
		if resets == 0 {
			t.Logf("no consumer create on %s replaced the consumer of the read of the new bucket", roleStream)
		}
	})
	if err := registry.Rewatch(testwait.Context(t), rewatchConn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	readCompleted := func() bool { return registry.RoleClaimRepair().Completed > completed }
	var heldAt []int
	refilling := 0
	for i, at := range applies.holds {
		waitFor := fmt.Sprintf("the read of the new bucket, once the server has answered its watch's create, to reach entry %d of its %d at the stand-in, or to complete", at.entry, entries)
		if i > 0 {
			waitFor = fmt.Sprintf("the read of the new bucket, let go at entry %d, to reach entry %d of its %d at the stand-in, or to complete", applies.holds[i-1].entry, at.entry, entries)
		}
		got := testwait.Until(t, waitFor, func() (heldRead, bool) {
			got := heldRead{held: at.reached(), completed: readCompleted()}
			return got, got.held || got.completed
		})
		if !got.held {
			break
		}
		heldAt = append(heldAt, at.entry)
		ask()
		if !readCompleted() {
			refilling++
		}
		at.release()
	}
	applies.releaseAll()
	last := applies.holds[len(applies.holds)-1].entry
	testwait.Until(t, fmt.Sprintf("the read of the new bucket, let go at entry %d, to complete: the end of its scan, nats.go's nil after its last record, its read of the bucket's stream, then its read of the newest record of its keys from the stream's leader", last), func() (string, bool) {
		report := registry.RoleClaimRepair()
		return fmt.Sprintf("%d reads of the role bucket completed, %d of them before the Rewatch", report.Completed, completed), report.Completed > completed
	})
	testwait.Eventually(t, "both session routes to answer "+holder+" with its roles once the read of the new bucket completed", ask)
	t.Logf("the read of the new bucket was held at entries %v of its %d; at %d of those holds, with the read still under way, the session routes answered the copy the view had, or the bus-unavailable 503", heldAt, entries, refilling)
	switch {
	case hold.Replaced(t):
		t.Logf("nats.go replaced the old watcher's held consumer, so the old watcher may have read the new bucket before the Rewatch: the row does not judge how many holds landed during the read")
	case refilling == 0:
		t.Fatalf("none of the %d holds landed while the read of the new bucket was under way: the session routes were never asked during the read", len(heldAt))
	}
	if got := decodeSessionInfo(t, sessionEntryRoute(t, state, target)).Roles; !slices.Equal(got, []string{"architect"}) {
		t.Fatalf("after the refill GET /v1/registry/%s reports roles %v, want [architect]: the old bucket's revision fenced out the new bucket's claim", target, got)
	}
	if got := publishedSender(t, state, holder, target).Roles; !slices.Equal(got, want) {
		t.Fatalf("after the refill a send from %s stamps roles %v, want %v", holder, got, want)
	}
}

type heldRead struct {
	held, completed bool
}

func (r heldRead) String() string {
	return fmt.Sprintf("held at the stand-in: %v, read completed: %v", r.held, r.completed)
}

type applyHolds struct {
	holds   []*applyHold
	ended   <-chan struct{}
	entries atomic.Int64
}

type applyHold struct {
	entry             int
	arrived, released chan struct{}
	releaseOnce       sync.Once
}

func newApplyHolds(t *testing.T, entries ...int) *applyHolds {
	h := &applyHolds{ended: testwait.Context(t).Done()}
	for _, entry := range entries {
		h.holds = append(h.holds, &applyHold{entry: entry, arrived: make(chan struct{}), released: make(chan struct{})})
	}
	return h
}

func (h *applyHolds) before(read kvwatch.Read) {
	if read.Epoch == 0 {
		return
	}
	entry := int(h.entries.Add(1))
	for _, hold := range h.holds {
		if hold.entry != entry {
			continue
		}
		close(hold.arrived)
		select {
		case <-hold.released:
		case <-h.ended:
		}
	}
}

func (h *applyHolds) releaseAll() {
	for _, hold := range h.holds {
		hold.release()
	}
}

func (h *applyHold) reached() bool {
	select {
	case <-h.arrived:
		return true
	default:
		return false
	}
}

func (h *applyHold) release() {
	h.releaseOnce.Do(func() { close(h.released) })
}

func requireRolesOrUnanswered(t *testing.T, what string, recorder *httptest.ResponseRecorder, want, kept []string, rolesOf func([]byte) []string) bool {
	t.Helper()
	switch recorder.Code {
	case http.StatusOK:
		got := rolesOf(recorder.Body.Bytes())
		switch {
		case slices.Equal(got, want):
			return true
		case slices.Equal(got, kept):
			return false
		default:
			t.Fatalf("%s answered 200 with roles %v, want %v, the copy the view had (%v), or the bus-unavailable 503: a holder reported without its role", what, got, want, kept)
			return false
		}
	case http.StatusServiceUnavailable:
		if !roleViewUnanswered(recorder) {
			t.Fatalf("%s answered 503 with Retry-After %q and body %s, want the bus-unavailable 503 naming the role claim view's refusal", what, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
		return false
	default:
		t.Fatalf("%s answered %d %s, want 200 with roles %v or the bus-unavailable 503", what, recorder.Code, recorder.Body.String(), want)
		return false
	}
}
