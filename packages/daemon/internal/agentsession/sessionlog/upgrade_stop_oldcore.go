package sessionlog

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf8"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// Frozen layouts 0 and 1 from 19a272fdaeb9. The numeric limits belong to the
// old writer, not to the enums that the running driver happens to support.
func transcodeLegacyCore(version int, state []byte) ([]byte, error) {
	if version < 0 || version > 1 {
		return nil, fmt.Errorf("unexpected legacy core_state version %d", version)
	}
	if len(state) == 0 {
		return core.EncodeState(core.State{}), nil
	}
	r := oldCoreReader{buf: state}
	s := core.State{
		Seq: r.int64(), Parent: r.string(), Turn: r.int64(), Phase: core.Phase(r.enum(3)),
		Code: core.TurnCode(r.enum(11)), EndedBy: core.CallID(r.string()), Step: r.int64(), Calling: r.bool(),
		Cancel: core.CancelState(r.enum(2)), Started: r.ints(), Taken: r.ints(), Joined: r.ints(), Waiting: r.ints(),
	}
	if n := r.count(); n > 0 {
		s.Calls = make([]core.Call, n)
		for i := range s.Calls {
			s.Calls[i] = core.Call{ID: core.CallID(r.string()), Placement: core.Placement(r.enum(1)), Turn: r.int64(),
				Status: core.CallStatus(r.enum(4)), Opened: r.int64(), Closed: r.int64(), EndsTurn: r.bool()}
		}
	}
	s.Floor, s.Compacting, s.Method, s.CoversTo = r.int64(), r.bool(), r.string(), r.int64()
	r.enum(4) // Old session lifecycle has no equivalent in a continuable session.
	endCode := r.enum(11)
	s.Lost = r.bool()
	if version == 1 {
		s.Shown = r.int64()
	}
	if s.Code == 2 || endCode == 2 {
		r.fail(errors.New("reserved legacy turn code 2"))
	}
	if r.err == nil && len(r.buf) > 0 {
		r.fail(fmt.Errorf("%d bytes remain after the fields of layout %d", len(r.buf), version))
	}
	if r.err != nil {
		return nil, fmt.Errorf("decode legacy core_state: %w", r.err)
	}
	if s.Code == 8 { // The old "closed" code is now reserved.
		s.Code = core.CodeCancelled
	}
	return core.EncodeState(s), nil
}

type oldCoreReader struct {
	buf []byte
	err error
}

func (r *oldCoreReader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
	r.buf = nil
}

func (r *oldCoreReader) int64() int64 {
	if len(r.buf) < 8 {
		r.fail(errors.New("an int64 needs 8 bytes"))
		return 0
	}
	v := int64(binary.LittleEndian.Uint64(r.buf))
	r.buf = r.buf[8:]
	return v
}

func (r *oldCoreReader) bool() bool {
	if len(r.buf) == 0 || r.buf[0] > 1 {
		r.fail(errors.New("a bool is one byte, 0 or 1"))
		return false
	}
	v := r.buf[0] == 1
	r.buf = r.buf[1:]
	return v
}

func (r *oldCoreReader) count() int {
	n, size := binary.Uvarint(r.buf)
	if size <= 0 {
		r.fail(errors.New("a count is a varint"))
		return 0
	}
	r.buf = r.buf[size:]
	if n > uint64(len(r.buf)) {
		r.fail(fmt.Errorf("a length of %d is more than the %d bytes that remain", n, len(r.buf)))
		return 0
	}
	return int(n)
}

func (r *oldCoreReader) enum(last uint64) uint64 {
	v := r.int64()
	if v < 0 || uint64(v) > last {
		r.fail(fmt.Errorf("the value %d is no value of an enum whose last is %d", v, last))
		return 0
	}
	return uint64(v)
}

func (r *oldCoreReader) string() string {
	n := r.count()
	if !utf8.Valid(r.buf[:n]) {
		r.fail(errors.New("a string is UTF-8"))
		return ""
	}
	s := string(r.buf[:n])
	r.buf = r.buf[n:]
	return s
}

func (r *oldCoreReader) ints() []int64 {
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
