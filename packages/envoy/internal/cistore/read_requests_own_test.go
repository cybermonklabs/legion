package cistore

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *heldRig) pending(h head, what string) uint64 {
	r.t.Helper()
	entry, held := readRequestOf(r.t, r.store, h)
	if !held {
		r.t.Fatalf("%s: no read request of %s:\n%s", what, h.key(), r.logs.String())
	}
	return entry.Revision()
}

func (r *heldRig) noRequest(h head, what string) {
	r.t.Helper()
	if entry, held := readRequestOf(r.t, r.store, h); held {
		r.t.Fatalf("%s: the read request of %s stays at revision %d, want it gone:\n%s", what, h.key(), entry.Revision(), r.logs.String())
	}
}

func (r *heldRig) dropRecord(h head) {
	r.t.Helper()
	if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(r.t), h.key()); err != nil {
		r.t.Fatalf("delete the record: %v", err)
	}
	testwait.Until(r.t, "the copy to drop the record", func() (cachedRecord, bool) {
		row, held := r.store.cached(h.key())
		return row, !held
	})
}

func (r *heldRig) heldAndAsked(h head) int64 {
	r.t.Helper()
	r.record(h.check("deploy", 9502, "in_progress", "", "2026-11-30T01:01:00Z"))
	bound := cachedAsStored(r.t, r.store, h).LastEventAt + heldBound.Milliseconds()
	r.pass(bound)
	r.pending(h, "at the held-head bound")
	return bound
}

func (r *heldRig) endsAndSettles(h head) {
	r.t.Helper()
	r.record(h.check("deploy", 9502, "completed", "success", "2026-11-30T01:09:00Z"))
	at := cachedAsStored(r.t, r.store, h).LastEventAt + r.z.debounce.Milliseconds()
	r.pass(at)
	if st := cachedAsStored(r.t, r.store, h); !st.SettledEmitted {
		r.t.Fatalf("the ended commit is not settled: %+v", st)
	}
	r.pass(at)
}

func TestAReadRequestGoesOnceItsCommitIsNoLongerHeld(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "71", "5e1d000000000000000000000000000000000071"}
	for _, row := range []struct {
		name string
		ends func(r *heldRig, bound int64)
	}{
		{"it settles between two asks", func(r *heldRig, _ int64) { r.endsAndSettles(h) }},
		{"its record is gone", func(r *heldRig, bound int64) {
			r.dropRecord(h)
			r.pass(bound + time.Minute.Milliseconds())
		}},
		{"it waits on no read any more", func(r *heldRig, bound int64) {
			if _, _, err := r.store.casState(h.key(), func(st *State) (bool, error) {
				st.Overflowed = true
				return true, nil
			}); err != nil {
				r.t.Fatalf("mark the record overflowed: %v", err)
			}
			cachedAsStored(r.t, r.store, h)
			r.pass(bound + time.Hour.Milliseconds())
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			row.ends(r, r.heldAndAsked(h))
			r.noRequest(h, row.name)
			if lines := warnings(r.logs, "checks read request not deleted"); len(lines) != 0 {
				t.Fatalf("the delete logged %v, want nothing", lines)
			}
		})
	}
}

