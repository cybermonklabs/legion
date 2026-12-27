//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	plainServerGoLimit = "20666MiB"
	plainServerProcs   = 5
	plainServerMemory  = 32 << 30
	plainStateBytes    = 400
	plainOldSessions   = 20

	// plainLostSignal is how many seconds a copy whose signal was lost may wait until it is read: a
	// heartbeat, and 2 for the read.
	plainLostSignal = 92
)

var (
	plainAged         = flag.Int("plain.aged", 10_000_000, "copies written and deleted before the first question")
	plainUnread       = flag.Int("plain.unread", 500_000, "unread copies of the sessions that are away, one after every aged/unread deleted ones")
	plainPresent      = flag.Int("plain.present", 21_700, "sessions that are present")
	plainAway         = flag.Int("plain.away", 4_300, "sessions that are away")
	plainReplicas     = flag.Int("plain.replicas", 12, "replicas of the stand-in, each a process")
	plainCopies       = flag.Float64("plain.copies", 240, "copies a second outside the busiest minutes")
	plainBusyCopies   = flag.Float64("plain.busy-copies", 500, "copies a second in the busiest minutes")
	plainStored       = flag.Float64("plain.messages", 270, "stored messages a second beside the copies, outside the busiest minutes")
	plainBusyStored   = flag.Float64("plain.busy-messages", 700, "stored messages a second beside the copies in the busiest minutes and at each of the rates above them")
	plainMessageBytes = flag.Int("plain.message-bytes", 3250, "bytes of a stored message")
	plainCopyBytes    = flag.Int("plain.copy-bytes", 3300, "bytes of a copy")
	plainOldReceipts  = flag.Float64("plain.old-receipts", 1, "receipts a second, in every part of question 1, for copies that lie in the store since the ageing; 0 sends none")
	plainOldFor       = flag.Duration("plain.old-receipts-for", 0, "how long the receipts for old copies are sent from the start of each part; 0 is all of it")
	plainListAll      = flag.Duration("plain.list-all", 0, "time between two listings of every subject of the mailbox stream, or of all mailbox streams one after another, in every part of question 1; 0 lists none")
	plainOutage       = flag.Int("plain.outage", 40, "unread copies of each session that comes back in question 4: an hour of plain.copies")
	plainSteady       = flag.Duration("plain.steady", 30*time.Minute, "time at plain.copies")
	plainBusy         = flag.Duration("plain.busy", 2*time.Minute, "time at plain.busy-copies")
	plainAfter        = flag.Duration("plain.after", 3*time.Minute, "time at plain.copies right after plain.busy, long enough for the server's next pass over its files")
	plainPasses       = flag.Duration("plain.passes", 4*time.Minute+30*time.Second, "time between the restart and the measured load, long enough for two of the server's passes over its files, one every 2 minutes")
	plainReference    = flag.Duration("plain.reference", 5*time.Minute, "time at plain.copies with a position write in place of each delete; as long as plain.busy follows at plain.busy-copies")
	plainSync         = flag.String("plain.sync", "always", "sync_interval of the three servers, always or 2m; of two separated by a comma the second runs question 1 again on the same store where it failed with the first")
	plainReceiptBy    = flag.String("plain.receipt", plainByPurge, "how a receipt ends its copy, also in the ageing: purge, one purge of the copy's own subject, or delete, a read, a comparison and a delete of its sequence")
	plainRoot         = flag.String("plain.disk", "", "directories on disks that take the stores, one for all three servers or one for each, separated by commas; empty takes the temporary directory")
	plainQuestions    = flag.String("plain.questions", "1,3,4,away,rates", "the questions to run, in order; 1 holds question 2 as well, away is the return of sessions that were away for days, and rates raises the load past plain.busy-copies once all is judged; these two are reported and not judged; D2 runs alone, on a store of its own: receipts that write a place, and a slow purge over the branch of one session after another; positions runs alone too, with each setting of plain.sync: receipts that write a position, on a store of positions aged by plain.aged-positions, where plain.aged is 0 and plain.sync is always,2m unless they are given")
	plainHour         = flag.Int("plain.hour", 0, "confirmed copies that D2's store holds before it starts; 0 is an hour of plain.copies")
	plainClears       = flag.Float64("plain.clears", 6, "purges a second over a whole branch in D2")
	plainRampTime     = flag.Duration("plain.ramp", 2*time.Minute, "time at each of the rates above the busiest minutes, 750, 1,000 and 1,500 copies a second; 0 runs none")
	plainStreams      = flag.Int("plain.streams", 1, "streams that the copies lie in, each session's in one of them by a hash of its name, and all led by n1; the questions positions and D2 take 1 alone")
)

type plainConfig struct {
	aged, unread, present, away, replicas  int
	outage, copyBytes, messageBytes        int
	steady, busy, after, reference, passes time.Duration
	copies, messages, state, oldReceipts   float64
	hour                                   int
	clears                                 float64
	ramp                                   []float64
	rampTime                               time.Duration
	busyCopies, busyMessages               float64
	fault, receipt                         string
	mail                                   plainMailbox
	// small says that the store is too small for its files to show whether they grow.
	small bool
	// stored says that a receipt moves the stored position and that a read takes it from the store, and
	// agedPositions how often the ageing overwrites these. oldReads is how many old copies are read a
	// second beside it, with no receipt.
	stored        bool
	agedPositions int
	oldReads      float64
}

