package api

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// Every /api/v2 read whose answer is JSON is a conditional GET (RFC 9110 §13.1.2): its answer
// carries a strong ETag, and a read whose If-None-Match still names that tag is answered
// 304 Not Modified with no body (§15.4.5). So is each /api/v1 read whose row names why its
// /api/v1 mount is one too (routeShape.TaggedAtV1): a read a page makes again and again, GET
// /api/v1/agents, /api/v1/inbox and /api/v1/credential-requests among them, whose bytes stay what
// each /api/v1 reader has always read and which answers 304 for as long as those bytes do not
// change. tagAnswers does this for every such route in one place, mounted by routeHandler around
// each route apiRoute.tagsItsAnswers names, so a handler takes part without computing a validator
// of its own.
//
// The tag is the SHA-256 of the bytes the answer sends. A collision-resistant hash of a
// representation's bytes is a strong validator (§8.8.1), and one layer that hashes what each route
// sends covers every route and stays right through every change to what a route answers. A
// validator read for each route from metadata would need a revision that every writer of the
// route's data keeps, and it is worth that cost only where it saves the database read as well as
// the transfer, which a hash cannot do: the answer is read and encoded before it is hashed. So a
// 304 from this layer saves the bytes on the wire and the browser's parse, not the read. The routes
// that keep a validator of their own are the six reads that answer their own 304
// (answerNotModified) - five lists and a comment's body - and a file version. The comment lists of
// an issue and of a document and an issue's event feed read theirs from metadata before they read
// their rows, so their 304 saves the read as well; an issue's references and reference-targets
// hash their own answer once they have read it, so theirs saves no read; and a comment's body
// (getCommentBodyV2) tags its whole answer and revision, read as one snapshot (commentBodyV2.etag).
// The body must be read before comparing the tag, so its 304 saves no read either, and its tag is
// one for every content coding. On /api/v2 a file version's bytes and a document's Markdown
// download carry a quoted tag of the stored hash, or of the Markdown, the file name and the type
// the answer sends, and answer their own 304 (versionETag); on /api/v1 a file version keeps its
// bare stored hash and answers no 304 (serveFileVersion). The layer passes each of these through
// with its own tag: no hash of the body replaces a validator a route chose.
//
// The layer sits outside compressAnswers, so the bytes it hashes are the bytes that go on the
// wire: a gzip answer and a plain one of the same read carry different tags, as each content coding
// of a resource has an entity tag of its own (§8.8.3.3), and the tag of one never answers 304 to a
// reader of the other. A browser sends the same Accept-Encoding on each read, so it meets its own
// tag again. The layer sits inside the access log, so the line records the 304 the reader was sent.
//
// Every 200 or 304 that carries an ETag, the layer's or the route's own, carries
// `Cache-Control: private, no-cache` unless its route set a Cache-Control of its own. private keeps
// a shared cache from holding an answer that depends on its caller (RFC 9111 §5.2.2.7), and
// no-cache has the browser that keeps the answer ask Dispatch before each use of it (§5.2.2.4), so
// a page never shows an answer older than the server's, and an unchanged answer costs no body. An
// answer of any other status - such as a 500 or 503 after a list route has already set its metadata
// ETag - passes with no Cache-Control added, so a private cache does not store an error (RFC 9111
// §3). A route's own Cache-Control states a rule of that route's own, such as a file version's
// year-long immutable, so it is kept.
//
// A route whose answer holds a time that moves on every read, or that a decision keeps from a
// conditional read, names its reason in routeShape.NoETag, and the layer is not mounted around it:
// a hash of an answer that differs on every read never matches, so holding and hashing that answer
// would cost the server its memory and its time for nothing.

// taggedAnswerCacheControl is the Cache-Control of every 200 or 304 that carries an ETag and whose
// route sets none of its own.
const taggedAnswerCacheControl = "private, no-cache"

