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

type ListAnswerCache struct {
	*bytelru.Cache[ListAnswerKey, ListAnswerBytes]
	writes atomic.Uint64
}

func (c *ListAnswerCache) Answer(w http.ResponseWriter, key ListAnswerKey) bool {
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
	passProjectedAnswer(w)
	w.Header().Set("Content-Type", "application/json")
	if gzipped {
		w.Header().Set("Content-Encoding", CompressedEncoding)
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write list answer failed", "error", err)
	}
}

func (s *Server) WriteListAnswer(w http.ResponseWriter, key ListAnswerKey, encoded ListAnswerBytes, ownerHeld bool) {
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
		s.ListAnswers.keep(key, body)
	}
	writeListAnswerBytes(w, gzipped, body)
}

func (s *Server) WritePastListAnswer(w http.ResponseWriter, r *http.Request, cut asof.Cut, encoded ListAnswerBytes, trees bool) {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	_, _ = hash.Write(encoded)
	if AnswerNotModified(w, r, s.ListETag(hash, trees)) {
		return
	}
	writeListAnswerBytes(w, false, encoded)
}

// EncodeListAnswer is body as JSON without the agents and the posts that ctx's reader does not see.
func (s *Server) EncodeListAnswer(ctx context.Context, body any) (ListAnswerBytes, error) {
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(body); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	redacted, _, err := s.redactHiddenActors(ctx, encoded.Bytes())
	if err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	texts := [][]byte{redacted}
	if _, err := hideNamedPosts(ctx, s.Deps.Store.Pool, texts); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	return texts[0], nil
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

func ListAnswerKeyFor(r *http.Request, route, owner, etag string) ListAnswerKey {
	return ListAnswerKey{
		route: route,
		owner: owner,
		Etag:  etag,
		Sight: ListAnswerSight(r.Context()),
		gzip:  AcceptsEncoding(r.Header.Get("Accept-Encoding"), CompressedEncoding),
	}
}

// ListAnswerSight names what the reader of ctx sees, for a tag that must change with it, and is empty for one who sees every row.
func ListAnswerSight(ctx context.Context) string {
	viewer := ViewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return ""
	}
	digest := sha256.New()
	for _, project := range viewer.Sees {
		digest.Write([]byte(project))
		digest.Write([]byte{0})
	}
	_, _ = fmt.Fprintf(digest, "open=%t\nrestricted=%t\nheld_to=%q\n", viewer.Open, viewer.Restricted, viewer.HeldTo)
	if !viewer.Open {
		_, _ = fmt.Fprintf(digest, "person=%q\nsession=%q\n", viewer.Person, viewer.Session)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// SightedTag is etag for a reader who sees every row, and for any other reader a tag that also names what they see, so
// that an answer from before something was hidden from them is sent again.
func SightedTag(ctx context.Context, etag string) string {
	ctx = withAnswerViewer(ctx)
	if !ViewerHidesRows(ctx) {
		return etag
	}
	sum := sha256.Sum256([]byte(etag + ListAnswerSight(ctx)))
	return QuotedTag(sum[:])
}

func (s *Server) ListETag(hash hash.Hash, trees bool) string {
	_, _ = fmt.Fprintf(hash, "trees=%t\nparser=%d\nbuild=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.Deps.BuildCommit)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func AnswerNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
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
