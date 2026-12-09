package api

// The specs whose task items the issue read and the issue listing at a cut count (tasksAtTheCut):
// the rows one read at the cut answers, taken out of that read's transaction before any of them is
// counted, in memory up to a bound and past it in a temporary file, so no transaction stays open
// while their markdown is parsed and no listing holds all of its specs in memory at once.

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// cutSpecsBufferBytes is the most bytes of keys and markdown a read at a cut holds in memory
// (cutSpecs.add): the most one document holds (pmdoc.MaxDocumentBytes). The first spec is held
// whatever its size, as the read holds it to scan it, so a read of one issue, or of specs that
// total at most this, writes nothing to disk; a read of more holds at most this in memory and
// counts the rest one at a time from its spool.
const cutSpecsBufferBytes = pmdoc.MaxDocumentBytes

// cutSpecsBufferLimit, while a test sets it, is the bound in place of cutSpecsBufferBytes, so a
// test spools specs of a few bytes. The server leaves it zero.
var cutSpecsBufferLimit int

// cutSpecsBuffer is the bound a read at a cut holds its specs in memory within:
// cutSpecsBufferBytes, or the bound a test set (cutSpecsBufferLimit).
func cutSpecsBuffer() int {
	if cutSpecsBufferLimit != 0 {
		return cutSpecsBufferLimit
	}
	return cutSpecsBufferBytes
}

// cutSpecsSpoolPattern names the temporary file, in os.TempDir, that a read at a cut spools its
// specs past the bound to (os.CreateTemp).
const cutSpecsSpoolPattern = "dispatch-specs-at-cut-*"

// cutSpecsSpoolBuffer is the buffer a spool is written and read back through, so a spec of a few
// bytes costs the file no system call of its own.
const cutSpecsSpoolBuffer = 64 << 10

// cutSpec is one issue's key and its spec's markdown at the cut.
type cutSpec struct{ key, markdown string }

// cutSpecs is the specs one read at a cut answered (readSpecsAtTheCut), in the order it answered
// them: those it read first in memory (held) while they total at most cutSpecsBuffer, and every
// one after them in a temporary file (spool), each as its key's length as a uvarint, the key, its
// markdown's length as a uvarint and the markdown. spooled is how many the file holds and size its
// length in bytes. remove closes the file and removes it.
type cutSpecs struct {
	held      []cutSpec
	heldBytes int
	spool     *os.File
	writer    *bufio.Writer
	spooled   int
	size      int64
}

// readSpecsAtTheCut is the specs tasksAtTheCutStatement answers for keys at the cut ctx carries,
// read through their last row, so the read's own transaction (store.Pool's queryAtCut) has ended
// when it returns and no spec is counted inside it. A read that fails, ctx's end included,
// removes what it spooled before it returns.
func (s *server) readSpecsAtTheCut(ctx context.Context, keys []string) (*cutSpecs, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, tasksAtTheCutStatement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the primary documents' versions at the cut: %w", err)
	}
	defer rows.Close()
	specs := &cutSpecs{}
	kept := false
	defer func() {
		if !kept {
			specs.remove()
		}
	}()
	for rows.Next() {
		var key string
		var markdown pgtype.DriverBytes
		if err := rows.Scan(&key, &markdown); err != nil {
			return nil, err
		}
		if err := specs.add(key, markdown); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := specs.flush(); err != nil {
		return nil, err
	}
	kept = true
	return specs, nil
}