// plainWrite is one write beside the copies: a stored message or a key-value write.
type plainWrite struct {
	kind          string
	due, answered time.Time
}

// plainWait is a read that a session had to ask more than once, since a replica did not answer it.
type plainWait struct {
	phase, sid      string
	first, answered time.Time
	timeouts        int
	copies          int
}

// plainLate is one receipt for a copy that lay in the store since the ageing.
type plainLate struct {
	sid            string
	seq            uint64
	sent, answered time.Time
	tries          int
	ended          uint64
	position       bool
}

// plainReturn is a session that was away for days, from its connect until it had every copy.
type plainReturn struct {
	phase, sid        string
	connected, caught time.Time
}

// plainPlace is the last copy that a session confirmed where its receipts write a place.
type plainPlace struct {
	id  string
	seq uint64
}

// plainCleared is one purge over the whole branch of a session.
type plainCleared struct {
	sid                 string
	due, answered       time.Time
	before, first, last uint64
	unfinished          bool
	tries, listed       int
	ended               uint64
	listTook, took      time.Duration
}

type plainEvent struct {
	At   time.Time `json:"at"`
	What string    `json:"what"`
}

type plainRun struct {
	t         *testing.T
	ctx       context.Context
	config    plainConfig
	cluster   *plainCluster
	artifacts string
	conns     []*natsgo.Conn
	streams   []jetstream.JetStream
	started   int
	disks     []plainDisk

	sessionsMu sync.Mutex
	sessions   map[string]*plainSession

	ledger   *plainLedger
	position atomic.Bool
	phase    atomic.Pointer[string]
	ids      atomic.Uint64

	timeouts, askErrors, busy, refused, connectRetries, unfound atomic.Uint64

	// interval is the servers' sync_interval now.
	interval string
	// comparing says that what is recorded now is reported beside its bound and not judged.
	comparing bool

	rowsMu      sync.Mutex
	writes      []plainWrite
	waits       []plainWait
	quiet       []plainTime
	late        []plainLate
	listings    []plainListing
	outstanding plainOutstanding
	back        []plainReturn
	// unread is the sequence of each unread copy of the ageing, ended those that a receipt has ended.
	unread []uint64
	ended  map[int]bool
	// hour is the sequence of each copy of the hour before D2, cut the sequence below which each
	// session's copies are gone.
	hour     []uint64
	hourBase uint64
	cut      map[string]uint64
	clears   []plainCleared

	// places says that a receipt writes a place and deletes nothing.
	places   bool
	placesMu sync.Mutex
	lastRead map[string]plainPlace
	writing  sync.Map
	events   []plainEvent

	// marks is the last position of each session that the store has shown, and wentBack each step back.
	marks    map[string]plainSeen
	wentBack []plainWentBack
	// agedAt is the revision at which the ageing stored the position of each session that is away.
	agedAt     []uint64
	moves      []plainMoved
	oldRead    []plainOldRead
	oldReadsAt int
	blockUsed  map[uint64]time.Time

	samplesMu sync.Mutex
	samples   []plainSample
	looks     []plainPositions
	checks    []plainCheck

	replicasMu sync.Mutex
	replicas   []*plainProcess
}

