package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const listAnswerEntryBytes = 256

const (
	commentListRoute = http.MethodGet + " /api/v1/issues/{key}/comments"
)

type ListAnswerKey struct {
	route string
	owner string
	Etag  string `json:"-" dispatch:"private"`
	Sight string `json:"-" dispatch:"private"`
	gzip  bool
}

type ListAnswerBytes []byte

type PreparedListAnswer struct {
	key         ListAnswerKey
	Etag        string          `json:"-" dispatch:"private"`
	Body        ListAnswerBytes `json:"-" dispatch:"private"`
	NotModified bool            `json:"-" dispatch:"private"`
	cached      bool
	Keep        bool `json:"-" dispatch:"private"`
	Private     bool `json:"-" dispatch:"private"`
}

func (s *Server) PrepareListAnswer(r *http.Request, key ListAnswerKey) (PreparedListAnswer, bool) {
	answer := PreparedListAnswer{key: key, Etag: SightedTag(r.Context(), key.Etag)}
	if RequestETagMatches(r, answer.Etag) {
		answer.NotModified = true
		return answer, true
	}
	if s.ListAnswers != nil {
		if body, held := s.ListAnswers.Get(key); held {
			answer.Body, answer.cached = body, true
			return answer, true
		}
	}
	return answer, false
}

func (s *Server) WritePreparedListAnswer(w http.ResponseWriter, answer PreparedListAnswer) {
	if answer.Private {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	if answer.Etag != "" {
		w.Header().Set("ETag", answer.Etag)
	}
	switch {
	case answer.NotModified:
		w.WriteHeader(http.StatusNotModified)
	case answer.cached:
		s.ListAnswers.writes.Add(1)
		writeListAnswerBytes(w, answer.key.gzip, answer.Body)
	default:
		s.writeListAnswer(w, answer.key, answer.Body, answer.Keep)
	}
}

type ListAnswerCache struct {
	*bytelru.Cache[ListAnswerKey, ListAnswerBytes]
	writes atomic.Uint64
}

func (c *ListAnswerCache) answer(w http.ResponseWriter, key ListAnswerKey) bool {
	if c == nil {
		return false
	}
	kept, held := c.Get(key)
	if !held {
		return false
	}
	writeListAnswerBytes(w, key.gzip, kept)
	c.writes.Add(1)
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

func (c *ListAnswerCache) answered() uint64 {
	if c == nil {
		return 0
	}
	return c.writes.Load()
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

// CommentListV2 is a list of comments read under one block schema: the tag that names it, the basis
// that says whether its answer may be kept, and the read of its rows. Read reads for the request's
// own viewer, whose sight Etag names: a list for a later one would be kept under a sight that is not
// its own.
type CommentListV2 struct {
	Etag  string              `json:"-" dispatch:"private"`
	Basis CommentListBasis    `json:"-" dispatch:"private"`
	Read  func() (any, error) `json:"-" dispatch:"private"`
}

// AnswerCommentListV2 answers the list that list names: with 304 to a request that holds it, else with
// the answer kept for it, else with the rows it reads, which are kept where its basis allows it. route
// and owner are the kept answer's. list and its read run again for each block schema that is installed
// while they draw the rows' trees.
func (s *Server) AnswerCommentListV2(w http.ResponseWriter, r *http.Request, route, owner string, list func(r *http.Request, schema pmdoc.Schema) (CommentListV2, error)) {
	answer, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, schema pmdoc.Schema) (PreparedListAnswer, error) {
		r := r.WithContext(ctx)
		named, err := list(r, schema)
		if err != nil {
			return PreparedListAnswer{}, err
		}
		answer, held := s.PrepareListAnswer(r, ListAnswerKeyFor(r, route, owner, named.Etag))
		if held {
			return answer, nil
		}
		rows, err := named.Read()
		if err != nil {
			return PreparedListAnswer{}, err
		}
		if err := texttrees.DisplayError(ctx); err != nil {
			return PreparedListAnswer{}, err
		}
		answer.Body, err = EncodeListAnswer(rows)
		answer.Keep = named.Basis.Keeps()
		return answer, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WritePreparedListAnswer(w, answer)
}

func (s *Server) writeListAnswer(w http.ResponseWriter, key ListAnswerKey, encoded ListAnswerBytes, ownerHeld bool) {
	body, gzipped := encoded, false
	if key.gzip && len(encoded) >= CompressibleMinimum {
		compressed, err := gzipListAnswer(encoded)
		if err != nil {
			slog.Warn("dispatch: compress list answer failed", "route", key.route, "error", err)
		} else {
			body, gzipped = compressed, true
		}
	}
	s.writeKeptListAnswer(w, key, body, gzipped, ownerHeld)
}

func (s *Server) writeKeptListAnswer(w http.ResponseWriter, key ListAnswerKey, body ListAnswerBytes, gzipped, ownerHeld bool) {
	if ownerHeld && gzipped == key.gzip {
		keepDisplayResponse(w, func() { s.ListAnswers.keep(key, body) })
	}
	writeListAnswerBytes(w, gzipped, body)
}

func (s *Server) PastListETag(cut asof.Cut, encoded ListAnswerBytes, trees bool, schema pmdoc.Schema) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	_, _ = hash.Write(encoded)
	return s.ListETagUnder(hash, trees, schema)
}

func EncodeListAnswer(body any) (ListAnswerBytes, error) {
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(body); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	return encoded.Bytes(), nil
}

func gzipListAnswer(encoded ListAnswerBytes) (ListAnswerBytes, error) {
	var compressed bytes.Buffer
	compressed.Grow(len(encoded)/8 + 64)
	writer := AcquireGzip(&compressed)
	defer ReleaseGzip(writer)
	if _, err := writer.Write(encoded); err != nil {
		return nil, fmt.Errorf("compress the list answer: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close the compressed list answer: %w", err)
	}
	return compressed.Bytes(), nil
}

// ListAnswerKeyFor is the key of a kept list answer. The answer of a caller from whom rows are
// hidden is kept and written plain, since the route's layers still take the origins of hidden
// agents out of it.
func ListAnswerKeyFor(r *http.Request, route, owner, etag string) ListAnswerKey {
	sight := listAnswerSight(r.Context())
	return ListAnswerKey{
		route: route,
		owner: owner,
		Etag:  etag,
		Sight: sight,
		gzip:  sight == "" && AcceptsEncoding(r.Header.Get("Accept-Encoding"), CompressedEncoding),
	}
}

func listAnswerSight(ctx context.Context) string {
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
	sum := sha256.Sum256([]byte(etag + listAnswerSight(ctx)))
	return QuotedTag(sum[:])
}

func (s *Server) ListETag(hash hash.Hash, trees bool) string {
	return s.ListETagUnder(hash, trees, pmdoc.ServedSchema())
}

func (s *Server) ListETagUnder(hash hash.Hash, trees bool, schema pmdoc.Schema) string {
	_, _ = fmt.Fprintf(hash, "trees=%t\nparser=%d\nschema=%q\nbuild=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), schema.Digest(), s.Deps.BuildCommit)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func AnswerNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	return AnswerTagNotModified(w, r, SightedTag(r.Context(), etag))
}

// AnswerTagNotModified is AnswerNotModified for a tag that a write takes back in If-Match, so that
// each reader is sent the tag itself.
func AnswerTagNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	if !RequestETagMatches(r, etag) {
		return false
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}

func RequestETagMatches(r *http.Request, etag string) bool {
	if RequestAPIVersion(r) == ApiV1 {
		return r.Header.Get("If-None-Match") == etag
	}
	return IfNoneMatchMatches(r.Header.Values("If-None-Match"), etag)
}