// tagsItsAnswers reports whether the conditional-read layer serves route (tagAnswers): every
// /api/v2 GET whose row states no reason for its answer to carry no ETag (routeShape.NoETag), the
// test hooks' /api/v2/_test mounts and the OfINFRA979 rows' /api/v2 mounts among them, and the
// /api/v1 mount of each GET whose row states why that mount is a conditional read too
// (routeShape.TaggedAtV1) and no reason for it to carry no ETag. Every other /api/v1 mount's
// answer keeps its own headers. The OpenAPI emitter reads the same method to declare each such
// operation's 304 (responses).
func (route apiRoute) tagsItsAnswers() bool {
	return route.Method == http.MethodGet && route.Shape.NoETag == "" &&
		(route.Version == apiV2 || route.Shape.TaggedAtV1 != "")
}

// ifNoneMatchMatches reports whether an If-None-Match field names tag, as RFC 9110 §13.1.2 reads
// the field: values are the request's field lines (r.Header.Values), which form one comma list as
// if joined (§5.2). The field `*` alone matches any tag, since the answer is a current
// representation. Any other field is a list of entity-tags (§8.8.3), which may hold empty elements
// and optional whitespace (§5.6.1), and it matches when one of them matches tag under the weak
// comparison §13.1.2 requires (§8.8.3.2): the opaque-tags, the weak indicator `W/` dropped from
// each side, are the same bytes, so `W/"a"` matches `"a"`. A field that does not parse anywhere in
// it - an unquoted token, a `*` inside a list, an unterminated quote - matches nothing, and so does
// an empty or absent field, and an empty tag.
//
// It is the one reading of the field for every /api/v2 route and for each /api/v1 read the layer
// serves: the layer's tags (taggingWriter.finish), a file version's and a document's Markdown
// download's (versionNotModified), and the validators the six reads that make their own read for
// themselves (answerNotModified). On /api/v1 the five lists among them keep the exact match against
// the first field line (answerNotModified), and no other /api/v1 route reads the field but those
// the layer serves.
func ifNoneMatchMatches(values []string, tag string) bool {
	if tag == "" {
		return false
	}
	if len(values) == 1 && strings.Trim(values[0], " \t") == "*" {
		return true
	}
	want := strings.TrimPrefix(tag, "W/")
	matched := false
	for _, value := range values {
		for rest := strings.TrimLeft(value, " \t"); rest != ""; rest = strings.TrimLeft(rest, " \t") {
			if rest[0] == ',' {
				rest = rest[1:]
				continue
			}
			opaque, after, ok := cutEntityTag(rest)
			if !ok {
				return false
			}
			// The whole field is read before it answers, so a list that names the tag and then
			// breaks the grammar matches nothing.
			matched = matched || opaque == want
			rest = strings.TrimLeft(after, " \t")
			if rest != "" && rest[0] != ',' {
				return false
			}
		}
	}
	return matched
}

// cutEntityTag reads the entity-tag field opens with, `[W/]"<etagc>*"` (RFC 9110 §8.8.3), and
// answers its opaque-tag, quotes included, and what follows it. ok is false where field opens with
// no entity-tag.
func cutEntityTag(field string) (opaque, rest string, ok bool) {
	field = strings.TrimPrefix(field, "W/")
	if field == "" || field[0] != '"' {
		return "", "", false
	}
	for end := 1; end < len(field); end++ {
		switch c := field[end]; {
		case c == '"':
			return field[:end+1], field[end+1:], true
		case c < 0x21 || c == 0x7f:
			// An etagc is a visible character but the quote, or obs-text: no control, no space and
			// no DEL.
			return "", "", false
		}
	}
	return "", "", false
}

// tagAnswers serves one route so that its answer is a conditional read: a 200 whose media type is
// application/json is held whole, tagged with the hash of its bytes, and answered 304 with no body
// where the request's If-None-Match names that tag, and every other answer passes as its handler
// wrote it (taggingWriter).
func tagAnswers(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &taggingWriter{ResponseWriter: w}
		handler(answer, r)
		// Only a handler that returned has an answer to tag, as compressAnswers ends only a handler
		// that returned: one that panics sends none of what it held, and its connection is dropped.
		answer.finish(r.Header.Values("If-None-Match"))
	}
}

