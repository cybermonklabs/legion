//go:build catchupload

package loadrun

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	plainFullAgeing = 62_000_000
	// plainBlockBytes is the size of a block of the mailbox stream, which has no limit in bytes, and
	// plainCopyExtra about what a copy takes there beside its body.
	plainBlockBytes = 8 << 20
	plainCopyExtra  = 250
	plainGrowth     = 4_000_000
)

var (
	plainAgedPositions = flag.Int("plain.aged-positions", plainFullAgeing, "overwrites of the stored positions before the question positions, three days at 240 a second; a run with fewer is no result")
	plainWindow        = flag.Int("plain.position-window", 4000, "writes of the ageing of the positions that wait for their answer at once, at most half of the sessions that are present")
	plainOldReads      = flag.Float64("plain.old-reads", 1, "copies of the sessions that are away that are read a second beside the load of the question positions, each from a block that nobody has used for a minute, and not confirmed")
)

// plainMark is a session's position: the copy up to which it has confirmed all, by the number that its
// id begins with and by its sequence.
type plainMark struct {
	Seq   uint64 `json:"seq"`
	Place uint64 `json:"place"`
}

func plainPlaceOf(id string) uint64 { return must(strconv.ParseUint(id[:20], 10, 64)) }

func plainMarkSubject(sid string) string {
	return "$KV." + strings.TrimPrefix(plainPosition, "KV_") + "." + sid
}

// plainMarkMessage is the write of mark for sid that the store takes only on revision. The ageing and
// the replicas both send it, so the aged records have the size of those of the run.
func plainMarkMessage(sid string, mark plainMark, revision uint64) *natsgo.Msg {
	msg := natsgo.NewMsg(plainMarkSubject(sid))
	msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(revision, 10))
	msg.Data = encodePlain(mark)
	return msg
}

// plainMarkOf reads the position of sid at the stream's leader, with its revision. Both are zero for a
// session that has none.
func plainMarkOf(ctx context.Context, nc *natsgo.Conn, sid string) (mark plainMark, revision uint64, err error) {
	var answer struct {
		Message struct {
			Seq  uint64 `json:"seq"`
			Data []byte `json:"data"`
		} `json:"message"`
	}
	err = plainAPI(ctx, nc, "STREAM.MSG.GET."+plainPosition, map[string]any{"last_by_subj": plainMarkSubject(sid)}, &answer)
	var refused *plainAPIError
	if errors.As(err, &refused) && refused.ErrCode == 10037 {
		return plainMark{}, 0, nil
	}
	if err != nil {
		return plainMark{}, 0, err
	}
	return mark, answer.Message.Seq, json.Unmarshal(answer.Message.Data, &mark)
}

// move writes the session's position on the revision that it read, and reads again when another write
// came first, so that a receipt that comes after a later one changes nothing. Took begins at the first
// write. For an old copy it reads the copy at the leader before it writes.
func (r *plainReplica) move(ctx context.Context, request plainReceiptRequest) plainReceiptAnswer {
	answer := plainReceiptAnswer{Replica: r.name}
	fail := func(err error) plainReceiptAnswer {
		answer.Error = err.Error()
		return answer
	}
	mark := plainMark{Seq: request.Seq, Place: plainPlaceOf(request.ID)}
	if r.fault.forget != 0 && mark.Place%r.fault.forget == 0 {
		return answer
	}
	held := r.fault.slow != 0 && r.fault.deletes.Add(1)%r.fault.slow == 0
	for {
		before, revision, err := plainMarkOf(ctx, r.nc, request.SID)
		if err != nil {
			return fail(err)
		}
		answer.Before, answer.BeforeRevision = before, revision
		if before.Place >= mark.Place {
			answer.After, answer.Revision = before, revision
			return answer
		}
		began := time.Now()
		if held {
			held = false
			time.Sleep(1500 * time.Millisecond)
		}
		written, err := plainWriteMark(ctx, r.nc, plainMarkMessage(request.SID, mark, revision))
		answer.Took += time.Since(began)
		var refused *plainAPIError
		if errors.As(err, &refused) && (refused.ErrCode == 10071 || refused.ErrCode == 10164) {
			continue
		}
		if err != nil {
			return fail(err)
		}
		answer.After, answer.Revision = mark, written
		return answer
	}
}

func plainWriteMark(ctx context.Context, nc *natsgo.Conn, msg *natsgo.Msg) (revision uint64, err error) {
	reply, err := nc.RequestMsgWithContext(ctx, msg)
	if err != nil {
		return 0, err
	}
	var ack struct {
		Error *plainAPIError `json:"error"`
		Seq   uint64         `json:"seq"`
	}
	if err := json.Unmarshal(reply.Data, &ack); err != nil {
		return 0, err
	}
	if ack.Error != nil {
		return 0, ack.Error
	}
	if ack.Seq == 0 {
		return 0, fmt.Errorf("the store answered a position's write with %q", reply.Data)
	}
	return ack.Seq, nil
}

