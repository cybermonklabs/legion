//go:build catchupload

package loadrun

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// fullBeacon is the rights of two copies alone, one near the front of the filled mailbox and one at its
// end, so that a search for them passes over every block between.
const fullBeacon = "00beacon"

// fullRun is a run of the full mailbox. It uses the servers, the events and the bounds of plainRun, and
// none of its load, sessions or replicas.
type fullRun struct {
	*plainRun
	c     fullConfig
	who   *fullRecipients
	logID string

	// quiet is how long the sessions of part 3 are connected before they ask, and askAt when those that connect now do.
	quiet time.Duration
	askAt time.Time
	even  time.Duration

	// filled is the last copy before those that the ledger looks at, and logFrom the first message that it
	// looks at. sessionOf is the session of each copy up to filled.
	filled, logFrom uint64
	sessionOf       []int32
	// newest is the number of each session's newest copy up to filled, and placed the one up to which it has
	// handled all, as the preparation leaves it.
	newest, placed []uint64
	// beaconAt and beaconEnd are the two copies under fullBeacon.
	beaconAt, beaconEnd uint64
	// firsts is the number that each block's file begins with, so that a full mailbox is not opened block by
	// block each time that its end is read.
	firsts map[string]uint64
	// fault is what the processes of this setting break on purpose.
	fault string
	// restarted is when the servers last began anew.
	restarted time.Time
	blocks    []fullBlock
	// late says that part 7 stopped n1 and that its files do not hold the mailbox yet, and lateFrom from which copy on
	// they are compared once they do. heldAt is what the leader said of the mailbox when they came to its end. lead is the server that leads the mailbox and whose files the program reads: n1,
	// or n2 where n1 did not come back in time or lacks a copy.
	late     bool
	lateFrom uint64
	heldAt   jetstream.StreamState
	lead     int

	// label is the setting that runs, and control what stands before the name of a part while a control
	// runs.
	label, control string
	present        map[int]*fullSession

	// table is where the driver writes its rows now, in the directory rowsDir with those of every process.
	table   atomic.Pointer[fullRows]
	rowsDir string
	links   []*fullLink

	files []*fullFiles
	// tellsMemory says that the machine's answer to what lies in its memory changes when it is asked to
	// give it up.
	tellsMemory bool
	storeLooks  []fullStoreLook

	// writers and reader are guarded by missingMu.
	writers []*plainProcess
	reader  *plainProcess
	// whoMu guards who, rights and held: how often each session's rights have changed, and the sessions
	// whose next copy waits for a message that does not name them yet.
	whoMu  sync.Mutex
	rights []int
	held   []int

	odd fullOdd
	// states is when the key-value writes that wait go next.
	states fullWave
	// askWait is how long a session waits for an answer before it asks again.
	askWait time.Duration

	missingMu sync.Mutex
	missing   []string
	// unseen is the controls that nothing saw, brokeOff the phase in which the parts ended early, and stopAfter the
	// time after which a return may end early.
	unseen    []string
	brokeOff  string
	stopAfter time.Duration
	// unjudged is how many bounds and conditions the run is too small to judge.
	unjudged int

	lateJudge fullLateState
}

// noResult says that a condition of the bounds does not hold, so that the run proves nothing.
func (r *fullRun) noResult(format string, args ...any) {
	r.missingMu.Lock()
	r.missing = append(r.missing, fmt.Sprintf(format, args...))
	r.missingMu.Unlock()
	r.event("NO RESULT: "+format, args...)
}

// lacks is noResult where this run can have what is missing, and a run at full size can have all of it. One
// that breaks something on purpose has no result of its own, and a small one counts what it is too small for.
func (r *fullRun) lacks(possible bool, format string, args ...any) {
	switch {
	case r.control != "":
		r.event("beside the control: "+format, args...)
	case !possible && !r.c.whole():
		r.missingMu.Lock()
		r.unjudged++
		r.missingMu.Unlock()
		r.event("NOT JUDGED at this size: "+format, args...)
	default:
		r.noResult(format, args...)
	}
}

