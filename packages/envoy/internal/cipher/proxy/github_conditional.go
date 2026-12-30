package proxy

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/hopheader"
)

const (
	githubBodyLimit       = 2 << 20
	githubCacheLimit      = 64 << 20
	githubCacheTTL        = time.Hour
	githubInitialBodySize = 32 << 10
)

// All request data retained by the cache is hashed, including header names and values.
// Length prefixes distinguish absent, empty and ordered multiple values without separators
// that a caller could also put in a value.
type githubDigest = [sha256.Size]byte
type githubRequestHeaders map[githubDigest]githubDigest

func githubHash(values ...string) githubDigest {
	h := sha256.New()
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(values)))
	h.Write(size[:])
	for _, value := range values {
		binary.BigEndian.PutUint64(size[:], uint64(len(value)))
		h.Write(size[:])
		io.WriteString(h, value)
	}
	var sum githubDigest
	h.Sum(sum[:0])
	return sum
}

func githubHeaderName(name string) githubDigest {
	return sha256.Sum256([]byte(strings.ToLower(name)))
}

func githubHeaders(header http.Header) githubRequestHeaders {
	out := make(githubRequestHeaders, len(header))
	for name, values := range header {
		out[githubHeaderName(name)] = githubHash(values...)
	}
	return out
}

type githubEntry struct {
	key          githubDigest
	request      []githubHeaderDigest
	header       githubStoredHeaders
	body         []byte
	stored       time.Time
	fresh        githubFreshCopy
	uncompressed bool
	gzip         bool
	charge       int
	keepExisting bool
	refs         int
	buffer       *githubBodyBuffer
	expiry       *list.Element // ordering links belong to the cache mutex, not snapshots
}

type githubFreshCopy struct {
	readAt, until time.Time
	invalidation  uint64
}

const githubFreshReadCharge = 256

type githubFreshReads struct {
	invalidation uint64
	count        int
}

func (e *githubEntry) matches(request githubRequestHeaders) bool {
	for _, field := range e.request {
		if field.value != request[field.name] {
			return false
		}
	}
	return true
}

// Each live entry owns one buffer reference, regardless of its snapshot count.
// A metadata replacement takes its buffer reference before releasing the old entry.
type githubBodyBuffer struct {
	charge int
	refs   int
}

// prepare creates one candidate reference. insert and replace consume it, even on
// failure. get adds a snapshot reference, which the caller releases or transfers
// to a replay body. Removing both indices releases only the cache's reference.
// All charges and reference counts belong to the cache mutex. Entries and buffers
// remain charged until their last owner releases them.
type githubConditionalCache struct {
	mu         sync.Mutex
	entries    map[githubDigest][]*list.Element
	indexKeys  int
	lru        list.List
	expiry     list.List // oldest storage at the back, independent of access order
	bytes      int
	maxBytes   int
	ttl        time.Duration
	freshReads map[githubDigest]*githubFreshReads
}

func (c *githubConditionalCache) remove(element *list.Element) {
	entry := element.Value.(*githubEntry)
	bucket := c.entries[entry.key]
	for i, candidate := range bucket {
		if candidate == element {
			bucket = slices.Delete(bucket, i, i+1)
			break
		}
	}
	if len(bucket) == 0 {
		delete(c.entries, entry.key)
	} else {
		if len(bucket) < cap(bucket)/2 {
			bucket = append([]*list.Element(nil), bucket...)
		}
		c.entries[entry.key] = bucket
	}
	if len(c.entries) == 0 {
		c.entries, c.indexKeys = nil, 0
	} else if len(c.entries) < c.indexKeys/2 {
		entries := make(map[githubDigest][]*list.Element, len(c.entries))
		for key, bucket := range c.entries {
			entries[key] = bucket
		}
		c.entries, c.indexKeys = entries, len(entries)
	}
	c.lru.Remove(element)
	c.expiry.Remove(entry.expiry)
	entry.expiry = nil
	c.releaseLocked(entry)
}

func (c *githubConditionalCache) releaseLocked(entry *githubEntry) {
	entry.refs--
	if entry.refs == 0 {
		c.bytes -= entry.charge
		if entry.buffer != nil {
			entry.buffer.refs--
			if entry.buffer.refs == 0 {
				c.bytes -= entry.buffer.charge
			}
		}
	}
}

