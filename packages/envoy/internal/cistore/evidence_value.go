package cistore

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"io"
	"sync"

	"github.com/sjawhar/envoy/cievidence"
)

// A source series' stored value (evidenceValue, at its key src.<series>, D3) is framed in two
// parts, each compressed with deflate (compress/flate) as it is stored or sent (D7):
//
//	byte 0         sourceFormat
//	bytes 1 to 4   n, the length of the compressed record, big-endian
//	the n bytes    the record: the value's JSON, the kept revision's text left out, compressed at
//	               valueCompression (recordBytes)
//	the rest       the kept revision's text (keptRevision.Text), the exact bytes
//	               cievidence.EncodeRevision wrote and the revision loop sends, or nothing where
//	               the value keeps no revision
//
// The parts are framed by a length rather than in a JSON envelope: compressed bytes are no UTF-8,
// so JSON would carry the kept text in base64, a third longer, and decode it again before each send.
// Framed, the kept text is stored as the one byte string a send publishes, and the record's length
// finds it without decompressing the record.
const (
	sourceFormat      byte = 1
	sourceHeaderBytes      = 1 + 4
)

// valueCompression is the compress/flate level of the record the store compresses, the level of a
// revision's text (cievidence.EncodeRevision).
const valueCompression = 6

// valueWriters holds compress/flate writers for reuse: each holds about a megabyte of compression
// state, and every source change compresses its record.
var valueWriters sync.Pool

// valueError is the store's refusal of a stored source value it reads (inflateSource): not the
// frame this build writes, or a compressed record that does not decompress, that decompresses to
// more than cievidence.DecodedRevisionBytes, or that holds a byte after the end of its compressed
// stream. A reader takes nothing of such a value.
type valueError struct {
	Reason string
}

func (e *valueError) Error() string {
	return "cistore: the stored value is no source series: " + e.Reason
}

// deflateValue is plain compressed with deflate at valueCompression.
func deflateValue(plain []byte) ([]byte, error) {
	var compressed bytes.Buffer
	writer, _ := valueWriters.Get().(*flate.Writer)
	if writer == nil {
		var err error
		if writer, err = flate.NewWriter(&compressed, valueCompression); err != nil {
			return nil, err
		}
	} else {
		writer.Reset(&compressed)
	}
	defer valueWriters.Put(writer)
	if _, err := writer.Write(plain); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

// inflateValue is data, a compressed part of a stored value, decompressed: the one decoder of the
// parts the store compresses (D7). It reads data through a reader bounded at
// cievidence.DecodedRevisionBytes plus one byte, so no part makes it hold more, and through a
// bytes.Reader, an io.ByteReader, so compress/flate reads no byte past the end of its stream and
// what follows is left to see. It refuses, with a *valueError, a part that does not decompress,
// that decompresses to more than cievidence.DecodedRevisionBytes, or that holds a byte after the
// end of its compressed stream.
func inflateValue(data []byte) ([]byte, error) {
	compressed := bytes.NewReader(data)
	plain, err := io.ReadAll(io.LimitReader(flate.NewReader(compressed), cievidence.DecodedRevisionBytes+1))
	switch {
	case err != nil:
		return nil, &valueError{fmt.Sprintf("its record does not decompress: %v", err)}
	case len(plain) > cievidence.DecodedRevisionBytes:
		return nil, &valueError{fmt.Sprintf("its record decompresses to more than %d bytes", cievidence.DecodedRevisionBytes)}
	case compressed.Len() > 0:
		return nil, &valueError{fmt.Sprintf("its record holds %d bytes after the end of its compressed stream", compressed.Len())}
	}
	return plain, nil
}

// frameSource is a source series' stored value: record, its compressed record, and kept, the kept
// revision's text as sent, nil where it keeps none.
func frameSource(record, kept []byte) []byte {
	framed := make([]byte, sourceHeaderBytes, sourceHeaderBytes+len(record)+len(kept))
	framed[0] = sourceFormat
	binary.BigEndian.PutUint32(framed[1:], uint32(len(record)))
	return append(append(framed, record...), kept...)
}

// sourceParts splits data, a source series' stored value, into its parts as stored: its compressed
// record and its kept revision's text, empty where it keeps none. A value that is not the frame
// frameSource writes is refused with a *valueError.
func sourceParts(data []byte) (record, kept []byte, err error) {
	if len(data) < sourceHeaderBytes || data[0] != sourceFormat {
		return nil, nil, &valueError{"it does not begin with the frame of a source series"}
	}
	body := data[sourceHeaderBytes:]
	n := binary.BigEndian.Uint32(data[1:sourceHeaderBytes])
	if uint64(n) > uint64(len(body)) {
		return nil, nil, &valueError{fmt.Sprintf("its record of %d bytes runs past its %d", n, len(body))}
	}
	return body[:n], body[n:], nil
}

// inflateSource reads data, a source series' stored value (sourceParts): the JSON its record
// decompresses to (inflateValue), and its kept revision's text as stored, which it leaves
// compressed. It is the store's one decoder of a source series' stored value.
func inflateSource(data []byte) (record, kept []byte, err error) {
	compressed, kept, err := sourceParts(data)
	if err != nil {
		return nil, nil, err
	}
	if record, err = inflateValue(compressed); err != nil {
		return nil, nil, err
	}
	return record, kept, nil
}