// plainSeen is the last position of a session that the store has shown the program.
type plainSeen struct {
	mark     plainMark
	revision uint64
}

type plainWentBack struct {
	at        time.Time
	sid       string
	from, now plainSeen
}

// plainMoved is one receipt with the position that it found and the one that stands after it.
type plainMoved struct {
	sid, id        string
	sent, answered time.Time
	tries          int
	before, after  plainSeen
	took           time.Duration
}

// observe notes a position that the store has shown, and that it went back where an earlier one showed
// more.
func (r *plainRun) observe(sid string, now plainSeen) {
	r.placesMu.Lock()
	defer r.placesMu.Unlock()
	if from := r.marks[sid]; now.mark.Place < from.mark.Place || now.revision < from.revision {
		r.wentBack = append(r.wentBack, plainWentBack{at: time.Now(), sid: sid, from: from, now: now})
	}
	r.marks[sid] = now
}

// moved notes a receipt. The position after it is taken from the store's own answer to the write, which
// carries a revision.
func (r *plainRun) moved(row plainMoved, answer plainReceiptAnswer) {
	row.before, row.after = plainSeen{answer.Before, answer.BeforeRevision}, plainSeen{answer.After, answer.Revision}
	row.took = answer.Took
	if row.after.revision != 0 {
		r.observe(row.sid, row.before)
		r.observe(row.sid, row.after)
	}
	r.rowsMu.Lock()
	r.moves = append(r.moves, row)
	r.rowsMu.Unlock()
}

// plainOldRead is one read of a copy of a session that is away. idle is how long no such read had used
// the copy's block, and wrong that the leader held no such copy there.
type plainOldRead struct {
	seq             uint64
	asked, answered time.Time
	idle            time.Duration
	wrong           bool
}

// plainOldAt is the copy among unread that the nth read of an old one takes. Any 60 that follow each
// other lie more than a block apart in a mailbox of 500,000.
func plainOldAt(n, unread int) int {
	_, at := math.Modf(float64(n+1) * (math.Sqrt(5) - 1) / 2)
	return int(at * float64(unread))
}

// readOldCopies reads a copy of a session that is away, by its sequence at the leader, at the rate of
// config.oldReads until ctx ends, and confirms none. Each comes from a block that no such read has used
// for a minute, unless the mailbox is too small to have one.
func (r *plainRun) readOldCopies(ctx context.Context) {
	if r.config.oldReads == 0 {
		return
	}
	ticker := time.NewTicker(time.Duration(float64(time.Second) / r.config.oldReads))
	defer ticker.Stop()
	var reads sync.WaitGroup
	defer reads.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var copied int
		var block uint64
		var idle time.Duration
		for range 100 {
			copied = plainOldAt(r.oldReadsAt, len(r.unread))
			r.oldReadsAt++
			block = r.unread[copied] / uint64(plainBlockBytes/(r.config.copyBytes+plainCopyExtra))
			if idle = time.Since(r.blockUsed[block]); idle >= time.Minute {
				break
			}
		}
		r.blockUsed[block] = time.Now()
		reads.Go(func() {
			row := plainOldRead{seq: r.unread[copied], asked: time.Now(), idle: idle}
			wait, cancel := context.WithTimeout(r.ctx, time.Minute)
			defer cancel()
			stored, _, err := plainGetAt(wait, r.conns[rand.IntN(len(r.conns))], row.seq)
			row.wrong = errors.Is(err, errPlainNoCopy) || err == nil && stored.ID != plainID(r.config.unreadPlace(copied), 'u')
			if err == nil {
				row.answered = time.Now()
			}
			r.rowsMu.Lock()
			defer r.rowsMu.Unlock()
			r.oldRead = append(r.oldRead, row)
		})
	}
}

// awayMark is the position of the ith session that is away as the ageing writes it: just before its
// first copy, since it has confirmed none.
func (r *plainRun) awayMark(i int) plainMark {
	place := uint64(i)
	if i >= plainOldSessions {
		place = r.config.unreadPlace(i - plainOldSessions)
	}
	if place == 0 {
		return plainMark{}
	}
	return plainMark{Seq: place, Place: place - 1}
}

