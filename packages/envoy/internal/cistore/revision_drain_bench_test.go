package cistore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// revisionDrainHeads defaults to ten times today's 87,691 evidence records, the population R4's
// one-hour publication-eligibility bound is held at. A local run of the benchmark's controls gives
// a smaller one after -args.
var revisionDrainHeads = flag.Int("revision-drain-heads", 876_910, "heads BenchmarkRevisionDrainAtTenTimes seeds, each owing two revisions")

const (
	// drainRepos spreads the heads over enough repositories that the hourly accounting is judged
	// on many lines, not one.
	drainRepos = 64
	// drainUpdateEvery picks one head in ten for a source update during the drain: today's
	// population of changes, landing on heads in every state of their sends.
	drainUpdateEvery = 10
	drainWorkers     = 256
	drainBound       = time.Hour
	drainProgress    = 30 * time.Second
	drainExamples    = 10
)

// drainHead is what the benchmark learns of one head. Each part has one writer: seeding, the
// observer of head writes, Dispatch's durable, the store's log or the updater; every check reads
// them only after its writer stopped.
type drainHead struct {
	seq1, seq2 uint64
	text1      [sha256.Size]byte

	texts      [3]drainText
	nTexts     uint8
	textsSplit bool

	delivered  [3]drainDelivery
	nDelivered uint8
	extra      uint8

	acks  [3]drainAck
	nAcks uint8

	updated bool
	final   drainFinal
}

type drainText struct {
	seq  uint64
	text [sha256.Size]byte
}

type drainDelivery struct {
	seq, lowest, stream uint64
	text                [sha256.Size]byte
	status              cievidence.RunStatus
	runs                int
	settled, complete   bool
}

// drainAck is one "ci revision acknowledged" line: the store logs it once the head fence committed
// the acknowledgement, so its time is no earlier than the moment the revision stopped being owed.
type drainAck struct {
	seq, lowest, stream uint64
	at, logged          time.Time
	settled, complete   bool
}

type drainFinal struct {
	err        string
	owed       int
	acked      uint64
	seq        uint64
	sentText   [sha256.Size]byte
	hasSent    bool
	activated  uint64
	active     bool
	receipt    bool
	status     cievidence.RunStatus
	runs       int
	changes    uint64
	joined     uint64
	published  publishedCounts
	failed     uint64
	expired    uint64
	peak       peakOwed
	ledgerOwed int
}

type drainRun struct {
	heads    []drainHead
	template contracts.CIObservation
	checks   drainChecks

	seedRetries atomic.Int64
	delivered   atomic.Int64
	acked       atomic.Int64
	writes      atomic.Int64
	consumeErrs atomic.Int64
	conflicts   atomic.Int64
	slotWaits   atomic.Int64
	updates     atomic.Int64

	marks map[string][]uint64
}

// BenchmarkRevisionDrainAtTenTimes holds R4's one-hour publication-eligibility bound on the actual
// scenario at ten times today's population: every head owes both revision slots when publishing
// turns on, on three file-backed servers, and the real revision loop drains them through the
// declared revisions stream to Dispatch's acknowledging durable while source updates arrive.
//
// Seeding goes through the head fence alone, before the enabling boundary: with the setting on in
// one epoch each head's first change begins its first send, which freezes its text (a process that
// stopped before it published); the setting then turns off, and each head's second change keeps
// that frozen revision in the kept slot and owes a second. Starting the loop turns the setting on in
// a new epoch, so no head is activated until its own next first send.
//
// It checks each head against what the system delivered, acknowledged and stored, never against
// counts it expects or a rate: both sequences and their texts (the first byte for byte as frozen
// before the boundary), the publications and their acknowledgements once each, the head's ledger
// and accounting, no write that owes a third revision, and no revision whose eligibility age at its
// acknowledgement passed an hour.
func BenchmarkRevisionDrainAtTenTimes(b *testing.B) {
	for range b.N {
		benchmarkRevisionDrain(b, *revisionDrainHeads)
	}
}

