package agentsession

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf8"
)

// StateVersion is the core_state layout EncodeState writes, which a checkpoint records beside the
// bytes (event.Checkpoint's core_state_version). Layout 0 is the first: a checkpoint that records no
// layout holds it. A change to the layout (a field added, removed or moved) raises StateVersion, and
// Init keeps reading every earlier layout, so a driver of the new release resumes every session an
// earlier one checkpointed. A value added at the end of an enum needs no new layout: no earlier state
// holds it, and an earlier reader refuses it by the enum's bound.
//
// Layout 1 adds Shown after Lost. A layout-0 state reads Shown as 0, which only holds compaction
// back until the session's next answered reply.
//
// Layout 2 replaces the session's end state and end code after CoversTo with Stops, Awaiting, Held,
// AwaitingEvidence, Asking and EvidenceRound. A state of layout 0 or 1 reads them as empty and
// drops its end state, so a session that an earlier release ended continues.
const StateVersion = 2

// EncodeState writes a checkpoint's core_state in layout StateVersion, the format the Lean copy
// reads: an int64 as 8 bytes little-endian, a bool as one byte, a length as an unsigned varint, a
// string as its length and UTF-8 bytes, a list as its length and elements, a struct as its fields in
// declaration order, and an enum as its value in an int64.
// Every string must be UTF-8, or Init refuses the state.
func EncodeState(s State) []byte {
	var w writer
	w.int64(s.Seq)
	w.string(s.Parent)
	w.int64(s.Turn)
	w.int64(int64(s.Phase))
	w.int64(int64(s.Code))
	w.string(string(s.EndedBy))
	w.int64(s.Step)
	w.bool(s.Calling)
	w.int64(int64(s.Cancel))
	w.ints(s.Started)
	w.ints(s.Taken)
	w.ints(s.Joined)
	w.ints(s.Waiting)
	w.count(len(s.Calls))
	for _, c := range s.Calls {
		w.string(string(c.ID))
		w.int64(int64(c.Placement))
		w.int64(c.Turn)
		w.int64(int64(c.Status))
		w.int64(c.Opened)
		w.int64(c.Closed)
		w.bool(c.EndsTurn)
	}
	w.int64(s.Floor)
	w.bool(s.Compacting)
	w.string(s.Method)
	w.int64(s.CoversTo)
	w.count(len(s.Stops))
	for _, stop := range s.Stops {
		w.int64(stop.Seq)
		w.bool(stop.Asked)
		w.bool(stop.Completing)
		w.ints(stop.Settled)
	}
	w.count(len(s.Awaiting))
	for _, a := range s.Awaiting {
		w.string(a.Child)
		w.int64(a.Request)
	}
	w.count(len(s.Held))
	for _, o := range s.Held {
		w.string(o)
	}
	w.count(len(s.AwaitingEvidence))
	for _, ev := range s.AwaitingEvidence {
		w.string(ev.Incarnation.Executor)
		w.string(ev.Incarnation.ID)
		w.int64(ev.LastStarted)
		w.int64(ev.Covered)
		w.bool(ev.Lost)
	}
	w.int64(s.Asking)
	w.int64(s.EvidenceRound)
	w.bool(s.Lost)
	w.int64(s.Shown)
	return w.buf
}