// agePositions overwrites the positions of the sessions that are present, each time that of one drawn by
// chance as in the run, and among them writes the position of each session that is away once, evenly.
func (r *plainRun) agePositions() {
	r.t.Helper()
	r.setPhase("ageing of the positions")
	if r.config.agedPositions < plainFullAgeing {
		r.event("the positions are overwritten %d times and not %d: this run is no result", r.config.agedPositions, plainFullAgeing)
	}
	last, writes := r.ids.Load(), r.config.agedPositions+r.config.present
	var end uint64
	r.agedAt, end = r.ageRecords(plainAgeing{
		what: "positions", overwrites: r.config.agedPositions,
		present: func(n, session int, revision uint64) *natsgo.Msg {
			place := 1 + uint64(n)*last/uint64(writes)
			return plainMarkMessage(presentSession(session), plainMark{Seq: place + 1, Place: place}, revision)
		},
		away: func(i int) *natsgo.Msg { return plainMarkMessage(plainAwayName(i), r.awayMark(i), 0) },
	})
	r.requireSpread(end)
	r.tellPositions("aged")
}

// plainAgeing is the ageing of a store that keeps one record for each session: present is the nth write,
// for a session that is present, on the revision of its last one, and away the one write of the ith
// session that is away.
type plainAgeing struct {
	what       string
	overwrites int
	present    func(n, session int, revision uint64) *natsgo.Msg
	away       func(i int) *natsgo.Msg
	// again has a write that the server refuses since the one before it is still under way sent again: it
	// answers a write before it lets go of its subject, which few sessions meet often.
	again bool
}

// ageRecords runs ageing, and answers where the record of each session that is away was stored and the
// last sequence that the stream then has.
// The server refuses a write on a subject whose last one it has not stored yet, whatever its revision, so
// a session with a write under way is passed over.
func (r *plainRun) ageRecords(ageing plainAgeing) (agedAt []uint64, end uint64) {
	r.t.Helper()
	present, away := r.config.present, r.config.away
	writes, window := ageing.overwrites+present, max(1, min(*plainWindow, present/2))
	leader := must(natsgo.Connect(strings.Split(r.cluster.urls(), ",")[0], plainOptions("ageing")...))
	defer leader.Close()
	js := must(jetstream.New(leader, jetstream.WithPublishAsyncMaxPending(window+8), jetstream.WithPublishAsyncTimeout(time.Minute)))

	type sent struct {
		future  jetstream.PubAckFuture
		number  int
		session int
	}
	pending := make(chan sent, window)
	flying, revisions := make([]atomic.Bool, present), make([]atomic.Uint64, present)
	agedAt = make([]uint64, away)
	var failure atomic.Pointer[string]
	fail := func(number int, err error) {
		text := fmt.Sprintf("write %d of the ageing of the %s: %v", number, ageing.what, err)
		failure.CompareAndSwap(nil, &text)
	}
	var acks sync.WaitGroup
	acks.Go(func() {
		for s := range pending {
			select {
			case ack := <-s.future.Ok():
				if s.session < present {
					revisions[s.session].Store(ack.Sequence)
				} else {
					agedAt[s.session-present] = ack.Sequence
				}
			case err := <-s.future.Err():
				var refused *jetstream.APIError
				var ack *jetstream.PubAck
				for ageing.again && errors.As(err, &refused) && refused.ErrorCode == 10164 {
					ack, err = js.PublishMsg(r.ctx, s.future.Msg())
				}
				switch {
				case err != nil:
					fail(s.number, err)
				case s.session < present:
					revisions[s.session].Store(ack.Sequence)
				default:
					agedAt[s.session-present] = ack.Sequence
				}
			}
			if s.session < present {
				flying[s.session].Store(false)
			}
		}
	})
	number, full := 0, 0
	send := func(session int, msg *natsgo.Msg) {
		number++
		future, err := js.PublishMsgAsync(msg, jetstream.WithStallWait(time.Minute))
		if err != nil {
			fail(number, err)
			if session < present {
				flying[session].Store(false)
			}
			return
		}
		if len(pending) == cap(pending) {
			full++
		}
		pending <- sent{future, number, session}
	}

	var before [3]float64
	var disks [3]diskCount
	for i, member := range r.cluster.running() {
		before[i], _ = member.usage()
		disks[i] = r.cluster.disk(i)
	}
	driver, _ := processUsage(os.Getpid())
	began, told, toldAt := time.Now(), time.Now(), 0
	written := 0
	for n := range writes {
		for written < away && int64(written)*int64(writes) <= int64(n)*int64(away) {
			send(present+written, ageing.away(written))
			written++
		}
		session := rand.IntN(present)
		for flying[session].Load() {
			session = (session + 1) % present
		}
		flying[session].Store(true)
		send(session, ageing.present(n, session, revisions[session].Load()))
		if failure.Load() != nil {
			break
		}
		if n%10_000 == 0 && time.Since(told) >= time.Minute {
			r.event("ageing of the %s: %d written in %s, %.0f a second since the last line", ageing.what, n, time.Since(began).Round(time.Second), float64(n-toldAt)/time.Since(told).Seconds())
			told, toldAt = time.Now(), n
		}
	}
	close(pending)
	acks.Wait()
	if text := failure.Load(); text != nil {
		r.t.Fatal(*text)
	}
	seconds := time.Since(began).Seconds()
	r.event("ageing of the %s: %d overwrites and %d first writes in %.1f s, %.0f a second; the window of %d was full at %.1f%% of the writes", ageing.what, writes-present, present+away, seconds, float64(number)/seconds, window, 100*float64(full)/float64(number))
	for i, member := range r.cluster.running() {
		used, _ := member.usage()
		disk := r.cluster.disk(i)
		r.event("ageing of the %s: %s used %.2f processors, its disk took %.0f writes, %.0f flushes and %.1f MB a second", ageing.what, plainMember(i), (used-before[i])/seconds, float64(disk.Writes-disks[i].Writes)/seconds, float64(disk.Flushes-disks[i].Flushes)/seconds, float64(disk.Bytes-disks[i].Bytes)/seconds/1e6)
	}
	used, _ := processUsage(os.Getpid())
	r.event("ageing of the %s: the driver used %.2f processors", ageing.what, (used-driver)/seconds)
	return agedAt, uint64(writes + away)
}

