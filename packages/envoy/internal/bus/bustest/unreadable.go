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

// ReadKind names the form of a stored-message read of the notification stream.
type ReadKind string

const (
	// NextRead is a read of the first message on a subject at or after a sequence.
	NextRead ReadKind = "next"
	// SinceRead is a read of the first message on a subject stored at or after a time.
	SinceRead ReadKind = "since"
	// LastRead is a read of the last message on a subject.
	LastRead ReadKind = "last"
	// SequenceRead is a read of the message at one sequence.
	SequenceRead ReadKind = "sequence"
)

// StoredRead is one stored-message read a client sent through UnreadableReads, as the client sent
// it (NoHeader for a read that asked for no headers, as the read of a subject's end does), and
// whether UnreadableReads made the server answer it "no message found".
type StoredRead struct {
	Kind     ReadKind
	Subject  string
	Seq      uint64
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
}

const (
	pastEverySequence = uint64(1) << 62
	unreadableSubject = "ses_bustest_unreadable"
)

var afterEveryTime = time.Date(2200, time.January, 1, 0, 0, 0, 0, time.UTC)

// StartUnreadableReads relays the NATS server at target; a client connects to its URL.
func StartUnreadableReads(t testing.TB, target string) *UnreadableReads {
	t.Helper()
	u := &UnreadableReads{faults: map[unreadableRead]int{}}
	u.relay = testnats.StartPublishRewriteRelayOn(t, target, "$JS.API.STREAM.MSG.GET."+bus.Stream, u.rewrite)
	return u
}

func (u *UnreadableReads) URL() string { return u.relay.URL() }

// Fail makes the next reads reads of kind on subject, the subject exactly as the client names it,
// answer "no message found"; reads below 0 make every such read so until Heal.
func (u *UnreadableReads) Fail(kind ReadKind, subject string, reads int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.faults[unreadableRead{kind, subject}] = reads
}

// Heal passes every read on unchanged from now on.
func (u *UnreadableReads) Heal() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.faults)
}

// Before runs hook on each stored-message read before the relay sends it on.
func (u *UnreadableReads) Before(hook func(StoredRead)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.before = hook
}

// Reads is every stored-message read the relay has sent on, in order.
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
		read.Kind, read.Subject = SinceRead, request.NextFor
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
