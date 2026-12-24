package claudebridge

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

const InboxVariable = "LEGION_CLAUDE_INBOX"

const InboxStopVariable = "LEGION_CLAUDE_INBOX_STOP"

const InboxAttemptRowsVariable = "LEGION_CLAUDE_INBOX_ATTEMPT_ROWS"

const InboxReceiptsVariable = "LEGION_CLAUDE_INBOX_RECEIPTS"

const InboxWaitingVariable = "LEGION_CLAUDE_INBOX_WAITING"

const waitingUndecided = string(HeldUndecidedInput)

func waitStartOf(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return at
}

type InboxDelivery struct {
	ID            string            `json:"id"`
	UUID          string            `json:"uuid,omitempty"`
	LegacyUUID    string            `json:"legacy_uuid,omitempty"`
	Content       string            `json:"content"`
	Message       string            `json:"message,omitempty"` // Dispatch id of a person's message
	PublishedAt   string            `json:"published_at,omitempty"`
	WaitStart     string            `json:"wait_start,omitempty"`
	StoredAt      string            `json:"stored_at,omitempty"`
	Blocks        []json.RawMessage `json:"blocks,omitempty"`
	TakeReceipts  bool              `json:"take_receipts,omitempty"`
	RowSeen       bool              `json:"row_seen,omitempty"`
	RehandUUID    bool              `json:"rehand_uuid,omitempty"`
	HandoffRecord bool              `json:"handoff_record,omitempty"`
	Carried       string            `json:"carried,omitempty"`
}

