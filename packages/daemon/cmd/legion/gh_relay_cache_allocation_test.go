package main

import (
	"bytes"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
)

func TestTheCacheRejectsUnrepresentableContentLengthsWithoutChangingTheAnswer(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"maximum wire length", "envelope overflows native capacity"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cache := ghCacheBoundary(t)
			cache.answerBound = math.MaxInt64
			read := cache.request(ghCacheBoundaryRequest(t, "/unrepresentable-length"), func() { t.Error("unexpected cache error") })
			if read == nil {
				t.Fatal("eligible request has no cache read")
			}
			response := &http.Response{StatusCode: http.StatusOK, Header: ghRelayOK().Headers,
				ContentLength: math.MaxInt64, Body: io.NopCloser(strings.NewReader(ghRelayBody))}
			defer response.Body.Close()
			if name == "envelope overflows native capacity" {
				metadata, err := ghCacheEncodeAnswer(ghCacheAnswer{Status: response.StatusCode, Header: response.Header})
				if err != nil || metadata == nil {
					t.Fatalf("cannot size response metadata: %v", err)
				}
				response.ContentLength = int64(math.MaxInt) - int64(ghCacheHeaderSize+len(metadata)+4+ghCacheTagSize) + 1
			}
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

func TestTheCacheGrowthHonorsItsAllocationBound(t *testing.T) {
	t.Parallel()
	const answerBound = 64
	const allocationBound = ghCacheHeaderSize + answerBound + ghCacheTagSize
	for _, row := range []struct {
		name     string
		capacity int
		extra    int
		want     bool
	}{
		{name: "existing room", capacity: 40, extra: 1, want: true},
		{name: "double capacity", capacity: 40, extra: 20, want: true},
		{name: "required size exceeds doubling", capacity: 40, extra: 70, want: true},
		{name: "doubling crosses bound", capacity: 64, extra: 44, want: true},
		{name: "exact allocation bound", capacity: 40, extra: allocationBound - ghCacheHeaderSize, want: true},
		{name: "past allocation bound", capacity: 40, extra: allocationBound - ghCacheHeaderSize + 1},
		{name: "required size would overflow", capacity: 40, extra: math.MaxInt},
		{name: "negative growth", capacity: 40, extra: -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			capture := &ghCacheCapture{read: &ghCacheRead{cache: &ghRelayCache{answerBound: answerBound}},
				data: make([]byte, ghCacheHeaderSize, row.capacity)}
			for i := range capture.data {
				capture.data[i] = byte(i)
			}
			prefix := bytes.Clone(capture.data)
			if got := capture.grow(row.extra); got != row.want {
				t.Fatalf("growth accepted=%t, want %t", got, row.want)
			}
			if !row.want {
				if capture.data != nil {
					t.Fatal("impossible growth retained the capture")
				}
				if n, err := capture.Write([]byte(ghRelayBody)); n != len(ghRelayBody) || err != nil || capture.data != nil {
					t.Fatalf("abandoned capture affected later streaming: written=%d error=%v", n, err)
				}
				return
			}
			if !bytes.Equal(capture.data, prefix) || cap(capture.data) < len(prefix)+row.extra || cap(capture.data) > allocationBound {
				t.Fatalf("growth changed bytes or violated capacity: length=%d capacity=%d extra=%d", len(capture.data), cap(capture.data), row.extra)
			}
			payload := bytes.Repeat([]byte{'x'}, row.extra)
			capture.data = append(capture.data, payload...)
			if !bytes.Equal(capture.data[:len(prefix)], prefix) || !bytes.Equal(capture.data[len(prefix):], payload) {
				t.Fatal("reserved growth did not preserve appended bytes")
			}
		})
	}
}

func TestTheCacheStreamsAndReusesSmallAnswersUnderLargeBounds(t *testing.T) {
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
			cache.answerBound = math.MaxInt64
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
			var forwarded bytes.Buffer
			if n, err := io.Copy(io.MultiWriter(&forwarded, capture), got.Body); err != nil || n != int64(len(body)) || forwarded.String() != body {
				t.Fatalf("capture growth affected streaming: written=%d error=%v", n, err)
			}
			if capture.data == nil {
				t.Fatal("representable answer abandoned its capture")
			}
			start := &capture.data[0]
			roomForSeal := cap(capture.data)-len(capture.data) >= len(capture.metadata)+4+ghCacheTagSize
			capture.store()
			if capture.data == nil {
				t.Fatal("representable answer was not sealed")
			}
			if roomForSeal && start != &capture.data[0] {
				t.Fatal("sealing copied a body whose buffer already had room")
			}
			ghCacheBoundaryHit(t, cache, "/large-bound", body)
		})
	}
}
