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
// Each reader's sight takes an entry of its own too, and a validator of its own. Two readers of one
// list can be answered different bytes: an ask's referenced_by_count is counted under the reader's
// row security (attachAskEventFields), and a delivery to a session the reader does not see is
// masked (maskCommentDeliveryReads, maskDeliveryEvents). The validator of metadata both lists
// read first moves for none of that, nor for a change of what the reader may see. So the kept
// answer's key and the ETag each carry the reader's sight (listAnswerSight) beside that content
// validator: a reader is written only bytes read under its own sight, and a reader whose sight
// changed is answered the list again rather than 304.

// listAnswerCacheBytes bounds the answers kept here. 64 MiB holds the warm lists of a few
// thousand issues at the size the trees make them, which is every list a deployment's readers
// touch in a working day; it is the bound the display trees of the same process are held to
// (pmdoc.DisplayCacheBytes), a bound a server carries beside its pools rather than a target to
// fill. The bound is on what each entry really holds, which this file counts for every entry it
// keeps (listAnswerEntrySize).
const listAnswerCacheBytes = 64 << 20

// listAnswerEntryBytes is what one entry costs beyond the answer's buffer and the bytes of the
// key's own strings: the map's slot, the list's element, the entry and the key inside it, which
// the slot and the entry each hold - three string headers, the coding and the sight's 32 bytes.
// It is a round number above what those come to on a 64-bit build, because the figure it keeps
// honest is the memory a flood of tiny answers under keys a caller chooses takes, and that flood
// is all entry and no answer.
const listAnswerEntryBytes = 320

// The lists kept here, each named by its route, so one issue's comment list and its activity
// feed never share an entry, and the comment list of /api/v1, a bare array, and of /api/v2, one
// page of an envelope, never answer for each other: each version's route is the key's own.
const (
	commentListRoute   = http.MethodGet + " /api/v1/issues/{key}/comments"
	commentListV2Route = http.MethodGet + " /api/v2/issues/{key}/comments"
	eventFeedRoute     = http.MethodGet + " /api/v1/issues/{key}/events"
)

