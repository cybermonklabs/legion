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
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

const InboxVariable = "LEGION_CLAUDE_INBOX"

const InboxStopVariable = "LEGION_CLAUDE_INBOX_STOP"

// InboxDelivery is one line that brings mail.
// NotSaid says that its sender reads the code not_said. Without it, a message that Claude Code left without a word stays open.
type InboxDelivery struct {
	ID        string            `json:"id"`
	Content   string            `json:"content"`
	Message   string            `json:"message,omitempty"`
	Blocks    []json.RawMessage `json:"blocks,omitempty"`
	Carried   string            `json:"carried,omitempty"`
	InputUUID string            `json:"inputUuid,omitempty"`
	Repeats   string            `json:"repeats,omitempty"`
	NotSaid   bool              `json:"notSaid,omitempty"`
}

type InboxAnswer struct {
	ID              string             `json:"id"`
	OK              bool               `json:"ok"`
	Error           string             `json:"error,omitempty"`
	Code            string             `json:"code,omitempty"`
	Outcome         string             `json:"outcome,omitempty"`
	Withdrawn       *[]string          `json:"withdrawn,omitempty"`
	WithdrawnInputs *[]string          `json:"withdrawnInputs,omitempty"`
	Capabilities    *InboxCapabilities `json:"capabilities,omitempty"`
}

// InboxCapabilities answers a capabilities line.
// The answers after it on that connection come in the order they settle, not the order of their lines.
type InboxCapabilities struct {
	InputUUID         bool `json:"inputUuid"`
	CorrelatedAnswers bool `json:"correlatedAnswers"`
}

const (
	codeWithdrawn     = "withdrawn"
	codeNotKnown      = "not_known"
	codeRepeatPending = "repeat_pending"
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
	id         string
	answer     <-chan InboxAnswer
	watch      *turnWatch
	correlated *correlation
}

type correlation struct {
	settled chan InboxAnswer
	owed    chan struct{}

	mu         sync.Mutex
	open       int
	late       []InboxAnswer
	lateAnswer chan struct{}
}

func newCorrelation() *correlation {
	return &correlation{settled: make(chan InboxAnswer, inboxPending), owed: make(chan struct{}, inboxPending), lateAnswer: make(chan struct{}, 1)}
}

func (c *correlation) giveBackPlace() {
	c.mu.Lock()
	c.open++
	c.mu.Unlock()
	<-c.owed
}

func (c *correlation) answerLate(answer InboxAnswer) {
	c.mu.Lock()
	c.late = append(c.late, answer)
	c.mu.Unlock()
	select {
	case c.lateAnswer <- struct{}{}:
	default:
	}
}

func (c *correlation) takeLate() []InboxAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	answers := c.late
	c.late = nil
	c.open -= len(answers)
	return answers
}

func (c *correlation) owes() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open > 0 || len(c.owed) > 0
}

type turnWatch struct {
	id       string
	updates  chan string
	dropped  chan struct{}
	peerGone chan struct{}
}

func (d delivery) respond(err error) {
	answer := InboxAnswer{ID: d.id, OK: err == nil}
	if err != nil {
		answer.Error = err.Error()
	}
	d.send(answer)
}

func (d delivery) refuse(code, reason string) {
	d.send(InboxAnswer{ID: d.id, Error: reason, Code: code})
}

func (d delivery) send(answer InboxAnswer) {
	if d.late && d.place != nil {
		d.place.answerLate(answer)
		return
	}
	if d.answer != nil {
		d.answer <- answer
	}
}

func (d *delivery) giveBackPlace() {
	if d.late {
		return
	}
	d.late = true
	if d.place != nil {
		d.place.giveBackPlace()
	}
}

func canonicalUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed.String() == value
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
		var correlated *correlation
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var d struct {
				InboxDelivery
				Kind string `json:"kind"`
				Turn string `json:"turn"`
			}
			var answer chan InboxAnswer
			if correlated != nil {
				answer = correlated.settled
			} else {
				answer = make(chan InboxAnswer, 1)
			}
			var request event
			var capabilities *InboxCapabilities
			var watch *turnWatch
			var refusal string
			switch err := json.Unmarshal(line, &d); {
			case err != nil:
				refusal = malformedDelivery
			case d.Kind == "" && (d.ID == "" || d.Content == ""):
				refusal = malformedDelivery
			case d.Kind == "" && d.InputUUID != "" && !canonicalUUID(d.InputUUID):
				refusal = "an inbox delivery's inputUuid is not a lowercase, hyphenated UUID"
			case d.Kind == "":
				request = event{delivery: &delivery{id: d.ID, uuid: d.InputUUID, message: d.Message, repeats: d.Repeats, content: d.Content, blocks: d.Blocks, carried: d.Carried, answer: answer, correlated: correlated != nil, place: correlated, notSaid: correlated != nil && d.NotSaid}}
			case d.Kind == "capabilities" && d.ID == "":
				refusal = "an inbox capabilities line has no id"
			case d.Kind == "capabilities":
				capabilities = &InboxCapabilities{InputUUID: true, CorrelatedAnswers: true}
			case d.Kind == "turns" && d.ID == "":
				refusal = "an inbox turns line has no id"
			case d.Kind == "turns" && correlated != nil:
				refusal = "an inbox turns line needs a connection of its own"
			case d.Kind == "turns":
				watch = &turnWatch{id: d.ID, updates: make(chan string, inboxPending), dropped: make(chan struct{}), peerGone: make(chan struct{})}
			case d.Kind == "stop" && d.ID == "":
				refusal = "an inbox stop line has no id"
			case d.Kind == "stop" && d.Turn == "":
				refusal = "an inbox stop line has no turn"
			case d.Kind == "stop":
				request = event{stop: &stopRequest{id: d.ID, turn: d.Turn, answer: answer}}
			default:
				refusal = "the bridge reads no inbox line of kind " + d.Kind
			}
			next := owed{id: d.ID, answer: answer, watch: watch, correlated: correlated}
			if correlated != nil {
				select {
				case correlated.owed <- struct{}{}:
				case <-served:
					return
				case <-stop:
					return
				}
			} else {
				if capabilities != nil {
					next.correlated = newCorrelation()
				}
				select {
				case pending <- next:
				case <-served:
					return
				case <-stop:
					return
				}
			}
			if watch != nil {
				_, _ = reader.ReadByte()
				close(watch.peerGone)
				_ = conn.Close()
				return
			}
			if capabilities != nil {
				answer <- InboxAnswer{ID: d.ID, OK: true, Capabilities: capabilities}
				correlated = next.correlated
				continue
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
		if err := encoder.Encode(answer); err != nil {
			logger.Printf("could not answer inbox line %s: %v", o.id, err)
			return
		}
		if o.correlated != nil {
			serveCorrelated(encoder, o.correlated, readerDone, stop, logger)
			return
		}
	}
}

func serveCorrelated(encoder *json.Encoder, c *correlation, readerDone, stop <-chan struct{}, logger *log.Logger) {
	encode := func(answer InboxAnswer) bool {
		if err := encoder.Encode(answer); err != nil {
			logger.Printf("could not answer inbox line %s: %v", answer.ID, err)
			return false
		}
		return true
	}
	write := func(answer InboxAnswer) bool {
		if !encode(answer) {
			return false
		}
		<-c.owed
		return true
	}
	writeLate := func() bool {
		for _, answer := range c.takeLate() {
			if !encode(answer) {
				return false
			}
		}
		return true
	}
	for readerDone != nil || c.owes() {
		select {
		case answer := <-c.settled:
			if !write(answer) {
				return
			}
		case <-c.lateAnswer:
			if !writeLate() {
				return
			}
		case <-readerDone:
			readerDone = nil
		case <-stop:
			for {
				select {
				case answer := <-c.settled:
					if !write(answer) {
						return
					}
				default:
					writeLate()
					return
				}
			}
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
			state := struct {
				ID      string `json:"id"`
				Running bool   `json:"running"`
				Turn    string `json:"turn,omitempty"`
			}{ID: w.id, Running: turn != "", Turn: turn}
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