func (c *githubConditionalCache) release(entry *githubEntry) {
	if entry == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseLocked(entry)
}

func (c *githubConditionalCache) reserveLocked(size int) bool {
	limit := c.maxBytes
	if limit == 0 {
		limit = githubCacheLimit
	}
	for size > limit-c.bytes {
		oldest := c.lru.Back()
		if oldest == nil {
			return false
		}
		c.remove(oldest)
	}
	c.bytes += size
	return true
}

func (c *githubConditionalCache) reserve(size int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reserveLocked(size)
}

func (c *githubConditionalCache) unreserve(size int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bytes -= size
}

// prepare shares the storage checks and metadata reservation for misses and 304s.
// header has already lost connection fields, but still belongs to the response.
// No retained metadata is allocated until its full charge has been reserved.
func (c *githubConditionalCache) prepare(key githubDigest, request githubRequestHeaders, header http.Header, credentials []string) (*githubEntry, bool) {
	if c.ttl == 0 && header.Get("ETag") == "" && header.Get("Last-Modified") == "" {
		return nil, false
	}
	encoding := header.Values("Content-Encoding")
	gzip := len(encoding) != 0
	if gzip && (len(encoding) != 1 || !strings.EqualFold(strings.TrimSpace(encoding[0]), "gzip")) {
		return nil, false
	}
	fields, storable := githubStorable(header, credentials)
	if !storable {
		return nil, false
	}
	charge := githubEntryCharge(fields, header)
	if !c.reserve(charge) {
		return nil, true
	}
	return &githubEntry{
		key: key, request: githubMatchingHeaders(request, header, fields), header: githubPackHeaders(header),
		gzip: gzip, charge: charge, refs: 1,
	}, true
}

func (c *githubConditionalCache) newBody(entry *githubEntry, capacity int) ([]byte, bool) {
	charge := githubAllocationCharge(capacity)
	if !c.reserve(charge) {
		return nil, false
	}
	entry.buffer = &githubBodyBuffer{charge: charge, refs: 1}
	return make([]byte, 0, capacity), true
}

func (c *githubConditionalCache) growBody(entry *githubEntry, buffer []byte, capacity int) ([]byte, bool) {
	charge := githubAllocationCharge(capacity)
	if !c.reserve(charge) {
		return nil, false
	}
	grown := make([]byte, len(buffer), capacity)
	copy(grown, buffer)
	c.mu.Lock()
	c.bytes -= entry.buffer.charge
	entry.buffer.charge = charge
	c.mu.Unlock()
	return grown, true
}

func (c *githubConditionalCache) get(key githubDigest, request githubRequestHeaders, clock clock.Clock) (*githubEntry, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := clock.Now()
	ttl := c.ttl
	if ttl == 0 {
		ttl = githubCacheTTL
	}
	for oldest := c.expiry.Back(); oldest != nil; oldest = c.expiry.Back() {
		element := oldest.Value.(*list.Element)
		if now.Before(element.Value.(*githubEntry).stored.Add(ttl)) {
			break
		}
		c.remove(element)
	}
	for _, element := range c.entries[key] {
		entry := element.Value.(*githubEntry)
		if !entry.matches(request) {
			continue
		}
		var age time.Duration
		if !entry.fresh.until.IsZero() {
			selected := clock.Now()
			if !selected.Before(entry.fresh.until) {
				continue
			}
			age = max(0, selected.Sub(entry.fresh.readAt))
		}
		c.lru.MoveToFront(element)
		entry.refs++
		return entry, age
	}
	return nil, 0
}

func (c *githubConditionalCache) invalidateFresh(key githubDigest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if reads := c.freshReads[key]; reads != nil {
		reads.invalidation++
	}
	for len(c.entries[key]) > 0 {
		c.remove(c.entries[key][0])
	}
}

func (c *githubConditionalCache) startFreshRead(key githubDigest) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	reads := c.freshReads[key]
	if reads == nil {
		if c.bytes+githubFreshReadCharge > c.maxBytes {
			return 0
		}
		c.bytes += githubFreshReadCharge
		if c.freshReads == nil {
			c.freshReads = make(map[githubDigest]*githubFreshReads)
		}
		reads = &githubFreshReads{invalidation: 1}
		c.freshReads[key] = reads
	}
	reads.count++
	return reads.invalidation
}

