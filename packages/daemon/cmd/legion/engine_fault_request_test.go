//go:build enginefault

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestEngineFaultRequestIsRegisteredAndRequiresItsKind(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args := []string{"legion", "engine", "request", "--help"}
	if code := run(t.Context(), args, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "--body-file") {
		t.Fatalf("test sender help: exit %d\n%s\n%s", code, &stdout, &stderr)
	}
	for _, kind := range []string{"not-an-engine-kind", "admission_grant", "close_request"} {
		t.Run(kind, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"legion", "engine", "request", "--kind", kind, "--issue", "ACME-1", "--body-file", filepath.Join(t.TempDir(), "request.json")}
			if code := run(t.Context(), args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--kind must name architect_authority") {
				t.Fatalf("unsupported request kind %q: exit %d\n%s\n%s", kind, code, &stdout, &stderr)
			}
		})
	}
}

func TestEngineFaultRequestQueuesTheExactBodyOnce(t *testing.T) {
	dsn := testdb.Database(t, "legion_engine_fault_request")
	st, err := testpg.OpenStore(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := mergeHistoryConfig(t, dsn)
	file := filepath.Join(t.TempDir(), "request.json")
	const id = "00000000-0000-4000-8000-000000000073"
	wire := []byte(`{ "request_id":"` + id + `","run_epoch":4,"mode_epoch":2,"expected_revision":7,"authority_epoch":1,"session_attempt":"00000000-0000-4000-8000-000000000074" }` + "\n")
	write := func(wire []byte) {
		t.Helper()
		if err := os.WriteFile(file, wire, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"legion", "engine", "request", "--kind", "architect_authority", "--issue", "ACME-1", "--config", cfg, "--body-file", file}
	write(wire)
	var row int64
	for range 2 {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 0 {
			t.Fatalf("queue request: exit %d\n%s\n%s", code, &stdout, &stderr)
		}
		var result struct {
			ID  string `json:"request_id"`
			Row int64  `json:"outbox_id"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.ID != id || result.Row <= 0 ||
			(row != 0 && result.Row != row) {
			t.Fatalf("queued %s (error %v), want request %s and original row %d", &stdout, err, id, row)
		}
		row = result.Row
	}
	write(bytes.Replace(wire, []byte(`"expected_revision":7`), []byte(`"expected_revision":8`), 1))
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), args, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "different body") {
		t.Fatalf("request ID reuse: exit %d\n%s\n%s", code, &stdout, &stderr)
	}
	got, found, err := record.ReadEngineRequest(t.Context(), st.Pool(), id)
	if err != nil || !found || got.State != "owed" || !bytes.Equal(got.Body, wire) || got.OutboxID != row {
		t.Fatalf("stored request = %+v found %t error %v; want unchanged pending request at row %d", got, found, err, row)
	}
}
