package cievidence

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// revisionKind is the kind every revision's text names, so a value of another kind, a JetStream
// API answer among them, is never read as one.
const revisionKind = "ci-revision"

// DecodedRevisionBytes is the most bytes a revision's text decompresses to: 16 MiB, about thirteen
// times the largest JSON revision measured over the 200 public heads with the most check runs in a
// week, 1,242,216 bytes with no output. EncodeRevision writes no text that decompresses to more,
// and DecodeRevision refuses one.
const DecodedRevisionBytes = 16 << 20

// revisionCompression is the compress/flate level of a revision's text.
const revisionCompression = 6

// revisionWriters holds compress/flate writers of revision texts for reuse: each holds about a
// megabyte of compression state, and Envoy publishes up to 1,000 revisions a second.
var revisionWriters sync.Pool

// bufferSink forwards writes to buf so a pooled flate.Writer can release its output buffer before
// returning to revisionWriters without resetting the compressor a second time.
type bufferSink struct {
	buf *bytes.Buffer
}

func (s *bufferSink) Write(p []byte) (int, error) {
	return s.buf.Write(p)
}

type revisionWriter struct {
	sink   *bufferSink
	writer *flate.Writer
}

// Revision is one revision of a head's record, published on the head's subject (HeadSubject). It
// carries the head's whole record at one committed version, held runs left out, and the inclusive
// range of record changes it carries: from LowestSeq, the first change it carries, to Seq, the
// last, the sequence of the version it carries. Changes it carries after the first are changes
// joined into it. The sequence only grows for a head, so a consumer drops a revision it holds a
// newer one of (RevisionNewer). Its text is its JSON, deflate-compressed (compress/flate), and
// decompresses to at most DecodedRevisionBytes, 16 MiB (EncodeRevision, DecodeRevision).
type Revision struct {
	Seq       uint64 `json:"seq"`
	LowestSeq uint64 `json:"lowest_seq"`
	// Settled says every check of the record has finished and its settlement is ready.
	Settled bool `json:"settled"`
	// Complete says a whole read of GitHub made the record, and no run is held.
	Complete bool `json:"complete"`
	// AnswersRead says a version it carries was written by the answer to a read request.
	AnswersRead bool   `json:"answers_read"`
	Record      Record `json:"record"`
}

// revisionText is a revision's text: its kind, then the revision.
type revisionText struct {
	Kind string `json:"kind"`
	Revision
}

// Head is the head r is a revision of.
func (r Revision) Head() Head { return r.Record.Head }

// Covers reports whether r carries the change of head's record whose sequence is seq: r is of
// head, of the same repository and SHA, and seq lies in r's inclusive range, from LowestSeq to Seq.
// A read answer or a settlement names the change it made by its sequence, and matches the
// revision that covers it, whether that change was the revision's first or one joined into it.
func (r Revision) Covers(head Head, seq uint64) bool {
	return r.Head() == head && r.LowestSeq <= seq && seq <= r.Seq
}

// problem names what keeps r from being a revision, "" for none.
func (r Revision) problem() string {
	switch {
	case r.Seq == 0:
		return "its sequence is 0"
	case r.LowestSeq == 0 || r.LowestSeq > r.Seq:
		return fmt.Sprintf("its covered range %d to %d is no range of record changes", r.LowestSeq, r.Seq)
	}
	return r.Record.problem()
}

