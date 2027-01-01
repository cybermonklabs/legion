package fleetalert

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/timewords"
)

const Prefix = "LEGION FLEET ALERT"

const (
	ListSilentFor = 20 * time.Minute

	RelaunchAgainAfter = 6 * time.Hour
)

type Case struct {
	Word     string
	Sentence string
}

var (
	ControllerUnreachable = Case{
		Word:     "controller_unreachable",
		Sentence: controllerUnreachableSentence(RelaunchAgainAfter),
	}
	ControllerRelaunchRefused = Case{
		Word:     "controller_relaunch_refused",
		Sentence: "the project's controller is out of reach of Envoy and the daemon cannot relaunch it; a person must look at its process",
	}
	ClaimUnreachable = Case{
		Word:     "claim_unreachable",
		Sentence: claimUnreachableSentence(RelaunchAgainAfter),
	}
	ClaimRelaunchRefused = Case{
		Word:     "claim_relaunch_refused",
		Sentence: "a workflow role's claim is out of reach of Envoy and the daemon cannot relaunch it; a person must look at its pod or its process",
	}
	NoLiveSession = Case{
		Word:     "envoy_no_live_session",
		Sentence: noLiveSessionSentence(ListSilentFor),
	}
	SessionListUnreadable = Case{
		Word:     "envoy_session_list_unreadable",
		Sentence: sessionListUnreadableSentence(ListSilentFor),
	}
	NewerProcessRefused = Case{
		Word:     "newer_process_refused",
		Sentence: "a claim's current process is still locked out of its worker stream by an older process that will not stop; a person must end that process on its node",
	}
)

// SendFault is the case of a fault of the role service's setup that role messages have waited an hour for.
// Each fault is a case of its own, since one fault stops every role of the project at once.
func SendFault(fault string) Case {
	return Case{
		Word: "role_send_" + fault,
		Sentence: "messages to the project's roles have waited an hour, since the role service refuses the daemon's sends for a fault of the setup; " +
			"each waits, and is tried again once a person has put the setup right",
	}
}

// SendUndecided is the case of an answer that decides nothing, which role messages have waited 15 minutes past.
var SendUndecided = Case{
	Word: "role_send_undecided",
	Sentence: "messages to the project's roles have waited 15 minutes without a decision, since the role service does not answer, or does not say what became of a message or who holds a role; " +
		"each is tried again until it gets a decision, and a person must look at the role service and at the releases of the listeners",
}

// SendOverdue is the case of a message past its hour that the listener has decided nothing about.
var SendOverdue = Case{
	Word: "role_send_overdue",
	Sentence: "messages to the project's roles are more than an hour old, and the Envoy listener has not said what became of them; " +
		"each is tried again until it does, and a person must look at the Envoy listener and its NATS server",
}

func controllerUnreachableSentence(bound time.Duration) string {
	return "the project's controller is out of reach of Envoy and the daemon's one relaunch of it in " + timewords.Words(bound) + " is spent; nobody else holds that role, so a person must start it"
}

func claimUnreachableSentence(bound time.Duration) string {
	return "a workflow role's claim is out of reach of Envoy and the daemon's one relaunch of it in " + timewords.Words(bound) + " is spent; a person must look at its pod or its connection"
}

func noLiveSessionSentence(bound time.Duration) string {
	return "Envoy has listed no live session for " + timewords.Words(bound) + ", so no agent of the fleet can hear anything; a person must look at the Envoy listener and its NATS server"
}

func sessionListUnreadableSentence(bound time.Duration) string {
	return "the daemon has not read Envoy's session list for " + timewords.Words(bound) + ", so it cannot tell which roles are out of reach; a person must look at the Envoy listener and the daemon's connection to it"
}

type Writer struct {
	log     *slog.Logger
	project string

	mu        sync.Mutex
	open      map[Line]struct{}
	lines     Lines
	unkept    map[Line]struct{}
	undeleted map[Line]struct{}
	pending   []lineRecord
	draining  bool
	settled   *sync.Cond
}

type lineRecord struct {
	line Line
	keep bool
}