// taggingWriter is the writer of a route tagAnswers serves. It decides at the answer's status - its
// WriteHeader, or else the first Write, ReadFrom or Flush, which net/http answers 200 - and from
// then on it holds the body or passes everything through:
//
//   - an answer whose handler set an ETag passes as it is written; a 200 or 304 gets the
//     Cache-Control every tagged answer carries where its route set none, while any other status
//     (such as a 500 or 503 after a list route has set its metadata ETag) gets none;
//   - a 200 whose media type is application/json is held whole until its handler returns (finish);
//   - every other answer - a refusal, a run's event stream, a file's bytes, a Markdown download -
//     passes as it is written, as soon as it is written, so a stream still streams and a file still
//     goes through the server's own copy.
type taggingWriter struct {
	http.ResponseWriter
	// decided is true once the answer's status is known.
	decided bool
	// holding is true while the answer's body is held for its tag.
	holding bool
	// held is the body of a held answer, in a buffer from heldAnswers that decide takes when the
	// answer is first held and finish or Hijack gives back once its bytes are written (releaseHeld),
	// and nil otherwise. A handler that panics never reaches finish, so its buffer is left to the
	// GC.
	held *bytes.Buffer
}

// heldAnswers keeps the buffers held answers are gathered in between answers: a gzip answer
// reaches this layer in many small writes, through which a fresh buffer would regrow by doubling
// on every read.
var heldAnswers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// heldAnswerPoolBytes bounds the capacity of a buffer given back to heldAnswers: 1 MiB. A buffer
// that one large answer grew past it is left to the GC rather than pooled, so the pool never pins
// that answer's memory for the smaller answers after it.
const heldAnswerPoolBytes = 1 << 20

// releaseHeld gives the held answer's buffer back to heldAnswers once its bytes are written, but
// for one whose capacity grew past heldAnswerPoolBytes, which is left to the GC.
func (w *taggingWriter) releaseHeld() {
	if w.held.Cap() <= heldAnswerPoolBytes {
		heldAnswers.Put(w.held)
	}
	w.held = nil
}

// decide makes the choice at the answer's status, and reports whether the answer is held.
func (w *taggingWriter) decide(status int) bool {
	w.decided = true
	header := w.Header()
	if header.Get("ETag") != "" {
		if status == http.StatusOK || status == http.StatusNotModified {
			revalidateEachUse(header)
		}
		return false
	}
	w.holding = status == http.StatusOK && answersJSON(header)
	if w.holding {
		w.held = heldAnswers.Get().(*bytes.Buffer)
		w.held.Reset()
	}
	return w.holding
}

// revalidateEachUse gives a 200 or 304 that carries an ETag the Cache-Control of a tagged answer,
// unless its route set its own.
func revalidateEachUse(header http.Header) {
	if header.Get("Cache-Control") == "" {
		header.Set("Cache-Control", taggedAnswerCacheControl)
	}
}

// quotedTag formats a SHA-256 sum as a strong entity-tag (RFC 9110 §8.8.3): its lowercase hex
// wrapped in double quotes.
func quotedTag(sum []byte) string {
	var quoted [2 + 2*sha256.Size]byte
	quoted[0], quoted[len(quoted)-1] = '"', '"'
	hex.Encode(quoted[1:len(quoted)-1], sum)
	return string(quoted[:])
}

// answersJSON reports whether an answer's media type is application/json, under any parameters
// and in any case: the type of every answer WriteJSON writes.
func answersJSON(header http.Header) bool {
	mediaType, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mediaType), "application/json")
}

func (w *taggingWriter) WriteHeader(status int) {
	switch {
	case status < http.StatusOK:
		// An informational response (100 Continue, 103 Early Hints) is not the answer.
		w.ResponseWriter.WriteHeader(status)
	case !w.decided:
		if !w.decide(status) {
			w.ResponseWriter.WriteHeader(status)
		}
	case !w.holding:
		// A status after the answer's own is net/http's to complain about, as it would be without
		// this layer. One after a held answer's is dropped, as net/http drops it.
		w.ResponseWriter.WriteHeader(status)
	}
}

