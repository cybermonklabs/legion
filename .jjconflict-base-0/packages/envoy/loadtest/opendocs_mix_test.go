package main

import (
	"math"
	"strings"
	"testing"
)

func TestTheOpenDocsMixFileHoldsTheReading(t *testing.T) {
	mix, err := openDocsReadMix("open-docs-2026-11-30.json")
	if err != nil {
		t.Fatalf("read committed reading file: %v", err)
	}
	if len(mix.Rows) != 35 {
		t.Fatalf("rows = %d, want 35", len(mix.Rows))
	}
	if mix.Peak.Documents != 35 {
		t.Errorf("peak.documents = %d, want 35", mix.Peak.Documents)
	}
	if mix.Peak.At != "2026-11-30T23:13:45Z" {
		t.Errorf("peak.at = %q, want 2026-11-30T23:13:45Z", mix.Peak.At)
	}
	if mix.Peak.Sockets != 49 {
		t.Errorf("peak.sockets = %d, want 49", mix.Peak.Sockets)
	}

	var totalBytes int64
	var totalSockets int
	for i, r := range mix.Rows {
		totalBytes += r.Bytes
		totalSockets += r.Sockets
		if i > 0 && r.Bytes > mix.Rows[i-1].Bytes {
			t.Errorf("rows not sorted descending at %d: %d > %d", i, r.Bytes, mix.Rows[i-1].Bytes)
		}
	}
	if totalBytes != 983447 {
		t.Errorf("total bytes = %d, want 983447", totalBytes)
	}
	if totalSockets != 49 {
		t.Errorf("total sockets = %d, want 49", totalSockets)
	}
	if mix.Rows[0].Bytes != 278519 {
		t.Errorf("largest row bytes = %d, want 278519", mix.Rows[0].Bytes)
	}

	sizeShareSum := 0.0
	socketShareSum := 0.0
	sizeBands := 0
	socketBands := 0
	for _, b := range mix.Bands {
		switch b.By {
		case "size":
			sizeBands++
			sizeShareSum += b.Share
		case "sockets":
			socketBands++
			socketShareSum += b.Share
		default:
			t.Errorf("unexpected band kind %q", b.By)
		}
	}
	if sizeBands != 5 || socketBands != 5 {
		t.Errorf("bands counts size=%d sockets=%d, want 5 each", sizeBands, socketBands)
	}
	if math.Abs(sizeShareSum-100.0) > 1e-9 {
		t.Errorf("size band shares sum = %.4f, want 100.0", sizeShareSum)
	}
	if math.Abs(socketShareSum-100.0) > 1e-9 {
		t.Errorf("socket band shares sum = %.4f, want 100.0", socketShareSum)
	}

	if mix.Source.Log == "" {
		t.Errorf("source.log is empty")
	}
	if !strings.Contains(mix.Source.Query, `route=/ws/doc/{room}`) {
		t.Errorf("source.query = %q, missing route filter", mix.Source.Query)
	}
	if strings.Contains(mix.Source.Query, "projects/") || strings.Contains(mix.Source.Query, "/views/") || strings.Contains(mix.Source.Query, "/buckets/") {
		t.Errorf("source.query = %q must not name a project, bucket or view", mix.Source.Query)
	}
	if !strings.Contains(mix.Source.ViewAfter30Days, "projects/<project>/locations/global/buckets/<bucket>/views/<view>") {
		t.Errorf("source.view_after_30_days = %q must use placeholders only", mix.Source.ViewAfter30Days)
	}
	if strings.Contains(mix.Source.Log, "/views/") || strings.Contains(mix.Source.Log, "projects/") {
		t.Errorf("source.log = %q must not name a project or view", mix.Source.Log)
	}
}