func plainAwayName(i int) string { return fmt.Sprintf("away%06d", i) }

// requireSpread fails the run unless the leader holds the position of each session that is away where the
// ageing had it stored, and these lie evenly from the first write to the last.
func (r *plainRun) requireSpread(last uint64) {
	r.t.Helper()
	info, err := r.info(plainPosition)
	if err != nil {
		r.t.Fatalf("read the stream of the positions: %v", err)
	}
	if info.State.LastSeq != last {
		r.t.Fatalf("the stream of the positions ends at %d, want %d", info.State.LastSeq, last)
	}
	marks := r.storedMarks(func(yield func(string) bool) {
		for i := range r.config.away {
			if !yield(plainAwayName(i)) {
				return
			}
		}
	})
	for i, revision := range r.agedAt {
		if got := marks[plainAwayName(i)].revision; got == 0 || got != revision {
			r.t.Fatalf("the position of %s stands at %d, and the ageing stored it at %d", plainAwayName(i), got, revision)
		}
	}
	if widest, limit := plainWidest(r.agedAt, last), last/uint64(r.config.away)+3; widest > limit {
		r.t.Fatalf("%d writes lie between two positions of sessions that are away, want at most %d", widest, limit)
	}
	r.event("the %d positions of the sessions that are away lie evenly among %d writes", r.config.away, last)
}

// plainWidest is the widest distance from the start, over sequences, to last.
func plainWidest(sequences []uint64, last uint64) (widest uint64) {
	before := uint64(0)
	for _, seq := range append(slices.Sorted(slices.Values(sequences)), last) {
		widest, before = max(widest, seq-before), seq
	}
	return widest
}

// storedMarks reads the position of each of sids at the leader. One that has no answer after a minute
// fails the run.
func (r *plainRun) storedMarks(sids func(func(string) bool)) map[string]plainSeen {
	r.t.Helper()
	marks := map[string]plainSeen{}
	var mu sync.Mutex
	var failed atomic.Pointer[string]
	asked := make(chan string)
	var readers sync.WaitGroup
	for n := range 64 {
		readers.Go(func() {
			for sid := range asked {
				var seen plainSeen
				var err error
				for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
					ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
					seen.mark, seen.revision, err = plainMarkOf(ctx, r.conns[n%len(r.conns)], sid)
					cancel()
					if err == nil || time.Now().After(deadline) || r.ctx.Err() != nil {
						break
					}
				}
				if err != nil {
					text := fmt.Sprintf("the leader gives no position of %s: %v", sid, err)
					failed.CompareAndSwap(nil, &text)
				}
				mu.Lock()
				marks[sid] = seen
				mu.Unlock()
			}
		})
	}
	for sid := range sids {
		asked <- sid
	}
	close(asked)
	readers.Wait()
	if text := failed.Load(); text != nil {
		r.t.Fatal(*text)
	}
	return marks
}

// plainPositions is what the store of the positions is made of at one moment.
type plainPositions struct {
	at     time.Time
	phase  string
	blocks [3]int
	files  [3]uint64
	state  jetstream.StreamState
}