func rerunAskedForAndChanged(t *testing.T) (*missedRig, head) {
	t.Helper()
	r, h := newMissedRig(t), missedHead(76)
	r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
	r.record(actionsRun(h, "test", 100, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
	r.attempt(h, "501", 2, "2026-11-19T16:00:00Z")
	r.job(h, 200, 2)
	r.job(h, 201, 2)
	r.record(actionsRun(h, "test", 200, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), completedSuite(h, "501", 2, "2026-11-19T16:07:00Z"))
	r.attemptEnds(h, "501", 2, "2026-11-19T16:07:00Z")
	if got := r.settle(h); got != 0 {
		t.Fatalf("a re-run one run short published %d settlements, want none", got)
	}
	asked := r.pending(h, "a re-run one run short")

	r.attempt(h, "502", 1, "2026-11-19T16:08:00Z")
	r.record(actionsRun(h, "docs", 300, "502", "2026-11-19T16:08:00Z", "2026-11-19T16:09:00Z"), completedSuite(h, "502", 1, "2026-11-19T16:09:00Z"))
	r.attemptEnds(h, "502", 1, "2026-11-19T16:09:00Z")
	awaitRowAtStored(t, r.store, h)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	if got := r.pending(h, "before the next ask"); got != asked {
		t.Fatalf("the read request is at revision %d before the next ask, want %d", got, asked)
	}
	return r, h
}

func TestARerunThatEndsBeforeItsNextAskLeavesNoReadRequest(t *testing.T) {
	t.Parallel()
	r, h := rerunAskedForAndChanged(t)
	r.record(actionsRun(h, "lint", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:06:00Z"))
	if got := r.settle(h); got != 1 {
		t.Fatalf("the whole re-run published %d settlements, want one", got)
	}
	r.settle(h)
	r.noRequest(h, "once the re-run settled")
}

func TestARecordThatGoesAfterANewMessageTakesItsReadRequestAlong(t *testing.T) {
	t.Parallel()
	r, h := rerunAskedForAndChanged(t)
	r.dropRecord(h)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	r.noRequest(h, "once the record is gone")
}

func TestAReadRequestThatIsStillThereGetsANewRevisionAtTheNextAsk(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "72", "5e1d000000000000000000000000000000000072"}
	again := (20 * time.Minute).Milliseconds()
	for _, row := range []struct {
		name    string
		between func(r *heldRig)
		pending bool
	}{
		{"nobody touched it", func(*heldRig) {}, true},
		{"the listener restarted", func(r *heldRig) {
			forgetTestSummarizer(r.store)
			r.z = testSummarizer(r.store, heldDebounce)
		}, true},
		{"another listener wrote it", func(r *heldRig) { askRead(r.t, r.store, h) }, true},
		{"Dispatch read the commit", func(r *heldRig) {
			entry, _ := readRequestOf(r.t, r.store, h)
			if err := deleteReadRequest(r.t.Context(), r.store, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, entry.Revision()); err != nil {
				r.t.Fatalf("delete the read request: %v", err)
			}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			bound := r.heldAndAsked(h)
			row.between(r)
			before := r.lastRevision(h)
			r.pass(bound + again)
			after := r.pending(h, "at the next ask")
			if after <= before {
				t.Fatalf("the next ask left the read request at revision %d, want one after %d", after, before)
			}
			entry, _ := readRequestOf(t, r.store, h)
			var request readRequest
			if err := json.Unmarshal(entry.Value(), &request); err != nil || request != (readRequest{Kind: "read", Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}) {
				t.Fatalf("the read request holds %s (%v), want one that names %s", entry.Value(), err, h.key())
			}
			if lines := warnings(r.logs, readLine); len(lines) != 2 || lines[1]["pending"] != row.pending {
				t.Fatalf("the loop logged the read lines %v, want two, the second with pending %t", lines, row.pending)
			}
			r.endsAndSettles(h)
			r.noRequest(h, "once the commit settled")
		})
	}
}

func (r *heldRig) lastRevision(h head) uint64 {
	r.t.Helper()
	revision, err := r.store.kv().LastRevisionFromLeader(testnats.Context(r.t), readKey(h.owner, h.repo, h.number, h.sha))
	if err != nil {
		r.t.Fatalf("read the newest revision of the read request: %v", err)
	}
	return revision
}

func TestAnOldRevisionDeletesNoReadRequest(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	h := head{"example-org", "example-repo", "73", "5e1d000000000000000000000000000000000073"}
	r.heldAndAsked(h)
	theirs := askRead(t, r.store, h)
	r.endsAndSettles(h)
	if got := r.pending(h, "after a delete with the older revision"); got != theirs.Revision {
		t.Fatalf("the request of another listener is at revision %d, want %d", got, theirs.Revision)
	}
	if lines := warnings(r.logs, "checks read request not deleted"); len(lines) != 0 {
		t.Fatalf("the refused delete logged %v, want nothing", lines)
	}
}

func TestACommitThatSettlesInThePassThatOwesItsReadLeavesNoRequest(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	h := head{"example-org", "example-repo", "74", "5e1d000000000000000000000000000000000074"}
	r.z.mu.Lock()
	r.z.owedReads = []owedRead{{key: h.key(), head: contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, asks: 1}}
	r.z.mu.Unlock()
	r.pass(time.Now().UnixMilli())
	r.noRequest(h, "a commit that the loop forgot before the write")
}

func TestTheReaderOfTheReadRequestsNeedsNoWriteToTheirBucket(t *testing.T) {
	t.Parallel()
	var methods []string
	for method := range reflect.TypeFor[*RequestReader]().Methods() {
		methods = append(methods, method.Name)
	}
	if want := []string{"End", "Requests", "Wake"}; !slices.Equal(methods, want) {
		t.Fatalf("the reader has the methods %v, want %v: none that writes", methods, want)
	}

	ownerSeed, ownerPublic := testnats.User(t)
	readerSeed, readerPublic := testnats.User(t)
	stream := "KV_" + bus.CIStateBucket
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: ownerPublic, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: readerPublic, Subscribe: []string{"_INBOX.>"}, Publish: []string{
			"$JS.API.INFO", "$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.MSG.GET." + stream, "$JS.API.DIRECT.GET." + stream + ".>",
			"$JS.API.CONSUMER.CREATE." + stream + ".>", "$JS.API.CONSUMER.DELETE." + stream + ".>", "$JS.API.CONSUMER.INFO." + stream + ".>",
			"$JS.API.CONSUMER.MSG.NEXT." + stream + ".>",
		}},
	), []string{"-js"}, false)
	owner, err := testnats.AwaitConnectSeed(t, uri, ownerSeed)
	if err != nil {
		t.Fatalf("connect as the listener: %v", err)
	}
	t.Cleanup(owner.Close)
	testnats.CreateKeyValueOn(t, owner, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage, TTL: time.Hour})
	s := openStore(t, owner)
	h := head{"example-org", "example-repo", "75", "5e1d000000000000000000000000000000000075"}
	asked := askRead(t, s, h)

	client := bustest.Client(t, uri, bus.WithEnvironment(testnats.SeedOnly(readerSeed)))
	reader := NewRequestReader(client, logging.New("reader"))
	ended := testwait.Context(t)
	t.Cleanup(func() { reader.End(ended) })
	list := func(what string) []contracts.CIReadRequest {
		t.Helper()
		requests, err := reader.Requests(testwait.Context(t))
		if err != nil {
			t.Fatalf("%s: list the read requests: %v", what, err)
		}
		return requests
	}
	wantWake := func(what string, want bool) {
		t.Helper()
		woken := false
		select {
		case <-reader.Wake():
			woken = true
		default:
		}
		if woken != want {
			t.Errorf("%s: a wake waits: %t, want %t", what, woken, want)
		}
	}
	wantWake("before the first listing", false)
	if got := list("with one request"); !sameReads(got, []contracts.CIReadRequest{asked}) {
		t.Fatalf("the reader lists %+v, want %+v", got, asked)
	}
	wantWake("with one request", true)
	again := askRead(t, s, h)
	if got := list("with the request written again"); again.Revision <= asked.Revision || !sameReads(got, []contracts.CIReadRequest{again}) {
		t.Fatalf("the reader lists %+v, want the request at its new revision: %+v", got, again)
	}
	wantWake("with the request written again", true)
	s.dropReadRequest(t.Context(), h.key(), again.Revision)
	if got := list("with the request gone"); len(got) != 0 {
		t.Fatalf("the reader lists %+v, want nothing", got)
	}
	wantWake("with the request gone", false)
	if _, err := client.Connection().Request("$KV."+bus.CIStateBucket+"."+readKey(h.owner, h.repo, h.number, h.sha), nil, time.Second); err == nil {
		t.Fatal("the reader's connection wrote to the bucket: this test then proves nothing")
	}
}

