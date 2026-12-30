package leancodec

import (
	"bytes"
	"math"
	"strings"
	"testing"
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
	ints := []int64{math.MinInt64, math.MaxInt64, -1}
	text := strings.Repeat("ü", 200)
	var w Writer
	for _, value := range ints {
		w.Int64(value)
	}
	w.String(text)
	List(&w, []string{"a", "", "日本"}, (*Writer).String)
	w.Bool(true)
	r := NewReader(w.Bytes())
	for _, want := range ints {
		if got := r.Int64(); got != want {
			t.Errorf("int64: read %d, wrote %d", got, want)
		}
	}
	if got := r.String(); got != text {
		t.Errorf("string: read %q, wrote %q", got, text)
	}
	if got := ReadList(r, (*Reader).String); len(got) != 3 || got[0] != "a" || got[1] != "" || got[2] != "日本" {
		t.Errorf("list: read %q", got)
	}
	if !r.Bool() {
		t.Error("bool: read false, wrote true")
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
	}
	for _, c := range cases {
		r := NewReader(c.bytes)
		c.read(r)
		if err := r.Done(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error saying %q", c.name, err, c.want)
		}
	}
}
