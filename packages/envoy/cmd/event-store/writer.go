package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const streamName = bus.Stream

// The capture families, each a subject filter; the history copy gates its start on each.
const (
	legionFamily   = "notifications.legion.>"
	dispatchFamily = "notifications.dispatch.>"
	githubFamily   = "notifications.github.>"
)

// captureFilters are the subjects the writer stores from streamName.
var captureFilters = []string{legionFamily, dispatchFamily, githubFamily}

const (
	// fetchBatch is the most messages one read, and so one insert, carries.
	fetchBatch = 256
	// maxBatchBytes is the most message bytes one read carries.
	maxBatchBytes = 64 << 20
)

const (
	publishedLayout = "2006-01-02 15:04:05.000000000"
	millisLayout    = "2006-01-02 15:04:05.000"
)

// timing holds every period of the writer, so a test can shorten each one.
type timing struct {
	// quorumTimeout is insert_quorum_timeout.
	quorumTimeout time.Duration
	// idleMark is the age of the key's newest mark at which a round that found nothing new
	// appends a mark all the same.
	idleMark time.Duration
	// refreshEvery is how often the marks of keys the stream no longer carries are appended anew.
	refreshEvery time.Duration
	// refreshWindow is how recent a mark of this process on the key NATS carries now must be for
	// that refresh to run.
	refreshWindow time.Duration
	// tailPace is the longest a tail round waits after the one before, once the tail is within a
	// batch of the stream's last sequence.
	tailPace time.Duration
	// catchUpRetry is how long p's reading waits after an insert or a mark missed its quorum before
	// it tries quorum again from p.
	catchUpRetry time.Duration
	// stopRecheck is how often a writer that rule 1 stopped runs its checks again.
	stopRecheck time.Duration
	// roundPace is how long p's reading waits after a round that read everything up to the
	// stream's last sequence.
	roundPace time.Duration
	// setupRetry is how long the writer waits after a setup that failed before the next.
	setupRetry time.Duration
	// replicaWait bounds the identification of an address and the replica read on one address.
	replicaWait time.Duration
	// requestWait bounds every ClickHouse request; a quorum insert waits up to quorumTimeout.
	requestWait time.Duration
}

func defaultTiming() timing {
	return timing{
		quorumTimeout: 5 * time.Second,
		idleMark:      10 * time.Minute,
		refreshEvery:  time.Hour,
		refreshWindow: 20 * time.Minute,
		tailPace:      10 * time.Second,
		catchUpRetry:  10 * time.Second,
		stopRecheck:   time.Minute,
		roundPace:     time.Second,
		setupRetry:    time.Second,
		replicaWait:   5 * time.Second,
		requestWait:   30 * time.Second,
	}
}

// loopName names the part of the writer that makes a get or an insert.
type loopName string

const (
	loopSetup   loopName = "setup"
	loopRound   loopName = "round"
	loopTail    loopName = "tail"
	loopReread  loopName = "re-read"
	loopRefresh loopName = "refresh"
)

// insertPoint is an insert the writer is about to send.
type insertPoint struct {
	loop  loopName
	table string
	rows  int
	// quorum is the insert's insert_quorum, 0 for rule 7's insert to every address.
	quorum int
}

// getPoint is a get of the merged read the writer is about to send.
type getPoint struct {
	loop   loopName
	filter string
	seq    uint64
}

// hooks let a test hold the writer at a point: each runs, and may block, before the insert or the
// get it names, or before setup's walk visits a page of marks.
type hooks struct {
	beforeInsert   func(context.Context, insertPoint)
	beforeGet      func(context.Context, getPoint)
	beforeWalkPage func(context.Context, []throughMarks)
}

func (h hooks) onInsert(ctx context.Context, at insertPoint) {
	if h.beforeInsert != nil {
		h.beforeInsert(ctx, at)
	}
}

func (h hooks) onGet(ctx context.Context, at getPoint) {
	if h.beforeGet != nil {
		h.beforeGet(ctx, at)
	}
}

func (h hooks) onWalkPage(ctx context.Context, page []throughMarks) {
	if h.beforeWalkPage != nil {
		h.beforeWalkPage(ctx, page)
	}
}

// busRow is one captured message: its stream sequence, subject, stream timestamp, bytes and
// message key.
type busRow struct {
	seq     uint64
	subject string
	at      time.Time
	raw     []byte
	key     string
}

// seenState is a key's seen: the highest last sequence the writer checked, its anchor, and the
// stream's created time under which that anchor was read.
type seenState struct {
	seq     uint64
	key     string
	created time.Time
}

// tailState is rule 7's tail: its position q in the stream of key, q's anchor and the created
// time it was read under.
type tailState struct {
	running bool
	key     string
	q       uint64
	qKey    string
	created time.Time
	// fromSetup is a tail the running setup started, which it stops again when it leaves p within
	// a batch of the stream's last sequence.
	fromSetup bool
	// restarting is a tail restarted on an anchor change whose stream may still be loading a
	// restore; lastL is the last sequence its previous info read showed.
	restarting bool
	lastL      uint64
	// covers is the sequence above which the tail and p's newest-first re-read read everything:
	// the q the tail started at, lowered when a batch of p below it misses its quorum.
	covers uint64
}

// rereadRange is the newest-first read again of (lo, hi] in key's stream after a tail restart, or
// below a running tail after a batch of p missed its quorum (rereadBelowTail).
// Windows of fetchBatch sequences are read from the top down: a started window is
// (windowLo, hi], whose read goes on after from.
type rereadRange struct {
	key      string
	lo, hi   uint64
	started  bool
	windowLo uint64
	from     uint64
}