// EncodeRevision is r's text, or why r is no revision a reader would take: r's JSON, compressed
// with deflate (compress/flate, level 6). It writes no text that decompresses to more than
// DecodedRevisionBytes, 16 MiB, since DecodeRevision refuses such a text.
func EncodeRevision(r Revision) ([]byte, error) {
	if reason := r.problem(); reason != "" {
		return nil, fmt.Errorf("cievidence: the revision %d of %s: %s", r.Seq, r.Head(), reason)
	}
	text, err := json.Marshal(revisionText{Kind: revisionKind, Revision: r})
	if err != nil {
		return nil, err
	}
	if len(text) > DecodedRevisionBytes {
		return nil, fmt.Errorf("cievidence: the revision %d of %s: its JSON is %d bytes, above %d", r.Seq, r.Head(), len(text), DecodedRevisionBytes)
	}
	var compressed bytes.Buffer
	pooled, _ := revisionWriters.Get().(*revisionWriter)
	if pooled == nil {
		sink := &bufferSink{buf: &compressed}
		writer, err := flate.NewWriter(sink, revisionCompression)
		if err != nil {
			return nil, err
		}
		pooled = &revisionWriter{sink: sink, writer: writer}
	} else {
		pooled.sink.buf = &compressed
		pooled.writer.Reset(pooled.sink)
	}
	defer func() {
		pooled.sink.buf = nil
		revisionWriters.Put(pooled)
	}()
	if _, err := pooled.writer.Write(text); err != nil {
		return nil, err
	}
	if err := pooled.writer.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

// NotARevisionError is DecodeRevision's refusal of a message on Subject: it is no revision of the
// head that Subject names, for Reason. A reader takes it and applies nothing of the message.
type NotARevisionError struct {
	Subject string
	Reason  string
}

func (e *NotARevisionError) Error() string {
	return fmt.Sprintf("cievidence: the message on %s is no revision of its head: %s", e.Subject, e.Reason)
}

// DecodeRevision reads data, a message on subject, as a revision of the head subject names: JSON
// compressed with deflate, as EncodeRevision writes it. It decompresses data through a reader
// bounded at DecodedRevisionBytes plus one byte, so it never holds more of a text that would
// decompress further. It decodes strictly and fails closed, with a *NotARevisionError: a text that
// does not decompress, that decompresses to more than DecodedRevisionBytes (16 MiB), that holds
// any byte after the end of its compressed stream, whose JSON is not one JSON object, that holds a
// repeated decoded member name in any JSON object at any depth, that holds a member the contract
// does not know, that names another kind, that breaks a rule of the contract (a held run, a range
// of no changes, a head GitHub cannot name, an output above its bound), that is not the JSON
// EncodeRevision writes of the revision it holds (a member missing, at any depth, or written
// otherwise), or whose head's subject is not subject. Any caller can have the server store a
// JetStream API answer on a subject of the stream, as the reply of its request, so such an answer
// is refused like any other text that is no revision.
func DecodeRevision(subject string, data []byte) (Revision, error) {
	refuse := func(format string, args ...any) (Revision, error) {
		return Revision{}, &NotARevisionError{Subject: subject, Reason: fmt.Sprintf(format, args...)}
	}
	plain, reason := inflateRevision(data)
	if reason != "" {
		return refuse("%s", reason)
	}
	// The JSON EncodeRevision writes, as a reader most often takes it: decoded once, it passes
	// every rule, and written again it is plain byte for byte, so the full reading below would
	// take it too. Any other JSON, and every JSON refused, takes the full reading, which names why.
	text, textErr := decodeRevisionText(plain)
	var (
		problem      string
		own          string
		canonical    []byte
		canonicalErr error
	)
	if textErr == nil && text.Kind == revisionKind {
		problem = text.Revision.problem()
		if problem == "" {
			own = HeadSubject(text.Head())
			if own == subject {
				canonical, canonicalErr = json.Marshal(text)
				if canonicalErr == nil && bytes.Equal(canonical, plain) {
					return text.Revision, nil
				}
			}
		}
	}
	given, repeated, err := decodeUniqueJSON(plain)
	if err != nil {
		return refuse("it is not one JSON value: %v", err)
	}
	if repeated != "" {
		return refuse("its member %s is repeated", repeated)
	}
	if _, ok := given.(map[string]any); !ok {
		return refuse("it is not a JSON object")
	}
	if textErr != nil {
		return refuse("%v", textErr)
	}
	if text.Kind != revisionKind {
		return refuse("its kind is %q, not %q", text.Kind, revisionKind)
	}
	if problem != "" {
		return refuse("%s", problem)
	}
	if canonical == nil && canonicalErr == nil {
		canonical, canonicalErr = json.Marshal(text)
	}
	if canonicalErr != nil {
		return refuse("%v", canonicalErr)
	}
	var want any
	if err := json.Unmarshal(canonical, &want); err != nil {
		return refuse("%v", err)
	}
	if member := firstDifference("", given, want); member != "" {
		return refuse("its member %s is not as the contract writes it", member)
	}
	if own != subject {
		return refuse("it is a revision of %s, whose subject is %s", text.Head(), own)
	}
	return text.Revision, nil
}

// inflateRevision is the JSON data, a revision's text, compresses, or why data is no such text:
// it does not decompress, it decompresses to more than DecodedRevisionBytes, or a byte follows the
// end of its compressed stream. It reads through a reader bounded at DecodedRevisionBytes plus one
// byte, so no text makes it hold more. It reads data through a bytes.Reader, an io.ByteReader, so
// compress/flate reads no byte past the end of its stream, and what follows is left to see.
func inflateRevision(data []byte) ([]byte, string) {
	compressed := bytes.NewReader(data)
	plain, err := io.ReadAll(io.LimitReader(flate.NewReader(compressed), DecodedRevisionBytes+1))
	switch {
	case err != nil:
		return nil, fmt.Sprintf("it does not decompress: %v", err)
	case len(plain) > DecodedRevisionBytes:
		return nil, fmt.Sprintf("it decompresses to more than %d bytes", DecodedRevisionBytes)
	case compressed.Len() > 0:
		return nil, fmt.Sprintf("it holds bytes after the end of its compressed stream (%d)", compressed.Len())
	}
	return plain, ""
}

// maxRevisionJSONDepth matches encoding/json's nesting bound so a deeply nested text cannot
// exhaust the call stack while decoding.
const maxRevisionJSONDepth = 10000

// revisionJSONPath keeps one segment on the traversal stack, not a copy of its full prefix.
// A negative index names an object member; otherwise it names an array element.
type revisionJSONPath struct {
	parent *revisionJSONPath
	name   string
	index  int
}

// writeTo builds a diagnostic path only when an object repeats a member.
func (path *revisionJSONPath) writeTo(dst *strings.Builder) {
	if path == nil {
		return
	}
	path.parent.writeTo(dst)
	if path.index < 0 {
		dst.WriteByte('.')
		dst.WriteString(path.name)
	} else {
		var index [20]byte
		dst.WriteByte('[')
		dst.Write(strconv.AppendInt(index[:0], int64(path.index), 10))
		dst.WriteByte(']')
	}
}

// decodeUniqueJSON decodes data, one JSON value, as json.Unmarshal into any does, while refusing
// any JSON object at any depth that repeats a decoded member name. Where an object repeats a
// member, repeated names its path and err is nil.
func decodeUniqueJSON(data []byte) (value any, repeated string, err error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	value, repeated, err = decodeUniqueJSONValue(decoder, nil, 0)
	if err != nil || repeated != "" {
		return nil, repeated, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("more than one JSON value")
		}
		return nil, "", err
	}
	return value, "", nil
}

