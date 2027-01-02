package wirekit

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/binary"
	"hash/crc32"
	"io"

	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	CompressedEncoding  = "gzip"
	CompressibleMinimum = 1024
)

func AcceptsEncoding(header, coding string) bool {
	if header == "" {
		return false
	}
	wildcard := false
	for rest := header; rest != ""; {
		var field string
		field, rest, _ = strings.Cut(rest, ",")
		name, parameters, _ := strings.Cut(field, ";")
		name = strings.TrimSpace(name)
		switch {
		case strings.EqualFold(name, coding):
			return !refusedWeight(parameters)
		case name == "*":
			wildcard = !refusedWeight(parameters)
		}
	}
	return wildcard
}

func refusedWeight(parameters string) bool {
	for rest := parameters; rest != ""; {
		var parameter string
		parameter, rest, _ = strings.Cut(rest, ";")
		name, value, found := strings.Cut(parameter, "=")
		if !found || !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		weight, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return err == nil && weight <= 0
	}
	return false
}

const AnswerCompressionLevel = gzip.BestSpeed

var gzipWriters = sync.Pool{New: func() any {
	writer, _ := gzip.NewWriterLevel(io.Discard, AnswerCompressionLevel)
	return writer
}}

func AcquireGzip(w io.Writer) *gzip.Writer {
	writer := gzipWriters.Get().(*gzip.Writer)
	writer.Reset(w)
	return writer
}

func ReleaseGzip(writer *gzip.Writer) {
	writer.Reset(io.Discard)
	gzipWriters.Put(writer)
}

var deflaters = sync.Pool{New: func() any {
	writer, _ := flate.NewWriter(io.Discard, AnswerCompressionLevel)
	return writer
}}

// AcquireDeflater gives a writer that compresses one part of a gzip member to w. A part ends with the
// writer's Flush, at a whole byte, so that another one can follow it, and the member's last with its
// Close. ReleaseDeflater takes the writer back.
func AcquireDeflater(w io.Writer) *flate.Writer {
	writer := deflaters.Get().(*flate.Writer)
	writer.Reset(w)
	return writer
}

func ReleaseDeflater(writer *flate.Writer) {
	writer.Reset(io.Discard)
	deflaters.Put(writer)
}

// GzipHeader starts each gzip member that is joined from parts.
var GzipHeader = func() []byte {
	var member bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&member, AnswerCompressionLevel)
	_ = writer.Close()
	return member.Bytes()[:10]
}()

// GzipTrailer ends a gzip member whose text has this checksum and size.
func GzipTrailer(checksum, size uint32) []byte {
	return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(make([]byte, 0, 8), checksum), size)
}

// GzipMember writes one gzip member from parts that AcquireDeflater's writers compressed, in their
// order, so that several goroutines can compress one answer. A browser reads the first member of an
// answer alone.
type GzipMember struct {
	checksum, size uint32
	begun          bool
}

// WritePart writes the next part to w: text, and deflated, what it was compressed to. The last part
// closes the member.
func (m *GzipMember) WritePart(w io.Writer, text, deflated []byte, last bool) error {
	if !m.begun {
		m.begun = true
		if _, err := w.Write(GzipHeader); err != nil {
			return err
		}
	}
	m.checksum = crc32.Update(m.checksum, crc32.IEEETable, text)
	m.size += uint32(len(text))
	if _, err := w.Write(deflated); err != nil || !last {
		return err
	}
	_, err := w.Write(GzipTrailer(m.checksum, m.size))
	return err
}

func AnswerNamesNoType(header http.Header, status int) bool {
	if status == http.StatusNoContent || status == http.StatusNotModified {
		return false
	}
	return header.Get("Content-Type") == ""
}

type WriteOnly struct{ io.Writer }