// add holds key's spec, whose markdown is the read's own buffer (pgtype.DriverBytes), good until
// the read's next row. It holds it in memory, as a string of its own, when no spec is spooled yet
// and either none is held or the held ones total at most the bound with it; otherwise it writes it
// to the spool from that buffer, making the spool for the first spec it spools.
func (s *cutSpecs) add(key string, markdown []byte) error {
	bytes := len(key) + len(markdown)
	if s.spool == nil && (len(s.held) == 0 || s.heldBytes+bytes <= cutSpecsBuffer()) {
		s.held = append(s.held, cutSpec{key: key, markdown: string(markdown)})
		s.heldBytes += bytes
		return nil
	}
	if s.spool == nil {
		file, err := os.CreateTemp("", cutSpecsSpoolPattern)
		if err != nil {
			return fmt.Errorf("make the spool of the specs at the cut: %w", err)
		}
		s.spool, s.writer = file, bufio.NewWriterSize(file, cutSpecsSpoolBuffer)
	}
	var keyLength, markdownLength [binary.MaxVarintLen64]byte
	k := binary.PutUvarint(keyLength[:], uint64(len(key)))
	m := binary.PutUvarint(markdownLength[:], uint64(len(markdown)))
	_, _ = s.writer.Write(keyLength[:k])
	_, _ = s.writer.WriteString(key)
	_, _ = s.writer.Write(markdownLength[:m])
	// A bufio.Writer keeps the first error it meets and returns it from every later write, so the
	// last write's error is that of any of the four.
	if _, err := s.writer.Write(markdown); err != nil {
		return fmt.Errorf("spool the specs at the cut: %w", err)
	}
	s.spooled++
	s.size += int64(k + m + bytes)
	return nil
}

// flush writes what the spool's buffer still holds to its file, so every spooled spec is on the
// file before one is read back. Specs with no spool have nothing to write.
func (s *cutSpecs) flush() error {
	if s.writer == nil {
		return nil
	}
	if err := s.writer.Flush(); err != nil {
		return fmt.Errorf("spool the specs at the cut: %w", err)
	}
	s.writer = nil
	return nil
}

// each hands use each spec's key and markdown, in the order the read answered them: those held in
// memory, then those of the spool, read back one at a time, each into a string of its own. It
// stops with ctx's error before any spec once ctx has ended, and with the error of a spool it
// cannot read back.
func (s *cutSpecs) each(ctx context.Context, use func(key, markdown string)) error {
	for _, spec := range s.held {
		if err := ctx.Err(); err != nil {
			return err
		}
		use(spec.key, spec.markdown)
	}
	if s.spool == nil {
		return nil
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(s.spool, 0, s.size), cutSpecsSpoolBuffer)
	for range s.spooled {
		if err := ctx.Err(); err != nil {
			return err
		}
		key, err := s.readBack(reader)
		if err != nil {
			return err
		}
		markdown, err := s.readBack(reader)
		if err != nil {
			return err
		}
		use(key, markdown)
	}
	return nil
}

// readBack reads the spool's next text from reader, its length as a uvarint and then its bytes,
// into a string it copies once from reader's buffer.
func (s *cutSpecs) readBack(reader *bufio.Reader) (string, error) {
	length, err := binary.ReadUvarint(reader)
	if err != nil {
		return "", fmt.Errorf("read back the specs at the cut: %w", err)
	}
	if length > uint64(s.size) {
		return "", fmt.Errorf("read back the specs at the cut: a text of %d bytes in a spool of %d", length, s.size)
	}
	var text strings.Builder
	text.Grow(int(length))
	for left := int(length); left > 0; {
		chunk, err := reader.Peek(min(left, cutSpecsSpoolBuffer))
		if err != nil {
			return "", fmt.Errorf("read back the specs at the cut: %w", err)
		}
		text.Write(chunk)
		_, _ = reader.Discard(len(chunk))
		left -= len(chunk)
	}
	return text.String(), nil
}

// remove closes the spool's file and removes it, where the specs have one, logging a removal that
// fails. A second remove finds no spool.
func (s *cutSpecs) remove() {
	if s.spool == nil {
		return
	}
	name := s.spool.Name()
	_ = s.spool.Close()
	if err := os.Remove(name); err != nil {
		slog.Warn("dispatch: the spool of the specs read at a cut could not be removed", "file", name, "error", err)
	}
	s.spool, s.writer = nil, nil
}
