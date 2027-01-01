package wirekit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

const listAnswerEntryBytes = 256

type ListAnswerKey struct {
	Route string `json:"-" dispatch:"private"`
	Owner string `json:"-" dispatch:"private"`
	Etag  string `json:"-" dispatch:"private"`
	Sight string `json:"-" dispatch:"private"`
	// Begun is that of the basis which the answer is made from.
	Begun ListReadBegun `json:"-" dispatch:"private"`
	Gzip  bool          `json:"-" dispatch:"private"`
}

type ListAnswerBytes []byte

type ListAnswerCache struct {
	*bytelru.Cache[ListAnswerKey, ListAnswerBytes]

	hooks listAnswersTestHooks
}

func (c *ListAnswerCache) Answer(w http.ResponseWriter, key ListAnswerKey) bool {
	write := c.Kept(key)
	if write == nil {
		return false
	}
	write(w)
	return true
}

// Kept is Answer for a read that has to end its snapshot before it writes the answer: what writes the
// one kept under key, or nil where none is.
func (c *ListAnswerCache) Kept(key ListAnswerKey) func(http.ResponseWriter) {
	if c == nil {
		return nil
	}
	kept, held := c.Get(key)
	if !held {
		return nil
	}
	return func(w http.ResponseWriter) {
		WriteListAnswerBytes(w, key.Gzip, kept)
		c.hooks.afterKeptAnswer()
	}
}

func (c *ListAnswerCache) Keep(key ListAnswerKey, body ListAnswerBytes) {
	if c == nil {
		return
	}
	key.Owner = strings.Clone(key.Owner)
	c.PutSize(key, body, listAnswerEntrySize(key, body))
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
