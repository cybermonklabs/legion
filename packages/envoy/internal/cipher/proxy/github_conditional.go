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

	"github.com/sjawhar/envoy/internal/clock"
)

const (
	githubBodyLimit       = 2 << 20
	githubCacheLimit      = 64 << 20
	githubCacheTTL        = time.Hour
	githubInitialBodySize = 32 << 10
	// 768 bytes cover the entry (256), two list nodes (128), body owner (16),
	// candidate/replay readers (128) and per-variant pointer backing (64).
	// Another 1024 cover the key and expiry indices, including growth and
	// compaction allocations. remove keeps both indices dense. Pointer-free
	// metadata and body allocations are charged separately.
	githubEntryOverhead = 768 + 1024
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
	uncompressed bool
	charge       int
	refs         int
	buffer       *githubBodyBuffer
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
	mu          sync.Mutex
	entries     map[githubDigest][]*list.Element
	indexKeys   int
	lru         list.List
	expiry      list.List // oldest storage at the back, independent of access order
	expiryNodes map[*list.Element]*list.Element
	expiryKeys  int
	bytes       int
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
		// Deleted variants must not leave a large, mostly empty backing array.
		if len(bucket) < cap(bucket)/2 {
			bucket = append([]*list.Element(nil), bucket...)
		}
		c.entries[entry.key] = bucket
	}
	// Go maps do not shrink on deletion. Keep their high-water allocation tied
	// to live keys so a fixed per-entry index allowance remains a bound.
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
	c.expiry.Remove(c.expiryNodes[element])
	delete(c.expiryNodes, element)
	if len(c.expiryNodes) == 0 {
		c.expiryNodes, c.expiryKeys = nil, 0
	} else if len(c.expiryNodes) < c.expiryKeys/2 {
		nodes := make(map[*list.Element]*list.Element, len(c.expiryNodes))
		for access, expiry := range c.expiryNodes {
			nodes[access] = expiry
		}
		c.expiryNodes, c.expiryKeys = nodes, len(nodes)
	}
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
	for size > githubCacheLimit-c.bytes {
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
		charge: charge, refs: 1,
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
	// The old and new allocations coexist during the copy.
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

func (c *githubConditionalCache) get(key githubDigest, request githubRequestHeaders, now time.Time) *githubEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	for oldest := c.expiry.Back(); oldest != nil; oldest = c.expiry.Back() {
		element := oldest.Value.(*list.Element)
		if now.Before(element.Value.(*githubEntry).stored.Add(githubCacheTTL)) {
			break
		}
		c.remove(element)
	}
	for _, element := range c.entries[key] {
		entry := element.Value.(*githubEntry)
		if entry.matches(request) {
			c.lru.MoveToFront(element)
			entry.refs++
			return entry
		}
	}
	return nil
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

func (c *githubConditionalCache) insert(candidate *githubEntry, body []byte, now clock.Clock) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeOverlaps(candidate, nil)
	if c.entries == nil {
		c.entries = make(map[githubDigest][]*list.Element)
	}
	if c.expiryNodes == nil {
		c.expiryNodes = make(map[*list.Element]*list.Element)
	}
	// Stamp under the index lock so storage order is also expiry order.
	candidate.body, candidate.stored = body, now.Now()
	element := c.lru.PushFront(candidate)
	c.entries[candidate.key] = append(c.entries[candidate.key], element)
	c.expiryNodes[element] = c.expiry.PushFront(element)
	c.indexKeys = max(c.indexKeys, len(c.entries))
	c.expiryKeys = max(c.expiryKeys, len(c.expiryNodes))
}