// listAnswerKey is everything that decides one list answer's bytes. content is the list's content
// validator, made from metadata alone: for the feed the issue's event sequence and the paging
// query, for the comment list its watermark, its owner's event sequence and its page - and, for
// both, the trees variant, the display parser version and the build (listETag), so a deploy of
// any kind and a caller that changes its header both land on keys of their own. Beside it the key
// names the route and its owner, which the feed's content validator does not carry, the content
// coding the caller takes, which decides whether the entry holds the compressed form or the plain
// one, and the reader's sight (listAnswerSight), which decides which rows and counts the answer
// was read with. Two requests share a kept answer only where both the content validator and the
// sight are equal.
//
// The owner is the owner exactly as the request spelled it, which a signed-in caller chooses and
// which is as long as it likes to make it, so the bytes of the key are charged to the entry that
// holds it (listAnswerEntrySize) and an answer for an owner no row holds is never kept at all
// (writeListAnswer).
//
// The sight is read from the request beside the ETag's (listAnswerETag), never out of it: the key
// and the validator each carry it, so neither hands a reader what another reader's sight read.
type listAnswerKey struct {
	route   string
	owner   string
	content string
	gzip    bool
	sight   store.ViewerDigest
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
// is never written to again: a key carries the answer's content validator and its reader's sight,
// so an entry under it holds the one answer that those decided.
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
	return int64(cap(body)) + int64(len(key.route)+len(key.owner)+len(key.content)) + listAnswerEntryBytes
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

// writePastListAnswer writes encoded as a list answer at cut, the comment list's or the feed's.
// Its ETag hashes the cut and the answer's own bytes, closed with the lines both lists' validators
// carry (listETag), with the reader's sight added as every present answer's ETag adds it
// (listAnswerETag): an answer at a cut can move with no write its validator of metadata reads (a
// post deleted after the cut reads as deleted at it), and an ETag that names its cut is never a
// present answer's or another cut's. It is kept under no key, since the kept answers name no cut,
// and it goes out as plain JSON: the writer of a past-time answer takes out the members it leaves
// out (pastAnswer), and compressAnswers compresses what that writer writes.
func (s *server) writePastListAnswer(w http.ResponseWriter, r *http.Request, cut asof.Cut, encoded listAnswerBytes, trees bool) {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	_, _ = hash.Write(encoded)
	if answerNotModified(w, r, listAnswerETag(s.listETag(hash, trees), listAnswerSight(r))) {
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
// names, the answer's content validator, whether this caller takes gzip, which decides which form
// of the answer it is sent and which form the entry holds, and the reader's sight.
func listAnswerKeyFor(r *http.Request, route, owner, content string, sight store.ViewerDigest) listAnswerKey {
	return listAnswerKey{
		route:   route,
		owner:   owner,
		content: content,
		gzip:    AcceptsEncoding(r.Header.Get("Accept-Encoding"), compressedEncoding),
		sight:   sight,
	}
}

// listAnswerSight is the request's sight: the digest of the viewer settings the request pool
// sends for it (store.ViewerSettingsDigest), which decide every row a list answer is read from.
// They decide what the answer masks too: a mask of the sessions a reader does not see first asks
// whether the viewer sees every project (model.Viewer.SeesEveryProject), which its open and
// private settings answer for every viewer but the server's own, whose settings answer it the
// same way (model.ServerViewer), and then reads the sessions it sees through the request pool.
// Every viewer that sees every project has one sight (everyProjectSight): every policy passes it
// every row by its fast path and no mask reads anything for it, so each such reader is answered
// the same bytes, and they share one kept answer, as every reader did before a project could be
// private, where a digest of each one's settings would keep a copy per person and per session.
// withViewer puts a viewer on every request a route serves; a request that carries none, a
// handler a test serves outside it, is digested as the viewer that sees no project, which is how
// withViewer serves a caller that resolves to nobody.
func listAnswerSight(r *http.Request) store.ViewerDigest {
	viewer, ok := store.ViewerFrom(r.Context())
	if ok && viewer.SeesEveryProject() {
		return everyProjectSight
	}
	return store.ViewerSettingsDigest(viewer)
}

// everyProjectSight is the sight of every viewer that sees every project (listAnswerSight): a
// digest of its own words, so it is no viewer's settings digest and not the zero digest that
// store.ViewerSettingsDigest answers for settings it cannot encode.
var everyProjectSight = store.ViewerDigest(sha256.Sum256([]byte("dispatch list answer sight: a viewer that sees every project")))

// listAnswerETag is the ETag a kept list answers under: its content validator (listAnswerKey)
// with the reader's sight hashed in after it, the hash's hex in double quotes. The content
// validator is read from metadata that moves for no change of what a reader may see, so an ETag
// of it alone would answer 304 to a reader whose access was taken away since it was given the
// body it holds, and to a reader holding a validator that another reader's sight read. Two
// requests of one sight are still answered 304 for an unchanged list.
func listAnswerETag(content string, sight store.ViewerDigest) string {
	// A content validator is 66 bytes, so the input is written where it allocates nothing.
	var buffer [128]byte
	sum := sha256.Sum256(append(append(buffer[:0], content...), sight[:]...))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// listETag closes a hash with the three lines both lists' content validators and an issue's
// references read's (referencesETag) carry, and answers the validator itself: the hash's hex in
// double quotes; a list's ETag adds the reader's sight to it (listAnswerETag). The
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
// The ETag goes on the answer either way, as RFC 9110 §15.4.5 asks of a 304, and so do the two
// Vary headers every route carries (varyOnDisplayTrees, compressAnswers), which the layers above
// this one have already set on both answers.
func answerNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") != etag {
		return false
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}

// keptListAnswer answers a kept list's read from what is decided of it before its rows are read,
// under one sight, the request's (listAnswerSight), so its ETag and its key always carry the same
// one: a 304 to a request whose If-None-Match names the ETag of content under that sight
// (listAnswerETag, answerNotModified), else the bytes kept under the key of route, owner and
// content under that sight (listAnswerKeyFor, listAnswerCache.answer). It answers that key, under
// which the read keeps the answer it makes, and whether it answered the request.
func (s *server) keptListAnswer(w http.ResponseWriter, r *http.Request, route, owner, content string) (listAnswerKey, bool) {
	sight := listAnswerSight(r)
	if answerNotModified(w, r, listAnswerETag(content, sight)) {
		return listAnswerKey{}, true
	}
	key := listAnswerKeyFor(r, route, owner, content, sight)
	return key, s.listAnswers.answer(w, key)
}