func benchmarkRevisionDrain(b *testing.B, n int) {
	ctx := testwait.Context(b)
	r := &drainRun{heads: make([]drainHead, n), template: drainTemplate(b)}
	drainSay("%d heads in %d repositories, every %dth head updated during the drain, GOMAXPROCS %d", n, drainRepos, drainUpdateEvery, runtime.GOMAXPROCS(0))

	cluster := testnats.LargeFileStoreLimit.StartCluster(b, 3)
	conn := bustest.Connect(b, cluster.URL())
	js, err := jetstream.New(conn)
	if err != nil {
		b.Fatal(err)
	}
	legacy, err := conn.JetStream(testnats.MaxWait(b))
	if err != nil {
		b.Fatal(err)
	}
	if _, err := js.CreateKeyValue(ctx, EvidenceBucketConfig()); err != nil {
		b.Fatalf("make the evidence bucket from its declared row: %v", err)
	}
	cluster.AwaitStreamApplied(b, natsserver.DEFAULT_GLOBAL_ACCOUNT, evidenceStream)
	evidence, err := OpenEvidenceBucket(ctx, conn, legacy)
	if err != nil {
		b.Fatalf("open the evidence bucket: %v", err)
	}
	durable := drainRevisionsStream(b, ctx, cluster, legacy)

	observer := testnats.Connect(b, cluster.URL())
	b.Cleanup(observer.Close)
	writes, err := observer.Subscribe("$KV."+cievidence.EvidenceBucketName+".head.>", r.observeWrite)
	if err != nil {
		b.Fatal(err)
	}
	if err := writes.SetPendingLimits(-1, -1); err != nil {
		b.Fatal(err)
	}
	if err := observer.FlushWithContext(ctx); err != nil {
		b.Fatal(err)
	}

	sink := &drainLog{run: r, counts: map[string]int{}}
	store := openStore(b, conn, WithEvidenceBucket(evidence), WithReplicas(3))
	store.logger = logging.NewWithWriter("drain", sink)
	store.fenceHook = func(cievidence.Head, error) { r.conflicts.Add(1) }
	store.slotHook = func(cievidence.Head) { r.slotWaits.Add(1) }

	seedStart := time.Now()
	first, firstEnded, off := r.seed(b, ctx, store)
	seedEnd := time.Now()
	seedConflicts := r.conflicts.Swap(0)
	drainSay("seeded %d heads in %s: first changes and first sends %s, second changes %s; %d seed retries, %d conditional-write conflicts",
		n, seedEnd.Sub(seedStart).Round(time.Millisecond), firstEnded.Sub(seedStart).Round(time.Millisecond), seedEnd.Sub(firstEnded).Round(time.Millisecond),
		r.seedRetries.Load(), seedConflicts)

	reader, err := durable.Consume(r.take, jetstream.PullMaxMessages(1024), jetstream.ConsumeErrHandler(func(jetstream.ConsumeContext, error) { r.consumeErrs.Add(1) }))
	if err != nil {
		b.Fatalf("consume Dispatch's durable: %v", err)
	}
	defer reader.Stop()

	evidenceState, err := js.Stream(ctx, evidenceStream)
	if err != nil {
		b.Fatal(err)
	}
	before, err := evidenceState.Info(ctx)
	if err != nil {
		b.Fatal(err)
	}
	r.marks = map[string][]uint64{}
	markers, err := js.OrderedConsumer(ctx, evidenceStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{"$KV." + cievidence.EvidenceBucketName + ".head.*.*.*." + sentKey},
		DeliverPolicy:  jetstream.DeliverByStartSequencePolicy, OptStartSeq: before.State.LastSeq + 1,
	})
	if err != nil {
		b.Fatal(err)
	}
	marking, err := markers.Consume(r.markAcks)
	if err != nil {
		b.Fatal(err)
	}

	enableAt := time.Now()
	loopCtx, stopLoop := context.WithCancel(context.Background())
	loop, err := StartRevisionLoop(loopCtx, store, RevisionLoopConfig{Revisions: js, Send: true})
	if err != nil {
		stopLoop()
		b.Fatalf("start the revision loop: %v", err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			stopLoop()
			testwait.Receive(b, "the revision loop to stop", loop.Done())
		}
	}
	defer stop()
	enabled, err := store.readPublishing(ctx)
	if err != nil {
		b.Fatal(err)
	}
	if !enabled.on() || enabled.Epoch <= off.Epoch {
		b.Fatalf("the loop's start left the publishing state %+v after %+v, want the setting on in a new epoch", enabled, off)
	}

	updateLatencies, updateErrs := make(chan []time.Duration, 1), make(chan []string, 1)
	go r.updateHeads(ctx, store, updateLatencies, updateErrs)
	r.awaitDrain(b, ctx, loop, enableAt)
	latencies, failedUpdates := <-updateLatencies, <-updateErrs
	stop()
	drainEnd := time.Now()

	r.settleObservers(b, ctx, observer, writes, durable, reader)
	marking.Stop()
	testwait.Receive(b, "the consumer of acknowledgement marks to stop", marking.Closed())
	final, err := store.readPublishing(ctx)
	if err != nil {
		b.Fatal(err)
	}
	r.readFinal(b, ctx, store)
	r.verify(b, verifyInput{
		first: first, enabled: enabled, final: final, seedEnd: seedEnd, enableAt: enableAt,
		hours: sink.hourLines(), failedUpdates: failedUpdates,
	})
	r.verifyStream(b, ctx, legacy)
	r.summarize(b, summaryInput{
		seed: seedEnd.Sub(seedStart), firstPhase: firstEnded.Sub(seedStart), enableAt: enableAt, drainEnd: drainEnd,
		eligibleFrom: final.EligibleFrom, latencies: latencies, sink: sink, seedConflicts: seedConflicts,
	})
}

// drainTemplate is the contract's captured check run as the listener's webhook maps it, which
// every head of the benchmark carries as its one run.
func drainTemplate(b *testing.B) contracts.CIObservation {
	data, err := os.ReadFile("../contracts/testdata/ci/check_run-completed.json")
	if err != nil {
		b.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		b.Fatal(err)
	}
	o, ok := contracts.GithubCIObservation("check_run", body["check_run"].(map[string]any), "Codertocat", "Hello-World", "2")
	if !ok {
		b.Fatal("the captured run did not map")
	}
	o.AppSlug = "octocoders-linter"
	return o
}

func drainHeadOf(template contracts.CIObservation, i int) cievidence.Head {
	return cievidence.Head{Owner: template.Owner, Repo: fmt.Sprintf("repo-%02d", i%drainRepos), SHA: fmt.Sprintf("%040x", i)}
}

func drainObservation(template contracts.CIObservation, i int, status cievidence.RunStatus) contracts.CIObservation {
	head := drainHeadOf(template, i)
	o := template
	o.Repo, o.SHA, o.Number = head.Repo, head.SHA, strconv.Itoa(i+1)
	o.CheckRunID += uint64(i)
	if status != cievidence.RunCompleted {
		o.Status, o.Conclusion, o.CompletedAt = string(status), "", ""
	}
	return o
}

func drainIndex(sha string) (int, bool) {
	i, err := strconv.ParseUint(sha, 16, 63)
	return int(i), err == nil
}

// drainRevisionsStream makes the revisions stream and Dispatch's durable from their declared row,
// as the hub holds them.
func drainRevisionsStream(b *testing.B, ctx context.Context, cluster *testnats.Cluster, legacy natsgo.JetStreamContext) jetstream.Consumer {
	for _, row := range topology.Declared() {
		if row.Stream == nil || row.Stream.Name != cievidence.RevisionsStream {
			continue
		}
		if _, err := legacy.AddStream(row.Stream); err != nil {
			b.Fatalf("make the revisions stream from its declared row: %v", err)
		}
		cluster.AwaitStreamApplied(b, natsserver.DEFAULT_GLOBAL_ACCOUNT, cievidence.RevisionsStream)
		if _, err := legacy.AddConsumer(cievidence.RevisionsStream, &row.Consumers[0].Config); err != nil {
			b.Fatalf("make Dispatch's durable from its declared row: %v", err)
		}
		js, err := jetstream.New(testnats.Connect(b, cluster.URL()))
		if err != nil {
			b.Fatal(err)
		}
		durable, err := js.Consumer(ctx, cievidence.RevisionsStream, cievidence.DispatchDurable)
		if err != nil {
			b.Fatal(err)
		}
		return durable
	}
	b.Fatalf("topology.Declared() holds no row of %s", cievidence.RevisionsStream)
	return nil
}