func startPlainRun(t *testing.T, config plainConfig, artifacts string) *plainRun {
	t.Helper()
	given := strings.Split(*plainRoot, ",")
	if *plainRoot == "" {
		given = []string{t.TempDir()}
	}
	if len(given) != 1 && len(given) != 3 {
		t.Fatalf("-plain.disk names %d directories, want one or three", len(given))
	}
	roots := make([]string, 3)
	for i := range roots {
		roots[i] = must(os.MkdirTemp(given[i%len(given)], "plain-"))
		t.Cleanup(func() { _ = os.RemoveAll(roots[i]) })
	}
	if err := os.MkdirAll(artifacts, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &plainRun{t: t, ctx: ctx, config: config, artifacts: artifacts, sessions: map[string]*plainSession{}, ended: map[int]bool{}, cut: map[string]uint64{}, lastRead: map[string]plainPlace{}, marks: map[string]plainSeen{}, blockUsed: map[uint64]time.Time{}, ledger: &plainLedger{entries: map[string]*plainEntry{}}}
	r.setPhase("setup")
	for i := range given {
		r.disks = append(r.disks, measureDisk(t, roots[i]))
	}
	r.writeMachine()
	// The ageing runs with the server's default sync, which leaves the same store sooner; the
	// questions run after a restart with the setting of the run.
	r.cluster = startPlainCluster(t, roots, artifacts, "2m")
	for i := range 6 {
		conn := must(natsgo.Connect(strings.Split(r.cluster.urls(), ",")[i%3], append(plainOptions(fmt.Sprintf("writer-%d", i)), natsgo.DontRandomize())...))
		t.Cleanup(conn.Close)
		r.conns = append(r.conns, conn)
		r.streams = append(r.streams, must(jetstream.New(conn)))
	}
	r.createStreams()
	return r
}

func (r *plainRun) setPhase(name string) { r.phase.Store(&name) }

func (r *plainRun) event(format string, args ...any) {
	event := plainEvent{At: time.Now(), What: fmt.Sprintf(format, args...)}
	r.rowsMu.Lock()
	r.events = append(r.events, event)
	r.rowsMu.Unlock()
	fmt.Printf("PLAIN %s %s\n", event.At.UTC().Format("15:04:05.000"), event.What)
}

func (r *plainRun) notReady(answer any) {
	switch answer := answer.(type) {
	case *plainReadAnswer:
		r.countNotReady(answer.Busy, answer.Error)
	case *plainReceiptAnswer:
		r.countNotReady(answer.Busy, answer.Error)
	}
}

func (r *plainRun) countNotReady(busy bool, reason string) {
	if busy {
		r.busy.Add(1)
	} else if r.refused.Add(1) <= 20 {
		r.event("a replica answered an error: %s", reason)
	}
}

func (r *plainRun) waitedRead(sid string, first, answered time.Time, timeouts, copies int) {
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	r.waits = append(r.waits, plainWait{phase: *r.phase.Load(), sid: sid, first: first, answered: answered, timeouts: timeouts, copies: copies})
}

// quietRead notes a read at a heartbeat that found nothing.
func (r *plainRun) quietRead(first, answered time.Time) {
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	r.quiet = append(r.quiet, plainTime{first, between(first, answered)})
}

func (r *plainRun) createStreams() {
	r.t.Helper()
	var configs []jetstream.StreamConfig
	for i, stream := range r.config.mail.names() {
		configs = append(configs, jetstream.StreamConfig{Name: stream, Subjects: []string{r.config.mail.prefix(i) + ">"}, Discard: jetstream.DiscardNew})
	}
	for _, config := range append(configs, []jetstream.StreamConfig{
		{Name: plainMessages, Subjects: []string{"plain.msg.>"}, Duplicates: 2 * time.Minute},
		{Name: plainState, Subjects: []string{"$KV.plain_state.>"}, MaxMsgsPerSubject: 1, AllowRollup: true, Discard: jetstream.DiscardNew},
		{Name: plainPosition, Subjects: []string{"$KV.plain_position.>"}, MaxMsgsPerSubject: 1, AllowRollup: true, Discard: jetstream.DiscardNew},
	}...) {
		config.Storage, config.Replicas = jetstream.FileStorage, 3
		deadline := time.Now().Add(time.Minute)
		for {
			ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
			_, err := r.streams[0].CreateStream(ctx, config)
			cancel()
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("create %s: %v", config.Name, err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	r.place()
	if r.config.mail > 1 {
		present, away := make([]int, r.config.mail), make([]int, r.config.mail)
		for i := range r.config.present {
			present[r.config.mail.index(presentSession(i))]++
		}
		for i := range r.config.away {
			away[r.config.mail.index(plainAwayName(i))]++
		}
		r.event("n1 leads all %d mailbox streams, %s; in this order they hold the copies of %v sessions that are present and of %v that are away", r.config.mail, strings.Join(r.config.mail.names(), ", "), present, away)
	}
}

// place moves the lead of each stream to a server of its own, but that of every mailbox stream and of the
// position bucket to the first, and waits until every copy is current. One server that leads all mailbox
// streams is the harder case than several that share them.
func (r *plainRun) place() {
	r.t.Helper()
	leaders := map[string]string{plainPosition: "n1", plainMessages: "n2", plainState: "n3"}
	for _, stream := range r.config.mail.names() {
		leaders[stream] = "n1"
	}
	for stream, want := range leaders {
		deadline := time.Now().Add(5 * time.Minute)
		for {
			info, err := r.info(stream)
			if err == nil && info.Cluster != nil && info.Cluster.Leader == want && currentCopies(info) == 2 {
				break
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("%s is not led by %s with every copy current after 5 minutes: %+v, %v", stream, want, info, err)
			}
			if err == nil && info.Cluster != nil && info.Cluster.Leader != "" && info.Cluster.Leader != want {
				_, _ = r.conns[0].Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, encodePlain(map[string]any{"placement": map[string]string{"preferred": want}}), 5*time.Second)
			}
			time.Sleep(time.Second)
		}
	}
}

func currentCopies(info *jetstream.StreamInfo) int {
	n := 0
	for _, peer := range info.Cluster.Replicas {
		if peer.Current && !peer.Offline && peer.Lag == 0 {
			n++
		}
	}
	return n
}

func (r *plainRun) info(stream string) (*jetstream.StreamInfo, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	handle, err := r.streams[1].Stream(ctx, stream)
	if err != nil {
		return nil, err
	}
	return handle.CachedInfo(), nil
}

// message is the copy id of sid, which the stream stores only while its subject is empty.
func (r *plainRun) message(sid, id string) *natsgo.Msg {
	msg := natsgo.NewMsg(r.config.mail.subject(sid, id))
	msg.Header.Set(plainIDHeader, id)
	msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, "0")
	msg.Data = plainLetters[:r.config.copyBytes]
	return msg
}

// plainLetters is what every message is cut from, as long as nats-server's largest payload.
var plainLetters = func() []byte {
	body := make([]byte, 1<<20)
	for i := range body {
		body[i] = byte('a' + rand.IntN(26))
	}
	return body
}()

func presentSession(i int) string { return fmt.Sprintf("present%06d", i) }

// awaySession is the session of the nth unread copy. The first plainOldSessions sessions that are
// away hold one copy each, at the very start of their stream, and none of the others.
func (c plainConfig) awaySession(n int) string {
	return fmt.Sprintf("away%06d", plainOldSessions+n%(c.away-plainOldSessions))
}

// unreadPlace is the place in the ageing of the nth unread copy, and unreadIndex the n of the copy
// that id names.
func (c plainConfig) unreadPlace(n int) uint64 {
	return uint64(plainOldSessions + (n+1)*(c.aged/c.unread+1) - 1)
}

func (c plainConfig) unreadIndex(id string) int {
	place := must(strconv.Atoi(id[:20]))
	return (place-plainOldSessions+1)/(c.aged/c.unread+1) - 1
}

func (r *plainRun) endUnread(id string) {
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	r.ended[r.config.unreadIndex(id)] = true
}

func oldSession(i int) string { return fmt.Sprintf("away%06d", i) }

// age writes the very old copies, and then the deleted ones with an unread one after each
// aged/unread of them, and ends each deleted one as a receipt does, while the writes behind it go on.
func (r *plainRun) age() {
	r.t.Helper()
	began := time.Now()
	leader := must(natsgo.Connect(strings.Split(r.cluster.urls(), ",")[0], plainOptions("ageing")...))
	defer leader.Close()
	js := must(jetstream.New(leader, jetstream.WithPublishAsyncMaxPending(4000)))
	for i := range plainOldSessions {
		must(js.PublishMsg(r.ctx, r.message(oldSession(i), plainID(uint64(i), 'o'))))
	}
	type sent struct {
		future jetstream.PubAckFuture
		unread int
	}
	type stored struct {
		stream, subject string
		seq             uint64
	}
	pending, doomed := make(chan sent, 4000), make(chan stored, 100_000)
	var failures atomic.Uint64
	var deleters, acks sync.WaitGroup
	for range 16 {
		conn := must(natsgo.Connect(strings.Split(r.cluster.urls(), ",")[0], plainOptions("ageing")...))
		defer conn.Close()
		for range 48 {
			deleters.Go(func() {
				for copied := range doomed {
					for try := 0; ; try++ {
						ctx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
						_, err := plainEnd(ctx, conn, r.config.receipt, copied.stream, copied.subject, copied.seq)
						cancel()
						if err == nil {
							break
						}
						if try == 20 || r.ctx.Err() != nil {
							failures.Add(1)
							break
						}
						time.Sleep(100 * time.Millisecond)
					}
				}
			})
		}
	}
	acks.Go(func() {
		for s := range pending {
			select {
			case ack := <-s.future.Ok():
				if s.unread < 0 {
					doomed <- stored{ack.Stream, s.future.Msg().Subject, ack.Sequence}
				} else {
					r.unread[s.unread] = ack.Sequence
				}
			case err := <-s.future.Err():
				if failures.Add(1) <= 5 {
					r.event("an ageing write failed: %v", err)
				}
			}
		}
	})
	every := r.config.aged/r.config.unread + 1
	unread := 0
	r.unread = make([]uint64, r.config.unread)
	for i := range r.config.unread * every {
		var msg *natsgo.Msg
		index := -1
		dies, place := i%every != every-1, uint64(plainOldSessions+i)
		if dies {
			msg = r.message(presentSession(rand.IntN(r.config.present)), plainID(place, 'd'))
		} else {
			msg = r.message(r.config.awaySession(unread), plainID(place, 'u'))
			index = unread
			unread++
		}
		future, err := js.PublishMsgAsync(msg, jetstream.WithStallWait(time.Minute))
		if err != nil {
			r.t.Fatalf("ageing write %d: %v", i, err)
		}
		pending <- sent{future: future, unread: index}
		if i%1_000_000 == 0 && i != 0 {
			r.event("ageing: %d written in %s, %d wait for their delete", i, time.Since(began).Round(time.Second), len(doomed))
		}
	}
	close(pending)
	acks.Wait()
	close(doomed)
	deleters.Wait()
	r.ids.Store(uint64(plainOldSessions + r.config.unread*every))
	if n := failures.Load(); n != 0 {
		r.t.Fatalf("%d ageing writes or deletes failed", n)
	}
	r.event("ageing: %d copies written and deleted among %d unread ones in %s", r.config.unread*(every-1), unread, time.Since(began).Round(time.Second))
}

func (r *plainRun) restart(sync string) {
	r.t.Helper()
	began := time.Now()
	r.cluster.restartAll(r.t, sync)
	r.requireSync(sync)
	r.place()
	r.event("the three servers run again with sync_interval %s, as each of them says, after %s", sync, time.Since(began).Round(time.Millisecond))
}

// requireSync fails the run unless each server says that it runs with the sync setting sync.
func (r *plainRun) requireSync(sync string) {
	r.t.Helper()
	for i, port := range r.cluster.monitor {
		response := must(http.Get(fmt.Sprintf("http://127.0.0.1:%d/varz", port)))
		var varz natsserver.Varz
		err := json.NewDecoder(response.Body).Decode(&varz)
		_ = response.Body.Close()
		if config := varz.JetStream.Config; err != nil || config == nil || config.SyncAlways != (sync == "always") || sync != "always" && config.SyncInterval.String() != "2m0s" {
			r.t.Fatalf("%s does not say that it runs with sync_interval %s: %+v, %v", plainMember(i), sync, config, err)
		}
	}
}

func (r *plainRun) startReplicas(n int) {
	r.t.Helper()
	for range n {
		r.started++
		name := fmt.Sprintf("replica%02d", r.started)
		replica := startPlainProcess(r.t, name, "TestPlainReplicaProcess", r.artifacts,
			"PLAIN_REPLICA="+name, "PLAIN_URLS="+r.cluster.urls(), "PLAIN_FAULT="+r.config.fault, "PLAIN_RECEIPT="+r.config.receipt, "PLAIN_STREAMS="+strconv.Itoa(int(r.config.mail)), "GOMAXPROCS=2")
		r.replicasMu.Lock()
		r.replicas = append(r.replicas, replica)
		r.replicasMu.Unlock()
		r.event("%s started", name)
	}
}

// connectPresent connects every session that is present, at once, and with wake has each read then.
func (r *plainRun) connectPresent(wake bool) {
	r.t.Helper()
	var wg sync.WaitGroup
	var failed atomic.Uint64
	for i := range r.config.present {
		wg.Go(func() {
			s, err := r.connectSession(presentSession(i))
			if err != nil {
				failed.Add(1)
				return
			}
			r.sessionsMu.Lock()
			r.sessions[s.sid] = s
			r.sessionsMu.Unlock()
			if wake {
				s.signal()
			}
		})
	}
	wg.Wait()
	if n := failed.Load(); n != 0 {
		r.t.Fatalf("%d sessions did not connect", n)
	}
	r.event("%d sessions are connected, after %d refused connects", r.config.present, r.connectRetries.Load())
}

func (r *plainRun) disconnectPresent() {
	r.sessionsMu.Lock()
	sessions := r.sessions
	r.sessions = map[string]*plainSession{}
	r.sessionsMu.Unlock()
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Go(s.close)
	}
	wg.Wait()
	r.event("%d sessions are gone", len(sessions))
}

// offer runs the load of phase until the time is over or ctx ends, and waits for the answers.
func (r *plainRun) offer(ctx context.Context, phase string, duration time.Duration, copies, messages, state float64) (from, until time.Time) {
	r.setPhase(phase)
	r.event("%s: %g copies, %g messages and %g key-value writes a second for %s", phase, copies, messages, state, duration)
	from = time.Now()
	until = from.Add(duration)
	var offers, answers sync.WaitGroup
	offers.Go(func() {
		poisson(ctx, from, until, copies, func(due time.Time) {
			answers.Go(func() { r.writeCopy(phase, presentSession(rand.IntN(r.config.present)), due, true) })
		})
	})
	other := func(kind string, rate float64, subject func() string, body []byte) {
		offers.Go(func() {
			poisson(ctx, from, until, rate, func(due time.Time) {
				answers.Go(func() {
					write := plainWrite{kind: kind, due: due}
					wait, cancel := context.WithTimeout(r.ctx, time.Minute)
					defer cancel()
					if _, err := r.streams[rand.IntN(len(r.streams))].Publish(wait, subject(), body); err == nil {
						write.answered = time.Now()
					}
					r.rowsMu.Lock()
					r.writes = append(r.writes, write)
					r.rowsMu.Unlock()
				})
			})
		})
	}
	other("message", messages, func() string { return fmt.Sprintf("plain.msg.%d", rand.IntN(1000)) }, plainLetters[:r.config.messageBytes])
	other("state", state, func() string { return fmt.Sprintf("$KV.plain_state.k%d", rand.IntN(21_700)) }, plainLetters[:plainStateBytes])
	offers.Wait()
	until = time.Now()
	answers.Wait()
	return from, until
}

// writeCopy stores one copy for sid, asks again under the same id until the store answers or says
// that the subject holds a copy already, which then is this one, and then sends the session's signal,
// but for one in a thousand that it loses on purpose. Without signal no session is to read the copy.
func (r *plainRun) writeCopy(phase, sid string, due time.Time, signal bool) {
	if r.places || r.config.stored {
		// A place stands for every copy before it, so one session's copies are stored in the order of
		// their names, as the one writer of its mailbox stores them.
		order, _ := r.writing.LoadOrStore(sid, new(sync.Mutex))
		order.(*sync.Mutex).Lock()
		defer order.(*sync.Mutex).Unlock()
	}
	entry := &plainEntry{id: plainID(r.ids.Add(1), 'c'), sid: sid, phase: phase, due: due, left: !signal}
	r.ledger.add(entry)
	msg := r.message(sid, entry.id)
	for try := 1; r.ctx.Err() == nil && time.Since(due) < 5*time.Minute; try++ {
		n := rand.IntN(len(r.streams))
		wait, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		r.outstanding.begin(entry.id, r.config.mail.of(sid))
		ack, err := r.streams[n].PublishMsg(wait, msg)
		r.outstanding.end(entry.id)
		var refused *jetstream.APIError
		if errors.As(err, &refused) && (refused.ErrorCode == 10071 || refused.ErrorCode == 10164) {
			var stored plainCopy
			if stored, _, err = plainGetOf(wait, r.conns[n], r.config.mail, sid, msg.Subject); err == nil {
				ack = &jetstream.PubAck{Sequence: stored.Seq}
			}
		}
		cancel()
		if err != nil {
			r.ledger.change(entry.id, func(e *plainEntry) { e.publishTries = try })
			time.Sleep(200 * time.Millisecond)
			continue
		}
		now, sent := time.Now(), "none"
		if signal {
			sent = "sent"
			if rand.IntN(1000) == 0 {
				sent = "lost"
			} else if err := r.conns[n].Publish(plainSignalPrefix+sid, nil); err != nil {
				sent = "failed"
			}
		}
		r.ledger.change(entry.id, func(e *plainEntry) { e.acked, e.seq, e.publishTries, e.signal = now, ack.Sequence, try, sent })
		return
	}
}

// settle waits until each copy that was stored has an answer on its receipt, for as long as a
// heartbeat may take to find a copy whose signal was lost.
func (r *plainRun) settle() { r.settleWithin(plainHeartbeat + 30*time.Second) }

func (r *plainRun) settleWithin(wait time.Duration) {
	deadline := time.Now().Add(wait)
	for r.ledger.unconfirmed("") != 0 && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}
	r.event("%d stored copies have no answer on a receipt", r.ledger.unconfirmed(""))
}