func startFullRun(t *testing.T, c fullConfig, artifacts string) *fullRun {
	t.Helper()
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	r := &fullRun{c: c, askWait: plainAskWait, logFrom: fullLogFirst, firsts: map[string]uint64{}}
	r.plainRun = startPlainRun(t, plainConfig{
		present: c.Present, away: c.Away + c.Long + c.Empty, copyBytes: c.CopyBytes, messageBytes: c.MessageBytes,
		copies: c.Copies, busyCopies: c.BusyCopies, messages: c.Messages, busyMessages: c.BusyMessages, state: c.State,
		steady: c.Steady, busy: c.Busy, after: c.After, passes: c.Passes, replicas: c.Replicas, agedPositions: c.Overwrites,
		disk: *fullDisks, streams: c.streams(), leaders: fullLeaders,
	}, artifacts)
	info, err := r.info(plainMessages)
	if err != nil {
		t.Fatal(err)
	}
	r.logID = fullIdentity(info.Created)
	return r
}

// fullIdentity names a stream that was created at a moment, so that a number of a restored or a new one
// is not taken for a number of this one.
func fullIdentity(created time.Time) string {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(created.UTC().Format(time.RFC3339Nano)))
	return fmt.Sprintf("%08x", hash.Sum32())
}

func fullSubject(name, rights string) string { return fullMailPrefix + name + "." + rights }

func fullFrom(log string, sequence uint64) string {
	return log + "/" + strconv.FormatUint(sequence, 10)
}

func fullParseFrom(value string) (log string, sequence uint64, err error) {
	log, number, ok := strings.Cut(value, "/")
	if !ok {
		return "", 0, fmt.Errorf("a copy names its message as %q", value)
	}
	sequence, err = strconv.ParseUint(number, 10, 64)
	return log, sequence, err
}

// fullBody is the body of a copy: the message's sequence and the moment at which the log stored it, which
// a reader needs to say how long the message took, and then text.
func fullBody(sequence uint64, stored time.Time, bytes int) []byte {
	body := fmt.Appendf(make([]byte, 0, bytes), "%020d %020d ", sequence, stored.UnixNano())
	return append(body, plainLetters[:bytes-len(body)]...)
}

func fullBodyStored(body []byte) (time.Time, error) {
	if len(body) < 41 {
		return time.Time{}, fmt.Errorf("a copy of %d bytes", len(body))
	}
	at, err := strconv.ParseInt(string(body[21:41]), 10, 64)
	return time.Unix(0, at), err
}

// refuseBatches sends one batch to each store of fan-out, which has to refuse it: a server that comes back from a stop
// can lose the first copies of a batch without a word.
func (r *fullRun) refuseBatches() {
	r.t.Helper()
	for stream, subject := range map[string]string{plainMail: fullSubject(r.c.name(0), "batch"), fullFanout: fullSliceSubject(0)} {
		msg := natsgo.NewMsg(subject)
		msg.Header.Set("Nats-Batch-Id", "leftover")
		msg.Header.Set("Nats-Batch-Sequence", "1")
		msg.Header.Set("Nats-Batch-Commit", "1")
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		_, err := plainWriteMark(ctx, r.conns[0], msg)
		cancel()
		if fullRefusal(err) != fullNoBatches {
			r.t.Fatalf("%s does not refuse a batch: %v", stream, err)
		}
	}
}

func fullCopySize(subject string, header, body int) int {
	return 22 + len(subject) + 4 + header + body + 8
}

