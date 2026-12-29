package bustest

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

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

// ReadThroughLeaderAlone turns off the direct reads of a bucket for the handles opened after it. Any
// server of the stream answers a direct read, and UnreadableReads fails the leader's alone.
func ReadThroughLeaderAlone(t testing.TB, conn *natsgo.Conn, bucket string) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the stream of bucket %s: %v", bucket, err)
	}
	info.Config.AllowDirect = false
	testnats.UpdateStream(t, js, info.Config)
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
