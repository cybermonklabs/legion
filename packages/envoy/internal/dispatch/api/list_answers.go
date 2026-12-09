package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An issue's comment list and its activity feed are the two answers a dashboard tab reads again
// and again, and under `Dispatch-Trees: 1` each carries the display tree of every stored text
// beside the markdown (display_trees.go), which makes those answers several times larger. Both
// now answer under an ETag, so an unchanged list costs its reader no bytes and no parse, and both
// keep what they last answered here, so an unchanged list costs this server no encode and no
// compression either.
//
// Where this sits against the compression layer: the kept bytes are the bytes that go on the
// wire, compressed, so writing them sets `Content-Encoding` here rather than leaving the layer
// above to compress them a second time. compressAnswers leaves an answer that already carries an
// encoding exactly as the handler wrote it (compressibleAnswer), so nothing compresses twice;
// what this writes for a caller that takes no gzip carries no encoding and that layer leaves it
// alone too, since it only ever compresses what it is given, and it is given the final bytes.
// The compression this does is the compression that layer would have done - one pool of
// compressors, one level, one threshold (gzipListAnswer) - so a caller is sent the bytes it was
// sent before any of this existed.
//
// Each content coding takes an entry of its own rather than one entry serving both: what is kept
// is what goes on the wire, and one shared entry would mean compressing on every gzip read or
// expanding on every read without it, which is the work the cache exists to remove. The cost is
// one body held twice at most, under a bound that holds whole answers anyway.
//
// Both shortcuts, the 304 under a validator of metadata and the kept bytes, are for a reader that
// sees every project (model.Viewer.SeesEveryProject) alone. Any other reader's list holds what its
// sight decides outside the list's own rows: each delivery to a session it does not see is masked
// (maskCommentDeliveryReads, maskDeliveryEvents), and an ask event's referenced_by_count leaves out
// the backlinks from projects it does not see (attachAskEventFields). Its sight moves with no
// write that either validator reads - a session acts in another project, a project is made
// private, an access list changes - so such a reader's list is read whole on every request and
// goes out under a validator of its own bytes (sightBound, writeSightBoundListAnswer).

// listAnswerCacheBytes bounds the answers kept here. 64 MiB holds the warm lists of a few
// thousand issues at the size the trees make them, which is every list a deployment's readers
// touch in a working day; it is the bound the display trees of the same process are held to
// (pmdoc.DisplayCacheBytes), a bound a server carries beside its pools rather than a target to
// fill. The bound is on what each entry really holds, which this file counts for every entry it
// keeps (listAnswerEntrySize).
const listAnswerCacheBytes = 64 << 20

// listAnswerEntryBytes is what one entry costs beyond the answer's buffer and the bytes of the
// key's own strings: the map's slot, the list's element and the entry (bytelru), the key held in
// both the map's slot and the entry, each copy with the three string headers of route, owner and
// etag, and the entry's slice header of the answer. It is a round number above what those come to
// on a 64-bit build, because the figure it keeps honest is the memory a flood of tiny answers
// under keys a caller chooses takes, and that flood is all entry and no answer.
const listAnswerEntryBytes = 256

// The lists kept here, each named by its route, so one issue's comment list and its activity
// feed never share an entry, and the comment list of /api/v1, a bare array, and of /api/v2, one
// page of an envelope, never answer for each other: each version's route is the key's own.
const (
	commentListRoute   = http.MethodGet + " /api/v1/issues/{key}/comments"
	commentListV2Route = http.MethodGet + " /api/v2/issues/{key}/comments"
	eventFeedRoute     = http.MethodGet + " /api/v1/issues/{key}/events"
)

// listAnswerKey is everything that decides one list answer's bytes. The ETag carries what the
// answer is made of - for the feed the issue's event sequence and the paging query, for the
// comment list the answer's own bytes - and, for both, the trees variant, the display parser
// version and the build (listETag), so a deploy of any kind and a caller that changes its header
// both land on keys of their own. Beside it the key names the route and its owner, which the
// ETag of neither list carries, and the content coding the caller takes, which decides whether
// the entry holds the compressed form or the plain one.
//
// The owner is the owner exactly as the request spelled it, which a signed-in caller chooses and
// which is as long as it likes to make it, so the bytes of the key are charged to the entry that
// holds it (listAnswerEntrySize) and an answer for an owner no row holds is never kept at all
// (writeListAnswer).
//
// It names no viewer: only a reader that sees every project is written a kept answer or keeps one
// (sightBound), and such an answer is every such reader's.
type listAnswerKey struct {
	route string
	owner string
	etag  string
	gzip  bool
}

// listAnswerBytes is one answer exactly as it goes on the wire, under the coding its key names.
type listAnswerBytes []byte

// listAnswerCache is the answers one server keeps, with a count of those it has written. The
// count is what a test reads to tell a kept answer from one made again, as it reads
// pmdoc.DisplayTreeBuilds to tell a stored tree from one parsed again; nothing else reads it.
type listAnswerCache struct {
	*bytelru.Cache[listAnswerKey, listAnswerBytes]
	writes atomic.Uint64
}