func (c *githubConditionalCache) replace(validated, updated *githubEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element := c.find(validated)
	if element == nil {
		// Reservation may have evicted this snapshot, or another call replaced it.
		c.releaseLocked(updated)
		return
	}
	updated.body, updated.stored = validated.body, validated.stored
	updated.uncompressed, updated.buffer = validated.uncompressed, validated.buffer
	updated.buffer.refs++
	element.Value = updated
	c.releaseLocked(validated)
	c.lru.MoveToFront(element)
	// The expiry node still points to this access node, in its original position.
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

// githubVarySize counts an upper bound before allocating matching metadata.
// Duplicate fields consume no additional matching slot, but remain charged.
func githubVarySize(header http.Header) (int, bool) {
	fields := 3
	for _, value := range header.Values("Vary") {
		for name := range strings.SplitSeq(value, ",") {
			name = strings.TrimSpace(name)
			if name == "*" {
				return 0, false
			}
			if name != "" {
				fields++
			}
		}
	}
	return fields, true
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
	if header.Get("ETag") == "" && header.Get("Last-Modified") == "" || len(header.Values("Set-Cookie")) != 0 || githubNoStore(header) {
		return 0, false
	}
	encoding := header.Values("Content-Encoding")
	if len(encoding) != 0 && (len(encoding) != 1 || !strings.EqualFold(strings.TrimSpace(encoding[0]), "gzip")) {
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

// githubResponseHeaders removes connection fields from an upstream answer's owned
// header map, just as ReverseProxy does before forwarding it. Trailers are never
// combined with stored metadata.
func githubResponseHeaders(header http.Header) http.Header {
	removeConnectionHeaders(header)
	header.Del("Transfer-Encoding")
	return header
}

type githubConditionalTransport struct {
	base       http.RoundTripper
	cache      *githubConditionalCache
	clock      clock.Clock
	result     *boundResult
	credential string
}

func (t *githubConditionalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	credentials := githubCredentials(r.Header)
	if t.credential != "" && !slices.Contains(credentials, t.credential) {
		credentials = append(credentials, t.credential)
	}
	// Presence, not just a nonempty value, makes a validator the caller's own.
	_, ownETag := r.Header["If-None-Match"]
	_, ownModified := r.Header["If-Modified-Since"]
	if ownETag || ownModified || r.URL.Path == "/rate_limit" {
		return t.base.RoundTrip(r)
	}
	noStore := githubNoStore(r.Header)
	request := githubHeaders(r.Header)
	authorization := request[githubHeaderName("Authorization")]
	key := githubHash(string(authorization[:]), r.URL.EscapedPath(), r.URL.RawQuery)
	entry := t.cache.get(key, request, t.clock.Now())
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
			// replay consumes get's snapshot reference, including on cache replacement.
			return t.replay(answer, entry, request, credentials, noStore), nil
		}
		t.result.cache = "changed"
		t.cache.drop(entry)
		// Admission accounts for the snapshot through the end of this round trip.
		defer t.cache.release(entry)
	}
	if noStore || answer.StatusCode != http.StatusOK || answer.ContentLength > githubBodyLimit {
		return answer, nil
	}
	header := githubResponseHeaders(answer.Header)
	held, _ := t.cache.prepare(key, request, header, credentials)
	if held == nil {
		return answer, nil
	}
	capacity := githubInitialBodySize
	if answer.ContentLength >= 0 {
		capacity = int(answer.ContentLength)
	}
	buffer, ok := t.cache.newBody(held, capacity)
	if !ok {
		t.cache.release(held)
		return answer, nil
	}
	held.uncompressed = answer.Uncompressed
	answer.Body = &githubStoreBody{ReadCloser: answer.Body, cache: t.cache, clock: t.clock, result: t.result, entry: held, credentials: credentials, buffer: buffer}
	return answer, nil
}

// replay transfers the snapshot reference to the returned body's Close.
func (t *githubConditionalTransport) replay(answer *http.Response, entry *githubEntry, request githubRequestHeaders, credentials []string, noStore bool) *http.Response {
	t.result.cache = "revalidated"
	answer.Body.Close()
	header := entry.header.Clone()
	update := githubResponseHeaders(answer.Header)
	update.Del("Content-Length")
	if entry.uncompressed {
		update.Del("Content-Encoding")
		update.Del("Content-Range")
	}
	for name, values := range update {
		header[name] = values
	}
	// A no-store answer reaches the caller without changing the stored metadata.
	if !noStore {
		updated, storable := t.cache.prepare(entry.key, request, header, credentials)
		encoding := header.Get("Content-Encoding")
		// Unchanged encoding was checked when this immutable body was stored.
		if updated != nil &&
			!strings.EqualFold(strings.TrimSpace(encoding), strings.TrimSpace(entry.header.Get("Content-Encoding"))) &&
			!t.cache.safeToStore(entry.body, encoding, credentials) {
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
}

func (b *githubStoreBody) discard() {
	b.cache.release(b.entry)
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
		if !b.cache.safeToStore(b.buffer, b.entry.header.Get("Content-Encoding"), b.credentials) {
			b.discard()
			return n, err
		}
		b.cache.insert(b.entry, b.buffer, b.clock)
		if b.result.cache == "none" {
			b.result.cache = "stored"
		}
		// insert transfers the candidate reference to the cache's indices.
		b.entry, b.buffer, b.credentials = nil, nil, nil
	}
	return n, err
}

func (b *githubStoreBody) Close() error {
	b.discard()
	return b.ReadCloser.Close()
}