// plainAt is the place of a copy in the store. Each stream counts its sequences on its own.
type plainAt struct {
	stream string
	seq    uint64
}

// holding is what the mailbox holds, in all of its streams: each place with the id of its copy.
func (r *plainRun) holding(label string) map[plainAt]string {
	r.t.Helper()
	held := map[plainAt]string{}
	for _, stream := range r.config.mail.names() {
		r.addHolding(label, stream, held)
	}
	return held
}

func (r *plainRun) addHolding(label, stream string, held map[plainAt]string) {
	r.t.Helper()
	called := "mailbox stream" + r.config.mail.tell(" ", stream)
	info, err := r.info(stream)
	if err != nil {
		r.t.Fatalf("read the %s: %v", called, err)
	}
	state := info.State
	r.event("%s: the %s holds %d copies in %d bytes, from %d to %d, with %d deleted between them", label, called, state.Msgs, state.Bytes, state.FirstSeq, state.LastSeq, state.NumDeleted)
	consumer, err := r.streams[1].OrderedConsumer(r.ctx, stream, jetstream.OrderedConsumerConfig{HeadersOnly: true})
	if err != nil {
		r.t.Fatalf("list the %s: %v", called, err)
	}
	if state.Msgs != 0 {
		messages, err := consumer.Messages(jetstream.PullMaxMessages(5000))
		if err != nil {
			r.t.Fatalf("list the %s: %v", called, err)
		}
		for {
			msg, err := messages.Next()
			if err != nil {
				r.t.Fatalf("list the %s after %d copies: %v", called, len(held), err)
			}
			meta := must(msg.Metadata())
			_, held[plainAt{stream, meta.Sequence.Stream}] = r.config.mail.parse(msg.Subject())
			if meta.NumPending == 0 {
				break
			}
		}
		messages.Stop()
	}
	r.requireNoConsumer(stream)
	if err := r.writeHolding(label, info, held); err != nil {
		r.t.Fatal(err)
	}
}