func newListAnswerCache() *listAnswerCache {
	return &listAnswerCache{Cache: bytelru.New[listAnswerKey, listAnswerBytes](listAnswerCacheBytes)}
}

// answer writes the answer kept under key and reports whether it had one. Every method here
// takes a nil cache, which is a server a test built directly (directServer) rather than one
// register mounted: such a server keeps nothing and makes every answer the long way.
func (c *listAnswerCache) answer(w http.ResponseWriter, key listAnswerKey) bool {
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

// keep puts the bytes of one answer under its key, charged what the whole entry holds. The value
// is never written to again: a key carries the answer's ETag, so an entry under it holds the one
// answer that hashed to it.
func (c *listAnswerCache) keep(key listAnswerKey, body listAnswerBytes) {
	if c == nil {
		return
	}
	c.PutSize(key, body, listAnswerEntrySize(key, body))
}

// listAnswerEntrySize is what one kept answer costs this process: the whole backing array of the
// buffer handed over, not the part of it the answer fills - encodeListAnswer and gzipListAnswer
// both hand over a bytes.Buffer's array, which doubles its way up and ends half spare as often as
// not - the bytes of the key's own strings, and the entry itself. Charging the length of the
// answer alone would let a caller keep three-byte lists under keys of a megabyte until the
// process died, with the cache counting kilobytes.
func listAnswerEntrySize(key listAnswerKey, body listAnswerBytes) int64 {
	return int64(cap(body)) + int64(len(key.route)+len(key.owner)+len(key.etag)) + listAnswerEntryBytes
}

// answered is how many answers this cache has written since the process started.
func (c *listAnswerCache) answered() uint64 {
	if c == nil {
		return 0
	}
	return c.writes.Load()
}

// writeListAnswerBytes writes one list answer's final bytes: Dispatch's own JSON, under the gzip
// encoding when that is what the bytes carry.
func writeListAnswerBytes(w http.ResponseWriter, gzipped bool, body listAnswerBytes) {
	w.Header().Set("Content-Type", "application/json")
	if gzipped {
		w.Header().Set("Content-Encoding", compressedEncoding)
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write list answer failed", "error", err)
	}
}

// writeListAnswer writes encoded as the answer under key and keeps what it wrote. The caller has
// already compared the ETag, so what arrives here is an answer that goes out whole.
//
// ownerHeld is what the validator's read found: whether any row answers the owner the request
// named. An owner nothing holds is answered the empty list rather than a refusal, as both routes
// have always done, and that answer is kept under no key - the owner is the path the caller
// spelled, so a signed-in caller asking for one made-up owner after another would otherwise fill
// this cache with empty lists under keys of its own choosing.
func (s *server) writeListAnswer(w http.ResponseWriter, key listAnswerKey, encoded listAnswerBytes, ownerHeld bool) {
	body, gzipped := encoded, false
	if key.gzip && len(encoded) >= compressibleMinimum {
		compressed, err := gzipListAnswer(encoded)
		if err != nil {
			// A compressor that fails has written nothing the caller has seen, so the answer goes
			// out as the plain JSON it is - what a caller sending no Accept-Encoding is sent -
			// and nothing is kept under a key promising gzip.
			slog.Warn("dispatch: compress list answer failed", "route", key.route, "error", err)
		} else {
			body, gzipped = compressed, true
		}
	}
	if ownerHeld && gzipped == key.gzip {
		// The bytes carry the coding the key names, so a reader of this entry can be told what it
		// is being sent from the key alone. An answer under compressibleMinimum is left plain for
		// a caller that takes gzip (compressAnswers leaves it plain too) and is kept under no
		// key, which costs that caller nothing worth keeping: under a kilobyte, a warm read
		// encodes an answer that travels in the one segment it would travel in compressed.
		s.listAnswers.keep(key, body)
	}
	writeListAnswerBytes(w, gzipped, body)
}

// sightBound reports whether the request's viewer does not see every project, so that its list
// answer holds what its sight decides (list_answers.go's header): such a reader takes neither
// shortcut, the 304 under a validator of metadata or the kept bytes, and its list is read fresh and
// written by writeSightBoundListAnswer.
func sightBound(r *http.Request) bool {
	viewer, ok := store.ViewerFrom(r.Context())
	return ok && !viewer.SeesEveryProject()
}

// writeSightBoundListAnswer writes encoded, a list read fresh for a sight-bound reader
// (sightBound), and keeps it under no key. On /api/v2 it sets no ETag, so the conditional-read
// layer tags it with the hash of the bytes it sends and answers a reader that holds that tag 304
// (tagAnswers). On /api/v1, where that layer is not mounted, it goes out under an ETag that hashes
// its own bytes, closed with the lines every list ETag carries (listETag), and a reader whose
// If-None-Match names that ETag is answered 304 (answerNotModified). On either version the
// validator moves whenever the reader's sight changes what the answer holds.
func (s *server) writeSightBoundListAnswer(w http.ResponseWriter, r *http.Request, encoded listAnswerBytes, trees bool) {
	if requestAPIVersion(r) == apiV1 {
		hash := sha256.New()
		_, _ = hash.Write(encoded)
		if answerNotModified(w, r, s.listETag(hash, trees)) {
			return
		}
	}
	writeListAnswerBytes(w, false, encoded)
}

// writePastListAnswer writes encoded as a list answer at cut, the comment list's or the feed's.
// Its ETag hashes the cut and the answer's own bytes, closed with the lines both lists' ETags
// carry (listETag): an answer at a cut can move with no write its validator of metadata reads (a
// post deleted after the cut reads as deleted at it), and an ETag that names its cut is never a
// present answer's or another cut's. It is kept under no key, since the kept answers name no cut,
// and it goes out as plain JSON: the writer of a past-time answer takes out the members it leaves
// out (pastAnswer), and compressAnswers compresses what that writer writes.
func (s *server) writePastListAnswer(w http.ResponseWriter, r *http.Request, cut asof.Cut, encoded listAnswerBytes, trees bool) {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	_, _ = hash.Write(encoded)
	if answerNotModified(w, r, s.listETag(hash, trees)) {
		return
	}
	writeListAnswerBytes(w, false, encoded)
}

// encodeListAnswer is body encoded exactly as WriteJSON writes it, trailing newline and all, so
// the bytes a list answers with are the bytes it answered with before any of them were kept.
func encodeListAnswer(body any) (listAnswerBytes, error) {
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(body); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	return encoded.Bytes(), nil
}

// gzipListAnswer is encoded compressed as the compression layer would have compressed it on its
// way out: the same encoding, the same level and the same pool of compressors, which is that
// layer's own (acquireGzip), so the kept bytes are the bytes that layer would have sent.
func gzipListAnswer(encoded listAnswerBytes) (listAnswerBytes, error) {
	var compressed bytes.Buffer
	// These answers compress by a factor of ten or more, so a buffer that starts near the result
	// allocates once instead of doubling its way up from nothing.
	compressed.Grow(len(encoded)/8 + 64)
	writer := acquireGzip(&compressed)
	defer releaseGzip(writer)
	if _, err := writer.Write(encoded); err != nil {
		return nil, fmt.Errorf("compress the list answer: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close the compressed list answer: %w", err)
	}
	return compressed.Bytes(), nil
}

// listAnswerKeyFor is the entry key of one list answer: the route and the owner the request
// names, the answer's own ETag, and whether this caller takes gzip, which decides which form of
// the answer it is sent and which form the entry holds.
func listAnswerKeyFor(r *http.Request, route, owner, etag string) listAnswerKey {
	return listAnswerKey{
		route: route,
		owner: owner,
		etag:  etag,
		gzip:  AcceptsEncoding(r.Header.Get("Accept-Encoding"), compressedEncoding),
	}
}

// listETag closes a hash with the three lines both lists' ETags and an issue's references read's
// (referencesETag) carry, and answers the validator itself: the hash's hex in double quotes. The
// trees variant is in the hash rather than left to `Vary: Dispatch-Trees` alone, so a caller that
// gains or drops the header can never match an ETag given for the other reading however a cache
// between it and Dispatch behaves - a list of nothing answers the same bytes either way, and
// would otherwise share one. The parser version is in it for the same reason across a deploy: a
// build that reads markdown differently answers different trees, and every validator the build
// before it gave is then another reading's.
//
// The build commit is in it because the parser version moves for a change to what a tree holds
// and for nothing else, while a deploy can change what these lists carry in a dozen other ways:
// a new field, a shaper that fills one it filled wrongly, a fix to the trees hung on a reply
// block. The browser revalidates with the body it holds (web/src/api/client.ts sets no cache
// mode), so without it every open tab would be answered 304 against the build before this one
// and keep the old body until the issue's next write, and the two builds of a rolling deploy
// would give one validator for two different answers - which the dashboard's own page already
// avoids by naming its build in its ETag (routes.pageTag). It is the commit the process was
// handed at boot (Deps.BuildCommit, which says what an unstamped build hashes).
func (s *server) listETag(hash hash.Hash, trees bool) string {
	_, _ = fmt.Fprintf(hash, "trees=%t\nparser=%d\nbuild=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.deps.BuildCommit)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

// answerNotModified answers a request whose If-None-Match names etag, and reports whether it did.
// On /api/v1 the field names etag only where its first field line is exactly etag (Header.Get),
// so that each /api/v1 status stays as it is: `*`, the tag marked weak, a list that names it, and
// a second field line that names it after another first line answer 200 there. On /api/v2 the
// field is read as every /api/v2 route reads it, by RFC 9110 §13.1.2 (ifNoneMatchMatches): a list
// of tags, compared weakly, or `*`. The ETag goes on the answer either way, as RFC 9110 §15.4.5
// asks of a 304, and so do the two Vary headers every route carries (varyOnDisplayTrees,
// compressAnswers), which the layers above this one have already set on both answers. On a /api/v2
// route the conditional-read layer passes both answers through with this ETag and adds their
// Cache-Control (tagAnswers).
func answerNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	var matches bool
	if requestAPIVersion(r) == apiV1 {
		matches = r.Header.Get("If-None-Match") == etag
	} else {
		matches = ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag)
	}
	if !matches {
		return false
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}