// fill stores copies until the mailbox is full and its first ones have left it.
func (r *fullRun) fill() {
	r.t.Helper()
	r.setPhase("filling")
	c := r.c
	subjects := make([]string, c.sessions())
	for i := range subjects {
		subjects[i] = fullSubject(c.name(i), fullRights(c.name(i), 0))
	}
	sample := natsgo.NewMsg(subjects[0])
	sample.Header.Set(fullFromHeader, fullFrom(r.logID, 12_345_678))
	sample.Header.Set(fullBeforeHeader, "12345678")
	header := len("NATS/1.0\r\n\r\n")
	for key, values := range sample.Header {
		header += len(key) + len(values[0]) + len(": \r\n")
	}
	held := int(c.Bytes) / fullCopySize(subjects[0], header, c.CopyBytes)
	ahead := max(held/100, 4*c.Empty)
	who, err := newFullRecipients(c, held, ahead)
	if err != nil {
		r.t.Fatal(err)
	}
	r.who = who
	total := c.Empty + ahead + held
	r.sessionOf, r.newest, r.placed = make([]int32, 1, total+held/20), make([]uint64, c.sessions()), make([]uint64, c.sessions())
	r.beaconAt = uint64(c.Empty + ahead + held/4)

	leader := must(natsgo.Connect(strings.Split(r.cluster.urls(), ",")[0], plainOptions("filling")...))
	defer leader.Close()
	const window = 4000
	js := must(jetstream.New(leader, jetstream.WithPublishAsyncMaxPending(window), jetstream.WithPublishAsyncTimeout(2*time.Minute)))
	type sent struct {
		future jetstream.PubAckFuture
		number uint64
	}
	pending := make(chan sent, window)
	var failure atomic.Pointer[string]
	var acks sync.WaitGroup
	acks.Go(func() {
		for s := range pending {
			var text string
			select {
			case ack := <-s.future.Ok():
				if ack.Sequence == s.number {
					continue
				}
				text = fmt.Sprintf("copy %d of the filling is stored at %d", s.number, ack.Sequence)
			case err := <-s.future.Err():
				text = fmt.Sprintf("copy %d of the filling: %v", s.number, err)
			}
			failure.CompareAndSwap(nil, &text)
		}
	})
	began, told, toldAt := time.Now(), time.Now(), 0
	stored := time.Now()
	store := func(session int, rights string) {
		number := uint64(len(r.sessionOf))
		msg := natsgo.NewMsg(subjects[session])
		if rights != "" {
			msg.Subject = fullSubject(c.name(session), rights)
		}
		msg.Header.Set(fullFromHeader, fullFrom(r.logID, number))
		msg.Header.Set(fullBeforeHeader, strconv.FormatUint(r.newest[session], 10))
		msg.Data = fullBody(number, stored, c.CopyBytes)
		r.sessionOf = append(r.sessionOf, int32(session))
		r.newest[session] = number
		future, err := js.PublishMsgAsync(msg, jetstream.WithStallWait(time.Minute))
		if err != nil {
			text := fmt.Sprintf("copy %d of the filling: %v", number, err)
			failure.CompareAndSwap(nil, &text)
			return
		}
		pending <- sent{future, number}
	}
	for i := range c.Empty {
		store(c.Present+c.Away+c.Long+i, "")
	}
	var info *jetstream.StreamInfo
	for n := c.Empty; failure.Load() == nil; n++ {
		if n >= total && (n-total)%max(1, held/100) == 0 {
			<-js.PublishAsyncComplete()
			if info, err = r.info(plainMail); err == nil && info.State.LastSeq+1 == uint64(len(r.sessionOf)) && info.State.FirstSeq > uint64(2*c.Empty) {
				break
			}
			if n > total+held/20 {
				r.t.Fatalf("the mailbox is not full after %d copies: %+v, %v", n, info, err)
			}
		}
		rights := ""
		if number := uint64(len(r.sessionOf)); number == r.beaconAt || n == total-1 {
			rights = fullBeacon
			r.beaconEnd = number
		}
		store(who.next(), rights)
		if n%10_000 == 0 && time.Since(told) >= time.Minute {
			r.event("filling: %d copies in %s, %.0f a second since the last line", n, time.Since(began).Round(time.Second), float64(n-toldAt)/time.Since(told).Seconds())
			told, toldAt, stored = time.Now(), n, time.Now()
		}
	}
	close(pending)
	acks.Wait()
	if text := failure.Load(); text != nil {
		r.t.Fatal(*text)
	}
	r.filled = info.State.LastSeq
	seconds := time.Since(began).Seconds()
	r.report("store", "filling: copies stored", float64(r.filled), "copies")
	r.report("store", "filling: copies a second", float64(r.filled)/seconds, "a second")
	r.report("store", "filling: bytes a second", float64(info.State.Bytes)/seconds/1e6, "MB a second")
	r.event("the mailbox holds %d copies in %d bytes, from %d to %d, after %.0f s", info.State.Msgs, info.State.Bytes, info.State.FirstSeq, info.State.LastSeq, seconds)

	for number := uint64(1); number < info.State.FirstSeq; number++ {
		r.placed[r.sessionOf[number]] = number
	}
	for session := range r.placed {
		if !c.isAway(session) {
			r.placed[session] = r.newest[session]
		}
	}
	r.judgeFilling(info)

	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	if _, err := r.streams[0].UpdateStream(ctx, c.mailbox(true)); err != nil {
		r.t.Fatalf("let the mailbox send its live texts: %v", err)
	}
}

