package audit

import (
	"bytes"
	"unicode/utf8"
)

// searchKnown uses the same alternatives, priority and dense-search cutoff as
// knownCredentialRuns. Its cache contains only the next position of each anchor
// in one logical native piece, reused across successful searches of the scalar.
// A trial may invalidate borrowed data, but never these logical offsets.
// The next loop reacquires the borrowed data before inspecting it.
func (p *Projection) searchKnown(scalar *projectionScalar) (int64, int64) {
	r := &p.matchReader
	// More anchors than this fixed workspace can hold use the original regexp.
	next := &scalar.anchorNext
	for at := scalar.matches.known.from; at < r.descriptor.length; {
		// This is the original regexp, not another classifier. The trial count
		// is cumulative for the scalar, as in knownCredentialRuns, not reset
		// by a window or by a successful match.
		if knownCredentialAnchored == nil || len(credentialAnchors) > len(next) ||
			scalar.trials > denseAnchorTries && int64(scalar.trials) > at/denseAnchorBytes {
			r.seek(at)
			match := knownCredential.FindReaderIndex(r)
			if r.firstError != nil || match == nil {
				return -1, -1
			}
			return at + int64(match[0]), at + int64(match[1])
		}
		r.seek(at)
		data, err := r.nativePiece()
		if err != nil {
			return -1, -1
		}
		current := at / int64(r.descriptor.pieceBytes)
		base := current * int64(r.descriptor.pieceBytes)
		if current+1 != scalar.anchorPiece {
			scalar.anchorPiece = current + 1
			for i := range next {
				next[i] = -2
			}
		}
		start := int64(-1)
		for i, anchor := range credentialAnchors {
			if next[i] == -1 {
				continue
			}
			if next[i] < at {
				found := nativeAnchorIndex(data, int(at-base), anchor)
				if found < 0 {
					next[i] = -1
					continue
				}
				next[i] = base + int64(found)
			}
			if start < 0 || next[i] < start {
				start = next[i]
			}
		}
		if start < 0 {
			// Only consumed bytes are validated and recorded. ReadRune handles
			// a final rune split across pieces and may advance past this piece.
			if r.consumeUTF8(base+int64(len(data))) != nil {
				return -1, -1
			}
			at = r.position
			continue
		}
		if r.consumeUTF8(start) != nil {
			return -1, -1
		}
		r.seek(start)
		scalar.trials++
		match := knownCredentialAnchored.FindReaderIndex(r)
		// regexp maps every reader error to EOF, even after finding a match.
		if r.firstError != nil {
			return -1, -1
		}
		if match != nil {
			return start + int64(match[0]), start + int64(match[1])
		}
		// A failed long header may contain a later AWS token. Its furthest
		// read is not a safe search origin. The anchor's first byte is ASCII.
		at = start + 1
	}
	return -1, -1
}

// nativeAnchorIndex searches the complete literal in bulk. A suffix that is a
// proper prefix of it is also a candidate: the original anchored regexp resolves
// it across subsequent pieces. This needs no caller-byte carry or copied piece,
// preserves overlapping starts and never mistakes a native boundary for EOF.
func nativeAnchorIndex(data []byte, from int, anchor string) int {
	if found := bytes.Index(data[from:], []byte(anchor)); found >= 0 {
		return from + found
	}
	for at := max(from, len(data)-len(anchor)+1); at < len(data); at++ {
		if bytes.Equal(data[at:], []byte(anchor[:len(data)-at])) {
			return at
		}
	}
	return -1
}

// consumeUTF8 validates exactly the skipped range. An incomplete final rune or
// malformed encoding uses ReadRune, preserving its byte extent and source errors.
// An ASCII anchor cannot complete an earlier UTF-8 sequence.
func (r *scalarReader) consumeUTF8(to int64) error {
	for r.position < to {
		data, err := r.nativePiece()
		if err != nil {
			return err
		}
		data = data[r.position%int64(r.descriptor.pieceBytes):]
		data = data[:min(int64(len(data)), to-r.position)]
		end := len(data)
		start := end - 1
		for start > 0 && end-start < utf8.UTFMax && !utf8.RuneStart(data[start]) {
			start--
		}
		if width := utf8SequenceWidth(data[start]); width > end-start {
			end = start
		}
		if !utf8.Valid(data[:end]) {
			// A malformed rune still makes ReadRune consume its declared
			// width. Preserve a native error encountered in those bytes
			// rather than replacing it with an earlier UTF-8 diagnosis.
			for r.position < to {
				if _, _, err := r.ReadRune(); err != nil {
					return err
				}
			}
			return nil
		}
		if r.lookahead != nil {
			r.lookahead.recordBytes(r.position, data[:end])
		}
		r.position += int64(end)
		if end < len(data) {
			if _, _, err := r.ReadRune(); err != nil {
				return err
			}
		}
	}
	return nil
}