// requireNoConsumer removes the consumer that a listing of the mailbox stream called name leaves, since
// each purge passes over every consumer of its stream, and fails the run unless the stream then has none.
func (r *plainRun) requireNoConsumer(name string) {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		stream, err := r.streams[1].Stream(ctx, name)
		if err == nil {
			for name := range stream.ConsumerNames(ctx).Name() {
				_ = stream.DeleteConsumer(ctx, name)
			}
		}
		cancel()
		if info, err := r.info(name); err == nil && info.State.Consumers == 0 {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the mailbox stream%s still has a consumer 30 seconds after its listing", r.config.mail.tell(" ", name))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type plainListing struct {
	stream          string
	asked, answered time.Time
	subjects        int
}

// listAll asks the leader for every subject of the mailbox stream, or of all of them one after another,
// each plain.list-all until ctx ends, over a connection of its own, so that its long answer delays no
// other one on the way.
func (r *plainRun) listAll(ctx context.Context) {
	if *plainListAll == 0 {
		return
	}
	conn := must(natsgo.Connect(r.cluster.urls(), plainOptions("listing")...))
	defer conn.Close()
	ticker := time.NewTicker(*plainListAll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		for _, stream := range r.config.mail.names() {
			listing := plainListing{stream: stream, asked: time.Now()}
			for listing.answered.IsZero() {
				var page struct {
					Total int `json:"total"`
					State struct {
						Subjects map[string]uint64 `json:"subjects"`
					} `json:"state"`
				}
				wait, cancel := context.WithTimeout(r.ctx, time.Minute)
				err := plainAPI(wait, conn, "STREAM.INFO."+stream, map[string]any{"subjects_filter": ">", "offset": listing.subjects}, &page)
				cancel()
				if err != nil {
					r.event("a listing of the mailbox stream's subjects%s answered an error: %v", r.config.mail.tell(" in ", stream), err)
					break
				}
				listing.subjects += len(page.State.Subjects)
				if len(page.State.Subjects) == 0 || listing.subjects >= page.Total {
					listing.answered = time.Now()
				}
			}
			r.rowsMu.Lock()
			r.listings = append(r.listings, listing)
			r.rowsMu.Unlock()
		}
	}
}

// lateReceipts sends receipts, until ctx ends, for unread copies of the ageing, which end the copy or
// write a position as the receipts beside them do. Two that follow each other within a minute lie far
// apart in the store, so that the block of each has not been used for that long.
func (r *plainRun) lateReceipts(ctx context.Context) {
	if r.config.oldReceipts == 0 {
		return
	}
	if *plainOldFor != 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, *plainOldFor)
		defer stop()
	}
	ticker := time.NewTicker(time.Duration(float64(time.Second) / r.config.oldReceipts))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		r.rowsMu.Lock()
		_, at := math.Modf(float64(len(r.late)+1) * (math.Sqrt(5) - 1) / 2)
		n := int(at * float64(len(r.unread)))
		for tried := 0; r.ended[n]; tried++ {
			if tried == len(r.unread) {
				r.rowsMu.Unlock()
				r.event("no old copy is left for a receipt")
				return
			}
			n = (n + 1) % len(r.unread)
		}
		r.rowsMu.Unlock()
		id := plainID(r.config.unreadPlace(n), 'u')
		row := plainLate{sid: r.config.awaySession(n), seq: r.unread[n], sent: time.Now(), position: r.position.Load()}
		request := encodePlain(plainReceiptRequest{SID: row.sid, plainCopy: plainCopy{Seq: row.seq, ID: id}, Position: row.position})
		for try := 0; try < 60 && row.answered.IsZero() && r.ctx.Err() == nil; try++ {
			row.tries++
			var answer plainReceiptAnswer
			msg, err := plainAsk(r.ctx, r.conns[rand.IntN(len(r.conns))], plainReceipt, request, plainAskWait)
			if err == nil && json.Unmarshal(msg.Data, &answer) == nil && !answer.Busy && answer.Error == "" {
				row.answered, row.ended = time.Now(), answer.Ended
				if !row.position {
					r.endUnread(id)
				}
			} else if err == nil {
				r.notReady(&answer)
				time.Sleep(250 * time.Millisecond)
			}
		}
		r.rowsMu.Lock()
		r.late = append(r.late, row)
		r.rowsMu.Unlock()
	}
}

