package bustest

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

type ReadKind string

const (
	NextRead  ReadKind = "next"
	SinceRead ReadKind = "since"
	// LastRead also matches the newest-message read of every end check, so Fail(LastRead, s)
	// fails every end read of s.
	LastRead     ReadKind = "last"
	SequenceRead ReadKind = "sequence"
	// StartRead is a read of the first message stored at or after a time, on any subject.
	StartRead ReadKind = "start"
)

// StoredRead is one stored-message read a client sent through UnreadableReads, as the client sent
// it (NoHeader for a read that asked for no headers, as the read of a subject's end does), and
// whether UnreadableReads kept the message that it asked for from it.
type StoredRead struct {
	Kind     ReadKind
	Subject  string
	Seq      uint64
	Since    time.Time
	NoHeader bool
	Unread   bool
}

// UnreadableReads stands between a client and its NATS server and, for the reads a test names,
// makes the leader of one stream answer a stored-message read "no message found" while its
// index still lists the subject: the answer of a leader that cannot open the storage block that
// holds the message. It sends each such read on as one the server itself finds nothing for, a
// read past every sequence, after every time, or of a subject the stream holds nothing on, so the
// answer is the server's own. Every other request passes unchanged.
type UnreadableReads struct {
	t         testing.TB
	relay     *testnats.UnansweredRelay
	target    string
	stream    string
	neverHeld string
	mu        sync.Mutex
	faults    map[unreadableRead]int
	nextFrom  map[string]nextFromFault
	where     func(StoredRead) bool
	damaged   []uint64
	damagedOn string
	blocks    []bus.KeptGap
	server    *nats.Conn
	reads     []StoredRead
	before    func(StoredRead)
}

type nextFromFault struct {
	from  uint64
	reads int
}

type unreadableRead struct {
	kind    ReadKind
	subject string
	seq     uint64
}

const (
	pastEverySequence = uint64(1) << 62
	neverHeldSession  = "ses_bustest_unreadable"
	neverHeldKey      = "bustest.never.held"
)

var afterEveryTime = time.Date(2200, time.January, 1, 0, 0, 0, 0, time.UTC)

// StartUnreadableReads starts the relay before target for the reads of the notification stream.
func StartUnreadableReads(t testing.TB, target string) *UnreadableReads {
	t.Helper()
	return startUnreadable(t, target, bus.Stream, contracts.LegacyAgentSubject(neverHeldSession))
}

// StartUnreadableKeys starts the relay before target for the reads of a KV bucket, whose subjects are
// those of testnats.KVSubject.
func StartUnreadableKeys(t testing.TB, target, bucket string) *UnreadableReads {
	t.Helper()
	return startUnreadable(t, target, "KV_"+bucket, testnats.KVSubject(bucket, neverHeldKey))
}

// StartUnreadableCopies is StartUnreadableKeys where no other copy of the bucket's stream helps a reader:
// each watch of the bucket delivers nothing.
func StartUnreadableCopies(t testing.TB, target, bucket string) *UnreadableReads {
	t.Helper()
	empty := testnats.StartPublishRewriteRelayOn(t, target, "$JS.API.CONSUMER.CREATE.KV_"+bucket+".>", func(data []byte) ([]byte, error) {
		var create struct {
			Stream string         `json:"stream_name"`
			Config map[string]any `json:"config"`
			Action string         `json:"action,omitempty"`
		}
		if err := json.Unmarshal(data, &create); err != nil {
			return nil, err
		}
		create.Config["deliver_policy"], create.Config["opt_start_seq"] = "by_start_sequence", pastEverySequence
		return json.Marshal(create)
	})
	return StartUnreadableKeys(t, empty.URL(), bucket)
}

func startUnreadable(t testing.TB, target, stream, neverHeld string) *UnreadableReads {
	t.Helper()
	u := &UnreadableReads{t: t, target: target, stream: stream, neverHeld: neverHeld, faults: map[unreadableRead]int{}, nextFrom: map[string]nextFromFault{}}
	u.relay = testnats.StartPublishRewriteRelayOn(t, target, "$JS.API.STREAM.MSG.GET."+stream, u.rewrite)
	return u
}