func (r *plainRun) lookAtPositions() plainPositions {
	look := plainPositions{at: time.Now(), phase: *r.phase.Load()}
	for i := range 3 {
		_ = filepath.WalkDir(filepath.Join(r.cluster.dir(i), "jetstream", "$G", "streams", plainPosition, "msgs"), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			if info, err := entry.Info(); err == nil {
				look.files[i] += uint64(info.Size())
				if strings.HasSuffix(path, ".blk") {
					look.blocks[i]++
				}
			}
			return nil
		})
	}
	if info, err := r.info(plainPosition); err == nil {
		look.state = info.State
	}
	return look
}

func (r *plainRun) tellPositions(label string) {
	look := r.lookAtPositions()
	r.event("store of the positions, %s: blocks %v, files %v bytes, %d positions, %d removed, from %d to %d", label, look.blocks, look.files, look.state.Msgs, look.state.NumDeleted, look.state.FirstSeq, look.state.LastSeq)
}

// watchPositions looks at the store of the positions each second until the run ends, and tells what it is
// made of each minute.
func (r *plainRun) watchPositions() {
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		told := time.Now()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-ticker.C:
			}
			look := r.lookAtPositions()
			r.samplesMu.Lock()
			r.looks = append(r.looks, look)
			r.samplesMu.Unlock()
			if time.Since(told) >= time.Minute {
				told = time.Now()
				r.tellPositions(look.phase)
			}
		}
	}()
}

// positionsHold is the question positions: whether receipts that write a position, and delete nothing,
// hold on a store of positions that is three days old, with each of settings.
func (r *plainRun) positionsHold(settings []string) {
	r.t.Helper()
	const question = "positions"
	r.startSampling()
	r.watchPositions()
	r.catchStops()
	r.setPhase("ageing")
	r.age()
	r.judgeHolding(question, "aged")
	r.agePositions()
	r.position.Store(true)
	for _, interval := range settings {
		began := time.Now()
		r.begin(interval)
		r.event("the load waits %s for the server's passes over its files", r.config.passes)
		time.Sleep(r.config.passes)
		r.tellPositions(interval + ", right before the measured time")
		parts := []plainPart{
			{"steady", r.config.steady, r.config.copies, r.config.messages},
			{"busy", r.config.busy, r.config.busyCopies, r.config.busyMessages},
			{"after the busiest", r.config.after, r.config.copies, r.config.messages},
		}
		from := time.Now()
		r.measure(question, question, interval, []func(context.Context){r.readOldCopies}, parts...)
		phases := make([]string, len(parts))
		for i, part := range parts {
			phases[i] = interval + " " + part.phase
		}
		r.judgeWhole(question, interval+" whole run", phases, from)
		r.judgeMarks(question, interval+" positions", began)
	}
}

// judgeWhole compares the p99 over all of phases with a second, where judgeTimes compares each minute's,
// and reports the reads of old copies.
func (r *plainRun) judgeWhole(question, label string, phases []string, from time.Time) {
	var publishes, positions, ways, messages []float64
	for _, phase := range phases {
		for _, e := range r.ledger.snapshot(phase) {
			publishes = append(publishes, between(e.due, e.acked))
			if e.acked.IsZero() {
				continue
			}
			if e.signal == "sent" {
				ways = append(ways, between(e.stored, e.confirmed))
			}
			if !e.receipt.IsZero() {
				took := math.Inf(1)
				if !e.confirmed.IsZero() {
					took = e.deleteTook.Seconds()
				}
				positions = append(positions, took)
			}
		}
	}
	r.rowsMu.Lock()
	for _, w := range r.writes {
		if w.kind == "message" && !w.due.Before(from) {
			messages = append(messages, between(w.due, w.answered))
		}
	}
	old := slices.DeleteFunc(slices.Clone(r.oldRead), func(o plainOldRead) bool { return o.asked.Before(from) })
	r.rowsMu.Unlock()
	for _, each := range []struct {
		what  string
		times []float64
	}{
		{"answers to a stored message", messages}, {"answers to a publish", publishes},
		{"answers to a position write", positions}, {"ways from the store to the receipt's answer", ways},
	} {
		r.atMost(question, fmt.Sprintf("%s: p99 of %d %s", label, len(each.times), each.what), measure(each.times, 0, nil).P99Seconds, 1, "s")
	}
	reads := make([]float64, len(old))
	soon, wrong := 0, 0
	for i, o := range old {
		reads[i] = between(o.asked, o.answered)
		if o.idle < time.Minute {
			soon++
		}
		if o.wrong {
			wrong++
			r.event("%s: the leader does not hold the old copy at %d", label, o.seq)
		}
	}
	r.report(question, fmt.Sprintf("%s: longest of the reads of an old copy", label), longestOf(reads), "s")
	r.report(question, fmt.Sprintf("%s: p99 of %d reads of an old copy at the leader", label, len(reads)), measure(reads, 0, nil).P99Seconds, "s")
	r.report(question, label+": old copies from a block that such a read had used less than a minute before", float64(soon), "copies")
	r.atMost(question, label+": old copies that the leader did not hold", float64(wrong), 0, "copies")
}