// fullRecord is one stored message as a block of the store holds it.
type fullRecord struct {
	number  uint64
	at      int64
	subject []byte
	header  []byte
	body    []byte
}

// fullScanBlock goes through the messages of a block's file. The rest of a message that the server is still
// writing ends it.
func fullScanBlock(data []byte, visit func(fullRecord) error) error {
	const hasHeader, removed, tombstone = 1 << 31, 1 << 63, 1 << 62
	for len(data) >= 22 {
		length := binary.LittleEndian.Uint32(data)
		size := int(length &^ hasHeader)
		if size < 30 {
			return fmt.Errorf("a message of %d bytes", size)
		}
		if size > len(data) {
			return nil
		}
		record := fullRecord{number: binary.LittleEndian.Uint64(data[4:]), at: int64(binary.LittleEndian.Uint64(data[12:]))}
		rest := data[22 : size-8]
		subject := int(binary.LittleEndian.Uint16(data[20:]))
		data = data[size:]
		if record.number&(removed|tombstone) != 0 || record.number == 0 {
			continue
		}
		if subject > len(rest) {
			return fmt.Errorf("message %d has a subject of %d bytes", record.number, subject)
		}
		record.subject, rest = rest[:subject], rest[subject:]
		if length&hasHeader != 0 {
			if len(rest) < 4 || int(binary.LittleEndian.Uint32(rest)) > len(rest)-4 {
				return fmt.Errorf("message %d has no whole header", record.number)
			}
			header := int(binary.LittleEndian.Uint32(rest))
			record.header, rest = rest[4:4+header], rest[4+header:]
		}
		record.body = rest
		if err := visit(record); err != nil {
			return err
		}
	}
	return nil
}

func fullHeaderValue(header []byte, name string) string {
	_, after, ok := bytes.Cut(header, []byte("\r\n"+name+": "))
	if !ok {
		return ""
	}
	value, _, _ := bytes.Cut(after, []byte("\r\n"))
	return string(value)
}

type fullBlock struct {
	index       uint32
	first, last uint64
}

func (r *fullRun) blocksDir(server int, stream string) string {
	return filepath.Join(r.cluster.dir(server), "jetstream", "$G", "streams", stream, "msgs")
}

// scanStream goes through what server stores of stream in its files, block by block from the one that
// holds from, and answers the blocks. It reads them itself, so no server takes part and none has to
// answer for what it holds.
func (r *fullRun) scanStream(server int, stream string, from uint64, visit func(fullRecord) error) ([]fullBlock, error) {
	names, err := filepath.Glob(filepath.Join(r.blocksDir(server, stream), "*.blk"))
	if err != nil {
		return nil, err
	}
	var blocks []fullBlock
	for _, name := range names {
		index, err := strconv.ParseUint(strings.TrimSuffix(filepath.Base(name), ".blk"), 10, 32)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, fullBlock{index: uint32(index)})
	}
	slices.SortFunc(blocks, func(a, b fullBlock) int { return int(a.index) - int(b.index) })
	var data []byte
	kept := blocks[:0]
	for i := range blocks {
		block := &blocks[i]
		name := filepath.Join(r.blocksDir(server, stream), fmt.Sprintf("%d.blk", block.index))
		if block.first = r.firsts[name]; block.first == 0 {
			block.first, err = fullBlockFirst(name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			r.firsts[name] = block.first
		}
		kept = append(kept, *block)
	}
	for i := range kept {
		block := &kept[i]
		if i+1 < len(kept) && kept[i+1].first != 0 && kept[i+1].first <= from {
			block.last = kept[i+1].first - 1
			continue
		}
		data, err = fullReadFile(filepath.Join(r.blocksDir(server, stream), fmt.Sprintf("%d.blk", block.index)), data)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := fullScanBlock(data, func(record fullRecord) error {
			block.last = max(block.last, record.number)
			if record.number < from {
				return nil
			}
			return visit(record)
		}); err != nil {
			return nil, fmt.Errorf("block %d of %s on %s: %w", block.index, stream, plainMember(server), err)
		}
	}
	return kept, nil
}