func (r *plainRun) placeOf(sid string) plainPlace {
	r.placesMu.Lock()
	defer r.placesMu.Unlock()
	return r.lastRead[sid]
}

func (r *plainRun) setPlace(sid string, place plainPlace) {
	r.placesMu.Lock()
	defer r.placesMu.Unlock()
	r.lastRead[sid] = place
}

// unfinished says whether the nth present session has a copy at its start that it never finishes, as
// one in a hundred does.
func unfinished(n int) bool { return n%100 == 0 }

func (r *plainRun) hourID(n int) string { return plainID(r.hourBase+uint64(n), 'h') }

// storeHour stores an hour of copies that their sessions have confirmed and nothing has deleted, one
// for each present session in turn.
func (r *plainRun) storeHour() {
	r.t.Helper()
	began := time.Now()
	r.setPhase("an hour of confirmed copies")
	js := must(jetstream.New(r.conns[0], jetstream.WithPublishAsyncMaxPending(4000)))
	r.hour, r.hourBase = make([]uint64, r.config.hour), r.ids.Load()+1
	r.ids.Add(uint64(r.config.hour))
	pending := make(chan jetstream.PubAckFuture, 4000)
	failed := make(chan error, 1)
	var acks sync.WaitGroup
	acks.Go(func() {
		n := 0
		for future := range pending {
			select {
			case ack := <-future.Ok():
				r.hour[n] = ack.Sequence
			case err := <-future.Err():
				select {
				case failed <- fmt.Errorf("copy %d: %w", n, err):
				default:
				}
			}
			n++
		}
	})
	for n := range r.config.hour {
		future, err := js.PublishMsgAsync(r.message(presentSession(n%r.config.present), r.hourID(n)), jetstream.WithStallWait(time.Minute))
		if err != nil {
			r.t.Fatalf("store the hour: %v", err)
		}
		pending <- future
	}
	close(pending)
	acks.Wait()
	select {
	case err := <-failed:
		r.t.Fatalf("store the hour: %v", err)
	default:
	}
	for n, seq := range r.hour {
		r.setPlace(presentSession(n%r.config.present), plainPlace{id: r.hourID(n), seq: seq})
	}
	r.event("%d confirmed copies are stored after %s", r.config.hour, time.Since(began).Round(time.Millisecond))
}

