package paneuser

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// How much of a pane's doing the daemon logs. A helper runs as the pane user, and no process of
// that user's but one that may trace the helper can write on its output, a pipe the daemon's user
// made; what the helper writes there, though, carries what a process it starts for its act prints
// — a git hook or a configured program of a clone a pane writes, a plugin the gate's Oh My Pi
// loads — up to the switch's own bound on one line (lineBound). And a pane names every entry it
// leaves in a directory that user writes, which a boot step reads and logs. So the daemon logs a
// bounded part of each: every line and every value a pane chose cut to LineKept, an act's lines
// relayed up to LinesRelayed, a boot step's entries named up to EntriesLogged. What it leaves out
// it says, on the record itself or in one line once the act or the step is over, so nothing is
// dropped in silence. An error a helper answers, or a refusal a pane's shim answers on the worker
// stream, keeps at most LineKept bytes where the daemon reads it, its start and its end, and says
// itself how many bytes it left out between them (CutText), so every log line, error and record
// that carries it is bounded too.
//
// The bound on an act's lines and entries is the act's own: the act relays its lines through a
// Relay and names its entries through a StepLog, each made of the plain logger its caller handed
// it (Lines, Entries), so no caller can hand an act a log the bound does not hold.
const (
	// LineKept is how many bytes of one line a pane wrote the daemon logs: a line a helper
	// relayed (Relay), each path or reason a helper or a pane chose that a record carries
	// (CutAttrs), and each error a helper or a pane's shim answered, its start and its end with
	// the words that name the bytes cut between them (CutText). The lines an act relays name a
	// few paths and, at the most, a failed git's standard error joined onto one line, a few
	// hundred bytes; 4 KiB holds those whole, as the switch keeps 4 KiB of a helper's standard
	// error (stderrKept), while a line a pane fills to the switch's 4 MiB bound reaches the log
	// at a thousandth of that. It is the bound a pane's shim cuts a refusal's reason to,
	// shimwire.MaxAnswerErrorBytes itself, so the daemon's cut of a reason the shim cut leaves it
	// as it is.
	LineKept = shimwire.MaxAnswerErrorBytes
	// LinesRelayed is how many lines of one act the daemon relays (Relay). A provision logs a
	// line for each transfer it tries again, each stale lock it removes and each cache object it
	// reads, and the boot gate one for each failure it waits out and one when it passes: a few
	// to a few dozen. A hundred holds those, and bounds what one act adds to the log at
	// LinesRelayed lines of LineKept bytes, 400 KiB.
	LinesRelayed = 100
	// EntriesLogged is how many entries a pane left one boot step names with a line each
	// (StepLog), and how many of a list a pane chose a record names (CutList). An operator reads
	// the first few to learn what a pane left and where, and the count of the rest says how many
	// more there are to remove; a state directory no pane has written in holds none.
	EntriesLogged = 10
)

// The attributes of a record that left out part of what a pane wrote, which say how much.
const (
	// CutBytesKey is how many bytes were cut from a record's line or its values (CutAttrs,
	// CutList, Relay).
	CutBytesKey = "cut_bytes"
	// DroppedLinesKey is how many lines of an act the relay dropped (Relay.End).
	DroppedLinesKey = "dropped_lines"
	// UnnamedEntriesKey is how many entries a step went past with no line of their own
	// (StepLog.End), and how many of a list a record names none of (CutList).
	UnnamedEntriesKey = "unnamed_entries"
)

// cutValue is value as a record carries it, and how many bytes of what the URL rule left of it
// the record does not carry: the first LineKept bytes of that text once the rule has read value
// whole, the end moved back to the start of the character the bound falls inside (redact.Bytes),
// and 0 where that text is within the bound. The count is of the rule's text, not of value: the
// rule can make a value longer (a URL's userinfo becomes redact.URLWithCredentials), so a count
// against value could be none, or less than none, for a value the record does not carry whole.
func cutValue(value string) (string, int) {
	redacted := redact.URLCredentials(value)
	kept, cut := redact.Bytes(redacted, LineKept)
	if !cut {
		return kept, 0
	}
	return kept, len(redacted) - len(kept)
}

// CutAttrs is the attributes of a record that carries values a helper or a pane chose — a path,
// a reason, an error that quotes either — given as alternate keys and values: each value cut to
// its first LineKept bytes (cutValue), and, where any was, CutBytesKey with the bytes cut from them
// all.
func CutAttrs(keysAndValues ...string) []any {
	attrs := make([]any, 0, len(keysAndValues)+2)
	cut := 0
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		kept, n := cutValue(keysAndValues[i+1])
		attrs = append(attrs, keysAndValues[i], kept)
		cut += n
	}
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	return attrs
}

// CutList is the attributes of a record that carries a list a helper or a pane chose, as long and
// as many as it liked — what a launch's session search skipped, which the pane user's helper
// answers — under key: its first EntriesLogged entries, each cut as CutAttrs cuts a value,
// UnnamedEntriesKey with the count of the rest where there are more, and CutBytesKey with the
// bytes cut where any were.
func CutList(key string, entries []string) []any {
	named := make([]string, 0, min(len(entries), EntriesLogged))
	cut := 0
	for _, entry := range entries[:cap(named)] {
		kept, n := cutValue(entry)
		named, cut = append(named, kept), cut+n
	}
	attrs := []any{key, named}
	if unnamed := len(entries) - len(named); unnamed > 0 {
		attrs = append(attrs, UnnamedEntriesKey, unnamed)
	}
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	return attrs
}