// fullBlockFirst is the number that a block begins with, or 0 for one that holds none yet.
func fullBlockFirst(name string) (uint64, error) {
	file, err := os.Open(name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = file.Close() }()
	var head [12]byte
	if _, err := file.ReadAt(head[:], 0); err != nil {
		return 0, nil
	}
	return binary.LittleEndian.Uint64(head[4:]) &^ (3 << 62), nil
}

func fullReadFile(name string, into []byte) ([]byte, error) {
	file, err := os.Open(name)
	if err != nil {
		return into, err
	}
	defer func() { _ = file.Close() }()
	stat, err := file.Stat()
	if err != nil {
		return into, err
	}
	into = slices.Grow(into[:0], int(stat.Size()))[:stat.Size()]
	n, err := file.ReadAt(into, 0)
	if n == len(into) {
		err = nil
	}
	return into[:n], err
}

// fullStored is one copy as the mailbox stores it.
type fullStored struct {
	number  uint64
	at      int64
	session int32
	log     string
	message uint64
	// before is the number of the copy before it.
	before uint64
	rights string
}

func (c fullConfig) stored(record fullRecord) (fullStored, error) {
	return c.storedAs(record.number, record.at, string(record.subject), func(name string) string { return fullHeaderValue(record.header, name) })
}

func (c fullConfig) storedAs(number uint64, at int64, subject string, header func(name string) string) (fullStored, error) {
	copied := fullStored{number: number, at: at}
	name, rights, ok := strings.Cut(strings.TrimPrefix(subject, fullMailPrefix), ".")
	if !ok {
		return copied, fmt.Errorf("copy %d lies on %q", number, subject)
	}
	session, err := c.index(name)
	if err != nil {
		return copied, err
	}
	copied.session, copied.rights = int32(session), rights
	if copied.log, copied.message, err = fullParseFrom(header(fullFromHeader)); err != nil {
		return copied, err
	}
	copied.before, err = strconv.ParseUint(header(fullBeforeHeader), 10, 64)
	return copied, err
}

// judgeFilling reads the filled mailbox from the files of the first server, and compares each copy with
// what the driver sent, and the distances with fullShares.
func (r *fullRun) judgeFilling(info *jetstream.StreamInfo) {
	r.t.Helper()
	began := time.Now()
	last := make([]uint64, r.c.sessions())
	unread := make([]int, r.c.sessions())
	distances := fullDistances{c: r.c}
	next, wrong := info.State.FirstSeq, 0
	tell := func(format string, args ...any) {
		if wrong++; wrong <= 20 {
			r.event("filling: "+format, args...)
		}
	}
	blocks, err := r.scanStream(0, plainMail, info.State.FirstSeq, func(record fullRecord) error {
		if record.number != next {
			tell("copy %d follows %d", record.number, next-1)
		}
		next = record.number + 1
		copied, err := r.c.stored(record)
		if err != nil {
			tell("%v", err)
			return nil
		}
		if copied.session != r.sessionOf[copied.number] || copied.message != copied.number || copied.log != r.logID {
			tell("copy %d is %+v", copied.number, copied)
		}
		if before := last[copied.session]; before != 0 && before != copied.before || before == 0 && copied.before >= info.State.FirstSeq {
			tell("copy %d names %d as the one before it, and %d is", copied.number, copied.before, before)
		}
		last[copied.session] = copied.number
		unread[copied.session]++
		// No last copy can lie further back than the filling is long.
		if float64(copied.number) > fullShares[2].back*1.06*r.c.Scale {
			back := uint64(0)
			if copied.before != 0 {
				back = copied.number - copied.before
			}
			distances.add(back)
		}
		return nil
	})
	if err != nil {
		r.t.Fatalf("read the filled mailbox: %v", err)
	}
	if next != info.State.LastSeq+1 {
		tell("the files end at %d, and the stream at %d", next-1, info.State.LastSeq)
	}
	r.blocks = blocks
	r.event("the filled mailbox lies in %d blocks on n1, read in %s", len(blocks), time.Since(began).Round(time.Millisecond))
	r.atMost("store", "filling: copies that are not stored as they were sent", float64(wrong), 0, "copies")
	r.judgeDistances("filling", distances)
	without := 0
	for session, count := range unread {
		empty := session >= r.c.Present+r.c.Away+r.c.Long
		if empty != (count == 0) {
			without++
		}
	}
	r.atMost("store", "filling: sessions with a copy in the mailbox that should have none, or the other way round", float64(without), 0, "sessions")
	for _, group := range []struct {
		what           string
		from, sessions int
		want           int
	}{{"away", r.c.Present, r.c.Away, fullAwayUnread}, {"away for long", r.c.Present + r.c.Away, r.c.Long, fullLongUnread}} {
		least, most := unread[group.from], unread[group.from]
		for _, count := range unread[group.from : group.from+group.sessions] {
			least, most = min(least, count), max(most, count)
		}
		r.atLeast("store", fmt.Sprintf("filling: fewest unread copies of a session that is %s", group.what), float64(least), float64(group.want)*0.9, "copies")
		r.atMost("store", fmt.Sprintf("filling: most unread copies of a session that is %s", group.what), float64(most), float64(group.want)*1.1, "copies")
	}
}