func (u *UnreadableReads) URL() string { return u.relay.URL() }

// Fail makes reads of kind on subject answer "no message found"; a negative count lasts until Heal.
func (u *UnreadableReads) Fail(kind ReadKind, subject string, reads int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.faults[unreadableRead{kind: kind, subject: subject}] = reads
}

// FailAt is Fail for the reads by stream sequence seq alone.
func (u *UnreadableReads) FailAt(seq uint64, reads int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.faults[unreadableRead{kind: SequenceRead, seq: seq}] = reads
}

// FailSequence is FailAt: it makes exact reads of seq alone answer "no message found"; a negative
// count lasts until Heal.
func (u *UnreadableReads) FailSequence(seq uint64, reads int) {
	u.FailAt(seq, reads)
}

// FailNextFrom makes reads of the next message on subject that start at or past from answer "no
// message found"; a negative count lasts until Heal.
func (u *UnreadableReads) FailNextFrom(subject string, from uint64, reads int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.nextFrom[subject] = nextFromFault{from: from, reads: reads}
}

// FailWhere makes each read that where chooses answer "no message found" until Heal, beside those that
// Fail names.
func (u *UnreadableReads) FailWhere(where func(StoredRead) bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.where = where
}

// Damage damages the messages of subject at sequences until Heal. A read by one of those sequences
// answers "no message found". A read of the next message that comes to one of them, on subject or on a
// pattern that takes it, passes over it to a later message, as the server passes over one that it cannot load.
// Where the newest message of subject is one of them, the server finds no newest either: Fail(LastRead,
// subject, -1) says so.
func (u *UnreadableReads) Damage(subject string, sequences ...uint64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.connectLocked()
	u.damaged, u.damagedOn = sequences, subject
}

func (u *UnreadableReads) connectLocked() {
	if u.server == nil {
		u.server = testnats.Connect(u.t, u.target)
		u.t.Cleanup(u.server.Close)
	}
}

func (u *UnreadableReads) pastDamaged(read StoredRead) uint64 {
	u.mu.Lock()
	damaged, on := u.damaged, u.damagedOn
	u.mu.Unlock()
	next := read.Seq
	switch {
	case len(damaged) == 0:
	case read.Kind == SequenceRead && slices.Contains(damaged, next):
		next++
	case read.Kind == NextRead && bus.SubjectContains(read.Subject, on):
		for found := u.found(read); slices.Contains(damaged, found); found = u.found(read) {
			next = found + 1
			read.Seq = next
		}
	}
	return next
}

func (u *UnreadableReads) found(read StoredRead) uint64 {
	if read.Kind == SequenceRead {
		return read.Seq
	}
	request, err := json.Marshal(map[string]any{"last_by_subj": read.Subject})
	if read.Kind == NextRead {
		request, err = json.Marshal(map[string]any{"seq": read.Seq, "next_by_subj": read.Subject})
	}
	if err != nil {
		return 0
	}
	u.mu.Lock()
	server := u.server
	u.mu.Unlock()
	answer, err := server.Request("$JS.API.STREAM.MSG.GET."+u.stream, request, time.Minute)
	if err != nil {
		return 0
	}
	var stored struct {
		Message struct {
			Sequence uint64 `json:"seq"`
		} `json:"message"`
	}
	if json.Unmarshal(answer.Data, &stored) != nil {
		return 0
	}
	return stored.Message.Sequence
}

// Block makes the sequences from the first to the last of block a storage block that the server cannot
// open, until Heal. No message is found then by a read of a sequence in it, by a search that comes to it
// before it comes to its message, or by a read of the newest message of a subject whose newest lies in it.
// What the server counts still holds the messages in it. A later call adds another block.
func (u *UnreadableReads) Block(block bus.KeptGap) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.connectLocked()
	u.blocks = append(u.blocks, block)
}