// writer stores one captured stream name. Its rounds of p (setup, rounds, the re-read, the
// refresh) run in one loop and its tail in another; mu guards what both read or what a test
// reads through view while they run.
type writer struct {
	// id is a random 128-bit id this process drew at start, written in every mark.
	id      string
	stream  natsStream
	filters []string
	// filterList is filters sorted and comma-joined, as marks record them.
	filterList string
	ch         *clickhouse
	timing     timing
	hooks      hooks
	// setupDue says setup runs before p's next step: at start, after an error, and once rule 1's
	// checks pass again.
	setupDue bool

	mu sync.Mutex
	// current is the key NATS carries now, as the last setup read it; "" before one.
	current string
	// ready reports that setup chose p for current, which a running setup has not yet.
	ready bool
	// p is the position of current's rounds, and pKey its anchor.
	p    uint64
	pKey string
	// seen is each key's seen held in memory, current's and every key's a round raised before a
	// recreation.
	seen map[string]seenState
	// created is the stream's created time the writer holds for current.
	created time.Time
	// newest is the newest mark this process appended or setup chose for current, or nil.
	newest *mark
	// ownMarkAt is when this process last appended a mark of current.
	ownMarkAt time.Time
	// claimed is the gap canary of every gap row inserted with quorum since newest.
	claimed []string
	// gaps are the gap rows found and not yet inserted with quorum.
	gaps []heldGap
	// fallbackFrom and fallbackThrough span the sequences of current that rule 7's fallback stored
	// above p while their quorum failed, rows no mark claims; nothing is stored there when
	// fallbackThrough is at or below p.
	fallbackFrom, fallbackThrough uint64
	tail                          tailState
	reread                        *rereadRange
	// refreshAt is when the marks of keys the stream no longer carries are due again.
	refreshAt time.Time
	// lastAt is the at of the last mark this process appended.
	lastAt time.Time
	// tailWake starts the tail's loop when a tail starts.
	tailWake chan struct{}

	roundRows []busRow
	roundBody []byte
	tailRows  []busRow
	tailBody  []byte
}

// newWriter is the writer of stream with filters, over ch.
func newWriter(stream natsStream, filters []string, ch *clickhouse, t timing) *writer {
	sorted := slices.Sorted(slices.Values(filters))
	return &writer{id: newWriterID(), stream: stream, filters: filters, filterList: strings.Join(sorted, ","), ch: ch, timing: t, seen: map[string]seenState{}, tailWake: make(chan struct{}, 1), setupDue: true}
}

// newWriterID draws the writer's random 128-bit id, in hex.
func newWriterID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

// locked runs f under mu.
func (w *writer) locked(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f()
}

// busBody is rows as events.bus' JSONEachRow body, appended to dst.
func busBody(dst []byte, rows []busRow) []byte {
	written := time.Now().UTC().Format(millisLayout)
	for _, row := range rows {
		dst = append(dst, `{"stream":`...)
		dst = appendJSONString(dst, []byte(streamName))
		dst = append(dst, `,"stream_seq":`...)
		dst = strconv.AppendUint(dst, row.seq, 10)
		dst = append(dst, `,"subject":`...)
		dst = appendJSONString(dst, []byte(row.subject))
		dst = append(dst, `,"published_at":"`...)
		dst = row.at.UTC().AppendFormat(dst, publishedLayout)
		dst = append(dst, `","written_at":"`...)
		dst = append(dst, written...)
		dst = append(dst, `","raw":`...)
		dst = appendJSONString(dst, row.raw)
		dst = append(dst, '}', '\n')
	}
	return dst
}

func appendJSONString(dst []byte, data []byte) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for _, b := range data {
		switch {
		case b == '"' || b == '\\':
			dst = append(dst, '\\', b)
		case b < 0x20:
			dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&15])
		default:
			dst = append(dst, b)
		}
	}
	return append(dst, '"')
}

// gapsBody is rows as events.gaps' JSONEachRow body.
func gapsBody(rows []gapRow) ([]byte, error) {
	found := time.Now().UTC().Format(millisLayout)
	var body []byte
	for _, g := range rows {
		line, err := json.Marshal(struct {
			Stream string `json:"stream"`
			First  uint64 `json:"first_seq"`
			Last   uint64 `json:"last_seq"`
			Found  string `json:"found_at"`
			Reason string `json:"reason"`
		}{g.stream, g.first, g.last, found, g.reason})
		if err != nil {
			return nil, err
		}
		body = append(append(body, line...), '\n')
	}
	return body, nil
}

// marksBody is marks as events.writer_marks' JSONEachRow body.
func marksBody(marks []mark) ([]byte, error) {
	var body []byte
	for _, m := range marks {
		line, err := json.Marshal(struct {
			Stream       string   `json:"stream"`
			Filters      string   `json:"filters"`
			Through      uint64   `json:"through"`
			ThroughKey   string   `json:"through_key"`
			Created      string   `json:"created"`
			Seen         uint64   `json:"seen"`
			SeenKey      string   `json:"seen_key"`
			Canaries     []string `json:"canaries"`
			PrevCanaries []string `json:"prev_canaries"`
			Writer       string   `json:"writer"`
			At           string   `json:"at"`
		}{m.stream, m.filters, m.through, m.throughKey, m.created.UTC().Format(publishedLayout), m.seen, m.seenKey, nonNil(m.canaries), nonNil(m.prevCanaries), m.writer, m.at.UTC().Format(millisLayout)})
		if err != nil {
			return nil, err
		}
		body = append(append(body, line...), '\n')
	}
	return body, nil
}

// nonNil is list, or an empty list for nil, which JSON would write as null.
func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