// Write holds a held answer's body and passes every other body on as it comes.
func (w *taggingWriter) Write(body []byte) (int, error) {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return w.held.Write(body)
	}
	// CodeQL clears a body sink only where its type is named on this writer in this function
	// (answerNamesNoType); the layers inside named it already, so the wire is unchanged.
	if answerNamesNoType(w.Header(), http.StatusOK) {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	return w.ResponseWriter.Write(body)
}

// ReadFrom holds a held answer's body as Write does, and hands every other body to the server's
// own copy (sendfile, and its buffer reuse), so a file's bytes still stream as they did
// (accesslog.recorder.ReadFrom, compressingWriter.ReadFrom).
func (w *taggingWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return w.held.ReadFrom(body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(writeOnly{w.ResponseWriter}, body)
}

// Flush sends what the answer has so far, but for a held answer, whose bytes go out only once they
// are whole and tagged. It is written here, rather than left to http.ResponseController's Unwrap,
// so that a flush never reaches the connection while the answer is held: compressingWriter flushes
// through http.ResponseController after every flush of its compressor. A flush before any status
// sends the head of a 200, so it decides as a Write would.
func (w *taggingWriter) Flush() {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack hands over the connection for a handler that writes its own answer on it. Whatever was
// held before that goes out first, untagged, as it was written, as compressingWriter sends what it
// held.
func (w *taggingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	if w.holding {
		w.holding = false
		// CodeQL clears a body sink only where its type is named on this writer in this function
		// (answerNamesNoType); the layers inside named it already, so the wire is unchanged.
		if answerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.ResponseWriter.WriteHeader(http.StatusOK)
		_, _ = w.ResponseWriter.Write(w.held.Bytes())
		w.releaseHeld()
	}
	// Past the upgrade the connection's bytes are the handler's frames, not an answer's body.
	w.decided = true
	return hijacker.Hijack()
}

// Unwrap gives http.ResponseController the server's own writer for all but Flush, so a handler
// that moves its connection's deadlines reaches it through this wrapper
// (accesslog.recorder.Unwrap).
func (w *taggingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// finish ends a held answer once its handler has returned: it tags the held bytes, answers a
// reader whose If-None-Match (ifNoneMatch, the request's field lines) names the tag 304 with no
// body, and answers every other reader the 200 and its bytes in one write. The 304 keeps every
// header the 200 would carry - the ETag, the Cache-Control, both Vary lines, nosniff - as RFC 9110
// §15.4.5 asks, but for those that describe a body it does not carry. An answer that was not held
// has gone out already, and one whose handler wrote nothing is net/http's to answer, as it is
// without this layer.
func (w *taggingWriter) finish(ifNoneMatch []string) {
	if !w.holding {
		return
	}
	w.holding = false
	body := w.held.Bytes()
	sum := sha256.Sum256(body)
	tag := quotedTag(sum[:])
	header := w.Header()
	header.Set("ETag", tag)
	revalidateEachUse(header)
	if ifNoneMatchMatches(ifNoneMatch, tag) {
		header.Del("Content-Type")
		header.Del("Content-Encoding")
		header.Del("Content-Length")
		w.ResponseWriter.WriteHeader(http.StatusNotModified)
		w.releaseHeld()
		return
	}
	// The answer was held for naming application/json, but its handler could still take the type
	// off after its status, which net/http would have ignored and a held answer does not; it is
	// sent no typeless body all the same (answerNamesNoType says why this is written here).
	if answerNamesNoType(header, http.StatusOK) {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.ResponseWriter.WriteHeader(http.StatusOK)
	if len(body) > 0 {
		_, _ = w.ResponseWriter.Write(body)
	}
	w.releaseHeld()
}
