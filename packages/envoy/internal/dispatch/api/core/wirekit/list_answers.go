package wirekit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

const listAnswerEntryBytes = 256

type ListAnswerKey struct {
	Route string `json:"-" dispatch:"private"`
	Owner string `json:"-" dispatch:"private"`
	Etag  string `json:"-" dispatch:"private"`
	Sight string `json:"-" dispatch:"private"`
	Gzip  bool   `json:"-" dispatch:"private"`
	// generation is the cache's generation the read took before it read its basis
	// (Server.ListAnswerGeneration). Forget moves the generation on, so the answer of a read
	// begun before it is not kept (keep), and no key made after it names an answer kept before it.
	Generation uint64 `json:"-" dispatch:"private"`
}

type ListAnswerBytes []byte

type ListAnswerCache struct {
	*bytelru.Cache[ListAnswerKey, ListAnswerBytes]
	Generation atomic.Uint64 `json:"-" dispatch:"private"`
	// keeping orders keep against Forget: keep checks the generation and puts under it, and
	// Forget moves the generation on and drops every answer, each holding keeping.
	keeping sync.Mutex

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
	WriteListAnswerBytes(w, key.Gzip, kept)
	c.hooks.afterKeptAnswer()
	return true
}

// keep keeps body under key unless Forget ran after the read took key's generation. The check
// and the put hold keeping, as Forget does, so no answer of an older generation is put after it.
func (c *ListAnswerCache) Keep(key ListAnswerKey, body ListAnswerBytes) {
	if c == nil {
		return
	}
	c.keeping.Lock()
	defer c.keeping.Unlock()
	if key.Generation != c.Generation.Load() {
		return
	}
	key.Owner = strings.Clone(key.Owner)
	c.PutSize(key, body, listAnswerEntrySize(key, body))
}

// Forget drops every kept answer, and the answers of the reads begun before it (keep): after a
// test restore, a key can come again with other rows behind it (the forget test hook).
func (c *ListAnswerCache) Forget() {
	if c == nil {
		return
	}
	c.keeping.Lock()
	defer c.keeping.Unlock()
	c.Generation.Add(1)
	c.DeleteFunc(func(ListAnswerKey) bool { return true })
}

func listAnswerEntrySize(key ListAnswerKey, body ListAnswerBytes) int64 {
	return int64(cap(body)) + int64(len(key.Route)+len(key.Owner)+len(key.Etag)+len(key.Sight)) + listAnswerEntryBytes
}

func WriteListAnswerBytes(w http.ResponseWriter, gzipped bool, body ListAnswerBytes) {
	w.Header().Set("Content-Type", "application/json")
	if gzipped {
		w.Header().Set("Content-Encoding", CompressedEncoding)
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write list answer failed", "error", err)
	}
}

func EncodeListAnswer(list any, compress bool) (body ListAnswerBytes, gzipped bool, err error) {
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
	if err := EncodeJSONLine(&plain, list); err != nil {
		return nil, false, fmt.Errorf("encode the compressed list answer: %w", err)
	}
	if plain.count < CompressibleMinimum {
		return EncodeListAnswer(list, false)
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
