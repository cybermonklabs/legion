package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/dbgauge/dbgaugetest"
)

// TestTheDatabaseGaugeCommandPrintsTheReading: `envoy-dispatch database-gauge` prints, as JSON, the
// reading a person read from the admitting capture; with --capture it writes every answer it got,
// byte for byte as the capture holds them, and a capture.json of the same requests read with
// pageSize 10, and prints the same reading; a refused read exits 1 naming the read and prints no
// reading; and an argument it does not take exits 2.
func TestTheDatabaseGaugeCommandPrintsTheReading(t *testing.T) {
	t.Parallel()
	want := dbgaugetest.HandRead(t, dbgaugetest.Admit)
	printed := func(stdout []byte) {
		t.Helper()
		var got printedReading
		if err := json.Unmarshal(stdout, &got); err != nil {
			t.Fatalf("database-gauge printed %q: %v", stdout, err)
		}
		if got.ProvisionedBytes != want.ProvisionedBytes || got.FreeBytes != want.FreeBytes || got.ReserveBytes != want.ReserveBytes ||
			got.GrowableBytes != want.GrowableBytes || got.CurrentCores != want.CurrentCores || math.Abs(got.BusyCores-want.BusyCores) > 1e-9 ||
			!got.NewestSample.Equal(want.NewestSample) || !got.ReadAt.Equal(want.ReadAt) {
			t.Errorf("database-gauge printed %+v, want the hand-read %+v", got, want)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := runDatabaseGauge(context.Background(), nil, dbgaugetest.Serve(t, dbgaugetest.Admit), &stdout, &stderr); code != 0 {
		t.Fatalf("database-gauge: exit %d, stderr %q", code, stderr.String())
	}
	printed(stdout.Bytes())

	stdout.Reset()
	dir := filepath.Join(t.TempDir(), "capture")
	// The service's pageSize: --capture itself must ask for pages of 10, or the replay, which
	// recorded pageSize=10, answers nothing.
	capturing := dbgaugetest.Serve(t, dbgaugetest.Admit)
	capturing.PageSize = 0
	if code := runDatabaseGauge(context.Background(), []string{"--capture", dir}, capturing, &stdout, &stderr); code != 0 {
		t.Fatalf("database-gauge --capture: exit %d, stderr %q", code, stderr.String())
	}
	printed(stdout.Bytes())
	served := os.DirFS(dbgaugetest.CopyCapture(t, dbgaugetest.Admit))
	var servedRecord, wroteRecord dbgauge.CaptureRecord
	for name, record := range map[string]*dbgauge.CaptureRecord{"served": &servedRecord, "written": &wroteRecord} {
		files := served
		if name == "written" {
			files = os.DirFS(dir)
		}
		data, err := fs.ReadFile(files, dbgauge.CaptureRecordFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, record); err != nil {
			t.Fatal(err)
		}
	}
	if wroteRecord.PageSize != 10 || !wroteRecord.CapturedAt.Equal(servedRecord.CapturedAt) || wroteRecord.ConnectionName != servedRecord.ConnectionName ||
		!slices.EqualFunc(wroteRecord.Requests, servedRecord.Requests, func(a, b dbgauge.CapturedRequest) bool {
			return a.Method == b.Method && a.Path == b.Path && a.Status == b.Status && a.File == b.File && a.Query.Encode() == b.Query.Encode()
		}) {
		t.Errorf("--capture wrote the record %+v, want the requests of the capture it was answered from, %+v", wroteRecord, servedRecord)
	}
	for _, request := range servedRecord.Requests {
		want, _ := fs.ReadFile(served, request.File)
		if got, err := os.ReadFile(filepath.Join(dir, request.File)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("--capture wrote %s as %d bytes (%v), want the %d bytes it was answered", request.File, len(got), err, len(want))
		}
	}

	stdout.Reset()
	stderr.Reset()
	refused := dbgaugetest.Serve(t, dbgaugetest.CopyAnswering(t, dbgaugetest.Admit, "instance.json", http.StatusForbidden))
	if code := runDatabaseGauge(context.Background(), nil, refused, &stdout, &stderr); code != 1 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "403") || !strings.Contains(stderr.String(), "cloudsql.instances.get") {
		t.Errorf("database-gauge on a refused read: exit %d, stdout %q, stderr %q, want exit 1 naming the read and its 403", code, stdout.String(), stderr.String())
	}
	stderr.Reset()
	if code := runDatabaseGauge(context.Background(), []string{"extra"}, dbgaugetest.Serve(t, dbgaugetest.Admit), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), `"extra"`) {
		t.Errorf("database-gauge extra: exit %d, stderr %q, want exit 2 naming the argument", code, stderr.String())
	}
}
