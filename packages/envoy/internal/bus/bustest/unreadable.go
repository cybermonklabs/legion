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
// makes the notification stream's leader answer a stored-message read "no message found" while its
// index still lists the subject: the answer of a leader that cannot open the storage block that
// holds the message. It sends each such read on as one the server itself finds nothing for, a
// read past every sequence, after every time, or of a subject the stream holds nothing on, so the
// answer is the server's own. Every other request passes unchanged.
type UnreadableReads struct {
	relay  *testnats.UnansweredRelay
	mu     sync.Mutex
	faults map[unreadableRead]int
	reads  []StoredRead
	before func(StoredRead)
}

type unreadableRead struct {
	kind    ReadKind
	subject string
	seq     uint64
}

const (
	pastEverySequence = uint64(1) << 62
	unreadableSubject = "ses_bustest_unreadable"
)

var afterEveryTime = time.Date(2200, time.January, 1, 0, 0, 0, 0, time.UTC)

func StartUnreadableReads(t testing.TB, target string) *UnreadableReads {
	t.Helper()
	u := &UnreadableReads{faults: map[unreadableRead]int{}}
	u.relay = testnats.StartPublishRewriteRelayOn(t, target, "$JS.API.STREAM.MSG.GET."+bus.Stream, u.rewrite)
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

func (u *UnreadableReads) Heal() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.faults)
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
	}
	u.mu.Lock()
	for _, key := range []unreadableRead{{kind: read.Kind, subject: read.Subject}, {kind: read.Kind, subject: read.Subject, seq: read.Seq}} {
		if left := u.faults[key]; left != 0 && !read.Unread {
			read.Unread = true
			if left > 0 {
				u.faults[key] = left - 1
			}
		}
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
		request.LastFor = contracts.LegacyAgentSubject(unreadableSubject)
	case SinceRead:
		request.StartTime = &afterEveryTime
	default:
		request.Seq = pastEverySequence
	}
	return json.Marshal(request)
}
