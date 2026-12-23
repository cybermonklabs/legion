package api

import (
	"bytes"
	"compress/gzip"
	"testing"
)

// gzipped is how many bytes body takes under gzip at its default level, which is the level a
// proxy in front of this server compresses a response at.
func gzipped(t *testing.T, body []byte) int {
	t.Helper()
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(body); err != nil {
		t.Fatalf("compress the body: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("compress the body: %v", err)
	}
	return packed.Len()
}