func (c *githubConditionalCache) finishFreshRead(key githubDigest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	reads := c.freshReads[key]
	reads.count--
	if reads.count == 0 {
		delete(c.freshReads, key)
		c.bytes -= githubFreshReadCharge
		if len(c.freshReads) == 0 {
			c.freshReads = nil
		}
	}
}

func (c *githubConditionalCache) find(entry *githubEntry) *list.Element {
	for _, element := range c.entries[entry.key] {
		if element.Value.(*githubEntry) == entry {
			return element
		}
	}
	return nil
}

func (c *githubConditionalCache) drop(entry *githubEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element := c.find(entry); element != nil {
		c.remove(element)
	}
}

func (c *githubConditionalCache) removeOverlaps(entry *githubEntry, except *list.Element) {
	for i := 0; i < len(c.entries[entry.key]); {
		element := c.entries[entry.key][i]
		if element != except && element.Value.(*githubEntry).overlaps(entry) {
			c.remove(element)
		} else {
			i++
		}
	}
}

func (c *githubConditionalCache) insert(candidate *githubEntry, body []byte, clock clock.Clock) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := clock.Now()
	if !candidate.fresh.until.IsZero() {
		obsolete := !now.Before(candidate.fresh.until)
		if candidate.fresh.invalidation != 0 {
			obsolete = obsolete || candidate.fresh.invalidation != c.freshReads[candidate.key].invalidation
		}
		for _, element := range c.entries[candidate.key] {
			held := element.Value.(*githubEntry)
			if candidate.fresh.readAt.Before(held.fresh.readAt) && held.overlaps(candidate) {
				obsolete = true
				break
			}
		}
		if obsolete {
			c.releaseLocked(candidate)
			return false
		}
	}
	if candidate.keepExisting {
		for _, element := range c.entries[candidate.key] {
			if element.Value.(*githubEntry).overlaps(candidate) {
				c.releaseLocked(candidate)
				return false
			}
		}
	}
	c.removeOverlaps(candidate, nil)
	if c.entries == nil {
		c.entries = make(map[githubDigest][]*list.Element)
	}
	candidate.body, candidate.stored = body, now
	element := c.lru.PushFront(candidate)
	c.entries[candidate.key] = append(c.entries[candidate.key], element)
	candidate.expiry = c.expiry.PushFront(element)
	c.indexKeys = max(c.indexKeys, len(c.entries))
	return true
}

func (c *githubConditionalCache) replace(validated, updated *githubEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element := c.find(validated)
	if element == nil {
		c.releaseLocked(updated)
		return
	}
	updated.body, updated.stored = validated.body, validated.stored
	updated.uncompressed, updated.buffer = validated.uncompressed, validated.buffer
	updated.buffer.refs++
	updated.expiry, validated.expiry = validated.expiry, nil
	element.Value = updated
	c.releaseLocked(validated)
	c.lru.MoveToFront(element)
	c.removeOverlaps(updated, element)
}

func githubNoStore(header http.Header) bool {
	for _, value := range header.Values("Cache-Control") {
		for _, directive := range strings.Split(value, ",") {
			name, _, _ := strings.Cut(directive, "=")
			if strings.EqualFold(strings.TrimSpace(name), "no-store") {
				return true
			}
		}
	}
	return false
}

// Response metadata and bodies can echo a credential in any field. Refuse storage rather
// than redact a response that must still reach the caller unchanged. These strings belong
// only to the round trip and its streaming reader, never to a cache entry or cache closure.
func githubCredentials(header http.Header) []string {
	var credentials []string
	for _, value := range header.Values("Authorization") {
		credentials = append(credentials, value)
		if _, token, ok := strings.Cut(value, " "); ok && token != "" {
			credentials = append(credentials, token)
		}
	}
	return credentials
}

func githubContainsCredential(value string, credentials []string) bool {
	for _, credential := range credentials {
		if credential != "" && strings.Contains(value, credential) {
			return true
		}
	}
	return false
}

func githubStorable(header http.Header, credentials []string) (int, bool) {
	if len(header.Values("Set-Cookie")) != 0 || githubNoStore(header) {
		return 0, false
	}
	for name, values := range header {
		for _, credential := range credentials {
			if credential != "" && strings.Contains(strings.ToLower(name), strings.ToLower(credential)) {
				return 0, false
			}
		}
		for _, value := range values {
			if githubContainsCredential(value, credentials) {
				return 0, false
			}
		}
	}
	return githubVarySize(header)
}

