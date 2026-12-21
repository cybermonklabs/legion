package leancodec

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestWriterBytes(t *testing.T) {
	cases := []struct {
		name  string
		write func(*Writer)
		want  []byte
	}{
		{"int64 -2", func(w *Writer) { w.Int64(-2) }, []byte{0xfe, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
		{"int64 258", func(w *Writer) { w.Int64(258) }, []byte{2, 1, 0, 0, 0, 0, 0, 0}},
		{"bool true", func(w *Writer) { w.Bool(true) }, []byte{1}},
		{"zero values", func(w *Writer) { w.Int64(0); w.Bool(false); w.String("") }, make([]byte, 10)},
		{"count 300", func(w *Writer) { w.Len(300) }, []byte{0xac, 0x02}},
		{"nat 3600000", func(w *Writer) { w.Nat(3_600_000) }, []byte{0x80, 0xdd, 0xdb, 0x01}},
		{"string é", func(w *Writer) { w.String("é") }, []byte{2, 0xc3, 0xa9}},
		{"nil list", func(w *Writer) { List(w, []int64(nil), (*Writer).Int64) }, []byte{0}},
		{"list", func(w *Writer) { List(w, []bool{true, false}, (*Writer).Bool) }, []byte{2, 1, 0}},
	}
	for _, c := range cases {
		var w Writer
		c.write(&w)
		if !bytes.Equal(w.Bytes(), c.want) {
			t.Errorf("%s: wrote % x, want % x", c.name, w.Bytes(), c.want)
		}
	}
}

func TestReaderUndoesWriter(t *testing.T) {
	open := core.Open{Kind: "step", Subject: "T1", Episode: math.MinInt64, Owner: "arch", WorkLimit: core.DeliverBound, Until: 9}
	close := core.Close{Kind: "notice", Subject: strings.Repeat("ü", 200), Episode: math.MaxInt64, Outcome: "delivered"}
	moot := core.Moot{Kind: "step", Subject: "", Episode: -1, By: "task stopped"}
	var w Writer
	PutOpen(&w, open)
	PutClose(&w, close)
	PutMoot(&w, moot)
	List(&w, []string{"a", "", "日本"}, (*Writer).String)
	w.Bool(true)
	w.Nat(math.MaxInt64)
	r := NewReader(w.Bytes())
	if got := GetOpen(r); got != open {
		t.Errorf("Open: read %+v, wrote %+v", got, open)
	}
	if got := GetClose(r); got != close {
		t.Errorf("Close: read %+v, wrote %+v", got, close)
	}
	if got := GetMoot(r); got != moot {
		t.Errorf("Moot: read %+v, wrote %+v", got, moot)
	}
	if got := ReadList(r, (*Reader).String); len(got) != 3 || got[0] != "a" || got[1] != "" || got[2] != "日本" {
		t.Errorf("list: read %q", got)
	}
	if !r.Bool() {
		t.Error("bool: read false, wrote true")
	}
	if got := r.Nat(); got != math.MaxInt64 {
		t.Errorf("nat: read %d, wrote %d", got, int64(math.MaxInt64))
	}
	if err := r.Done(); err != nil {
		t.Error(err)
	}
}

func TestReaderRefuses(t *testing.T) {
	cases := []struct {
		name  string
		bytes []byte
		read  func(*Reader)
		want  string
	}{
		{"a bool of 2", []byte{2}, func(r *Reader) { _ = r.Bool() }, "a bool is 0 or 1"},
		{"a short int64", []byte{1, 2, 3}, func(r *Reader) { _ = r.Int64() }, "needs 8 bytes"},
		{"a count past the end", []byte{5, 'a'}, func(r *Reader) { _ = r.String() }, "more than the 1 bytes"},
		{"no count", []byte{0x80}, func(r *Reader) { _ = r.Len() }, "hold none"},
		{"bytes after the value", []byte{1, 9}, func(r *Reader) { _ = r.Bool() }, "1 bytes remain"},
		{"a string that is not UTF-8", []byte{1, 0xff}, func(r *Reader) { _ = r.String() }, "is not"},
		{"a nat above an int64", []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}, func(r *Reader) { _ = r.Nat() }, "more than an int64 holds"},
		{"no nat", []byte{0x80}, func(r *Reader) { _ = r.Nat() }, "hold none"},
	}
	for _, c := range cases {
		r := NewReader(c.bytes)
		c.read(r)
		if err := r.Done(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error saying %q", c.name, err, c.want)
		}
	}
}