// judgePositionFiles compares how much the files of the positions grow from the middle third of the
// window to the last with a quarter of what is written to their stream in the last third, and 4 MB.
func (r *plainRun) judgePositionFiles(question, phase string, from, until time.Time) {
	third := until.Sub(from) / 3
	var middle, last [3]uint64
	var first, end plainPositions
	r.samplesMu.Lock()
	for _, look := range r.looks {
		switch {
		case look.at.Before(from.Add(third)) || look.at.After(until):
		case look.at.Before(from.Add(2 * third)):
			for i, size := range look.files {
				middle[i] = max(middle[i], size)
			}
		default:
			for i, size := range look.files {
				last[i] = max(last[i], size)
			}
			if look.state.LastSeq != 0 {
				if first.at.IsZero() {
					first = look
				}
				end = look
			}
		}
	}
	r.samplesMu.Unlock()
	written := 0.0
	if end.state.Msgs != 0 {
		written = float64(end.state.LastSeq-first.state.LastSeq) * float64(end.state.Bytes) / float64(end.state.Msgs)
	}
	r.report(question, phase+": bytes written to the stream of the positions in the last third", written/1e6, "MB")
	for i := range 3 {
		grown := math.Inf(1)
		if middle[i] != 0 && last[i] != 0 {
			grown = float64(last[i]) - float64(middle[i])
		}
		r.atMost(question, fmt.Sprintf("%s: growth of the positions' files of %s from the middle third to the last", phase, plainMember(i)), grown/1e6, (written/4+plainGrowth)/1e6, "MB")
		r.report(question, fmt.Sprintf("%s: largest files of the positions of %s in the last third", phase, plainMember(i)), float64(last[i])/1e6, "MB")
	}
}

