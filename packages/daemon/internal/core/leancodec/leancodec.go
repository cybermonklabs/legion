// Package leancodec writes and reads the byte encoding that the daemon's pure cores share with their
// Lean copies (internal/core/lean, Cores/Codec.lean, which proves that its reader undoes its
// writer). An int64 is 8 bytes, little-endian two's complement. A bool is one byte, 0 or 1. A count,
// a string's byte length or a list's length, is an unsigned varint (binary.AppendUvarint). A string
// is its count and its UTF-8 bytes; both readers refuse other bytes. A list is its count and its
// elements in order, so nil and empty encode the same. A struct is its fields in declaration order.
// Only tests import this package: it carries a core's values to its Lean copy and back.
package leancodec

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"
)

// Writer appends encodings to its bytes.
type Writer struct {
	buf []byte
}

func (w *Writer) Int64(v int64) {
	w.buf = binary.LittleEndian.AppendUint64(w.buf, uint64(v))
}

func (w *Writer) Bool(b bool) {
	var v byte
	if b {
		v = 1
	}
	w.buf = append(w.buf, v)
}

func (w *Writer) Len(n int) {
	w.buf = binary.AppendUvarint(w.buf, uint64(n))
}

// Nat writes v, a value a Lean copy holds as a Nat, as an unsigned varint, the encoding of a count.
// v is not negative.
func (w *Writer) Nat(v int64) {
	w.buf = binary.AppendUvarint(w.buf, uint64(v))
}

func (w *Writer) String(s string) {
	w.Len(len(s))
	w.buf = append(w.buf, s...)
}

// Bytes is everything written so far.
func (w *Writer) Bytes() []byte {
	return w.buf
}

// List writes xs's count and each element with put.
func List[T any](w *Writer, xs []T, put func(*Writer, T)) {
	w.Len(len(xs))
	for _, x := range xs {
		put(w, x)
	}
}

// Reader reads encodings from the front of its bytes. The first read that fails sets Err, and every
// later read returns a zero value.
type Reader struct {
	buf []byte
	err error
}

func NewReader(b []byte) *Reader {
	return &Reader{buf: b}
}

func (r *Reader) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, args...)
	}
}

// Refuse fails r, where no read failed before, for a value its bytes hold and the caller's reader
// refuses, such as a tag no constructor has.
func (r *Reader) Refuse(format string, args ...any) {
	r.fail(format, args...)
}

func (r *Reader) Int64() int64 {
	if r.err != nil {
		return 0
	}
	if len(r.buf) < 8 {
		r.fail("leancodec: an int64 needs 8 bytes, %d remain", len(r.buf))
		return 0
	}
	v := int64(binary.LittleEndian.Uint64(r.buf))
	r.buf = r.buf[8:]
	return v
}

func (r *Reader) Bool() bool {
	if r.err != nil {
		return false
	}
	if len(r.buf) < 1 {
		r.fail("leancodec: a bool needs 1 byte, none remain")
		return false
	}
	v := r.buf[0]
	if v > 1 {
		r.fail("leancodec: a bool is 0 or 1, not %d", v)
		return false
	}
	r.buf = r.buf[1:]
	return v == 1
}

// Len reads a count. Every element of a list and every byte of a string takes at least one byte, so
// a count above the bytes that remain is refused before anything is allocated for it.
func (r *Reader) Len() int {
	if r.err != nil {
		return 0
	}
	n, size := binary.Uvarint(r.buf)
	if size <= 0 {
		r.fail("leancodec: a count is a varint, and the bytes that remain hold none")
		return 0
	}
	r.buf = r.buf[size:]
	if n > uint64(len(r.buf)) {
		r.fail("leancodec: a count of %d is more than the %d bytes that remain", n, len(r.buf))
		return 0
	}
	return int(n)
}

// Nat reads a value a Lean copy holds as a Nat: an unsigned varint no larger than an int64 holds,
// since the Go core keeps it in one. Unlike a count it is no length, so it is not held to the bytes
// that remain.
func (r *Reader) Nat() int64 {
	if r.err != nil {
		return 0
	}
	n, size := binary.Uvarint(r.buf)
	if size <= 0 {
		r.fail("leancodec: a nat is a varint, and the bytes that remain hold none")
		return 0
	}
	if n > math.MaxInt64 {
		r.fail("leancodec: a nat of %d is more than an int64 holds", n)
		return 0
	}
	r.buf = r.buf[size:]
	return int64(n)
}

// String refuses bytes that are not UTF-8, as the Lean reader does: a Lean String holds only UTF-8.
func (r *Reader) String() string {
	n := r.Len()
	if r.err != nil {
		return ""
	}
	if !utf8.Valid(r.buf[:n]) {
		r.fail("leancodec: a string is UTF-8, and % x is not", r.buf[:n])
		return ""
	}
	s := string(r.buf[:n])
	r.buf = r.buf[n:]
	return s
}

// ReadList reads a count and that many elements with get; a count of 0 reads as nil.
func ReadList[T any](r *Reader, get func(*Reader) T) []T {
	n := r.Len()
	if n == 0 {
		return nil
	}
	xs := make([]T, 0, n)
	for range n {
		xs = append(xs, get(r))
		if r.err != nil {
			return nil
		}
	}
	return xs
}

func (r *Reader) Err() error {
	return r.err
}

// Done is Err, or an error when bytes remain after the last read.
func (r *Reader) Done() error {
	if r.err != nil {
		return r.err
	}
	if len(r.buf) > 0 {
		return fmt.Errorf("leancodec: %d bytes remain after the value", len(r.buf))
	}
	return nil
}

// The marks of Cores/Codec.lean's Mark, which a Lean copy's round trip applies to the value it
// decoded, at place 1: a struct at place p marks its field j (the first is 1) at p+j, a list at place
// p its element k (the first is 0) at p+k. Go marks the value it sent the same way and compares it
// with what came back, so a Go writer and reader that agree with each other but swap two fields,
// reverse a list or reverse a number's bytes still fail the round trip.

func MarkString(place int64, s string) string { return s + "#" + strconv.FormatInt(place, 10) }

func MarkInt64(place, v int64) int64 { return v + place }

func MarkBool(place int64, b bool) bool { return b != (place%2 == 1) }

// MarkList marks xs[k] at place+k.
func MarkList[T any](place int64, xs []T, mark func(int64, T) T) []T {
	if len(xs) == 0 {
		return nil
	}
	out := make([]T, len(xs))
	for k, x := range xs {
		out[k] = mark(place+int64(k), x)
	}
	return out
}