// judgeDistances says how far the last copies lay back for the copies of what.
func (r *fullRun) judgeDistances(what string, distances fullDistances) {
	possible := what != "filling" || r.c.Scale == 1 || r.c.Often == 0 || r.c.Often == max(3, int(r.who.groups[fullOften].share*200*r.c.Scale))
	for i, each := range fullShares {
		name := fmt.Sprintf("%s: share of %d copies whose session's last copy lies at least %.0f copies back", what, distances.copies, each.back*r.c.Scale)
		r.report("store", name, 100*distances.share(i), "%")
		if !possible || !distances.held(i) {
			r.lacks(possible, "%s is %.3f%%, and has to be %.3f%% with at most %.3f%% between them", name, 100*distances.share(i), 100*each.share, 100*distances.allowed(i))
		}
	}
	r.report("store", what+": copies of a session that had none before", float64(distances.first), "copies")
}

func fullNumberSubject(name string) string { return "fan.s." + name }

func fullSliceSubject(slice int) string { return fmt.Sprintf("fan.m.%d", slice) }

func fullOwnerSubject(slice int) string { return fmt.Sprintf("fan.o.%d", slice) }

// fullNumber is what fan-out keeps for a session: the number of its newest copy, and the message that this
// one came from.
type fullNumber struct {
	Number  uint64 `json:"number"`
	Log     string `json:"log"`
	Message uint64 `json:"message"`
}

// fullRowNames is how many of a session's newest copies its row names at most.
const fullRowNames = 256

// fullRow is the row that fan-out keeps for a session. Before is the numbers of the copies before the newest one, each as
// the step down from the one behind it, so that all of them take about a KiB. Each one is what the copy behind it names as
// the one before it, and 0 stands for none: so a session knows all of its copies where the last number is not above its
// place, also when it is new and its place is 0.
type fullRow struct {
	fullNumber
	Before []byte `json:"before,omitempty"`
}

// fullRowOf is the row for newest. listed is the numbers of the session's copies, the oldest first, and can go on behind it.
func fullRowOf(newest fullNumber, listed []uint64) fullRow {
	row, last := fullRow{fullNumber: newest}, newest.Number
	names := 1
	for _, number := range slices.Backward(listed) {
		if number >= last {
			continue
		}
		if names++; names > fullRowNames {
			break
		}
		row.Before = binary.AppendUvarint(row.Before, last-number)
		last = number
	}
	return row
}

// names is the numbers in the row, the newest first.
func (r fullRow) names() (listed []uint64) {
	if r.Number == 0 {
		return nil
	}
	listed = append(listed, r.Number)
	for before := r.Before; len(before) != 0; {
		step, n := binary.Uvarint(before)
		if n <= 0 || step == 0 || step > listed[len(listed)-1] {
			break
		}
		listed, before = append(listed, listed[len(listed)-1]-step), before[n:]
	}
	return listed
}

// fullMark is what fan-out keeps for a slice, its place: the mailbox and the number in it up to which the numbers of
// the slice's sessions are right, and the message up to which every one has its copies.
type fullMark struct {
	Mailbox string `json:"mailbox"`
	Number  uint64 `json:"number"`
	Log     string `json:"log"`
	Message uint64 `json:"message"`
}

