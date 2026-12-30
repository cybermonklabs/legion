package bustest

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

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
)

// StoredRead is one stored-message read a client sent through UnreadableReads, as the client sent
// it (NoHeader for a read that asked for no headers, as the read of a subject's end does), and
// whether UnreadableReads made the server answer it "no message found".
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
	relay     *testnats.UnansweredRelay
	neverHeld string
	mu        sync.Mutex
	faults    map[unreadableRead]int
	where     func(StoredRead) bool
	reads     []StoredRead
	before    func(StoredRead)
}

type unreadableRead struct {
	kind    ReadKind
	subject string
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
	u := &UnreadableReads{neverHeld: neverHeld, faults: map[unreadableRead]int{}}
	u.relay = testnats.StartPublishRewriteRelayOn(t, target, "$JS.API.STREAM.MSG.GET."+stream, u.rewrite)
	return u
}

func (u *UnreadableReads) URL() string { return u.relay.URL() }

// Fail makes reads of kind on subject answer "no message found"; a negative count lasts until Heal.
func (u *UnreadableReads) Fail(kind ReadKind, subject string, reads int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.faults[unreadableRead{kind, subject}] = reads
}

// FailWhere makes each read that where chooses answer "no message found" until Heal, beside those that
// Fail names.
func (u *UnreadableReads) FailWhere(where func(StoredRead) bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.where = where
}

// FailAt damages the messages of subject at sequences until Heal: a read of the next message from one
// of them on answers "no message found", on subject and on each pattern that takes it.
func (u *UnreadableReads) FailAt(subject string, sequences ...uint64) {
	u.FailWhere(func(read StoredRead) bool {
		return read.Kind == NextRead && slices.Contains(sequences, read.Seq) && bus.SubjectContains(read.Subject, subject)
	})
}

func (u *UnreadableReads) Heal() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.faults)
	u.where = nil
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
	}
	u.mu.Lock()
	key := unreadableRead{read.Kind, read.Subject}
	if left, ok := u.faults[key]; ok && left != 0 {
		read.Unread = true
		if left > 0 {
			u.faults[key] = left - 1
		}
	}
	if u.where != nil && u.where(read) {
		read.Unread = true
	}
	u.reads = append(u.reads, read)
	before := u.before
	u.mu.Unlock()
	if before != nil {
		before(read)
	}
	if !read.Unread {
		return data, nil
	}
	switch read.Kind {
	case LastRead:
		request.LastFor = u.neverHeld
	case SinceRead:
		request.StartTime = &afterEveryTime
	default:
		request.Seq = pastEverySequence
	}
	return json.Marshal(request)
}
