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
	githubBodyLimit  = 2 << 20
	githubCacheLimit = 64 << 20
	githubCacheTTL   = time.Hour
	// 512 bytes cover the entry (at most 256), list node (64), body owner (16),
	// candidate/replay readers (128) and per-variant pointer backing (32).
	// Another 1024 cover the per-key hash index, including growth/compaction
	// allocations. remove keeps both index levels dense. Pointer-free metadata
	// and body allocations are charged separately.
	githubEntryOverhead = 512 + 1024
)

// boundResult belongs to one forwarded call. The transport records the service's status
// before a conditional response can replace it. The body reader finishes the cache result
// before serveBound writes the call's line.
type boundResult struct {
	upstreamStatus int
	cache          string
}

type boundStatusTransport struct {
	base   http.RoundTripper
	result *boundResult
}

func (t *boundStatusTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if answer != nil {
		t.result.upstreamStatus = answer.StatusCode
	}
	return answer, err
}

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

// Revalidated entries share a body without charging it twice. All reference counts,
// including snapshots removed from the LRU, belong to the cache mutex.
type githubBodyBuffer struct {
	charge int
	refs   int
}

// githubConditionalCache owns immutable entries and reserves candidates before allocation.
// Removed entries stay charged while an in-flight validator or replay owns a snapshot.
type githubConditionalCache struct {
	mu         sync.Mutex
	entries    map[githubDigest][]*list.Element
	indexKeys  int
	lru        list.List
	bytes      int
	nextExpiry time.Time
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
	c.releaseLocked(entry)
}