// githubConditionalTransport is one GET's way through the conditional cache. An entry's key is the
// hash of grant, the grant the call is handled for, beside the digest of the Authorization header
// after the credential swap, the escaped path and the raw query. So two grants that hold the same
// token bytes share no entry: neither sends the other's validator, and a 304 replays a stored body
// only to a request of the grant and the token it was stored under.
type githubConditionalTransport struct {
	base       http.RoundTripper
	cache      *githubConditionalCache
	clock      clock.Clock
	result     *boundResult
	credential string
	grant      string
}

// underGitHubGraphQL is whether path is GitHub's GraphQL endpoint, /graphql, or a path under it. A
// call there is no REST call: the conditional cache stores none of its answers and sends none of
// its validators (githubConditionalTransport), and none of its calls is a repeat
// (githubCalls.count).
func underGitHubGraphQL(path string) bool {
	return path == "/graphql" || strings.HasPrefix(path, "/graphql/")
}

func (t *githubConditionalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	_, ownETag := r.Header["If-None-Match"]
	_, ownModified := r.Header["If-Modified-Since"]
	if ownETag || ownModified || r.URL.Path == "/rate_limit" || underGitHubGraphQL(r.URL.Path) {
		return t.base.RoundTrip(r)
	}
	credentials := githubCredentials(r.Header)
	if t.credential != "" && !slices.Contains(credentials, t.credential) {
		credentials = append(credentials, t.credential)
	}
	noStore := githubNoStore(r.Header)
	request := githubHeaders(r.Header)
	authorization := request[githubHeaderName("Authorization")]
	key := githubHash(t.grant, string(authorization[:]), r.URL.EscapedPath(), r.URL.RawQuery)
	entry, _ := t.cache.get(key, request, t.clock)
	sent := r
	if entry != nil {
		sent = r.Clone(r.Context())
		if etag := entry.header.Get("ETag"); etag != "" {
			sent.Header.Set("If-None-Match", etag)
		} else {
			sent.Header.Set("If-Modified-Since", entry.header.Get("Last-Modified"))
		}
	}
	answer, err := t.base.RoundTrip(sent)
	if err != nil {
		t.cache.release(entry)
		return answer, err
	}
	if entry != nil {
		if answer.StatusCode == http.StatusNotModified {
			return t.replay(answer, entry, request, credentials, noStore), nil
		}
		t.result.cache = "changed"
		t.cache.drop(entry)
		defer t.cache.release(entry)
	}
	if !noStore {
		t.cache.capture(answer, key, request, credentials, t.clock, t.result, githubFreshCopy{}, false)
	}
	return answer, nil
}

func (t *githubConditionalTransport) rememberActionsCopy(r *http.Request, request githubRequestHeaders, answer *http.Response) {
	if len(r.Header.Values("If-None-Match")) != 0 || len(r.Header.Values("If-Modified-Since")) != 0 {
		return
	}
	authorization := request[githubHeaderName("Authorization")]
	key := githubHash(t.grant, string(authorization[:]), r.URL.EscapedPath(), r.URL.RawQuery)
	if entry, _ := t.cache.get(key, request, t.clock); entry != nil {
		t.cache.release(entry)
		return
	}
	credentials := githubCredentials(r.Header)
	if t.credential != "" && !slices.Contains(credentials, t.credential) {
		credentials = append(credentials, t.credential)
	}
	t.cache.capture(answer, key, request, credentials, t.clock, t.result, githubFreshCopy{}, true)
}

func (c *githubConditionalCache) capture(answer *http.Response, key githubDigest, request githubRequestHeaders, credentials []string, clock clock.Clock, result *boundResult, fresh githubFreshCopy, keepExisting bool) bool {
	if answer.StatusCode != http.StatusOK || answer.ContentLength > githubBodyLimit {
		return false
	}
	hopheader.Remove(answer.Header)
	held, _ := c.prepare(key, request, answer.Header, credentials)
	if held == nil {
		return false
	}
	capacity := githubInitialBodySize
	if answer.ContentLength >= 0 {
		capacity = int(answer.ContentLength)
	}
	buffer, ok := c.newBody(held, capacity)
	if !ok {
		c.release(held)
		return false
	}
	held.uncompressed = answer.Uncompressed
	held.fresh = fresh
	held.keepExisting = keepExisting
	body := &githubStoreBody{ReadCloser: answer.Body, cache: c, clock: clock, result: result, entry: held, credentials: credentials, buffer: buffer}
	if !fresh.until.IsZero() {
		body.trailers = &answer.Trailer
	}
	answer.Body = body
	return true
}

