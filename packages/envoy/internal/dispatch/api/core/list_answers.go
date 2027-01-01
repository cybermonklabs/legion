package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
		s.Hooks.AroundListKeep(key.Begun, func() { s.ListAnswers.Keep(key, body) })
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

// ListAnswerKeyFor is the key of a kept list answer. The answer of a caller from whom rows are
// hidden is kept and written plain, since the route's layers still take the origins of hidden
// agents out of it.
func ListAnswerKeyFor(r *http.Request, route, owner, etag string) ListAnswerKey {
	sight := ListAnswerSight(r.Context())
	return ListAnswerKey{
		Route: route,
		Owner: owner,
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

// TagOfBody is the tag of an answer's body. At the present it leaves out the as_of that the Dispatch-As-Of header
// repeats: that time moves with each read, also where everything else stands. At a past time as_of is the time
// that the request asks for, so it counts.
func TagOfBody(ctx context.Context, header http.Header, body []byte) string {
	sum := sha256.New()
	_, past := asof.CutFrom(ctx)
	if at := header.Get(contracts.DispatchAsOfHeader); at != "" && !past {
		member := []byte(`"as_of":"` + at + `"`)
		if start := bytes.LastIndex(body, member); start >= 0 {
			sum.Write(body[:start])
			body = body[start+len(member):]
		}
	}
	sum.Write(body)
	return QuotedTag(sum.Sum(nil))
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
