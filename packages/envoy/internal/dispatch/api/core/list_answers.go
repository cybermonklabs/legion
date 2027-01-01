package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const listAnswerEntryBytes = 256

type ListAnswerKey struct {
	route string
	owner string
	Etag  string `json:"-" dispatch:"private"`
	Sight string `json:"-" dispatch:"private"`
	// Begun is that of the basis which the answer is made from.
	Begun ListReadBegun `json:"-" dispatch:"private"`
	Gzip  bool          `json:"-" dispatch:"private"`
}

type ListAnswerBytes []byte

type ListAnswerCache struct {
	*bytelru.Cache[ListAnswerKey, ListAnswerBytes]

	hooks listAnswersTestHooks
}

func (c *ListAnswerCache) Answer(w http.ResponseWriter, key ListAnswerKey) bool {
	if c == nil {
		return false
	}
	kept, held := c.Get(key)
	if !held {
		return false
	}
	writeListAnswerBytes(w, key.Gzip, kept)
	c.hooks.afterKeptAnswer()
	return true
}

func (c *ListAnswerCache) keep(key ListAnswerKey, body ListAnswerBytes) {
	if c == nil {
		return
	}
	key.owner = strings.Clone(key.owner)
	c.PutSize(key, body, listAnswerEntrySize(key, body))
}

func listAnswerEntrySize(key ListAnswerKey, body ListAnswerBytes) int64 {
	return int64(cap(body)) + int64(len(key.route)+len(key.owner)+len(key.Etag)+len(key.Sight)) + listAnswerEntryBytes
}

func writeListAnswerBytes(w http.ResponseWriter, gzipped bool, body ListAnswerBytes) {
	w.Header().Set("Content-Type", "application/json")
	if gzipped {
		w.Header().Set("Content-Encoding", CompressedEncoding)
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write list answer failed", "error", err)
	}
}

// WriteListAnswer answers r with list, and keeps the answer under key where ownerHeld allows it.
func (s *Server) WriteListAnswer(w http.ResponseWriter, r *http.Request, key ListAnswerKey, list any, ownerHeld bool) {
	body, gzipped, err := encodeListAnswer(list, key.Gzip)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteKeptListAnswer(w, key, body, gzipped, ownerHeld)
}

func (s *Server) WriteKeptListAnswer(w http.ResponseWriter, key ListAnswerKey, body ListAnswerBytes, gzipped, ownerHeld bool) {
	if ownerHeld && gzipped == key.Gzip {
		s.Hooks.AroundListKeep(key.Begun, func() { s.ListAnswers.keep(key, body) })
	}
	writeListAnswerBytes(w, gzipped, body)
}

// WritePastListAnswer answers r with list as it stood at cut. The answer is never kept.
func (s *Server) WritePastListAnswer(w http.ResponseWriter, r *http.Request, cut asof.Cut, list any, trees bool) {
	encoded, _, err := encodeListAnswer(list, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	_, _ = hash.Write(encoded)
	if AnswerNotModified(w, r, s.ListETag(hash, trees)) {
		return
	}
	writeListAnswerBytes(w, false, encoded)
}

func encodeListAnswer(list any, compress bool) (body ListAnswerBytes, gzipped bool, err error) {
	var encoded bytes.Buffer
	if !compress {
		if err := json.NewEncoder(&encoded).Encode(list); err != nil {
			return nil, false, fmt.Errorf("encode the list answer: %w", err)
		}
		return encoded.Bytes(), false, nil
	}
	writer := AcquireGzip(&encoded)
	defer ReleaseGzip(writer)
	plain := countedWriter{out: writer}
	if err := encodeJSONLine(&plain, list); err != nil {
		return nil, false, fmt.Errorf("encode the compressed list answer: %w", err)
	}
	if plain.count < CompressibleMinimum {
		return encodeListAnswer(list, false)
	}
	if err := writer.Close(); err != nil {
		return nil, false, fmt.Errorf("close the compressed list answer: %w", err)
	}
	return bytes.Clone(encoded.Bytes()), true, nil
}

type countedWriter struct {
	out   io.Writer
	count int
}

func (w *countedWriter) Write(body []byte) (int, error) {
	written, err := w.out.Write(body)
	w.count += written
	return written, err
}

// ListAnswerKeyFor is the key of a kept list answer. The answer of a caller from whom rows are
// hidden is kept and written plain, since the route's layers still take the origins of hidden
// agents out of it.
func ListAnswerKeyFor(r *http.Request, route, owner, etag string) ListAnswerKey {
	sight := ListAnswerSight(r.Context())
	return ListAnswerKey{
		route: route,
		owner: owner,
		Etag:  etag,
		Sight: sight,
		Gzip:  sight == "" && AcceptsEncoding(r.Header.Get("Accept-Encoding"), CompressedEncoding),
	}
}

func ListAnswerSight(ctx context.Context) string {
	viewer, held := ViewerFrom(ctx)
	switch {
	case !held:
		return "unresolved"
	case access.SeesEveryRow(viewer):
		return ""
	}
	digest := sha256.New()
	for _, project := range viewer.Sees {
		digest.Write([]byte(project))
		digest.Write([]byte{0})
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// SightedTag is etag for a reader who sees every row, and for any other reader a tag that also names what they see, so
// that an answer from before something was hidden from them is sent again.
func SightedTag(ctx context.Context, etag string) string {
	if !ViewerHidesRows(ctx) {
		return etag
	}
	sum := sha256.Sum256([]byte(etag + ListAnswerSight(ctx)))
	return QuotedTag(sum[:])
}

func (s *Server) ListETag(hash hash.Hash, trees bool) string {
	_, _ = fmt.Fprintf(hash, "trees=%t\nparser=%d\nschema=%q\nbuild=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), pmdoc.ServedSchema().Digest(), s.Deps.BuildCommit)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func AnswerNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	return AnswerTagNotModified(w, r, SightedTag(r.Context(), etag))
}

// AnswerTagNotModified is AnswerNotModified for a tag that a write takes back in If-Match, so that
// each reader is sent the tag itself.
func AnswerTagNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	var matches bool
	if RequestAPIVersion(r) == ApiV1 {
		matches = r.Header.Get("If-None-Match") == etag
	} else {
		matches = IfNoneMatchMatches(r.Header.Values("If-None-Match"), etag)
	}
	if !matches {
		return false
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}
