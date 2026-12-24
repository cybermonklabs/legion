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

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

const InboxVariable = "LEGION_CLAUDE_INBOX"

const InboxStopVariable = "LEGION_CLAUDE_INBOX_STOP"

type InboxDelivery struct {
	ID      string            `json:"id"`
	Content string            `json:"content"`
	Message string            `json:"message,omitempty"`
	Blocks  []json.RawMessage `json:"blocks,omitempty"`
	Carried string            `json:"carried,omitempty"`
}

type InboxAnswer struct {
	ID        string             `json:"id"`
	OK        bool               `json:"ok"`
	Error     string             `json:"error,omitempty"`
	Code      string             `json:"code,omitempty"`
	Outcome   string             `json:"outcome,omitempty"`
	Withdrawn *[]string          `json:"withdrawn,omitempty"`
	Admission *admissionSnapshot `json:"admission,omitempty"`
}

type admissionSnapshot struct {
	Closed      bool `json:"closed"`
	TurnRunning bool `json:"turn_running"`
}

type admissionRequest struct {
	id, command string
	answer      chan<- InboxAnswer
}

func (b *bridge) setActorAdmission(req admissionRequest) {
	if !b.actorAdmission {
		req.answer <- InboxAnswer{ID: req.id, Error: "this bridge is not an actor role"}
		return
	}
	switch req.command {
	case "close":
		b.admissionClosed = true
	case "open":
		b.admissionClosed = false
		if b.turn == "" && !b.holdingStartup() && len(b.queue) != 0 {
			b.sendQueued()
		}
	case "status":
	default:
		req.answer <- InboxAnswer{ID: req.id, Error: "unknown actor admission command"}
		return
	}
	req.answer <- InboxAnswer{ID: req.id, OK: true, Admission: &admissionSnapshot{
		Closed: b.admissionClosed, TurnRunning: b.turn != "" || b.foreignTurn || b.holdingStartup() || len(b.queue) != 0 || len(b.taking) != 0,
	}}
}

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
	id     string
	answer <-chan InboxAnswer
	watch  *turnWatch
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
	d.answer <- answer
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
			var d struct {
				InboxDelivery
				Kind    string `json:"kind"`
				Turn    string `json:"turn"`
				Command string `json:"command"`
			}
			answer := make(chan InboxAnswer, 1)
			var request event
			var watch *turnWatch
			var refusal string
			switch err := json.Unmarshal(line, &d); {
			case err != nil:
				refusal = malformedDelivery
			case d.Kind == "" && (d.ID == "" || d.Content == ""):
				refusal = malformedDelivery
			case d.Kind == "":
				request = event{delivery: &delivery{id: d.ID, message: d.Message, content: d.Content, blocks: d.Blocks, carried: d.Carried, answer: answer}}
			case d.Kind == "turns" && d.ID == "":
				refusal = "an inbox turns line has no id"
			case d.Kind == "turns":
				watch = &turnWatch{id: d.ID, updates: make(chan string, inboxPending), dropped: make(chan struct{}), peerGone: make(chan struct{})}
			case d.Kind == "stop" && d.ID == "":
				refusal = "an inbox stop line has no id"
			case d.Kind == "stop" && d.Turn == "":
				refusal = "an inbox stop line has no turn"
			case d.Kind == "stop":
				request = event{stop: &stopRequest{id: d.ID, turn: d.Turn, answer: answer}}
			case d.Kind == "actor-admission" && d.ID == "":
				refusal = "an actor admission line has no id"
			case d.Kind == "actor-admission":
				request = event{admission: &admissionRequest{id: d.ID, command: d.Command, answer: answer}}
			default:
				refusal = "the bridge reads no inbox line of kind " + d.Kind
			}
			next := owed{id: d.ID, answer: answer}
			if watch != nil {
				next = owed{id: d.ID, watch: watch}
			}
			select {
			case pending <- next:
			case <-served:
				return
			case <-stop:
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
