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

// A source series' stored value (evidenceValue, at its key src.<series>, D3) is framed in four
// parts, each compressed with deflate (compress/flate) as it is stored or sent (D7):
//
//	byte 0          sourceFormat
//	bytes 1 to 12   r, k and s, the lengths of the first three parts, each four bytes big-endian
//	the r bytes     the record: the value's JSON, its sending state and its texts left out,
//	                compressed at valueCompression (recordBytes)
//	the k bytes     the kept revision's text (keptRevision.Text), the exact bytes the store's
//	                encoder wrote when the revision first went to the kept slot or began its first
//	                send, which every send of it publishes; nothing where the value keeps none
//	the s bytes     the sending state the value carries (evidenceValue.Sent): the JSON of a
//	                sentValue, compressed at valueCompression; nothing where it carries none
//	the rest        the current revision's first-send text (evidenceValue.SentText), the exact
//	                bytes its first send published and every send again publishes; nothing where
//	                its first send has not begun
//
// The parts are framed by their lengths rather than in a JSON envelope: compressed bytes are no
// UTF-8, so JSON would carry each text in base64, a third longer, and decode it again before each
// send. Framed, each text is stored as the one byte string a send publishes, and the three lengths
// find each part without decompressing any. The sending state is a part of its own, not a field of
// the record's JSON, so the first-send transition (Store.freezeSend) writes the record it read as
// its stored bytes, neither compressed again nor grown: a record the store took at its bounds is
// still within them once its revision's send begins. The format byte names this frame alone; a
// value in any other form, the two-part frame before it included, is refused with a *valueError.
const (
	sourceFormat      byte = 2
	sourceHeaderBytes      = 1 + 3*4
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
// parts the store compresses (D7), here its record (inflatePart).
func inflateValue(data []byte) ([]byte, error) {
	return inflatePart("record", data)
}

// inflatePart is data, the compressed part of a stored value that part names, decompressed. It reads
// data through a reader bounded at cievidence.DecodedRevisionBytes plus one byte, so no part makes it
// hold more, and through a bytes.Reader, an io.ByteReader, so compress/flate reads no byte past the
// end of its stream and what follows is left to see. It refuses, with a *valueError, a part that does
// not decompress, that decompresses to more than cievidence.DecodedRevisionBytes, or that holds a
// byte after the end of its compressed stream.
func inflatePart(part string, data []byte) ([]byte, error) {
	compressed := bytes.NewReader(data)
	plain, err := io.ReadAll(io.LimitReader(flate.NewReader(compressed), cievidence.DecodedRevisionBytes+1))
	switch {
	case err != nil:
		return nil, &valueError{fmt.Sprintf("its %s does not decompress: %v", part, err)}
	case len(plain) > cievidence.DecodedRevisionBytes:
		return nil, &valueError{fmt.Sprintf("its %s decompresses to more than %d bytes", part, cievidence.DecodedRevisionBytes)}
	case compressed.Len() > 0:
		return nil, &valueError{fmt.Sprintf("its %s holds %d bytes after the end of its compressed stream", part, compressed.Len())}
	}
	return plain, nil
}

// sourceFrame is a source series' stored value in its parts as stored: its compressed record, its
// kept revision's text, its compressed sending state and its current revision's first-send text,
// each empty where the value holds none.
type sourceFrame struct {
	record, kept, sending, sent []byte
}

// size is the length of the stored value the frame makes (frameSource).
func (f sourceFrame) size() int {
	return sourceHeaderBytes + len(f.record) + len(f.kept) + len(f.sending) + len(f.sent)
}

// frameSource is the stored value of a source series whose parts are f.
func frameSource(f sourceFrame) []byte {
	framed := make([]byte, sourceHeaderBytes, f.size())
	framed[0] = sourceFormat
	binary.BigEndian.PutUint32(framed[1:], uint32(len(f.record)))
	binary.BigEndian.PutUint32(framed[5:], uint32(len(f.kept)))
	binary.BigEndian.PutUint32(framed[9:], uint32(len(f.sending)))
	return append(append(append(append(framed, f.record...), f.kept...), f.sending...), f.sent...)
}

// sourceParts splits data, a source series' stored value, into its parts as stored. A value that
// is not the frame frameSource writes is refused with a *valueError.
func sourceParts(data []byte) (sourceFrame, error) {
	if len(data) < sourceHeaderBytes || data[0] != sourceFormat {
		return sourceFrame{}, &valueError{"it does not begin with the frame of a source series"}
	}
	body := data[sourceHeaderBytes:]
	r, k, s := binary.BigEndian.Uint32(data[1:]), binary.BigEndian.Uint32(data[5:]), binary.BigEndian.Uint32(data[9:])
	if uint64(r)+uint64(k)+uint64(s) > uint64(len(body)) {
		return sourceFrame{}, &valueError{fmt.Sprintf("its parts of %d, %d and %d bytes run past its %d", r, k, s, len(body))}
	}
	return sourceFrame{record: body[:r], kept: body[r : r+k], sending: body[r+k : r+k+s], sent: body[r+k+s:]}, nil
}

// inflateSource reads data, a source series' stored value (sourceParts): the JSON its record
// decompresses to, the JSON its sending state decompresses to, nil where it carries none, and its
// parts as stored, whose texts it leaves compressed. It is the store's one decoder of a source
// series' stored value.
func inflateSource(data []byte) (record, sending []byte, frame sourceFrame, err error) {
	if frame, err = sourceParts(data); err != nil {
		return nil, nil, sourceFrame{}, err
	}
	if record, err = inflateValue(frame.record); err != nil {
		return nil, nil, sourceFrame{}, err
	}
	if len(frame.sending) > 0 {
		if sending, err = inflatePart("sending state", frame.sending); err != nil {
			return nil, nil, sourceFrame{}, err
		}
	}
	return record, sending, frame, nil
}