// clearBranches purges the branch of one present session after another, evenly spread, until ctx ends.
func (r *plainRun) clearBranches(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(float64(time.Second) / r.config.clears))
	defer ticker.Stop()
	var purges sync.WaitGroup
	defer purges.Wait()
	for n := rand.IntN(r.config.present); ; n = (n + 1) % r.config.present {
		select {
		case <-ctx.Done():
			return
		case due := <-ticker.C:
			purges.Go(func() { r.clearBranch(n, due) })
		}
	}
}

func (r *plainRun) clearBranch(n int, due time.Time) {
	sid := presentSession(n)
	place := r.placeOf(sid)
	r.rowsMu.Lock()
	row := plainCleared{sid: sid, due: due, before: place.seq + 1, first: max(r.hour[n], r.cut[sid]), last: place.seq, unfinished: unfinished(n)}
	r.rowsMu.Unlock()
	if row.unfinished {
		row.before = r.hour[n]
	}
	request := encodePlain(plainClearRequest{SID: sid, Before: row.before})
	for row.answered.IsZero() && r.ctx.Err() == nil && row.tries < 20 {
		row.tries++
		var answer plainClearAnswer
		msg, err := plainAsk(r.ctx, r.conns[rand.IntN(len(r.conns))], plainClear, request, time.Minute)
		if err == nil && json.Unmarshal(msg.Data, &answer) == nil && !answer.Busy && answer.Error == "" {
			row.answered, row.listed, row.ended, row.listTook, row.took = time.Now(), answer.Listed, answer.Ended, answer.ListTook, answer.Took
			if row.tries != 1 {
				row.took = row.answered.Sub(due)
			}
			continue
		}
		if err == nil {
			r.countNotReady(answer.Busy, answer.Error)
		}
		time.Sleep(250 * time.Millisecond)
	}
	r.rowsMu.Lock()
	defer r.rowsMu.Unlock()
	r.clears = append(r.clears, row)
	if !row.answered.IsZero() {
		r.cut[sid] = max(r.cut[sid], row.before)
	}
}