func drainEach(b *testing.B, n int, do func(i int) error) {
	var next atomic.Int64
	var failed atomic.Bool
	var wg sync.WaitGroup
	errs := make(chan error, drainWorkers)
	for range drainWorkers {
		wg.Go(func() {
			for !failed.Load() {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				if err := do(i); err != nil {
					failed.Store(true)
					errs <- fmt.Errorf("head %d: %w", i, err)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		b.Fatal(err)
	}
}

// drainRetry gives a seeding step again after an error, as a webhook delivery is given again: each
// step is one the head fence decides afresh, so a step that committed before its error commits
// nothing more and answers what it committed.
func (r *drainRun) drainRetry(ctx context.Context, step func() error) error {
	var err error
	for range 5 {
		if err = step(); err == nil || ctx.Err() != nil {
			return err
		}
		r.seedRetries.Add(1)
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// seed leaves every head owing two revisions, the first frozen, through real fenced transitions,
// and answers the publishing state of the first phase, when it ended, and the state with the
// setting off.
func (r *drainRun) seed(b *testing.B, ctx context.Context, store *Store) (publishingState, time.Time, publishingState) {
	on, err := store.recordSetting(ctx, true)
	if err != nil {
		b.Fatal(err)
	}
	drainEach(b, len(r.heads), func(i int) error {
		head := drainHeadOf(r.template, i)
		var value evidenceValue
		if err := r.drainRetry(ctx, func() error {
			var err error
			value, _, err = store.changeEvidence(ctx, head, foldRuns([]contracts.CIObservation{drainObservation(r.template, i, cievidence.RunQueued)}))
			return err
		}); err != nil {
			return fmt.Errorf("its first change: %w", err)
		}
		if value.Seq == 0 || value.Kept != nil || value.Ledger.Setting != settingOn || value.Ledger.Epoch != on.Epoch || len(value.Ledger.Owed) != 1 {
			return fmt.Errorf("its first change committed seq %d, kept %v, ledger %+v; want one owed revision in epoch %d", value.Seq, value.Kept, value.Ledger, on.Epoch)
		}
		var rev pendingRevision
		if err := r.drainRetry(ctx, func() error {
			send, cancel := store.clock.WithTimeout(ctx, RecordWait)
			defer cancel()
			var ok bool
			var err error
			if rev, ok, err = store.startSend(send, head); err == nil && !ok {
				err = errors.New("it owes nothing")
			}
			return err
		}); err != nil {
			return fmt.Errorf("its first send: %w", err)
		}
		if rev.kept || rev.LowestSeq != value.Seq || rev.Seq != value.Seq || len(rev.text) == 0 {
			return fmt.Errorf("its first send began %+v (kept %t) with %d bytes of text, want its change %d", rev.owedRange, rev.kept, len(rev.text), value.Seq)
		}
		r.heads[i].seq1, r.heads[i].text1 = rev.Seq, sha256.Sum256(rev.text)
		return nil
	})
	firstEnded := time.Now()
	off, err := store.recordSetting(ctx, false)
	if err != nil {
		b.Fatal(err)
	}
	if off.on() || off.Epoch != on.Epoch {
		b.Fatalf("turning the setting off left %+v after %+v, want the epoch kept", off, on)
	}
	drainEach(b, len(r.heads), func(i int) error {
		head, seed := drainHeadOf(r.template, i), &r.heads[i]
		var value evidenceValue
		if err := r.drainRetry(ctx, func() error {
			var err error
			value, _, err = store.changeEvidence(ctx, head, foldRuns([]contracts.CIObservation{drainObservation(r.template, i, cievidence.RunInProgress)}))
			return err
		}); err != nil {
			return fmt.Errorf("its second change: %w", err)
		}
		owed := value.Ledger.Owed
		if value.Kept == nil || value.Kept.Seq != seed.seq1 || value.Kept.LowestSeq != seed.seq1 || sha256.Sum256(value.Kept.Text) != seed.text1 ||
			value.Seq <= seed.seq1 || value.LowestSeq != value.Seq || len(owed) != 2 || owed[0] != (owedRange{seed.seq1, seed.seq1}) ||
			owed[1] != (owedRange{value.Seq, value.Seq}) || value.Ledger.Mode != modeJoining || value.Ledger.Setting != settingOff {
			return fmt.Errorf("its second change committed seq %d (lowest %d), kept %+v, ledger %+v; want the frozen revision %d kept with its text and one revision of its own",
				value.Seq, value.LowestSeq, value.Kept, value.Ledger, seed.seq1)
		}
		seed.seq2 = value.Seq
		return nil
	})
	return on, firstEnded, off
}

type drainSource struct {
	Kind      string        `json:"kind"`
	Seq       uint64        `json:"seq"`
	LowestSeq uint64        `json:"lowest_seq"`
	Kept      *keptRevision `json:"kept"`
	Ledger    headLedger    `json:"ledger"`
}

// observeWrite reads every write of a head's state the stream was sent, the ones its expectation
// refused among them, since each carries a transition the head fence decided: none may owe a third
// revision, and every text written for one sequence must be the same text.
func (r *drainRun) observeWrite(msg *natsgo.Msg) {
	r.writes.Add(1)
	rest := strings.TrimPrefix(msg.Subject, "$KV."+cievidence.EvidenceBucketName+".head.")
	parts := strings.SplitN(rest, ".", 4)
	i, ok := -1, len(parts) == 4
	if ok {
		i, ok = drainIndex(parts[2])
		ok = ok && i < len(r.heads)
	}
	if !ok {
		r.checks.see("write-decodes", false, func() string { return "a write of " + msg.Subject + " is no head of the benchmark" })
		return
	}
	key := parts[3]
	ledgers := make([]headLedger, 0, 2)
	switch {
	case key == sentKey:
		var sent sentValue
		err := json.Unmarshal(msg.Data, &sent)
		r.checks.see("write-decodes", err == nil, func() string { return fmt.Sprintf("the sending state of head %d does not decode: %v", i, err) })
		ledgers = append(ledgers, sent.Ledger)
	case strings.HasPrefix(key, sourceKeyPrefix):
		record, sending, frame, err := inflateSource(msg.Data)
		var value drainSource
		if err == nil {
			err = json.Unmarshal(record, &value)
		}
		var sent sentValue
		if err == nil && sending != nil {
			err = json.Unmarshal(sending, &sent)
			ledgers = append(ledgers, sent.Ledger)
		}
		r.checks.see("write-decodes", err == nil, func() string { return fmt.Sprintf("a source write of head %d does not decode: %v", i, err) })
		if err != nil {
			return
		}
		r.checks.see("no-expiry", value.Kind != receiptKind, func() string { return fmt.Sprintf("head %d's series was expired", i) })
		ledgers = append(ledgers, value.Ledger)
		if len(frame.sent) > 0 {
			r.storedText(i, value.Seq, frame.sent)
		}
		if len(frame.kept) > 0 && value.Kept != nil {
			r.storedText(i, value.Kept.Seq, frame.kept)
		}
	default:
		return
	}
	for _, ledger := range ledgers {
		r.checks.see("no-third-slot", len(ledger.Owed) <= 2 && ledger.Peak.Joining <= 2 && ledger.Peak.Sending <= 2, func() string {
			return fmt.Sprintf("a write of head %d owes %d revisions, peak %+v", i, len(ledger.Owed), ledger.Peak)
		})
	}
}

func (r *drainRun) storedText(i int, seq uint64, text []byte) {
	head, sum := &r.heads[i], sha256.Sum256(text)
	for _, seen := range head.texts[:head.nTexts] {
		if seen.seq == seq {
			if seen.text != sum {
				head.textsSplit = true
			}
			return
		}
	}
	if int(head.nTexts) < len(head.texts) {
		head.texts[head.nTexts] = drainText{seq, sum}
		head.nTexts++
		return
	}
	head.textsSplit = true
}

func (h *drainHead) storedTextOf(seq uint64) ([sha256.Size]byte, bool) {
	for _, seen := range h.texts[:h.nTexts] {
		if seen.seq == seq {
			return seen.text, true
		}
	}
	return [sha256.Size]byte{}, false
}

func (r *drainRun) take(msg jetstream.Msg) {
	defer r.delivered.Add(1)
	subject := msg.Subject()
	rev, err := cievidence.DecodeRevision(subject, msg.Data())
	i, ok := drainIndex(rev.Head().SHA)
	ok = ok && err == nil && i < len(r.heads) && rev.Head() == drainHeadOf(r.template, i)
	r.checks.see("revision-decodes", ok, func() string {
		return fmt.Sprintf("the durable took %s that is no revision of the benchmark: %v", subject, err)
	})
	if !ok {
		_ = msg.Ack()
		return
	}
	meta, err := msg.Metadata()
	if err != nil {
		r.checks.see("revision-decodes", false, func() string { return fmt.Sprintf("the delivery of head %d has no metadata: %v", i, err) })
		_ = msg.Ack()
		return
	}
	id := msg.Headers().Get(jetstream.MsgIDHeader)
	r.checks.see("message-id", id == revisionMsgID(rev.Head(), rev.Seq), func() string {
		return fmt.Sprintf("head %d's revision %d carries message id %q", i, rev.Seq, id)
	})
	r.checks.see("delivered-once", meta.NumDelivered == 1, func() string {
		return fmt.Sprintf("head %d's revision %d was delivered %d times", i, rev.Seq, meta.NumDelivered)
	})
	head := &r.heads[i]
	if int(head.nDelivered) == len(head.delivered) {
		head.extra++
	} else {
		d := drainDelivery{seq: rev.Seq, lowest: rev.LowestSeq, stream: meta.Sequence.Stream, text: sha256.Sum256(msg.Data()),
			runs: len(rev.Record.CheckRuns), settled: rev.Settled, complete: rev.Complete}
		if len(rev.Record.CheckRuns) > 0 {
			d.status = rev.Record.CheckRuns[0].Status
		}
		head.delivered[head.nDelivered] = d
		head.nDelivered++
	}
	err = msg.Ack()
	r.checks.see("durable-acknowledges", err == nil, func() string { return fmt.Sprintf("acknowledge head %d's revision %d: %v", i, rev.Seq, err) })
}

// drainLog is the store's log. It keeps every acknowledgement line as the head's ack, every hourly
// accounting line, a count of each message and the first lines of each other message.
type drainLog struct {
	run    *drainRun
	mu     sync.Mutex
	counts map[string]int
	kept   []string
	hours  []drainHour
}

type drainHour struct {
	Repo        string   `json:"repo"`
	From        string   `json:"from"`
	FromSeq     uint64   `json:"from_seq"`
	BaselineSeq uint64   `json:"baseline_seq"`
	To          string   `json:"to"`
	Complete    bool     `json:"complete"`
	Incomplete  []string `json:"incomplete"`
	Changes     uint64   `json:"changes"`
	Joined      uint64   `json:"joined"`
	Published   struct {
		SettledComplete uint64 `json:"settled_complete"`
		Settled         uint64 `json:"settled"`
		Complete        uint64 `json:"complete"`
		Neither         uint64 `json:"neither"`
	} `json:"published"`
	Failed struct {
		NoStream   uint64 `json:"no_stream"`
		NoGrant    uint64 `json:"no_grant"`
		FullStream uint64 `json:"full_stream"`
		Timeout    uint64 `json:"timeout"`
		Error      uint64 `json:"error"`
	} `json:"failed"`
	Expired        uint64 `json:"expired"`
	SlotsFull      uint64 `json:"slots_full"`
	OwedStart      int64  `json:"owed_start"`
	OwedEnd        int64  `json:"owed_end"`
	OldestOwed     int64  `json:"oldest_owed_seconds"`
	OldestEligible int64  `json:"oldest_eligible_seconds"`
	EligibleFrom   string `json:"eligible_from"`
	MostJoining    int    `json:"most_owed_joining"`
	MostSending    int    `json:"most_owed_sending"`
}

func (h drainHour) published() uint64 {
	return h.Published.SettledComplete + h.Published.Settled + h.Published.Complete + h.Published.Neither
}

func (h drainHour) failures() uint64 {
	return h.Failed.NoStream + h.Failed.NoGrant + h.Failed.FullStream + h.Failed.Timeout + h.Failed.Error
}

var drainAckMsg = []byte(`"msg":"ci revision acknowledged"`)

func (l *drainLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if bytes.Contains(p, drainAckMsg) {
		l.counts["ci revision acknowledged"]++
		l.ack(p)
		return len(p), nil
	}
	var line struct {
		Msg string `json:"msg"`
	}
	if err := json.Unmarshal(p, &line); err != nil {
		l.kept = append(l.kept, "undecodable log line: "+string(p))
		return len(p), nil
	}
	l.counts[line.Msg]++
	if line.Msg == "ci revisions hour" {
		var hour drainHour
		if err := json.Unmarshal(p, &hour); err == nil {
			l.hours = append(l.hours, hour)
		}
	}
	if l.counts[line.Msg] <= drainExamples {
		l.kept = append(l.kept, strings.TrimSpace(string(p)))
	}
	return len(p), nil
}

func (l *drainLog) ack(p []byte) {
	var line struct {
		Time     time.Time `json:"time"`
		SHA      string    `json:"sha"`
		Seq      uint64    `json:"seq"`
		Lowest   uint64    `json:"lowest_seq"`
		Stream   uint64    `json:"stream_seq"`
		At       time.Time `json:"at"`
		Settled  bool      `json:"settled"`
		Complete bool      `json:"complete"`
	}
	err := json.Unmarshal(p, &line)
	i, ok := drainIndex(line.SHA)
	ok = ok && err == nil && i < len(l.run.heads)
	l.run.checks.see("ack-line-decodes", ok, func() string { return fmt.Sprintf("an acknowledgement line does not decode (%v): %s", err, p) })
	if !ok {
		return
	}
	head := &l.run.heads[i]
	if int(head.nAcks) == len(head.acks) {
		l.run.checks.see("acked-once", false, func() string {
			return fmt.Sprintf("head %d logged a fourth acknowledgement, of revision %d", i, line.Seq)
		})
		return
	}
	head.acks[head.nAcks] = drainAck{seq: line.Seq, lowest: line.Lowest, stream: line.Stream, at: line.At, logged: line.Time, settled: line.Settled, complete: line.Complete}
	head.nAcks++
	l.run.acked.Add(1)
}

func (l *drainLog) hourLines() []drainHour {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.hours)
}

// updateHeads gives every drainUpdateEvery-th head its run's completion through the listener's
// fold, in a shuffled order, the u-th once the durable has taken u in every hundred of nine tenths
// of the seeded revisions, so updates meet heads before, during and after their sends. A change
// refused for a full slot is given again, as the webhook's delivery is.
func (r *drainRun) updateHeads(ctx context.Context, store *Store, latencies chan<- []time.Duration, failures chan<- []string) {
	var order []int
	for i := 0; i < len(r.heads); i += drainUpdateEvery {
		order = append(order, i)
	}
	rand.New(rand.NewPCG(8376, uint64(len(r.heads)))).Shuffle(len(order), func(a, b int) { order[a], order[b] = order[b], order[a] })
	seeded := int64(2 * len(r.heads))
	var took []time.Duration
	var failed []string
	defer func() { latencies <- took; failures <- failed }()
	for u, i := range order {
		target := int64(u) * seeded * 9 / (10 * int64(len(order)))
		for r.delivered.Load() < target {
			if ctx.Err() != nil {
				failed = append(failed, fmt.Sprintf("%d updates not given: %v", len(order)-u, ctx.Err()))
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		r.heads[i].updated = true
		start := time.Now()
		var err error
		for attempt := 0; attempt < 30 && ctx.Err() == nil; attempt++ {
			if err = store.Record(ctx, drainObservation(r.template, i, cievidence.RunCompleted)); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		took = append(took, time.Since(start))
		if err != nil {
			failed = append(failed, fmt.Sprintf("head %d: %v", i, err))
		}
		r.updates.Add(1)
	}
}

// awaitDrain waits until the updates are given, the loop's index owes nothing and has nothing
// queued, sending or waiting, and the index has read every write the bucket stored; it logs the
// drain's progress as it goes. What the durable took is judged after, not waited for, so a
// publication that never reached the stream fails a check rather than the wait.
func (r *drainRun) awaitDrain(b *testing.B, ctx context.Context, loop *RevisionLoop, enableAt time.Time) {
	updates := int64((len(r.heads) + drainUpdateEvery - 1) / drainUpdateEvery)
	progress := time.Now()
	for {
		owed, busy := drainIdle(loop)
		if r.updates.Load() == updates && owed == 0 && busy == 0 && r.acked.Load() > 0 {
			caught, err := loop.watcher.WaitCaughtUp(ctx, segmentCatchUp)
			if err != nil {
				b.Fatalf("the loop's index did not catch up: %v", err)
			}
			if owed, busy := drainIdle(loop); caught.CaughtUp && owed == 0 && busy == 0 {
				r.logProgress("drained", enableAt, owed, busy)
				return
			}
		}
		if ctx.Err() != nil {
			r.logProgress("deadline", enableAt, owed, busy)
			b.Fatalf("the drain did not end before the benchmark's deadline: %d revisions owed in the loop's index, %d heads queued, sending or waiting, %d delivered, %d acknowledged",
				owed, busy, r.delivered.Load(), r.acked.Load())
		}
		if time.Since(progress) >= drainProgress {
			progress = time.Now()
			r.logProgress("draining", enableAt, owed, busy)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func drainIdle(loop *RevisionLoop) (owed, busy int) {
	loop.mu.Lock()
	defer loop.mu.Unlock()
	for _, row := range loop.rows {
		owed += int(row.count)
	}
	return owed, len(loop.queued) + len(loop.sending) + len(loop.retries)
}

// logProgress writes straight to stderr, so a run the deadline ends still shows how far it got.
func (r *drainRun) logProgress(stage string, enableAt time.Time, owed, busy int) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	fmt.Fprintf(os.Stderr, "revision drain %s: +%s delivered=%d acknowledged=%d index_owed=%d busy=%d updates=%d conflicts=%d slot_waits=%d head_writes=%d heap=%dMiB\n",
		stage, time.Since(enableAt).Round(time.Second), r.delivered.Load(), r.acked.Load(), owed, busy, r.updates.Load(), r.conflicts.Load(), r.slotWaits.Load(),
		r.writes.Load(), mem.HeapAlloc>>20)
}

// settleObservers waits until the observer of head writes has read every write it was sent and
// lost none, and Dispatch's durable holds nothing unacknowledged, then stops both.
func (r *drainRun) settleObservers(b *testing.B, ctx context.Context, observer *natsgo.Conn, writes *natsgo.Subscription, durable jetstream.Consumer, reader jetstream.ConsumeContext) {
	if err := observer.FlushWithContext(ctx); err != nil {
		b.Fatal(err)
	}
	testwait.Until(b, "the observer of head writes to read every write it was sent", func() (int, bool) {
		pending, _, err := writes.Pending()
		return pending, err == nil && pending == 0
	})
	dropped, err := writes.Dropped()
	if err != nil || dropped != 0 {
		b.Fatalf("the observer of head writes dropped %d writes (%v): its no-third-slot and stored-text checks cannot see every write", dropped, err)
	}
	if err := writes.Unsubscribe(); err != nil {
		b.Fatal(err)
	}
	info := testwait.Until(b, "Dispatch's durable to hold no unacknowledged revision and its reader to have taken each", func() (*jetstream.ConsumerInfo, bool) {
		info, err := durable.Info(ctx)
		return info, err == nil && info.NumAckPending == 0 && info.NumPending == 0 && info.Delivered.Consumer == uint64(r.delivered.Load())
	})
	reader.Stop()
	r.checks.see("durable-acknowledges", info.NumRedelivered == 0 && info.Delivered.Consumer == uint64(r.delivered.Load()), func() string {
		return fmt.Sprintf("the durable delivered %d (redelivered %d), the reader took %d", info.Delivered.Consumer, info.NumRedelivered, r.delivered.Load())
	})
	r.checks.see("consumer-errors", r.consumeErrs.Load() == 0, func() string { return fmt.Sprintf("the reader met %d consume errors", r.consumeErrs.Load()) })
}

func (r *drainRun) readFinal(b *testing.B, ctx context.Context, store *Store) {
	drainEach(b, len(r.heads), func(i int) error {
		snap, err := store.readHead(ctx, drainHeadOf(r.template, i))
		final := &r.heads[i].final
		if err != nil {
			final.err = err.Error()
			return nil
		}
		ledger := snap.ledger()
		final.owed, final.acked, final.seq = len(snap.owed()), snap.acked(), snap.source.Seq
		final.hasSent = len(snap.source.SentText) > 0
		final.sentText = sha256.Sum256(snap.source.SentText)
		final.activated, final.active, final.receipt = snap.sent.Activated, snap.activated(), snap.receipt != nil
		if runs := snap.source.Record.CheckRuns; len(runs) > 0 {
			final.status, final.runs = runs[0].Status, len(runs)
		}
		final.changes, final.joined, final.published, final.expired = ledger.Changes, ledger.Joined, ledger.Published, ledger.Expired
		failed := ledger.Failed
		final.failed = failed.NoStream + failed.NoGrant + failed.FullStream + failed.Timeout + failed.Error
		final.peak, final.ledgerOwed = ledger.Peak, len(ledger.Owed)
		return nil
	})
}

type verifyInput struct {
	first, enabled, final publishingState
	seedEnd, enableAt     time.Time
	hours                 []drainHour
	failedUpdates         []string
}

// drainRevision is one revision a head must have delivered and acknowledged: its range, the
// status of its run and, for the first, the hash of the text frozen before the boundary.
type drainRevision struct {
	lowest, seq uint64
	status      cievidence.RunStatus
	text        *[sha256.Size]byte
}

func (r *drainRun) verify(b *testing.B, in verifyInput) {
	ef := in.final.EligibleFrom
	r.checks.see("boundary", in.final.on() && in.final.Epoch == in.enabled.Epoch && in.final.Epoch > in.first.Epoch && in.final.RefusingSince.IsZero() &&
		!ef.IsZero() && !ef.Before(in.enableAt) && in.seedEnd.Before(ef), func() string {
		return fmt.Sprintf("the publishing state is %+v after seeding ended at %s and the loop started at %s, in epoch %d", in.final, in.seedEnd.Format(time.RFC3339Nano),
			in.enableAt.Format(time.RFC3339Nano), in.first.Epoch)
	})
	r.checks.see("updates", len(in.failedUpdates) == 0, func() string { return fmt.Sprintf("updates failed: %s", strings.Join(in.failedUpdates, "; ")) })

	repoPublished := make(map[string]uint64)
	var maxAge time.Duration
	var maxAt string
	for i := range r.heads {
		head := &r.heads[i]
		final := head.final
		r.checks.see("final-read", final.err == "", func() string { return fmt.Sprintf("read head %d: %s", i, final.err) })
		if final.err != "" {
			continue
		}
		want := []drainRevision{{head.seq1, head.seq1, cievidence.RunQueued, &head.text1}}
		changes, joined := uint64(2), uint64(0)
		switch {
		case !head.updated:
			want = append(want, drainRevision{head.seq2, head.seq2, cievidence.RunInProgress, nil})
		case head.nDelivered == 2:
			changes, joined = 3, 1
			want = append(want, drainRevision{head.seq2, final.seq, cievidence.RunCompleted, nil})
		default:
			changes = 3
			want = append(want, drainRevision{head.seq2, head.seq2, cievidence.RunInProgress, nil}, drainRevision{final.seq, final.seq, cievidence.RunCompleted, nil})
		}
		delivered := head.delivered[:head.nDelivered]
		r.checks.see("sequences", head.extra == 0 && len(delivered) == len(want) && (!head.updated || final.seq > head.seq2) && drainDelivers(delivered, want), func() string {
			return fmt.Sprintf("head %d (updated %t) delivered %+v and %d more, want %+v", i, head.updated, delivered, head.extra, want)
		})
		r.checks.see("frozen-first-text", len(delivered) > 0 && delivered[0].seq == head.seq1 && delivered[0].text == head.text1, func() string {
			return fmt.Sprintf("head %d's first revision was not delivered as the text frozen before the boundary", i)
		})
		r.checks.see("last-text", len(delivered) > 0 && final.hasSent && delivered[len(delivered)-1].text == final.sentText, func() string {
			return fmt.Sprintf("head %d's last delivered revision is not the text its source series stores", i)
		})
		for _, d := range delivered {
			stored, seen := head.storedTextOf(d.seq)
			r.checks.see("stored-text", seen && stored == d.text && !head.textsSplit, func() string {
				return fmt.Sprintf("head %d's revision %d: delivered text stored %t, equal %t, one text a sequence %t", i, d.seq, seen, stored == d.text, !head.textsSplit)
			})
		}
		acks := head.acks[:head.nAcks]
		r.checks.see("acked-once", drainAcked(delivered, acks), func() string {
			return fmt.Sprintf("head %d delivered %+v and logged acknowledgements %+v", i, delivered, acks)
		})
		var flags publishedCounts
		for _, d := range delivered {
			flags.add(d.settled, d.complete)
		}
		r.checks.see("ledger", final.owed == 0 && final.ledgerOwed == 0 && len(delivered) > 0 && final.acked == delivered[len(delivered)-1].seq &&
			final.changes == changes && final.joined == joined && final.published == flags && final.expired == 0 && !final.receipt &&
			final.peak.Joining <= 2 && final.peak.Sending <= 2 && final.status == want[len(want)-1].status && final.runs == 1, func() string {
			return fmt.Sprintf("head %d ends %+v, want nothing owed, acknowledged through its last revision, %d changes, %d joined, published %+v", i, final, changes, joined, flags)
		})
		r.checks.see("activated", final.active && final.activated == in.final.Epoch, func() string {
			return fmt.Sprintf("head %d is activated %t in epoch %d, want epoch %d", i, final.active, final.activated, in.final.Epoch)
		})
		r.checks.see("seeded-before-boundary", time.UnixMicro(int64(head.seq2)).Before(ef), func() string {
			return fmt.Sprintf("head %d's second revision became owed at %s, not before the boundary %s", i, time.UnixMicro(int64(head.seq2)).Format(time.RFC3339Nano), ef.Format(time.RFC3339Nano))
		})
		for _, ack := range acks {
			age := ack.logged.Sub(maxTime(time.UnixMicro(int64(ack.lowest)), ef))
			if age > maxAge {
				maxAge, maxAt = age, fmt.Sprintf("head %d revision %d", i, ack.seq)
			}
			r.checks.see("eligibility", age <= drainBound, func() string {
				return fmt.Sprintf("head %d's revision %d (owed from %d) was acknowledged %s after it became eligible", i, ack.seq, ack.lowest, age.Round(time.Millisecond))
			})
		}
		repoPublished[drainHeadOf(r.template, i).Owner+"/"+drainHeadOf(r.template, i).Repo] += uint64(len(delivered))
	}
	drainSay("oldest eligibility age reached at an acknowledgement: %s (%s), boundary %s", maxAge.Round(time.Millisecond), maxAt, ef.Format(time.RFC3339Nano))
	r.verifyHours(in.hours, repoPublished)
	r.checks.report(b, []string{"boundary", "final-read", "sequences", "frozen-first-text", "last-text", "stored-text", "acked-once", "ledger", "activated",
		"seeded-before-boundary", "eligibility", "no-third-slot", "message-id", "delivered-once", "accounting", "durable-acknowledges"})
}

func drainDelivers(delivered []drainDelivery, want []drainRevision) bool {
	for k, w := range want {
		d := delivered[k]
		if d.lowest != w.lowest || d.seq != w.seq || d.status != w.status || d.runs != 1 || w.text != nil && d.text != *w.text || k > 0 && d.stream <= delivered[k-1].stream {
			return false
		}
	}
	return true
}

func drainAcked(delivered []drainDelivery, acks []drainAck) bool {
	if len(acks) != len(delivered) {
		return false
	}
	for _, d := range delivered {
		matched := 0
		for _, a := range acks {
			if a.seq == d.seq && a.lowest == d.lowest && a.stream == d.stream && a.settled == d.settled && a.complete == d.complete && !a.logged.Before(a.at) {
				matched++
			}
		}
		if matched != 1 {
			return false
		}
	}
	return true
}

// verifyHours judges the loop's own hourly accounting on what the durable took, not on the flag a
// line logs: each line it counts as proof balances, by its own figures, and stays within the
// bounds; each repository has at least one such line and owes nothing at its last; and its lines'
// publications together with those its baseline took are exactly the revisions the durable
// delivered. The baseline's are the acknowledgements whose writes the stream stored at or before
// the baseline's sequence (marks), which the loop's first complete read took in and no line counts.
//
// It takes one incomplete line, and never as proof: the segment that starts at the baseline, for a
// skipped transition. A head whose only message an update replaced while the index's first read
// ran is one that read never delivered, so the index first meets it after the baseline, with
// counts it cannot split at the baseline, and says so. Its publications all came after the read's
// snapshot, so they still count toward the exact total.
func (r *drainRun) verifyHours(hours []drainHour, delivered map[string]uint64) {
	published, proven, last := map[string]uint64{}, map[string]int{}, map[string]drainHour{}
	startup := 0
	for _, hour := range hours {
		balanced := hour.OwedStart+int64(hour.Changes)-int64(hour.Joined)-int64(hour.Expired) == int64(hour.published())+hour.OwedEnd
		startedIncomplete := !hour.Complete && hour.FromSeq == hour.BaselineSeq && slices.Equal(hour.Incomplete, []string{"skipped transition"})
		if startedIncomplete {
			startup++
		}
		if hour.Complete && balanced {
			proven[hour.Repo]++
		}
		r.checks.see("accounting", (hour.Complete && balanced || startedIncomplete) && hour.MostJoining <= 2 && hour.MostSending <= 2 &&
			hour.OldestEligible <= int64(drainBound/time.Second) && hour.Expired == 0, func() string {
			return fmt.Sprintf("hourly line %+v (balanced %t)", hour, balanced)
		})
		published[hour.Repo] += hour.published()
		if prev, ok := last[hour.Repo]; !ok || hour.To >= prev.To {
			last[hour.Repo] = hour
		}
	}
	drainSay("hourly lines: %d, of which %d are the baseline's segment incomplete for a skipped transition", len(hours), startup)
	for repo, took := range delivered {
		line, ok := last[repo]
		baseline := uint64(0)
		for _, seq := range r.marks[repo] {
			if seq <= line.BaselineSeq {
				baseline++
			}
		}
		r.checks.see("accounting", ok && line.OwedEnd == 0 && proven[repo] > 0 && published[repo]+baseline == took, func() string {
			return fmt.Sprintf("%s: last hourly line %+v (found %t), %d complete balanced lines, %d publications counted and %d in the baseline, %d delivered",
				repo, line, ok, proven[repo], published[repo], baseline, took)
		})
	}
}

// markAcks keeps the stream sequence of each acknowledgement the stream stored after the loop's
// start, by repository. A later write of the same head's sending state replaces one before it is
// read only minutes later, and verifyHours needs the ones the loop's first read took in, from its
// first seconds.
func (r *drainRun) markAcks(msg jetstream.Msg) {
	parts := strings.SplitN(strings.TrimPrefix(msg.Subject(), "$KV."+cievidence.EvidenceBucketName+".head."), ".", 4)
	meta, err := msg.Metadata()
	var sent sentValue
	if err == nil {
		err = json.Unmarshal(msg.Data(), &sent)
	}
	r.checks.see("ack-marks-decode", err == nil && len(parts) == 4, func() string { return fmt.Sprintf("the sending state at %s does not decode: %v", msg.Subject(), err) })
	if err != nil || len(parts) != 4 || sent.Ledger.Delta.Kind != transitionAck {
		return
	}
	r.marks[parts[0]+"/"+parts[1]] = append(r.marks[parts[0]+"/"+parts[1]], meta.Sequence.Stream)
}

// verifyStream reads the revisions stream: every publication stored once, and each acknowledged
// away by the durable under its interest retention.
func (r *drainRun) verifyStream(b *testing.B, ctx context.Context, legacy natsgo.JetStreamContext) {
	info := testwait.Until(b, "the revisions stream to hold no acknowledged revision", func() (*natsgo.StreamInfo, bool) {
		info, err := legacy.StreamInfo(cievidence.RevisionsStream, natsgo.Context(ctx))
		return info, err == nil && info.State.Msgs == 0
	})
	r.checks.see("stored-once", info.State.LastSeq == uint64(r.delivered.Load()), func() string {
		return fmt.Sprintf("the revisions stream stored %d messages, the durable delivered %d", info.State.LastSeq, r.delivered.Load())
	})
	r.checks.report(b, []string{"stored-once"})
}

type summaryInput struct {
	seed, firstPhase   time.Duration
	enableAt, drainEnd time.Time
	eligibleFrom       time.Time
	latencies          []time.Duration
	sink               *drainLog
	seedConflicts      int64
}

// summarize logs and reports the run's numbers: what the plan asks recorded (activation backlog,
// per-head waits, conditional-write conflicts and drain age) beside seeding and drain time.
func (r *drainRun) summarize(b *testing.B, in summaryInput) {
	var lastAck, lastActivation time.Time
	waits := make([]time.Duration, 0, len(r.heads))
	failed := uint64(0)
	for i := range r.heads {
		head := &r.heads[i]
		failed += head.final.failed
		var headLast time.Time
		for k, ack := range head.acks[:head.nAcks] {
			if ack.logged.After(headLast) {
				headLast = ack.logged
			}
			if k == 1 && ack.logged.After(lastActivation) {
				lastActivation = ack.logged
			}
		}
		if headLast.After(lastAck) {
			lastAck = headLast
		}
		waits = append(waits, headLast.Sub(in.enableAt))
	}
	slices.Sort(waits)
	slices.Sort(in.latencies)
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	in.sink.mu.Lock()
	counts, kept := in.sink.counts, slices.Clone(in.sink.kept)
	in.sink.mu.Unlock()

	drainSay("seeding: %s (first changes and first sends %s, second changes %s), %d conditional-write conflicts", in.seed.Round(time.Millisecond),
		in.firstPhase.Round(time.Millisecond), (in.seed - in.firstPhase).Round(time.Millisecond), in.seedConflicts)
	drainSay("drain: last acknowledgement %s after the loop's start, %s after the boundary %s; loop stopped %s after its start",
		lastAck.Sub(in.enableAt).Round(time.Millisecond), lastAck.Sub(in.eligibleFrom).Round(time.Millisecond), in.eligibleFrom.Format(time.RFC3339Nano),
		in.drainEnd.Sub(in.enableAt).Round(time.Millisecond))
	drainSay("acknowledged revisions: %d logged, %d delivered; failed sends counted in ledgers: %d", r.acked.Load(), r.delivered.Load(), failed)
	drainSay("activation backlog: every head's second revision, its first send in the new epoch, acknowledged by %s after the loop's start", lastActivation.Sub(in.enableAt).Round(time.Millisecond))
	drainSay("per-head waits from the loop's start to the head's last acknowledgement: p50 %s, p99 %s, max %s", drainQuantile(waits, 0.5), drainQuantile(waits, 0.99), drainQuantile(waits, 1))
	drainSay("source updates: %d, each change's call p50 %s, p99 %s, max %s; %d slot waits; %d conditional-write conflicts during the drain",
		len(in.latencies), drainQuantile(in.latencies, 0.5), drainQuantile(in.latencies, 0.99), drainQuantile(in.latencies, 1), r.slotWaits.Load(), r.conflicts.Load())
	drainSay("head writes observed: %d; process CPU %s, max RSS %d MiB", r.writes.Load(), time.Duration(usage.Utime.Nano()+usage.Stime.Nano()).Round(time.Second), usage.Maxrss>>10)
	drainSay("store log message counts: %v", counts)
	for _, line := range kept {
		drainSay("store log: %s", line)
	}
	b.ReportMetric(float64(len(r.heads)), "heads")
	b.ReportMetric(float64(r.acked.Load()), "acknowledged-revisions")
	b.ReportMetric(in.seed.Seconds(), "seed-s")
	b.ReportMetric(lastAck.Sub(in.enableAt).Seconds(), "drain-s")
	b.ReportMetric(lastAck.Sub(in.eligibleFrom).Seconds(), "oldest-eligible-s")
	b.ReportMetric(float64(r.conflicts.Load()), "drain-conflicts")
}

// drainSay writes past the benchmark's log, which keeps ten lines of a passing run.
func drainSay(format string, args ...any) {
	fmt.Fprintf(os.Stdout, "revision drain: "+format+"\n", args...)
}

func drainQuantile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted))))].Round(time.Millisecond)
}

// drainCheck counts one check's subjects and keeps its first failures, so a clean result says how
// many it read and a failed one shows examples.
type drainCheck struct {
	passed, failed int
	examples       []string
}

type drainChecks struct {
	mu    sync.Mutex
	names []string
	by    map[string]*drainCheck
}

func (c *drainChecks) see(name string, ok bool, why func() string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[string]*drainCheck{}
	}
	check := c.by[name]
	if check == nil {
		check = &drainCheck{}
		c.by[name] = check
		c.names = append(c.names, name)
	}
	if ok {
		check.passed++
		return
	}
	check.failed++
	if len(check.examples) < drainExamples {
		check.examples = append(check.examples, why())
	}
}

// report logs each check and fails b for every failure, and for each check in want that read
// nothing: an empty check proved nothing.
func (c *drainChecks) report(b *testing.B, want []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range want {
		if check := c.by[name]; check == nil || check.passed+check.failed == 0 {
			drainSay("check %s: UNKNOWN, it read nothing", name)
			b.Errorf("check %s: UNKNOWN, it read nothing", name)
		}
	}
	for _, name := range c.names {
		check := c.by[name]
		if check.failed == 0 {
			drainSay("check %s: %d passed", name, check.passed)
			continue
		}
		drainSay("check %s: %d passed, %d FAILED; first failures:\n  %s", name, check.passed, check.failed, strings.Join(check.examples, "\n  "))
		b.Errorf("check %s: %d passed, %d FAILED", name, check.passed, check.failed)
	}
	clear(c.by)
	c.names = nil
}