type fullOwner struct {
	Writer string `json:"writer"`
	Term   uint64 `json:"term"`
}

// fullPlaceID is the name under which the replicas' form of a position takes a copy's number.
func fullPlaceID(number uint64) string { return fmt.Sprintf("%020d", number) }

// ageStores overwrites the places and the newest numbers, each three days long, with the ones of the
// sessions that are away once among them, evenly. Each write holds what the run starts with, since the last
// one of a session has to.
func (r *fullRun) ageStores() {
	r.t.Helper()
	r.setPhase("ageing")
	if r.c.Overwrites < plainFullAgeing {
		r.event("the places and the newest numbers are each overwritten %d times and not %d", r.c.Overwrites, plainFullAgeing)
	}
	quiet := func(i int) int { return r.c.Present + i }
	place := func(session int, revision uint64) *natsgo.Msg {
		return plainMarkMessage(r.c.name(session), plainMark{Seq: r.placed[session], Place: r.placed[session]}, revision)
	}
	agedAt, end := r.ageRecords(plainAgeing{
		what: "places", overwrites: r.c.Overwrites, again: true,
		present: func(_, session int, revision uint64) *natsgo.Msg { return place(session, revision) },
		away:    func(i int) *natsgo.Msg { return place(quiet(i), 0) },
	})
	r.requireEven(plainPosition, "places", func(session int) string { return plainMarkSubject(r.c.name(session)) }, agedAt, end)
	listed := fullNamesOf(r.sessionOf, r.c.sessions())
	number := func(session int) *natsgo.Msg {
		name := r.c.name(session)
		msg := natsgo.NewMsg(fullNumberSubject(name))
		// The header of a write in the run, so that the aged records have its size.
		msg.Header.Set("Full-Aged-Last-Subject-Sequence", "12345678")
		msg.Data = encodePlain(fullRowOf(fullNumber{Number: r.newest[session], Log: r.logID, Message: r.newest[session]}, listed[session]))
		return msg
	}
	agedAt, end = r.ageRecords(plainAgeing{
		what: "newest numbers", overwrites: r.c.Overwrites,
		present: func(_, session int, _ uint64) *natsgo.Msg { return number(session) },
		away:    func(i int) *natsgo.Msg { return number(quiet(i)) },
	})
	r.requireEven(fullFanout, "newest numbers", func(session int) string { return fullNumberSubject(r.c.name(session)) }, agedAt, end)

	mail, err := r.info(plainMail)
	if err != nil {
		r.t.Fatal(err)
	}
	for slice := range r.c.Slices {
		mark := fullMark{Mailbox: fullIdentity(mail.Created), Number: r.filled, Log: r.logID, Message: fullLogFirst - 1}
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		_, err := r.streams[2].Publish(ctx, fullSliceSubject(slice), encodePlain(mark))
		cancel()
		if err != nil {
			r.t.Fatalf("write the mark of slice %d: %v", slice, err)
		}
	}
	for _, stream := range []string{plainMail, plainPosition, fullFanout} {
		r.judgeEachServerOf("store", "prepared", stream, stream)
	}
}

// fullNamesOf is the numbers of the newest copies of each session, the oldest first, as many as its row names. sessionOf is
// the session of each copy, from the first one that the mailbox ever had.
func fullNamesOf(sessionOf []int32, sessions int) (listed [][]uint64) {
	listed = make([][]uint64, sessions)
	for number := len(sessionOf) - 1; number > 0; number-- {
		if session := sessionOf[number]; len(listed[session]) < fullRowNames {
			listed[session] = append(listed[session], uint64(number))
		}
	}
	for session, numbers := range listed {
		if len(numbers) != 0 && len(numbers) < fullRowNames {
			listed[session] = append(numbers, 0)
		}
		slices.Reverse(listed[session])
	}
	return listed
}