// replay transfers the snapshot reference to the returned body's Close.
func (t *githubConditionalTransport) replay(answer *http.Response, entry *githubEntry, request githubRequestHeaders, credentials []string, noStore bool) *http.Response {
	t.result.cache = "revalidated"
	answer.Body.Close()
	header := entry.header.Clone()
	hopheader.Remove(answer.Header)
	update := answer.Header
	update.Del("Content-Length")
	if entry.uncompressed {
		update.Del("Content-Encoding")
		update.Del("Content-Range")
	}
	for name, values := range update {
		header[name] = values
	}
	if !noStore {
		updated, storable := t.cache.prepare(entry.key, request, header, credentials)
		if updated != nil && updated.gzip != entry.gzip &&
			!t.cache.safeToStore(entry.body, updated.gzip, credentials) {
			t.cache.release(updated)
			storable = false
		}
		if !storable {
			t.cache.drop(entry)
		} else if updated != nil {
			t.cache.replace(entry, updated)
		}
	}
	answer.StatusCode, answer.Status = http.StatusOK, "200 OK"
	answer.Header = header
	answer.ContentLength = int64(len(entry.body))
	answer.Header.Set("Content-Length", strconv.Itoa(len(entry.body)))
	answer.Body = &githubReplayBody{reader: bytes.NewReader(entry.body), cache: t.cache, entry: entry}
	answer.TransferEncoding, answer.Trailer = nil, nil
	answer.Uncompressed = entry.uncompressed
	return answer
}

type githubReplayBody struct {
	reader *bytes.Reader
	cache  *githubConditionalCache
	entry  *githubEntry
}

func (b *githubReplayBody) Read(p []byte) (int, error) {
	if b.reader == nil {
		return 0, io.EOF
	}
	return b.reader.Read(p)
}

func (b *githubReplayBody) Close() error {
	b.reader = nil
	b.cache.release(b.entry)
	b.entry = nil
	return nil
}

// githubStoreBody tees only bytes that the reverse proxy consumes. EOF commits the entry.
// A partial read, a read error or the first byte beyond the bound discards the candidate.
type githubStoreBody struct {
	io.ReadCloser
	cache       *githubConditionalCache
	clock       clock.Clock
	result      *boundResult
	entry       *githubEntry
	credentials []string
	buffer      []byte
	trailers    *http.Header
}

func (b *githubStoreBody) discard() {
	b.cache.release(b.entry)
	b.reset()
}

func (b *githubStoreBody) reset() {
	if b.entry != nil && b.entry.fresh.invalidation != 0 {
		b.cache.finishFreshRead(b.entry.key)
	}
	b.entry, b.buffer, b.credentials = nil, nil, nil
}

func (b *githubStoreBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.entry == nil {
		return n, err
	}
	if len(b.buffer)+n > githubBodyLimit || err != nil && err != io.EOF {
		b.discard()
		return n, err
	}
	if needed := len(b.buffer) + n; needed > cap(b.buffer) {
		capacity := max(needed, min(2*cap(b.buffer), githubBodyLimit))
		grown, ok := b.cache.growBody(b.entry, b.buffer, capacity)
		if !ok {
			b.discard()
			return n, err
		}
		b.buffer = grown
	}
	b.buffer = append(b.buffer, p[:n]...)
	if err == io.EOF {
		if (b.trailers != nil && len(*b.trailers) != 0) || !b.cache.safeToStore(b.buffer, b.entry.gzip, b.credentials) {
			b.discard()
			return n, err
		}
		if stored := b.cache.insert(b.entry, b.buffer, b.clock); stored && b.result.cache == "none" {
			b.result.cache = "stored"
		}
		b.reset()
	}
	return n, err
}

func (b *githubStoreBody) Close() error {
	b.discard()
	return b.ReadCloser.Close()
}