// stopServer stops the server that leads the mailbox stream, or all of them, while the load goes on, with
// kill as a crash does, starts it again on its store, and answers the moments of the stop, of the start
// and of every copy being current.
func (r *plainRun) stopServer(kill bool) (stopped, started, current time.Time) {
	r.t.Helper()
	led := r.config.mail.or("the mailbox stream", fmt.Sprintf("all %d mailbox streams", r.config.mail))
	leader := r.cluster.running()[0]
	stopped = time.Now()
	if kill {
		leader.signal(r.t, syscall.SIGKILL)
		<-leader.ended
		r.event("n1, which led %s, is killed", led)
	} else {
		r.event("n1, which leads %s, is asked to stop", led)
		leader.stop(r.t)
		r.event("n1 has ended")
	}
	time.Sleep(20 * time.Second)
	started = time.Now()
	r.event("n1 starts again")
	r.cluster.startMember(r.t, 0)
	deadline := time.Now().Add(20 * time.Minute)
	for _, stream := range r.config.mail.names() {
		for ; ; time.Sleep(250 * time.Millisecond) {
			info, err := r.info(stream)
			if err == nil && info.Cluster != nil && info.Cluster.Leader != "" && currentCopies(info) == 2 {
				break
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("not every copy of %s is current 20 minutes after the start: %+v, %v", led, info, err)
			}
		}
	}
	current = time.Now()
	r.event("every copy of %s is current", led)
	return stopped, started, current
}

// stopReplica gives rush sessions a copy at once, so that reads are under way, and then freezes the
// first replica. With kill it kills it a second later; else the replica stays frozen, with its
// connections open, until the caller ends it.
func (r *plainRun) stopReplica(phase string, rush int, kill bool) (*plainProcess, time.Time) {
	r.t.Helper()
	r.replicasMu.Lock()
	victim := r.replicas[0]
	r.replicas = r.replicas[1:]
	r.replicasMu.Unlock()
	var wg sync.WaitGroup
	due := time.Now()
	for range rush {
		wg.Go(func() { r.writeCopy(phase, presentSession(rand.IntN(r.config.present)), due, true) })
	}
	time.Sleep(50 * time.Millisecond)
	stopped := time.Now()
	victim.signal(r.t, syscall.SIGSTOP)
	r.event("%s is frozen", victim.name)
	if kill {
		time.Sleep(time.Second)
		victim.signal(r.t, syscall.SIGKILL)
		r.event("%s is killed", victim.name)
	}
	wg.Wait()
	return victim, stopped
}

func (r *plainRun) artifact(name string) string { return filepath.Join(r.artifacts, name) }
