package raw

import (
	"fmt"
	"reflect"
	"time"
)

// observationKey is the attribute a daemon line names its observation by: one committed read,
// pass or decision. The daemon commits the id with the observation and writes the line after the
// commit, so a stop between the two writes the line again at the next start, under the same id,
// message and meaning, with only its own write time later.
const observationKey = "observation"

// observingMsgs is each msg whose line names its observation in observationKey. Another line's
// attribute of that name, such as the one `wake: could not stamp a resume` writes, is no id.
var observingMsgs = map[string]bool{
	"workflow: GitHub's merge state of a pull request was read": true,
	passMovedSlotsMsg: true,
	"workflow: the conflict rule was evaluated":                true,
	"workflow: the conflict state at a phase entry":            true,
	"admission: a delivery rank decision was taken":            true,
	"admission: the delivery rank is unread":                   true,
	"admission: the delivery rank state at the daemon's start": true,
}

// Observations is the first line of each observation a reading has read, by its id: a reader
// counts one observation per id, and a line with no id as one of its own. The zero value holds
// none.
type Observations struct {
	first map[string]observedLine
}

// observedLine is the first line of one observation: where it stands, and the line as read.
type observedLine struct {
	file   string
	lineNo int
	line   LogLine
}

// Repeats is where the first line of line's observation stands ("<file> line <n>") where line,
// the line at lineNo of file, is a later line of it, which no reader may read again; it is ""
// where line is the first line of its id or carries none. A reading hands it lines in the order
// the daemon wrote them, the earliest-written line of an observation first: collect sorts what
// it gathered so and writes the carries and the log so. A later line has the first line's id,
// message and meaning, whatever its own write time. The first line read again from another file,
// at its own write time, is that same native line held by two carries, and no later line. An id
// on two messages or two meanings is refused, and so is a line written before the first line read
// of its id, which breaks that order. Each refusal names both lines.
func (o *Observations) Repeats(file string, lineNo int, line LogLine) (string, error) {
	head := line.Head()
	if head.Observation == "" {
		return "", nil
	}
	first, seen := o.first[head.Observation]
	if !seen {
		if o.first == nil {
			o.first = make(map[string]observedLine)
		}
		o.first[head.Observation] = observedLine{file: file, lineNo: lineNo, line: line}
		return "", nil
	}
	held := first.line.Head()
	if head.Msg != held.Msg || !reflect.DeepEqual(unwritten(line), unwritten(first.line)) {
		what := "two meanings"
		if head.Msg != held.Msg {
			what = "two messages"
		}
		return "", fmt.Errorf("the observation %s has %s: the %q line at %s of %s line %d and the %q line at %s of %s line %d",
			head.Observation, what, held.Msg, held.Time.Format(time.RFC3339Nano), first.file, first.lineNo,
			head.Msg, head.Time.Format(time.RFC3339Nano), file, lineNo)
	}
	if head.Time.Equal(held.Time) && file != first.file {
		return "", nil
	}
	if head.Time.Before(held.Time) {
		return "", fmt.Errorf("the observation %s is read out of the order the daemon wrote it: its %q line at %s of %s line %d "+
			"is read after the line at %s of %s line %d", head.Observation, head.Msg, head.Time.Format(time.RFC3339Nano), file, lineNo,
			held.Time.Format(time.RFC3339Nano), first.file, first.lineNo)
	}
	return fmt.Sprintf("%s line %d", first.file, first.lineNo), nil
}

// unwritten is what line says: line with its own write time zero.
func unwritten(line LogLine) any {
	copied := reflect.New(reflect.TypeOf(line)).Elem()
	copied.Set(reflect.ValueOf(line))
	copied.FieldByName("LineHead").FieldByName("Time").SetZero()
	return copied.Interface()
}
