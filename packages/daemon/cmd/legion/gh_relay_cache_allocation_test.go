package main

import (
	"bytes"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestTheCacheRejectsOversizedContentLengthsWithoutChangingTheAnswer(t *testing.T) {
	t.Parallel()
	for _, length := range []int64{ghCacheAnswerBound + 1, math.MaxInt64} {
		t.Run(strconv.FormatInt(length, 10), func(t *testing.T) {
			t.Parallel()
			cache := ghCacheBoundary(t)
			read := cache.request(ghCacheBoundaryRequest(t, "/unrepresentable-length"), func() { t.Error("unexpected cache error") })
			if read == nil {
				t.Fatal("eligible request has no cache read")
			}
			response := &http.Response{StatusCode: http.StatusOK, Header: ghRelayOK().Headers,
				ContentLength: length, Body: io.NopCloser(strings.NewReader(ghRelayBody))}
			defer response.Body.Close()
			got, capture := read.response(response)
			if got != response || capture != nil {
				t.Fatal("unrepresentable allocation changed the response or started a capture")
			}
			body, err := io.ReadAll(got.Body)
			if err != nil || string(body) != ghRelayBody {
				t.Fatalf("uncacheable response changed caller bytes: body=%q error=%v", body, err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCacheStreamsAndReusesSmallAnswersWithoutAllocatingTheLimit(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", 64<<10)
	for _, row := range []struct {
		name   string
		length int64
	}{
		{name: "known length", length: int64(len(body))},
		{name: "unknown length", length: -1},
		{name: "underreported length", length: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cache := ghCacheBoundary(t)
			read := cache.request(ghCacheBoundaryRequest(t, "/large-bound"), func() { t.Error("unexpected cache error") })
			if read == nil {
				t.Fatal("eligible request has no cache read")
			}
			response := &http.Response{StatusCode: http.StatusOK, Header: ghRelayOK().Headers,
				ContentLength: row.length, Body: io.NopCloser(strings.NewReader(body))}
			defer response.Body.Close()
			got, capture := read.response(response)
			if got != response || capture == nil {
				t.Fatal("eligible response was changed or has no capture")
			}
			if cap(capture.data) >= ghCacheAnswerBound {
				t.Fatalf("small answer allocated the complete answer bound: %d", cap(capture.data))
			}
			var forwarded bytes.Buffer
			if n, err := io.Copy(io.MultiWriter(&forwarded, capture), got.Body); err != nil || n != int64(len(body)) || forwarded.String() != body {
				t.Fatalf("capture growth affected streaming: written=%d error=%v", n, err)
			}
			if capture.data == nil {
				t.Fatal("small answer abandoned its capture")
			}
			start := &capture.data[0]
			capture.store()
			if capture.data == nil {
				t.Fatal("representable answer was not sealed")
			}
			if start != &capture.data[0] {
				t.Fatal("sealing copied a body instead of using its reserved room")
			}
			ghCacheBoundaryHit(t, cache, "/large-bound", body)
		})
	}
}