type InboxAnswer struct {
	ID        string    `json:"id"`
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
	Code      string    `json:"code,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	Withdrawn *[]string `json:"withdrawn,omitempty"` // present (possibly empty) for stopped only
	RowUUID   string    `json:"row_uuid,omitempty"`
	Drop      string    `json:"drop,omitempty"`

	Taken *takenReport `json:"taken,omitempty"`
}

type inboxLine struct {
	InboxDelivery
	Kind        string   `json:"kind"`
	Turn        string   `json:"turn"`
	WaitMS      *int64   `json:"wait_ms"`
	Reads       []string `json:"reads"`
	WaitingCode string   `json:"reason"`
}

type turnState struct {
	ID      string `json:"id"`
	Running bool   `json:"running"`
	Turn    string `json:"turn,omitempty"`
}

const (
	droppedByHook        = "hook"
	droppedAtPromptCheck = "prompt_check"
)

const (
	codeLegacyUnknown    = "legacy_unknown"
	codeSuperseded       = "superseded"
	codeTranscriptUnread = "transcript_unread"
	codeWithdrawn        = "withdrawn"
)

type inbox struct {
	dir      string
	path     string
	listener net.Listener
	wg       sync.WaitGroup
}

const (
	inboxDirPrefix  = "legion-claude-"
	inboxSocketName = "inbox.sock"
)

const InboxLongestPath = inboxDirPrefix + "0123456789" + "/" + inboxSocketName

const inboxFallbackBase = "/tmp"

func inboxBase(base string) string {
	if base == "" {
		base = os.TempDir()
	}
	if len(base)+len("/"+InboxLongestPath) < len(syscall.RawSockaddrUnix{}.Path) {
		return base
	}
	return inboxFallbackBase
}

func listenInbox(tempDir string, events chan<- event, stop <-chan struct{}, clock Clock, logger *log.Logger) (*inbox, error) {
	dir, err := os.MkdirTemp(inboxBase(tempDir), inboxDirPrefix)
	if err != nil {
		return nil, fmt.Errorf("make the inbox directory: %w", err)
	}
	path := filepath.Join(dir, inboxSocketName)
	listener, err := net.Listen("unix", path)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("listen on the inbox: %w", err)
	}
	in := &inbox{dir: dir, path: path, listener: listener}
	in.wg.Add(1)
	go func() {
		defer in.wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					logger.Printf("the inbox stopped accepting: %v", err)
				}
				return
			}
			in.wg.Add(1)
			go func() {
				defer in.wg.Done()
				serveInbox(conn, events, stop, clock, logger)
			}()
		}
	}()
	return in, nil
}

const (
	inboxPending      = 64
	inboxFlushTimeout = 100 * time.Millisecond
	malformedDelivery = "an inbox delivery is one JSON object with an id and content"
)

var inboxFlushTimeoutBound = inboxFlushTimeout

func init() {
	programbound.Register(&inboxFlushTimeoutBound)
}

type owed struct {
	id       string
	answer   <-chan InboxAnswer
	watch    *turnWatch
	receipts *receiptsWatch
}

type turnWatch struct {
	id       string
	updates  chan string
	dropped  chan struct{}
	peerGone chan struct{}
}

func (d delivery) respond(err error) {
	if d.answer == nil {
		return
	}
	answer := InboxAnswer{ID: d.id, OK: err == nil}
	if err != nil {
		answer.Error = err.Error()
	} else {
		answer.RowUUID = d.row
	}
	d.answer <- answer
}

func (d delivery) respondNotTaken(drop string) {
	if d.answer == nil {
		return
	}
	d.answer <- InboxAnswer{ID: d.id, Error: errNotTaken.Error(), Drop: drop}
}

func (d delivery) refuse(code, reason string) {
	if d.answer == nil {
		return
	}
	d.answer <- InboxAnswer{ID: d.id, Error: reason, Code: code}
}

func serveInbox(conn net.Conn, events chan<- event, stop <-chan struct{}, clock Clock, logger *log.Logger) {
	served, readerDone := make(chan struct{}), make(chan struct{})
	defer func() {
		close(served)
		_ = conn.Close()
		<-readerDone
	}()
	hand := func(ev event) bool {
		select {
		case events <- ev:
			return true
		case <-stop:
		case <-served:
		}
		return false
	}
	go func() {
		select {
		case <-stop:
		case <-served:
			return
		}
		_ = conn.SetReadDeadline(time.Now())
		select {
		case <-clock.After(programbound.Of(&inboxFlushTimeoutBound)):
			_ = conn.SetWriteDeadline(time.Now())
		case <-served:
		}
	}()
	pending := make(chan owed, inboxPending)
	go func() {
		defer close(readerDone)
		defer close(pending)
		reader := bufio.NewReaderSize(conn, 64<<10)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var d inboxLine
			answer := make(chan InboxAnswer, 1)
			var request event
			var watch *turnWatch
			var receipts *receiptsWatch
			var waiting *announcedFrame
			var refusal string
			switch err := json.Unmarshal(line, &d); {
			case err != nil:
				refusal = malformedDelivery
			case d.Kind == "" && d.RowSeen && (d.ID == "" || d.UUID == "" || d.Message == "" || !d.TakeReceipts):
				refusal = "an inbox line marked row_seen needs an id, a uuid, a message and take_receipts"
			case d.Kind == "" && (d.ID == "" || d.Content == "" && !d.RowSeen):
				refusal = malformedDelivery
			case d.Kind == "" && d.LegacyUUID != "" && (d.UUID == "" || d.LegacyUUID == d.UUID):
				refusal = "an inbox delivery's legacy_uuid needs a uuid of the line's own that differs from it"
			case d.Kind == "":
				derived := d.UUID == ""
				if d.UUID == "" {
					d.UUID = heldTag(d.ID)
				}
				request = event{delivery: &delivery{id: d.ID, uuid: d.UUID, legacy: d.LegacyUUID, derived: derived, message: d.Message, published: d.PublishedAt, stored: d.StoredAt, content: d.Content, blocks: d.Blocks, receipts: d.TakeReceipts, rowSeen: d.RowSeen, mark: d.RehandUUID && d.TakeReceipts, handoffRecord: d.HandoffRecord && d.TakeReceipts && d.Message != "", queuedAt: waitStartOf(d.WaitStart), carried: d.Carried, answer: answer}}
			case d.Kind == "turns" && d.ID == "":
				refusal = "an inbox turns line has no id"
			case d.Kind == "turns":
				watch = &turnWatch{id: d.ID, updates: make(chan string, inboxPending), dropped: make(chan struct{}), peerGone: make(chan struct{})}
			case d.Kind == "stop" && d.ID == "":
				refusal = "an inbox stop line has no id"
			case d.Kind == "stop" && d.Turn == "":
				refusal = "an inbox stop line has no turn"
			case d.Kind == "stop" && d.WaitMS != nil && *d.WaitMS <= stopAnswerRoom.Milliseconds():
				refusal = fmt.Sprintf("an inbox stop line's wait_ms must be above the %d ms the bridge keeps for its answer", stopAnswerRoom.Milliseconds())
			case d.Kind == "stop" && d.WaitMS != nil && *d.WaitMS > maxStopWait.Milliseconds():
				refusal = fmt.Sprintf("an inbox stop line's wait_ms must be %d ms at most", maxStopWait.Milliseconds())
			case d.Kind == "stop":
				var wait time.Duration
				if d.WaitMS != nil {
					wait = time.Duration(*d.WaitMS) * time.Millisecond
				}
				request = event{stop: &stopRequest{id: d.ID, turn: d.Turn, wait: wait, answer: answer}}
			case d.Kind == "receipts" && d.ID == "":
				refusal = "an inbox receipts line has no id"
			case d.Kind == "receipts":
				receipts = newReceiptsWatch(d.ID)
				receipts.unsynced = slices.Contains(d.Reads, JournalAckUnsynced)
				receipts.taken = slices.Contains(d.Reads, JournalAckTaken)
				receipts.rehand = slices.Contains(d.Reads, receiptRehand)
				receipts.handoff = slices.Contains(d.Reads, receiptHandoff)
			case d.Kind == "waiting" && (d.ID == "" || d.UUID == ""):
				refusal = "an inbox waiting line needs an id and a uuid"
			case d.Kind == "waiting":
				waiting = &announcedFrame{d: delivery{id: d.ID, uuid: d.UUID, legacy: d.LegacyUUID, message: d.Message, queuedAt: waitStartOf(d.WaitStart)}, undecided: d.WaitingCode == waitingUndecided}
			default:
				refusal = "the bridge reads no inbox line of kind " + d.Kind
			}
			if waiting != nil {
				if hand(event{announce: waiting}) {
					_, _ = reader.ReadByte()
					hand(event{unannounce: waiting})
				}
				return
			}
			next := owed{id: d.ID, answer: answer}
			if watch != nil {
				next = owed{id: d.ID, watch: watch}
			}
			if receipts != nil {
				next = owed{id: d.ID, receipts: receipts}
			}
			select {
			case pending <- next:
			case <-served:
				return
			case <-stop:
				return
			}
			if receipts != nil {
				readAcks(reader, receipts, hand)
				return
			}
			if watch != nil {
				_, _ = reader.ReadByte()
				close(watch.peerGone)
				_ = conn.Close()
				return
			}
			if refusal == "" {
				if hand(request) {
					continue
				}
				refusal = errClaudeExited.Error()
			}
			answer <- InboxAnswer{ID: d.ID, Error: refusal}
		}
	}()
	encoder := json.NewEncoder(conn)
	for o := range pending {
		if o.watch != nil {
			serveTurns(conn, encoder, o.watch, hand, stop)
			return
		}
		if o.receipts != nil {
			serveReceipts(conn, encoder, o.receipts, hand, stop)
			return
		}
		var answer InboxAnswer
		select {
		case answer = <-o.answer:
		case <-stop:
			select {
			case answer = <-o.answer:
			default:
				return
			}
		}
		answer.ID = o.id
		if err := encoder.Encode(answer); err != nil {
			logger.Printf("could not answer inbox line %s: %v", o.id, err)
			return
		}
	}
}

func serveTurns(conn net.Conn, encoder *json.Encoder, w *turnWatch, hand func(event) bool, stop <-chan struct{}) {
	if !hand(event{watch: w}) {
		return
	}
	defer hand(event{unwatch: w})
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-w.dropped:
		case <-stop:
		case <-done:
			return
		}
		_ = conn.Close()
	}()
	for {
		select {
		case turn := <-w.updates:
			state := turnState{ID: w.id, Running: turn != "", Turn: turn}
			if err := encoder.Encode(state); err != nil {
				return
			}
		case <-w.peerGone:
			return
		case <-w.dropped:
			return
		case <-stop:
			return
		}
	}
}

func (in *inbox) close() {
	_ = in.listener.Close()
	in.wg.Wait()
	_ = os.RemoveAll(in.dir)
}

type cardField struct {
	key      string
	required bool
	object   bool
}

var (
	legacyEnvelope = []cardField{{key: "to"}, {key: "from", required: true}, {key: "at", required: true},
		{key: "id", required: true}, {key: "kept_at"}, {key: "by"}, {key: "urgency"}, {key: "expects_reply"},
		{key: "re"}, {key: "supersedes"}, {key: "reply_with", object: true}, {key: "reply_role", object: true},
		{key: "dispatch", required: true, object: true}}
	legacyEvent = []cardField{{key: "owner"}, {key: "type", required: true}, {key: "actor", required: true, object: true},
		{key: "relation"}, {key: "named"}, {key: "payload", required: true, object: true}}
)

func legacyCardMessage(id, content string) (string, bool) {
	rest, ok := strings.CutPrefix(content, "envoy:\n")
	if !ok {
		return "", false
	}
	card := cardLines{rest: rest}
	envelope, ok := card.fields("  ", legacyEnvelope, "id")
	if !ok || envelope != id && envelope != `"`+id+`"` {
		return "", false
	}
	if event, ok := card.fields("    ", legacyEvent, "type"); !ok || event != "message.created" {
		return "", false
	}
	line, _ := card.next()
	if message, ok := strings.CutPrefix(line, "      id: "); ok && message != "" {
		return message, true
	}
	return "", false
}

func legacySend(d delivery) (string, bool) {
	switch {
	case d.receipts || !d.derived:
		return "", false
	case d.message != "":
		return d.message, true
	}
	return legacyCardMessage(d.id, d.content)
}

func cardWords(id, content string) (message, body string, at time.Time, ok bool) {
	if message, ok = legacyCardMessage(id, content); !ok {
		return "", "", time.Time{}, false
	}
	if at, ok = cardAt(content); !ok {
		return "", "", time.Time{}, false
	}
	_, rest, ok := strings.Cut(content, "\n    payload:\n      id: "+message+"\n      body: ")
	if !ok {
		return "", "", time.Time{}, false
	}
	line, _, _ := strings.Cut(rest, "\n")
	if body, ok = toonString(line); !ok {
		return "", "", time.Time{}, false
	}
	return message, body, at, true
}

func cardAt(content string) (time.Time, bool) {
	header := cardLines{rest: strings.TrimPrefix(content, "envoy:\n")}
	stamp, ok := header.fields("  ", legacyEnvelope, "at")
	if !ok {
		return time.Time{}, false
	}
	if stamp, ok = toonString(stamp); !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, stamp)
	return at, err == nil
}

func wholeCardWords(id, content string) (string, bool) {
	message, body, _, ok := cardWords(id, content)
	if !ok {
		return "", false
	}
	_, rest, _ := strings.Cut(content, "\n    payload:\n      id: "+message+"\n      body: ")
	_, after, _ := strings.Cut(rest, "\n")
	return comparableWords(body), !strings.HasPrefix(after, "      body_truncated: true")
}

func toonString(value string) (string, bool) {
	if !strings.HasPrefix(value, `"`) {
		return value, value != ""
	}
	s, err := strconv.Unquote(value)
	return s, err == nil
}