// judgeMarks compares what the stores hold with what the program knows, once the load is over: each copy
// is there, each was read and confirmed, and the stored position of each session lies at or after the
// newest copy whose receipt was answered. What was seen while the load ran counts since from.
func (r *plainRun) judgeMarks(question, label string, from time.Time) {
	r.t.Helper()
	held := r.holding(label)
	marks := r.storedMarks(func(yield func(string) bool) {
		for i := range r.config.present {
			if !yield(presentSession(i)) {
				return
			}
		}
		for i := range r.config.away {
			if !yield(plainAwayName(i)) {
				return
			}
		}
	})
	for sid, seen := range marks {
		r.observe(sid, seen)
	}
	told := 0
	tell := func(format string, args ...any) {
		if told++; told <= 40 {
			r.event(label+": "+format, args...)
		}
	}
	// The listing asks one of the three servers, so the leader has the last word on a missing copy.
	late := 0
	there := func(id, sid string, seq uint64) bool {
		if held[seq] == id {
			return true
		}
		var err error
		var stored plainCopy
		for range 5 {
			ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
			stored, _, err = plainGetAt(ctx, r.conns[0], seq)
			cancel()
			if err == nil && stored.ID == id {
				late++
				return true
			}
			if err == nil || errors.Is(err, errPlainNoCopy) {
				break
			}
		}
		tell("lost %s of %s at %d: the leader holds %q there, %v", id, sid, seq, stored.ID, err)
		return false
	}
	lost, awayLost, repeated, waiting, passed, unheard, unanswered := 0, 0, 0, 0, 0, 0, 0
	for n, seq := range r.unread {
		if !there(plainID(r.config.unreadPlace(n), 'u'), r.config.awaySession(n), seq) {
			awayLost++
		}
	}
	newest := map[string]plainEntry{}
	for _, e := range r.ledger.snapshot("") {
		if e.acked.IsZero() && e.reads == 0 {
			unanswered++
			continue
		}
		if !there(e.id, e.sid, cmp.Or(e.seq, e.readSeq)) {
			lost++
		}
		if !e.again.IsZero() && !e.again.Before(from) {
			repeated++
			tell("%s of %s was read again at %s, and its receipt was answered at %s", e.id, e.sid, e.again.UTC().Format(time.RFC3339Nano), e.confirmed.UTC().Format(time.RFC3339Nano))
		}
		place := plainPlaceOf(e.id)
		switch covered := marks[e.sid].mark.Place >= place; {
		case !e.confirmed.IsZero():
			if place > 0 && (newest[e.sid].id == "" || e.id > newest[e.sid].id) {
				newest[e.sid] = e
			}
		case covered && !e.receipt.IsZero():
			unheard++
		case covered:
			passed++
			tell("the position of %s lies at %d, past %s, which has no receipt", e.sid, marks[e.sid].mark.Place, e.id)
		case !e.left:
			waiting++
			tell("%s of %s at %d has no answer on a receipt, stored %s, signal %s", e.id, e.sid, e.seq, e.acked.UTC().Format(time.RFC3339Nano), e.signal)
		}
	}
	behind := 0
	for sid, e := range newest {
		if marks[sid].mark.Place < plainPlaceOf(e.id) {
			behind++
			tell("the position of %s lies at %d, before %s, whose receipt was answered at %s", sid, marks[sid].mark.Place, e.id, e.confirmed.UTC().Format(time.RFC3339Nano))
		}
	}
	strayed := 0
	for i, revision := range r.agedAt {
		if sid := plainAwayName(i); marks[sid].revision != revision {
			strayed++
			tell("the position of %s, which is away, stands at %d and not at %d as aged", sid, marks[sid].revision, revision)
		}
	}
	back := 0
	r.placesMu.Lock()
	for _, w := range r.wentBack {
		if !w.at.Before(from) {
			back++
			tell("the position of %s went back from %+v to %+v", w.sid, w.from, w.now)
		}
	}
	r.placesMu.Unlock()
	r.atMost(question, label+": copies lost", float64(lost), 0, "copies")
	r.atMost(question, label+": unread copies missing of the sessions that are away", float64(awayLost), 0, "copies")
	r.atMost(question, label+": confirmed copies that a read returned which began after the receipt's answer", float64(repeated), 0, "copies")
	r.atMost(question, label+": sessions whose stored position lies before a copy whose receipt was answered", float64(behind), 0, "sessions")
	r.atMost(question, label+": copies that a position passed without a receipt", float64(passed), 0, "copies")
	r.atMost(question, label+": copies that no session read and confirmed", float64(waiting), 0, "copies")
	r.atMost(question, label+": positions that went back", float64(back), 0, "positions")
	r.atMost(question, label+": positions of the sessions that are away that are not as the ageing left them", float64(strayed), 0, "positions")
	r.report(question, label+": copies that the server listed did not have, and the leader did", float64(late), "copies")
	r.report(question, label+": copies whose receipt moved the position and never had an answer", float64(unheard), "copies")
	r.report(question, label+": publishes that never had an answer and that no session read", float64(unanswered), "copies")
	r.judgeEachServer(question, label)
	r.judgeEachServerOf(question, label+" store", plainPosition, "stream of the positions")
	r.tellPositions(label)
	if err := r.writeRows("marks-"+label+".tsv", "session\tplace\tseq\trevision", func(row func(string, ...any)) {
		for sid, seen := range marks {
			row("%s\t%d\t%d\t%d", sid, seen.mark.Place, seen.mark.Seq, seen.revision)
		}
	}); err != nil {
		r.t.Error(err)
	}
}

// writePositions writes the rows that only the question positions has.
func (r *plainRun) writePositions() error {
	at := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return fmt.Sprint(t.UnixNano())
	}
	r.rowsMu.Lock()
	moves, old := slices.Clone(r.moves), slices.Clone(r.oldRead)
	r.rowsMu.Unlock()
	r.samplesMu.Lock()
	looks := slices.Clone(r.looks)
	r.samplesMu.Unlock()
	return errors.Join(
		r.writeRows("receipts.tsv", "session\tcopy\tsent\tanswered\ttries\tplace_before\trevision_before\tplace_after\trevision_after\twrite_ns", func(row func(string, ...any)) {
			for _, m := range moves {
				row("%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d", m.sid, m.id, at(m.sent), at(m.answered), m.tries, m.before.mark.Place, m.before.revision, m.after.mark.Place, m.after.revision, int64(m.took))
			}
		}),
		r.writeRows("old-reads.tsv", "seq\tasked\tanswered\tblock_unused_ns\twrong", func(row func(string, ...any)) {
			for _, o := range old {
				row("%d\t%s\t%s\t%d\t%t", o.seq, at(o.asked), at(o.answered), int64(o.idle), o.wrong)
			}
		}),
		r.writeRows("position-store.tsv", "at\tphase\tserver\tblocks\tfile_bytes\tpositions\tbytes\tremoved\tfirst\tlast", func(row func(string, ...any)) {
			for _, look := range looks {
				for i := range 3 {
					row("%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d", at(look.at), look.phase, plainMember(i), look.blocks[i], look.files[i], look.state.Msgs, look.state.Bytes, look.state.NumDeleted, look.state.FirstSeq, look.state.LastSeq)
				}
			}
		}))
}