// CutText is text a process of the pane user wrote — the error a helper's act answered, a refusal
// a pane's shim answered on the worker stream, or an error that quotes either — as the daemon
// reads it into an error, or into the words of one (redact.Ends): once the URL rule has read it
// whole, text within LineKept is that text whole, and longer text keeps its start and its end,
// each cut where a character starts, so text of valid UTF-8 stays valid, with
// ` [<n> bytes cut] ` between them naming the bytes left out there, at most LineKept bytes in all.
// So a text cut once is read as it was: a refusal a pane's shim cut to the same bound
// (shimwire.CutAnswerError) keeps the shim's count of the bytes it cut. Both ends are kept because
// an error says what failed at its start and what to do at its end: the note
// workspace.RunCommand adds to a failed command, after jj's standard error. Each place that reads
// such text into an error, or into the words of one, goes through it, so no log line, error wrap
// or store write reads more of what a pane wrote than LineKept bytes.
func CutText(text string) string {
	return redact.Ends(text, LineKept)
}

// CutError is the error the daemon builds of text a process of the pane user wrote: its message
// is that text as CutText keeps it.
func CutError(text string) error {
	return errors.New(CutText(text))
}

// Lines is where the daemon logs the lines one act writes for it (LineLog), as the act's caller
// hands it over: a plain logger, and how each record reads — at Level, its message Message
// followed by the line, with Attrs. It holds no bound itself: the act relays its lines through a
// Relay of it (NewRelay), which keeps the bound, so no caller hands an act a log the bound does
// not hold. A Lines with no Log logs nothing.
type Lines struct {
	Log     *slog.Logger
	Level   slog.Level
	Message string
	Attrs   []any
}

// Relay is the daemon's log of the lines one act writes for it: each line one record of the
// act's Lines. Every relay of an act's lines goes through one, which keeps the bound in one place:
// each line is cut to LineKept (cutValue), its record naming the bytes cut (CutBytesKey); once
// LinesRelayed lines are relayed the rest are dropped; and End, once the act is over, logs one
// warning naming how many were (DroppedLinesKey). Its makers are the acts themselves —
// internal/daemon's PaneAct, and an act the daemon makes in its own process — never their
// callers. Line may be called from more than one goroutine, as an act the daemon makes in its own
// process may log from several.
type Relay struct {
	to Lines

	mu      sync.Mutex
	relayed int
	dropped int
}

// NewRelay is the relay of one act's lines to to.
func NewRelay(to Lines) *Relay {
	to.Attrs = slices.Clip(to.Attrs)
	return &Relay{to: to}
}

// Line relays one line the act wrote, or drops it where LinesRelayed are relayed already. It has
// the shape every act's log takes (workspace.Request.Log).
func (r *Relay) Line(text string) {
	if r.to.Log == nil {
		return
	}
	r.mu.Lock()
	if r.relayed == LinesRelayed {
		r.dropped++
		r.mu.Unlock()
		return
	}
	r.relayed++
	r.mu.Unlock()
	kept, cut := cutValue(text)
	attrs := r.to.Attrs
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	r.to.Log.Log(context.Background(), r.to.Level, r.to.Message+kept, attrs...)
}

// End logs, where the act wrote more than LinesRelayed lines, one warning naming how many were
// dropped, and nothing where none was. The act calls it once it is over.
func (r *Relay) End() {
	r.mu.Lock()
	dropped := r.dropped
	r.mu.Unlock()
	if dropped == 0 {
		return
	}
	r.to.Log.Warn(r.to.Message+"the act logged more lines than the daemon relays of one act, and the rest were dropped",
		append(r.to.Attrs, "relayed_lines", LinesRelayed, DroppedLinesKey, dropped)...)
}

// Entries is where the daemon logs the entries one boot step or act names — an entry a pane left
// where the step reads, a shared clone the credential fix-up rewrote, an entry it passed over —
// as the step's or the act's caller hands it over: a plain logger, and how each record reads.
// Each entry is one record of Log at Level, Message with the entry's own values and then Attrs;
// and where more came than EntriesLogged, one record of Summary with Attrs counts the rest. It
// holds no bound itself: the step or the act names its entries through a StepLog of it
// (NewStepLog), which keeps the bound. An Entries with no Log logs nothing.
type Entries struct {
	Log     *slog.Logger
	Level   slog.Level
	Message string
	Summary string
	Attrs   []any
}

// StepLog is one boot step's or act's log of the entries it names: a line each for the first
// EntriesLogged, each of the entry's values cut to LineKept (CutAttrs), and a count of the rest,
// which End logs in one line. A pane that fills a directory with names adds no more than that to
// a boot's log, however many it made, and the step still passes or renames aside every one of
// them, named or counted. A step logs from one goroutine.
type StepLog struct {
	to      Entries
	named   int
	unnamed int
}

// NewStepLog is the log of one step's entries to to.
func NewStepLog(to Entries) *StepLog {
	to.Attrs = slices.Clip(to.Attrs)
	return &StepLog{to: to}
}

// Line logs one entry, its values given as alternate keys and values, where fewer than
// EntriesLogged are logged already, and counts the entry otherwise.
func (s *StepLog) Line(keysAndValues ...string) {
	if s.named == EntriesLogged {
		s.unnamed++
		return
	}
	s.named++
	if s.to.Log == nil {
		return
	}
	s.to.Log.Log(context.Background(), s.to.Level, s.to.Message, append(CutAttrs(keysAndValues...), s.to.Attrs...)...)
}

// End logs, where the step counted entries it named no line for, its one line with that count
// (UnnamedEntriesKey), and nothing where it named every one. Its caller calls it once the step is
// over.
func (s *StepLog) End() {
	if s.unnamed == 0 || s.to.Log == nil {
		return
	}
	s.to.Log.Log(context.Background(), s.to.Level, s.to.Summary,
		append(s.to.Attrs, "named_entries", s.named, UnnamedEntriesKey, s.unnamed)...)
}