// requireEven compares where stream holds the record of each session with where the ageing stored those of
// the sessions that are away, and these with an even spread from the first write to the last.
func (r *fullRun) requireEven(stream, what string, subject func(int) string, agedAt []uint64, end uint64) {
	r.t.Helper()
	held, err := fullListed(r.ctx, end, func() (map[string]uint64, error) { return r.lastOfEach(stream) })
	if err != nil {
		r.t.Fatalf("list the %s: %v", what, err)
	}
	if held == nil {
		r.noResult("no listing of the %s had the last write, number %d, within %s", what, end, fullListWithin)
		return
	}
	astray := 0
	for session := range r.c.sessions() {
		at := held[subject(session)]
		if at == 0 || session >= r.c.Present && at != agedAt[session-r.c.Present] {
			if astray++; astray <= 10 {
				r.event("the %s of %s lies at %d", what, r.c.name(session), at)
			}
		}
	}
	r.atMost("store", fmt.Sprintf("ageing of the %s: sessions whose record is missing or not where the ageing stored it", what), float64(astray), 0, "sessions")
	widest := plainWidest(agedAt, end)
	limit := end/uint64(len(agedAt)) + 3
	r.atMost("store", fmt.Sprintf("ageing of the %s: widest distance between two sessions that are away, among %d writes", what, end), float64(widest), float64(limit), "writes")
	if astray != 0 || widest > limit {
		r.noResult("the %s of the sessions that are away do not lie evenly over the ageing", what)
	}
}

// fullListWithin is how long a server may take to come to the last write.
const fullListWithin = 2 * time.Minute

// fullListed lists until the listing has the number end, with which the last write was answered, and answers nothing where
// none has it in time. Any of the three servers may list, and one that is still behind leaves out what it does not have yet
// without a word.
func fullListed(ctx context.Context, end uint64, list func() (map[string]uint64, error)) (map[string]uint64, error) {
	for began := time.Now(); time.Since(began) < fullListWithin; fullSleep(ctx, 250*time.Millisecond) {
		held, err := list()
		if err != nil || slices.Max(append(slices.Collect(maps.Values(held)), 0)) >= end {
			return held, err
		}
	}
	return nil, nil
}

// lastOfEach is the sequence of the last message on each subject of stream.
func (r *fullRun) lastOfEach(stream string) (map[string]uint64, error) {
	held := map[string]uint64{}
	err := r.eachLast(stream, true, func(msg jetstream.Msg, sequence uint64) error {
		held[msg.Subject()] = sequence
		return nil
	})
	return held, err
}

func (r *fullRun) eachLast(stream string, headers bool, visit func(msg jetstream.Msg, sequence uint64) error) error {
	return fullEachLast(r.ctx, r.streams[1], stream, nil, headers, visit)
}

// fullEachLast goes through the last message on each subject of stream, or on those of filters.
func fullEachLast(ctx context.Context, js jetstream.JetStream, stream string, filters []string, headers bool, visit func(msg jetstream.Msg, sequence uint64) error) error {
	consumer, err := js.OrderedConsumer(ctx, stream, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverLastPerSubjectPolicy, FilterSubjects: filters, HeadersOnly: headers})
	if err != nil {
		return err
	}
	if consumer.CachedInfo().NumPending == 0 {
		return nil
	}
	messages, err := consumer.Messages(jetstream.PullMaxMessages(5000))
	if err != nil {
		return err
	}
	defer messages.Stop()
	for {
		msg, err := messages.Next(jetstream.NextContext(ctx))
		if err != nil {
			return err
		}
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		if err := visit(msg, meta.Sequence.Stream); err != nil {
			return err
		}
		if meta.NumPending == 0 {
			return nil
		}
	}
}

// serverState is what server itself says that it holds of stream.
func (r *fullRun) serverState(ctx context.Context, server int, stream string) (natsserver.StreamState, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/jsz?accounts=true&streams=true", r.cluster.monitor[server]), nil)
	if err != nil {
		return natsserver.StreamState{}, err
	}
	response, err := fullMonitor.Do(request)
	if err != nil {
		return natsserver.StreamState{}, err
	}
	defer func() { _ = response.Body.Close() }()
	var info natsserver.JSInfo
	if err := json.NewDecoder(response.Body).Decode(&info); err != nil {
		return natsserver.StreamState{}, err
	}
	for _, account := range info.AccountDetails {
		for _, each := range account.Streams {
			if each.Name == stream {
				return each.State, nil
			}
		}
	}
	return natsserver.StreamState{}, fmt.Errorf("%s names no stream %s", plainMember(server), stream)
}
