package paneuser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"unicode/utf8"
)

// How much of a pane's doing the daemon logs. A helper runs as the pane user, so any process of
// that user's may write lines on its output (/proc/<the helper's pid>/fd/1), as many and as long
// as it likes up to the switch's own bound on one line (lineBound); and a pane names every entry
// it leaves in a directory that user writes, which a boot step reads and logs. So the daemon logs
// a bounded part of each: every line and every value a pane chose cut to LineKept, an act's lines
// relayed up to LinesRelayed, a boot step's entries named up to EntriesLogged. What it leaves out
// it says, on the record itself or in one line once the act or the step is over, so nothing is
// dropped in silence. An error a helper answers, or a refusal a pane's shim answers on the worker
// stream, keeps at most LineKept bytes where the daemon reads it, its first and its last half of
// that bound, and says itself what it left out between them (CutText), so every log line, error
// and record that carries it is bounded too.
const (
	// LineKept is how many bytes of one line a pane wrote the daemon logs: a line a helper
	// relayed (Relay), each path or reason a helper or a pane chose that a record carries (Cut),
	// and each error a helper or a pane's shim answered, its first and its last half of the bound
	// (CutText). The lines an act relays name a few paths and, at the most, a failed git's
	// standard error joined onto one line, a few hundred bytes; 4 KiB holds those whole, as the
	// switch keeps 4 KiB of a helper's standard error (stderrKept), while a line a pane fills to
	// the switch's 4 MiB bound reaches the log at a thousandth of that.
	LineKept = 4 << 10
	// LinesRelayed is how many lines of one act the daemon relays (Relay). A provision logs a
	// line for each transfer it tries again, each stale lock it removes and each cache object it
	// reads, and the boot gate one for each failure it waits out and one when it passes: a few
	// to a few dozen. A hundred holds those, and bounds what one act adds to the log at
	// LinesRelayed lines of LineKept bytes, 400 KiB.
	LinesRelayed = 100
	// EntriesLogged is how many entries a pane left one boot step names with a line each
	// (StepLog). An operator reads the first few to learn what a pane left and where, and the
	// count of the rest says how many more there are to remove; a state directory no pane has
	// written in holds none.
	EntriesLogged = 10
)

// The attributes of a record that left out part of what a pane wrote, which say how much.
const (
	// CutBytesKey is how many bytes were cut from a record's line or its values (Cut).
	CutBytesKey = "cut_bytes"
	// DroppedLinesKey is how many lines of an act the relay dropped (Relay.End).
	DroppedLinesKey = "dropped_lines"
	// UnnamedEntriesKey is how many entries a step went past with no line of their own
	// (StepLog.End).
	UnnamedEntriesKey = "unnamed_entries"
)

// Cut is s as the daemon logs a line or a value a pane wrote: its first LineKept bytes, ended at
// the start of the character the bound falls inside, so text of valid UTF-8 stays valid, and how
// many bytes it cut, 0 where s is within the bound.
func Cut(s string) (string, int) {
	if len(s) <= LineKept {
		return s, 0
	}
	end := LineKept
	for back := 0; back < utf8.UTFMax-1 && !utf8.RuneStart(s[end]); back++ {
		end--
	}
	return s[:end], len(s) - end
}

// CutAttrs is the attributes of a record that carries values a helper or a pane chose — a path,
// a reason, an error that quotes either — given as alternate keys and values: each value cut
// (Cut), and, where any was, CutBytesKey with the bytes cut from them all.
func CutAttrs(keysAndValues ...string) []any {
	attrs := make([]any, 0, len(keysAndValues)+2)
	cut := 0
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		kept, n := Cut(keysAndValues[i+1])
		attrs = append(attrs, keysAndValues[i], kept)
		cut += n
	}
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	return attrs
}

// cutMark stands between the two ends of a text CutText cut, naming the bytes it left out there,
// as CutBytesKey names them on a record: the text carries its own count into every log line,
// error and record that reads it.
const cutMark = " [%d bytes cut] "