func (u *UnreadableReads) blocked(read StoredRead) bool {
	u.mu.Lock()
	blocks := slices.Clone(u.blocks)
	u.mu.Unlock()
	if len(blocks) == 0 {
		return false
	}
	found := u.found(read)
	return slices.ContainsFunc(blocks, func(block bus.KeptGap) bool {
		if read.Kind == NextRead {
			return found >= block.From && read.Seq <= block.Through
		}
		return block.Holds(found)
	})
}

func (u *UnreadableReads) Heal() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.faults)
	clear(u.nextFrom)
	u.where, u.damaged, u.blocks = nil, nil, nil
}

func (u *UnreadableReads) Before(hook func(StoredRead)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.before = hook
}

func (u *UnreadableReads) Reads() []StoredRead {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.reads)
}

// RequireNoSearch fails t unless every read sent through u was of one message at its place: at a
// sequence, the newest on a subject, or the first of the whole stream. nats-server crosses blocks for
// any other, with every publish waiting.
func (u *UnreadableReads) RequireNoSearch(t testing.TB) {
	t.Helper()
	sent := u.Reads()
	if len(sent) == 0 {
		t.Fatal("the relay saw no stored-message read")
	}
	for _, read := range sent {
		first := read.Kind == NextRead && read.Subject == ">" && read.Seq <= 1
		if (read.Kind == NextRead || read.Kind == SinceRead) && !first {
			t.Errorf("a read at a known sequence asked the server for the first message on %s from %d on, which holds the stream while it searches", read.Subject, read.Seq)
		}
	}
}

func (u *UnreadableReads) rewrite(data []byte) ([]byte, error) {
	var request struct {
		Seq       uint64     `json:"seq,omitempty"`
		LastFor   string     `json:"last_by_subj,omitempty"`
		NextFor   string     `json:"next_by_subj,omitempty"`
		StartTime *time.Time `json:"start_time,omitempty"`
		NoHeader  bool       `json:"no_hdr,omitempty"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, err
	}
	read := StoredRead{Kind: SequenceRead, Seq: request.Seq, NoHeader: request.NoHeader}
	switch {
	case request.LastFor != "":
		read.Kind, read.Subject = LastRead, request.LastFor
	case request.NextFor != "" && request.StartTime != nil:
		read.Kind, read.Subject, read.Since = SinceRead, request.NextFor, *request.StartTime
	case request.NextFor != "":
		read.Kind, read.Subject = NextRead, request.NextFor
	case request.StartTime != nil:
		read.Kind = StartRead
	}
	next := u.pastDamaged(read)
	read.Unread = u.blocked(read)
	u.mu.Lock()
	for _, key := range []unreadableRead{{kind: read.Kind, subject: read.Subject}, {kind: read.Kind, subject: read.Subject, seq: read.Seq}} {
		if left := u.faults[key]; left != 0 && !read.Unread {
			read.Unread = true
			if left > 0 {
				u.faults[key] = left - 1
			}
		}
	}
	if fault, ok := u.nextFrom[read.Subject]; ok && !read.Unread && read.Kind == NextRead && read.Seq >= fault.from && fault.reads != 0 {
		read.Unread = true
		if fault.reads > 0 {
			fault.reads--
			u.nextFrom[read.Subject] = fault
		}
	}
	if u.where != nil && u.where(read) {
		read.Unread = true
	}
	read.Unread = read.Unread || next != request.Seq
	passes := read.Kind == NextRead && next != request.Seq
	u.reads = append(u.reads, read)
	before := u.before
	u.mu.Unlock()
	if before != nil {
		before(read)
	}
	if !read.Unread {
		return data, nil
	}
	switch {
	case read.Kind == LastRead:
		request.LastFor = u.neverHeld
	case read.Kind == SinceRead || read.Kind == StartRead:
		request.StartTime = &afterEveryTime
	case passes:
		request.Seq = next
	default:
		request.Seq = pastEverySequence
	}
	return json.Marshal(request)
}