func askRead(t *testing.T, s *Store, h head) contracts.CIReadRequest {
	t.Helper()
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	if _, _, err := s.requestRead(t.Context(), ciHead, 0); err != nil {
		t.Fatalf("write the read request of %s: %v", h.key(), err)
	}
	entry, held := readRequestOf(t, s, h)
	if !held {
		t.Fatalf("the bucket holds no read request of %s after its write", h.key())
	}
	return contracts.CIReadRequest{Head: ciHead, Revision: entry.Revision(), Created: entry.Created()}
}

func sameReads(got, want []contracts.CIReadRequest) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Head != want[i].Head || got[i].Revision != want[i].Revision || !got[i].Created.Equal(want[i].Created) {
			return false
		}
	}
	return true
}

func newReadWatch(t *testing.T) *ReadWatch {
	t.Helper()
	reads := NewReadWatch(logging.New("reader"))
	ended := testwait.Context(t)
	t.Cleanup(func() { reads.End(ended) })
	return reads
}

type readLister struct {
	reads *ReadWatch
	kv    bus.KeyValue
	clock clock.Clock
}

func newReadLister(t *testing.T, conn *natsgo.Conn, wrap func(bus.KeyValue) bus.KeyValue) *readLister {
	t.Helper()
	kv := unwatchedStore(t, conn, nil).kv()
	if wrap != nil {
		kv = wrap(kv)
	}
	return &readLister{reads: newReadWatch(t), kv: kv, clock: clock.Real()}
}

func (l *readLister) list(ctx context.Context) ([]contracts.CIReadRequest, error) {
	ctx, cancel := l.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	return l.reads.list(ctx, l.kv)
}