// CutText is text a process of the pane user wrote — the error a helper's act answered, a refusal
// a pane's shim answered on the worker stream, or an error that quotes either — as the daemon
// reads it into an error, or into the words of one. Text within LineKept is that text whole.
// Longer text keeps both its ends: its first LineKept/2 bytes, ended at the start of the character
// the half falls inside, and its last LineKept/2 bytes, begun at the next character's start, so
// text of valid UTF-8 stays valid, with how many bytes it left out between them (cutMark). Both
// ends are kept because an error says what failed at its start and what to do at its end: the
// note workspace.RunCommand adds to a failed command, after jj's standard error, which a shim's
// own cut keeps as well (shimwire.CutAnswerError). Each place that reads such text into an error,
// or into the words of one, goes through it, so no log line, error wrap or store write reads more
// of what a pane wrote than LineKept bytes.
func CutText(text string) string {
	if len(text) <= LineKept {
		return text
	}
	head := LineKept / 2
	for back := 0; back < utf8.UTFMax-1 && !utf8.RuneStart(text[head]); back++ {
		head--
	}
	tail := len(text) - LineKept/2
	for ahead := 0; ahead < utf8.UTFMax-1 && !utf8.RuneStart(text[tail]); ahead++ {
		tail++
	}
	return fmt.Sprintf("%s"+cutMark+"%s", text[:head], tail-head, text[tail:])
}

// CutError is the error the daemon builds of text a process of the pane user wrote: its message
// is that text as CutText keeps it.
func CutError(text string) error {
	return errors.New(CutText(text))
}

// Relay is the daemon's log of the lines one act writes for it (LineLog): each line one record of
// the caller's, its message followed by the line, at its level, with its attributes. Every relay
// of an act's lines goes through one, which keeps the bound in one place: each line is cut to
// LineKept, its record naming the bytes cut (CutBytesKey); once LinesRelayed lines are relayed
// the rest are dropped; and End, once the act is over, logs one warning naming how many were
// (DroppedLinesKey). Line may be called from more than one goroutine, as an act the daemon makes
// in its own process may log from several.
type Relay struct {
	log     *slog.Logger
	level   slog.Level
	message string
	attrs   []any

	mu      sync.Mutex
	relayed int
	dropped int
}

// NewRelay is the relay of one act's lines, each logged to log at level as message followed by
// the line, with attrs.
func NewRelay(log *slog.Logger, level slog.Level, message string, attrs ...any) *Relay {
	return &Relay{log: log, level: level, message: message, attrs: slices.Clip(attrs)}
}

// Line relays one line the act wrote, or drops it where LinesRelayed are relayed already. It has
// the shape every act's log takes (workspace.Request.Log, internal/daemon's PaneAnswers.Log).
func (r *Relay) Line(text string) {
	r.mu.Lock()
	if r.relayed == LinesRelayed {
		r.dropped++
		r.mu.Unlock()
		return
	}
	r.relayed++
	r.mu.Unlock()
	kept, cut := Cut(text)
	attrs := r.attrs
	if cut > 0 {
		attrs = append(attrs, CutBytesKey, cut)
	}
	r.log.Log(context.Background(), r.level, r.message+kept, attrs...)
}

// End logs, where the act wrote more than LinesRelayed lines, one warning naming how many were
// dropped, and nothing where none was. Its caller calls it once the act is over.
func (r *Relay) End() {
	r.mu.Lock()
	dropped := r.dropped
	r.mu.Unlock()
	if dropped == 0 {
		return
	}
	r.log.Warn(r.message+"the act logged more lines than the daemon relays of one act, and the rest were dropped",
		append(r.attrs, "relayed_lines", LinesRelayed, DroppedLinesKey, dropped)...)
}

// StepLog is one boot step's log of the entries a pane left where the step reads: a line each for
// the first EntriesLogged, and a count of the rest, which End logs in one line. A pane that fills
// a directory with names adds no more than that to a boot's log, however many it made, and the
// step still passes or renames aside every one of them, named or counted. A step logs from one
// goroutine.
type StepLog struct {
	log     *slog.Logger
	level   slog.Level
	summary string
	attrs   []any
	named   int
	unnamed int
}

// NewStepLog is the log of one step's entries, each line at level, and End's line, summary with
// attrs.
func NewStepLog(log *slog.Logger, level slog.Level, summary string, attrs ...any) *StepLog {
	return &StepLog{log: log, level: level, summary: summary, attrs: slices.Clip(attrs)}
}

// Line logs one entry's line, message with attrs, where fewer than EntriesLogged are logged
// already, and counts the entry otherwise.
func (s *StepLog) Line(message string, attrs ...any) {
	if s.named == EntriesLogged {
		s.unnamed++
		return
	}
	s.named++
	s.log.Log(context.Background(), s.level, message, attrs...)
}

// End logs, where the step counted entries it named no line for, its one line with that count
// (UnnamedEntriesKey), and nothing where it named every one. Its caller calls it once the step is
// over.
func (s *StepLog) End() {
	if s.unnamed == 0 {
		return
	}
	s.log.Log(context.Background(), s.level, s.summary,
		append(s.attrs, "named_entries", s.named, UnnamedEntriesKey, s.unnamed)...)
}