// Init decodes a checkpoint's core_state written in layout version; an empty one is a new session.
// A field that a later layout added reads as its zero value from an earlier layout. Init refuses a
// layout newer than StateVersion, which a later release wrote, rather than read the part it knows
// and drop the rest. A state holds exactly its layout's fields: bytes after them are refused, since
// no layout writes them.
func Init(version int, state []byte) (State, error) {
	switch {
	case version > StateVersion:
		return State{}, fmt.Errorf("agentsession: core_state: layout %d is newer than this release reads (0 to %d): a later release wrote it", version, StateVersion)
	case version < 0:
		return State{}, fmt.Errorf("agentsession: core_state: layout %d is no layout", version)
	}
	if len(state) == 0 {
		return State{}, nil
	}
	r := reader{buf: state}
	s := State{
		Seq:     r.int64(),
		Parent:  r.string(),
		Turn:    r.int64(),
		Phase:   Phase(r.enum(uint64(Ending))),
		Code:    TurnCode(r.enum(uint64(CodeHistoryRefused))),
		EndedBy: CallID(r.string()),
		Step:    r.int64(),
		Calling: r.bool(),
		Cancel:  CancelState(r.enum(uint64(Cancelled))),
		Started: r.ints(),
		Taken:   r.ints(),
		Joined:  r.ints(),
		Waiting: r.ints(),
	}
	if n := r.count(); n > 0 {
		s.Calls = make([]Call, n)
		for i := range s.Calls {
			s.Calls[i] = Call{ID: CallID(r.string()), Placement: Placement(r.enum(uint64(PlaceDriver))), Turn: r.int64(),
				Status: CallStatus(r.enum(uint64(Done))), Opened: r.int64(), Closed: r.int64(), EndsTurn: r.bool()}
		}
	}
	s.Floor = r.int64()
	s.Compacting = r.bool()
	s.Method = r.string()
	s.CoversTo = r.int64()
	if version < 2 {
		// The end state (open to closed) and end code of layouts 0 and 1, which no state holds now.
		r.enum(4)
		if code := TurnCode(r.enum(uint64(CodeHistoryRefused))); code == reservedTurnCode {
			r.fail(fmt.Errorf("reserved turn code %d", code))
		}
	} else {
		if n := r.count(); n > 0 {
			s.Stops = make([]Stop, n)
			for i := range s.Stops {
				s.Stops[i] = Stop{Seq: r.int64(), Asked: r.bool(), Completing: r.bool(), Settled: r.ints()}
			}
		}
		if n := r.count(); n > 0 {
			s.Awaiting = make([]ChildAsk, n)
			for i := range s.Awaiting {
				s.Awaiting[i] = ChildAsk{Child: r.string(), Request: r.int64()}
			}
		}
		if n := r.count(); n > 0 {
			s.Held = make([]string, n)
			for i := range s.Held {
				s.Held[i] = r.string()
			}
		}
		if n := r.count(); n > 0 {
			s.AwaitingEvidence = make([]EvidenceWait, n)
			for i := range s.AwaitingEvidence {
				s.AwaitingEvidence[i] = EvidenceWait{Incarnation: Incarnation{Executor: r.string(), ID: r.string()},
					LastStarted: r.int64(), Covered: r.int64(), Lost: r.bool()}
			}
		}
		s.Asking = r.int64()
		s.EvidenceRound = r.int64()
	}
	s.Lost = r.bool()
	if version >= 1 {
		s.Shown = r.int64()
	}
	if s.Code == reservedTurnCode || s.Code == reservedClosedCode {
		r.fail(fmt.Errorf("reserved turn code %d", s.Code))
	}
	if r.err == nil && len(r.buf) > 0 {
		r.err = fmt.Errorf("%d bytes remain after the fields of layout %d", len(r.buf), version)
	}
	if r.err != nil {
		return State{}, fmt.Errorf("agentsession: core_state: %w", r.err)
	}
	return s, nil
}

type writer struct{ buf []byte }

func (w *writer) int64(v int64) { w.buf = binary.LittleEndian.AppendUint64(w.buf, uint64(v)) }

func (w *writer) bool(b bool) {
	if b {
		w.buf = append(w.buf, 1)
	} else {
		w.buf = append(w.buf, 0)
	}
}

func (w *writer) count(n int) { w.buf = binary.AppendUvarint(w.buf, uint64(n)) }

func (w *writer) string(s string) {
	w.count(len(s))
	w.buf = append(w.buf, s...)
}

func (w *writer) ints(xs []int64) {
	w.count(len(xs))
	for _, x := range xs {
		w.int64(x)
	}
}

type reader struct {
	buf []byte
	err error
}

func (r *reader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
	r.buf = nil
}

func (r *reader) int64() int64 {
	if len(r.buf) < 8 {
		r.fail(errors.New("an int64 needs 8 bytes"))
		return 0
	}
	v := int64(binary.LittleEndian.Uint64(r.buf))
	r.buf = r.buf[8:]
	return v
}

func (r *reader) bool() bool {
	if len(r.buf) < 1 || r.buf[0] > 1 {
		r.fail(errors.New("a bool is one byte, 0 or 1"))
		return false
	}
	v := r.buf[0] == 1
	r.buf = r.buf[1:]
	return v
}

func (r *reader) varint() uint64 {
	n, size := binary.Uvarint(r.buf)
	if size <= 0 {
		r.fail(errors.New("a count is a varint"))
		return 0
	}
	r.buf = r.buf[size:]
	return n
}

func (r *reader) count() int {
	n := r.varint()
	if n > uint64(len(r.buf)) {
		r.fail(fmt.Errorf("a length of %d is more than the %d bytes that remain", n, len(r.buf)))
		return 0
	}
	return int(n)
}

func (r *reader) enum(last uint64) uint64 {
	v := r.int64()
	if v < 0 || uint64(v) > last {
		r.fail(fmt.Errorf("the value %d is no value of an enum whose last is %d", v, last))
		return 0
	}
	return uint64(v)
}

func (r *reader) string() string {
	n := r.count()
	if !utf8.Valid(r.buf[:n]) {
		r.fail(errors.New("a string is UTF-8"))
		return ""
	}
	s := string(r.buf[:n])
	r.buf = r.buf[n:]
	return s
}

func (r *reader) ints() []int64 {
	n := r.count()
	if n == 0 {
		return nil
	}
	xs := make([]int64, n)
	for i := range xs {
		xs[i] = r.int64()
	}
	return xs
}
