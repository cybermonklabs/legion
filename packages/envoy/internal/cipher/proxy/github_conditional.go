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
	request      githubRequestHeaders
	vary         []githubDigest
	header       http.Header
	body         []byte
	stored       time.Time
	uncompressed bool
}

func (e *githubEntry) matches(request githubRequestHeaders) bool {
	for _, name := range e.vary {
		if e.request[name] != request[name] {
			return false
		}
	}
	return true
}

// githubConditionalCache owns immutable entries. A removed entry remains valid for an
// in-flight validator, and a late answer can remove only the entry it actually validated.
type githubConditionalCache struct {
	mu         sync.Mutex
	entries    map[githubDigest][]*list.Element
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
		c.entries[entry.key] = bucket
	}
	c.lru.Remove(element)
	c.bytes -= cap(entry.body)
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
			return entry
		}
	}
	return nil
}

func (c *githubConditionalCache) drop(entry *githubEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, element := range c.entries[entry.key] {
		if element.Value.(*githubEntry) == entry {
			c.remove(element)
			return
		}
	}
}

func (c *githubConditionalCache) put(entry *githubEntry, validated *githubEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[githubDigest][]*list.Element)
	}
	if validated != nil {
		// Do not overwrite a newer answer that completed during this validation.
		found := false
		for _, element := range c.entries[entry.key] {
			if element.Value.(*githubEntry) == validated {
				c.remove(element)
				found = true
				break
			}
		}
		if !found {
			return
		}
	} else {
		for i := 0; i < len(c.entries[entry.key]); {
			element := c.entries[entry.key][i]
			if element.Value.(*githubEntry).matches(entry.request) {
				c.remove(element)
			} else {
				i++
			}
		}
	}
	for c.bytes+cap(entry.body) > githubCacheLimit {
		c.remove(c.lru.Back())
	}
	c.entries[entry.key] = append(c.entries[entry.key], c.lru.PushFront(entry))
	c.bytes += cap(entry.body)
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
				vary = append(vary, githubHeaderName(name))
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
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		out.Del(name)
	}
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
	if ownETag || ownModified || r.URL.Path == "/rate_limit" || githubNoStore(r.Header) {
		return t.base.RoundTrip(r)
	}
	request := githubHeaders(r.Header)
	authorization, present := request[githubHeaderName("Authorization")]
	if !present {
		authorization = githubHash()
	}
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
		return answer, err
	}
	credentials := append(githubCredentials(r.Header), t.credential)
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
			updated := *entry
			updated.header = header
			updated.request = request
			if vary, ok := githubStorable(header, credentials); ok {
				updated.vary = vary
				t.cache.put(&updated, entry)
			} else {
				t.cache.drop(entry)
			}
			answer.StatusCode, answer.Status = http.StatusOK, "200 OK"
			answer.Header = header.Clone()
			answer.ContentLength = int64(len(entry.body))
			answer.Header.Set("Content-Length", strconv.Itoa(len(entry.body)))
			answer.Body = io.NopCloser(bytes.NewReader(entry.body))
			answer.TransferEncoding, answer.Trailer = nil, nil
			answer.Uncompressed = entry.uncompressed
			return answer, nil
		}
		t.result.cache = "changed"
		t.cache.drop(entry)
	}
	if answer.StatusCode != http.StatusOK || answer.ContentLength > githubBodyLimit {
		return answer, nil
	}
	vary, ok := githubStorable(answer.Header, credentials)
	if !ok {
		return answer, nil
	}
	held := &githubEntry{key: key, request: request, vary: vary, header: githubResponseHeaders(answer.Header), uncompressed: answer.Uncompressed}
	capacity := 32 << 10
	if answer.ContentLength >= 0 {
		capacity = int(answer.ContentLength)
	}
	answer.Body = &githubStoreBody{ReadCloser: answer.Body, cache: t.cache, clock: t.clock, result: t.result, entry: held, credentials: credentials, buffer: make([]byte, 0, capacity)}
	return answer, nil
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
		grown := make([]byte, len(b.buffer), capacity)
		copy(grown, b.buffer)
		b.buffer = grown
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
		b.discard()
	}
	return n, err
}

func (b *githubStoreBody) Close() error {
	b.discard()
	return b.ReadCloser.Close()
}