func (c *githubConditionalCache) releaseLocked(entry *githubEntry) {
	entry.refs--
	if entry.refs == 0 {
		c.bytes -= entry.charge
		entry.buffer.refs--
		if entry.buffer.refs == 0 {
			c.bytes -= entry.buffer.charge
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

func (c *githubConditionalCache) get(key githubDigest, request githubRequestHeaders, now time.Time) *githubEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A removal may leave an earlier nextExpiry, which costs one extra sweep, never a
	// late expiry. Ordinary hits inspect only their own key's variants.
	if !now.Before(c.nextExpiry) {
		c.nextExpiry = time.Time{}
		for element := c.lru.Back(); element != nil; {
			previous := element.Prev()
			expires := element.Value.(*githubEntry).stored.Add(githubCacheTTL)
			if !now.Before(expires) {
				c.remove(element)
			} else if c.nextExpiry.IsZero() || expires.Before(c.nextExpiry) {
				c.nextExpiry = expires
			}
			element = previous
		}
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

func (c *githubConditionalCache) put(entry *githubEntry, validated *githubEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if validated != nil {
		// The caller reserved and allocated only the new metadata. Its reservation
		// may have evicted the validated entry; never resurrect that snapshot.
		if element := c.find(validated); element != nil {
			c.remove(element)
		} else {
			c.bytes -= entry.charge
			return
		}
		entry.refs = 1
		entry.buffer.refs++
	} else {
		for i := 0; i < len(c.entries[entry.key]); {
			element := c.entries[entry.key][i]
			if element.Value.(*githubEntry).overlaps(entry) {
				c.remove(element)
			} else {
				i++
			}
		}
	}
	if c.entries == nil {
		c.entries = make(map[githubDigest][]*list.Element)
	}
	c.entries[entry.key] = append(c.entries[entry.key], c.lru.PushFront(entry))
	c.indexKeys = max(c.indexKeys, len(c.entries))
	if expires := entry.stored.Add(githubCacheTTL); c.nextExpiry.IsZero() || expires.Before(c.nextExpiry) {
		c.nextExpiry = expires
	}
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

func githubVary(header http.Header) ([]githubDigest, bool) {
	vary := []githubDigest{githubHeaderName("Accept"), githubHeaderName("Accept-Encoding"), githubHeaderName("X-GitHub-Api-Version")}
	for _, value := range header.Values("Vary") {
		for _, name := range strings.Split(value, ",") {
			name = strings.TrimSpace(name)
			if name == "*" {
				return nil, false
			}
			if name != "" {
				digest := githubHeaderName(name)
				if !slices.Contains(vary, digest) {
					vary = append(vary, digest)
				}
			}
		}
	}
	return vary, true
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

func githubStorable(header http.Header, credentials []string) ([]githubDigest, bool) {
	if header.Get("ETag") == "" && header.Get("Last-Modified") == "" || len(header.Values("Set-Cookie")) != 0 || githubNoStore(header) {
		return nil, false
	}
	for name, values := range header {
		for _, credential := range credentials {
			if credential != "" && strings.Contains(strings.ToLower(name), strings.ToLower(credential)) {
				return nil, false
			}
		}
		for _, value := range values {
			if githubContainsCredential(value, credentials) {
				return nil, false
			}
		}
	}
	return githubVary(header)
}

// githubResponseHeaders removes fields that belong to a connection rather than a
// representation. Trailers are discarded, never combined with the stored header.
func githubResponseHeaders(header http.Header) http.Header {
	out := header.Clone()
	for _, value := range header.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			out.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range connectionHeaders {
		out.Del(name)
	}
	out.Del("Transfer-Encoding")
	return out
}

type githubConditionalTransport struct {
	base       http.RoundTripper
	cache      *githubConditionalCache
	clock      clock.Clock
	result     *boundResult
	credential string
}

func (t *githubConditionalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	// Presence, not just a nonempty value, makes a validator the caller's own.
	_, ownETag := r.Header["If-None-Match"]
	_, ownModified := r.Header["If-Modified-Since"]
	if ownETag || ownModified || r.URL.Path == "/rate_limit" {
		return t.base.RoundTrip(r)
	}
	noStore := githubNoStore(r.Header)
	request := githubHeaders(r.Header)
	authorization, present := request[githubHeaderName("Authorization")]
	if !present {
		authorization = githubHash()
	}
	key := githubHash(string(authorization[:]), r.URL.EscapedPath(), r.URL.RawQuery)
	entry := t.cache.get(key, request, t.clock.Now())
	defer t.cache.release(entry)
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
		return answer, err
	}
	var credentials []string
	if !noStore {
		credentials = append(githubCredentials(r.Header), t.credential)
	}
	if entry != nil {
		if answer.StatusCode == http.StatusNotModified {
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
				header[name] = append([]string(nil), values...)
			}
			// A no-store request can reuse the representation, but none of its
			// answer's metadata may change the stored entry.
			if !noStore {
				if vary, ok := githubStorable(header, credentials); ok {
					charge := githubEntryCharge(vary, header)
					if t.cache.reserve(charge) {
						updated := &githubEntry{
							key: key, request: githubMatchingHeaders(request, vary), header: githubPackHeaders(header), body: entry.body,
							buffer: entry.buffer, stored: entry.stored, uncompressed: entry.uncompressed,
							charge: charge,
						}
						t.cache.put(updated, entry)
					}
				} else {
					t.cache.drop(entry)
				}
			}
			answer.StatusCode, answer.Status = http.StatusOK, "200 OK"
			answer.Header = header
			answer.ContentLength = int64(len(entry.body))
			answer.Header.Set("Content-Length", strconv.Itoa(len(entry.body)))
			t.cache.mu.Lock()
			entry.refs++
			t.cache.mu.Unlock()
			answer.Body = &githubReplayBody{reader: bytes.NewReader(entry.body), cache: t.cache, entry: entry}
			answer.TransferEncoding, answer.Trailer = nil, nil
			answer.Uncompressed = entry.uncompressed
			return answer, nil
		}
		t.result.cache = "changed"
		t.cache.drop(entry)
	}
	if noStore || answer.StatusCode != http.StatusOK || answer.ContentLength > githubBodyLimit {
		return answer, nil
	}
	vary, ok := githubStorable(answer.Header, credentials)
	if !ok {
		return answer, nil
	}
	capacity := 32 << 10
	if answer.ContentLength >= 0 {
		capacity = int(answer.ContentLength)
	}
	header := githubResponseHeaders(answer.Header)
	charge := githubEntryCharge(vary, header)
	bodyCharge := githubAllocationCharge(capacity)
	if !t.cache.reserve(charge + bodyCharge) {
		return answer, nil
	}
	held := &githubEntry{
		key: key, request: githubMatchingHeaders(request, vary), header: githubPackHeaders(header), uncompressed: answer.Uncompressed,
		charge: charge, refs: 1, buffer: &githubBodyBuffer{charge: bodyCharge, refs: 1},
	}
	answer.Body = &githubStoreBody{ReadCloser: answer.Body, cache: t.cache, clock: t.clock, result: t.result, entry: held, credentials: credentials, buffer: make([]byte, 0, capacity)}
	return answer, nil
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
		// The old and new allocations coexist during the copy, so reserve the
		// entire new capacity, not just its increase.
		charge := githubAllocationCharge(capacity)
		if !b.cache.reserve(charge) {
			b.discard()
			return n, err
		}
		grown := make([]byte, len(b.buffer), capacity)
		copy(grown, b.buffer)
		b.buffer = grown
		b.cache.mu.Lock()
		b.cache.bytes -= b.entry.buffer.charge
		b.entry.buffer.charge = charge
		b.cache.mu.Unlock()
	}
	b.buffer = append(b.buffer, p[:n]...)
	if err == io.EOF {
		for _, credential := range b.credentials {
			if credential != "" && bytes.Contains(b.buffer, []byte(credential)) {
				b.discard()
				return n, err
			}
		}
		b.entry.body, b.entry.stored = b.buffer, b.clock.Now()
		b.cache.put(b.entry, nil)
		if b.result.cache == "none" {
			b.result.cache = "stored"
		}
		// put transfers this candidate's existing reservation to the LRU.
		b.entry, b.buffer, b.credentials = nil, nil, nil
	}
	return n, err
}

func (b *githubStoreBody) Close() error {
	b.discard()
	return b.ReadCloser.Close()
}