// decodeUniqueJSONValue reads the next JSON value from decoder at path, returning the path of the
// first repeated decoded member name in any object at or below path.
func decodeUniqueJSONValue(decoder *json.Decoder, path *revisionJSONPath, depth int) (any, string, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, "", err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, "", nil
	}
	if depth >= maxRevisionJSONDepth {
		return nil, "", fmt.Errorf("exceeded max depth")
	}
	switch delim {
	case '{':
		object := map[string]any{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, "", err
			}
			name, ok := keyToken.(string)
			if !ok {
				return nil, "", fmt.Errorf("expected object member name, got %T", keyToken)
			}
			member := revisionJSONPath{parent: path, name: name, index: -1}
			if _, exists := object[name]; exists {
				var repeated strings.Builder
				member.writeTo(&repeated)
				return nil, repeated.String(), nil
			}
			value, repeated, err := decodeUniqueJSONValue(decoder, &member, depth+1)
			if err != nil || repeated != "" {
				return nil, repeated, err
			}
			object[name] = value
		}
		end, err := decoder.Token()
		if err != nil {
			return nil, "", err
		}
		if end != json.Delim('}') {
			return nil, "", fmt.Errorf("expected closing brace, got %v", end)
		}
		return object, "", nil
	case '[':
		items := []any{}
		for decoder.More() {
			element := revisionJSONPath{parent: path, index: len(items)}
			value, repeated, err := decodeUniqueJSONValue(decoder, &element, depth+1)
			if err != nil || repeated != "" {
				return nil, repeated, err
			}
			items = append(items, value)
		}
		end, err := decoder.Token()
		if err != nil {
			return nil, "", err
		}
		if end != json.Delim(']') {
			return nil, "", fmt.Errorf("expected closing bracket, got %v", end)
		}
		return items, "", nil
	default:
		return nil, "", fmt.Errorf("unexpected delimiter %q", delim)
	}
}

// decodeRevisionText decodes data's first JSON value strictly: a member the contract does not
// know is an error.
func decodeRevisionText(data []byte) (revisionText, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var text revisionText
	err := decoder.Decode(&text)
	return text, err
}

// firstDifference is the path of the first member at or below path where given, a decoded JSON
// value, is not want, "" where they are one value. A member given lacks is a difference even where
// want's is null.
func firstDifference(path string, given, want any) string {
	switch want := want.(type) {
	case map[string]any:
		given, ok := given.(map[string]any)
		if !ok {
			return orRoot(path)
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			value, ok := given[name]
			if !ok {
				return path + "." + name
			}
			if difference := firstDifference(path+"."+name, value, want[name]); difference != "" {
				return difference
			}
		}
		if len(given) > len(want) {
			for _, name := range slices.Sorted(maps.Keys(given)) {
				if _, ok := want[name]; !ok {
					return path + "." + name
				}
			}
		}
		return ""
	case []any:
		given, ok := given.([]any)
		if !ok || len(given) != len(want) {
			return orRoot(path)
		}
		for i := range want {
			if difference := firstDifference(fmt.Sprintf("%s[%d]", path, i), given[i], want[i]); difference != "" {
				return difference
			}
		}
		return ""
	default:
		if given != want {
			return orRoot(path)
		}
		return ""
	}
}

func orRoot(path string) string {
	if path == "" {
		return "."
	}
	return path
}