// TestPlainMailWithPositionsSeesAFault runs the question positions on a small store: with a sound replica
// every bound but those on the disk's own speed holds, with one that holds back a position's write the
// time of that write does not, and with one that answers a receipt in a thousand and stores nothing a
// confirmed copy comes back.
func TestPlainMailWithPositionsSeesAFault(t *testing.T) {
	for _, row := range []struct {
		name, fault string
		fails       []string
		// may fail as well, since it follows from the fault
		may []string
	}{
		{"sound", "", nil, nil},
		{"holds back a position", "slow:20", []string{"answers to a position write"}, nil},
		{"forgets a position", "forget:1000", []string{"returned which began after the receipt's answer"}, []string{"lies before a copy whose receipt was answered"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := []string{"always"}
			if row.fault == "" {
				settings = []string{"always", "2m"}
			}
			r := startPlainRun(t, plainConfig{
				unread: 4_000, present: 300, away: 60, replicas: 8,
				steady: time.Minute, busy: 20 * time.Second, after: 20 * time.Second,
				copies: 40, copyBytes: 1670, messageBytes: 1670, messages: 20, state: 50, busyCopies: 100, busyMessages: 40, fault: row.fault, receipt: plainByPurge, small: true,
				agedPositions: 100_000, stored: true, oldReads: 1,
			}, artifactDir(t)+"/positions-"+strings.ReplaceAll(row.name, " ", "-"))
			defer r.writeAll()
			r.positionsHold(settings)
			for _, want := range row.fails {
				if !slices.ContainsFunc(r.checks, func(c plainCheck) bool { return c.Judged && !c.Pass && strings.Contains(c.What, want) }) {
					t.Errorf("no bound on %q failed", want)
				}
			}
			r.requireBounds(slices.Concat([]string{"answers to a publish", "message writes", "answers to a stored message", "ways from the store"}, row.fails, row.may)...)
		})
	}
}

// TestPlainPositionRules feeds the rules that no planted fault reaches with what they have to refuse.
func TestPlainPositionRules(t *testing.T) {
	if got := plainWidest([]uint64{20, 1, 10}, 30); got != 10 {
		t.Errorf("the widest distance among 1, 10 and 20 up to 30 is %d, want 10", got)
	}
	if got := plainWidest([]uint64{1, 2, 3}, 100); got != 97 {
		t.Errorf("positions at the front alone lie %d from the end, want 97", got)
	}

	r := &plainRun{t: t, marks: map[string]plainSeen{}}
	for _, seen := range []plainSeen{{plainMark{Place: 5}, 10}, {plainMark{Place: 5}, 10}, {plainMark{Place: 8}, 12}} {
		r.observe("a", seen)
	}
	if len(r.wentBack) != 0 {
		t.Errorf("a position that moves on went back: %+v", r.wentBack)
	}
	r.observe("a", plainSeen{plainMark{Place: 7}, 13})
	r.observe("a", plainSeen{})
	if len(r.wentBack) != 2 {
		t.Errorf("a lower place and a lost position are %d steps back, want 2", len(r.wentBack))
	}

	from := time.Now()
	for _, row := range []struct {
		name  string
		grown uint64
		holds bool
	}{{"within the bound", 13_000_000, true}, {"past the bound", 15_000_000, false}} {
		r := &plainRun{t: t}
		for second := range 90 {
			look := plainPositions{at: from.Add(time.Duration(second) * time.Second)}
			look.state.LastSeq, look.state.Msgs, look.state.Bytes = 1000, 10, 1000
			for i := range look.files {
				look.files[i] = 50_000_000
				if second > 80 {
					look.files[i] += row.grown
				}
			}
			if second > 80 {
				look.state.LastSeq += 400_000
			}
			r.looks = append(r.looks, look)
		}
		r.judgePositionFiles("rule", row.name, from, from.Add(90*time.Second))
		if held := len(r.failed("rule")) == 0; held != row.holds {
			t.Errorf("40 MB written and %d bytes grown: held %t, want %t", row.grown, held, row.holds)
		}
	}

	used := map[int]int{}
	for second := range 4200 {
		block := plainOldAt(second, 500_000) / (plainBlockBytes / (3300 + plainCopyExtra))
		if before, ok := used[block]; ok && second-before < 60 {
			t.Fatalf("the read of second %d takes block %d again after %d seconds", second, block, second-before)
		}
		used[block] = second
	}
}