type Line struct {
	Word  string
	Claim string
}

type Lines interface {
	OpenLines(ctx context.Context) ([]Line, error)
	PutLine(ctx context.Context, l Line) error
	DeleteLine(ctx context.Context, l Line) error
}

const lineBudget = 30 * time.Second

func New(log *slog.Logger, project string) *Writer {
	w := &Writer{log: log, project: project, open: map[Line]struct{}{}, unkept: map[Line]struct{}{}, undeleted: map[Line]struct{}{}}
	w.settled = sync.NewCond(&w.mu)
	return w
}

func (w *Writer) Load(ctx context.Context, lines Lines) error {
	held, err := lines.OpenLines(ctx)
	if err != nil {
		return fmt.Errorf("read the fleet alert lines the last daemon left open: %w", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = lines
	for _, l := range held {
		w.open[l] = struct{}{}
	}
	w.log.Info("fleet alert: lines open at boot", "project", w.project, "open", len(held))
	return nil
}

func (w *Writer) Open(c Case, claim string, attrs ...any) bool {
	key := Line{Word: c.Word, Claim: claim}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, already := w.open[key]; already {
		if _, unkept := w.unkept[key]; unkept {
			delete(w.unkept, key)
			w.record(lineRecord{line: key, keep: true})
		}
		return false
	}
	w.open[key] = struct{}{}
	delete(w.undeleted, key)

	args := []any{"case", c.Word, "project", w.project}
	if claim != "" {
		args = append(args, "claim", claim)
	}
	w.log.Error(Prefix+": "+c.Sentence, append(args, attrs...)...)
	w.record(lineRecord{line: key, keep: true})
	return true
}

func (w *Writer) Close(c Case, claim string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := Line{Word: c.Word, Claim: claim}
	_, open := w.open[key]
	_, undeleted := w.undeleted[key]
	if !open && !undeleted {
		return
	}
	delete(w.open, key)
	delete(w.unkept, key)
	delete(w.undeleted, key)
	w.record(lineRecord{line: key})
}

func (w *Writer) CloseEnded(c Case, holds func(claim string) bool) {
	w.mu.Lock()
	var open []string
	for _, set := range []map[Line]struct{}{w.open, w.undeleted} {
		for l := range set {
			if l.Word == c.Word {
				open = append(open, l.Claim)
			}
		}
	}
	w.mu.Unlock()
	for _, claim := range open {
		if !holds(claim) {
			w.Close(c, claim)
		}
	}
}

func (w *Writer) Wait() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for w.draining {
		w.settled.Wait()
	}
}

func (w *Writer) record(rec lineRecord) {
	if w.lines == nil {
		return
	}
	w.pending = append(w.pending, rec)
	if !w.draining {
		w.draining = true
		go w.drain()
	}
}

func (w *Writer) drain() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for len(w.pending) > 0 {
		rec := w.pending[0]
		w.pending = w.pending[1:]
		w.mu.Unlock()
		err := w.write(rec)
		w.mu.Lock()
		switch {
		case err != nil && rec.keep:
			if _, open := w.open[rec.line]; open {
				w.unkept[rec.line] = struct{}{}
			}
			w.log.Warn("fleet alert: the line is written, but the store did not keep it open; it is kept again at its case's next open",
				"case", rec.line.Word, "claim", rec.line.Claim, "error", err)
		case err != nil:
			if _, reopened := w.open[rec.line]; !reopened {
				w.undeleted[rec.line] = struct{}{}
			}
			w.log.Warn("fleet alert: the store did not forget a line whose case ended; it is forgotten again at the next close",
				"case", rec.line.Word, "claim", rec.line.Claim, "error", err)
		case !rec.keep:
			delete(w.undeleted, rec.line)
		}
	}
	w.draining = false
	w.settled.Broadcast()
}

func (w *Writer) write(rec lineRecord) error {
	ctx, cancel := context.WithTimeout(context.Background(), lineBudget)
	defer cancel()
	if rec.keep {
		return w.lines.PutLine(ctx, rec.line)
	}
	return w.lines.DeleteLine(ctx, rec.line)
}
