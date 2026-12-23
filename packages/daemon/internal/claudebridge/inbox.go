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
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// InboxVariable names the inbox socket in Claude Code's environment, which its MCP servers inherit:
// packages/claude-envoy's channel server writes each Envoy delivery there instead of a channel
// notification, which Claude Code's print mode never delivers.
const InboxVariable = "LEGION_CLAUDE_INBOX"

// InboxStopVariable equals InboxVariable's value only when this bridge accepts stop and turns
// lines. An inherited value naming an older bridge's parent socket does not advertise support.
const InboxStopVariable = "LEGION_CLAUDE_INBOX_STOP"

// InboxDelivery is one rendered Envoy delivery written to the inbox. InboxAnswer is ok once Claude
// Code has taken the delivery (the bridge's echoed); otherwise it carries the error of the step's
// end, the process's exit or a Stop's withdrawal. An error does not prove the delivery was never
// taken.
type InboxDelivery struct {
	ID      string            `json:"id"`
	Content string            `json:"content"`
	Message string            `json:"message,omitempty"`
	Blocks  []json.RawMessage `json:"blocks,omitempty"`
}

type InboxAnswer struct {
	ID        string    `json:"id"`
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
	Code      string    `json:"code,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	Withdrawn *[]string `json:"withdrawn,omitempty"`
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

// InboxLongestPath is the longest path the bridge makes under the process TMPDIR, written
// relative to it: the inbox directory and the socket in it. The ten digits are os.MkdirTemp's own
// suffix at its widest, a random number below 1e10. A test that runs the bridge in-process hands
// this to testtmp.Dir as the room the TMPDIR it places needs, so that the socket's path stays
// inside the 107 bytes Linux holds.
const InboxLongestPath = inboxDirPrefix + "0123456789" + "/" + inboxSocketName

func listenInbox(events chan<- event, stop <-chan struct{}, clock Clock, logger *log.Logger) (*inbox, error) {
	dir, err := os.MkdirTemp("", inboxDirPrefix)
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
				Kind string `json:"kind"`
				Turn string `json:"turn"`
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
				request = event{delivery: &delivery{id: d.ID, message: d.Message, content: d.Content, blocks: d.Blocks, answer: answer}}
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