const noticeHeader = "envoy:\n  notice: message not shown\n  event_id: "

func noticeEvent(d delivery) (string, bool) {
	if d.message != "" || len(d.blocks) > 0 {
		return "", false
	}
	rest, ok := strings.CutPrefix(d.content, noticeHeader)
	if !ok {
		return "", false
	}
	event, _, ok := strings.Cut(rest, "\n")
	if !ok {
		return "", false
	}
	if quoted, ok := strings.CutPrefix(event, `"`); ok {
		if event, ok = strings.CutSuffix(quoted, `"`); !ok {
			return "", false
		}
	}
	return event, event != ""
}

const (
	noticeMessageField = "  message_id: "
	noticeAttemptField = "  attempt: "
)

func noticeSend(d delivery) (message string, attempt int, ok bool) {
	if _, ok := noticeEvent(d); !ok {
		return "", 0, false
	}
	lines := strings.SplitN(strings.TrimPrefix(d.content, noticeHeader), "\n", 4)
	if len(lines) < 3 {
		return "", 0, false
	}
	value, ok := strings.CutPrefix(lines[1], noticeMessageField)
	if !ok {
		return "", 0, false
	}
	if message, ok = toonString(value); !ok || message == "" {
		return "", 0, false
	}
	value, ok = strings.CutPrefix(lines[2], noticeAttemptField)
	if !ok {
		return "", 0, false
	}
	if value, ok = toonString(value); !ok {
		return "", 0, false
	}
	attempt, err := strconv.Atoi(value)
	if err != nil || attempt < 1 {
		return "", 0, false
	}
	return message, attempt, true
}

type cardLines struct{ rest string }

func (c *cardLines) next() (string, bool) {
	if c.rest == "" {
		return "", false
	}
	line, rest, _ := strings.Cut(c.rest, "\n")
	c.rest = rest
	return line, true
}

func (c *cardLines) fields(indent string, fields []cardField, key string) (string, bool) {
	deeper := indent + "  "
	var value string
	next, object := 0, false
	for {
		line, ok := c.next()
		if !ok {
			return "", false
		}
		if strings.HasPrefix(line, deeper) {
			if !object {
				return "", false
			}
			continue
		}
		field, ok := strings.CutPrefix(line, indent)
		if !ok {
			return "", false
		}
		name, v, ok := strings.Cut(field, ":")
		if !ok {
			return "", false
		}
		for next < len(fields) && fields[next].key != name {
			if fields[next].required {
				return "", false
			}
			next++
		}
		if next == len(fields) {
			return "", false
		}
		f := fields[next]
		next++
		if object = v == ""; object != f.object {
			return "", false
		}
		if !object {
			if v, ok = strings.CutPrefix(v, " "); !ok || v == "" {
				return "", false
			}
		}
		if name == key {
			value = v
		}
		if next == len(fields) {
			return value, true
		}
	}
}
