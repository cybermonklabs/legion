package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// The command's exits and its output: an empty log is no proof and exits 1; a process's chain of
// lifecycle records over the span with no other record passes and exits 0; a long transaction,
// written out of order, prints in time order and exits 1; a process named with --process that the
// log does not hold is a gap and exits 1; JSON carries the same verdict; and arguments or a log it
// cannot read exit 2.
func TestLongTransactionsExitCodesAndOrdering(t *testing.T) {
	t.Parallel()
	const from = "2026-01-01T00:00:00Z"
	const to = "2026-01-01T00:00:10Z"
	args := []string{"--from", from, "--to", to}
	var out, errOut bytes.Buffer
	if code := readLongTransactions(args, strings.NewReader(""), &out, &errOut); code != 1 || errOut.Len() != 0 ||
		!strings.HasSuffix(out.String(), "long-transactions: FAIL from "+from+" to "+to+": 0 records, 0 long transactions, 0 coverage records, 1 gaps, 0 processes, 0 acknowledgements\n") {
		t.Fatalf("empty input: exit=%d stdout=%q stderr=%q, want a FAIL with no process", code, out.String(), errOut.String())
	}

	lifecycle := `time=2025-12-31T23:59:59.000Z level=INFO msg="dispatch: transaction observer started" process=p1 interval_ms=4000
time=2026-01-01T00:00:03.000Z level=INFO msg="dispatch: transaction observer covered" process=p1 from=2025-12-31T23:59:59Z observations=0 failures=0
time=2026-01-01T00:00:07.000Z level=INFO msg="dispatch: transaction observer covered" process=p1 from=2026-01-01T00:00:03Z observations=1 failures=0
time=2026-01-01T00:00:11.000Z level=INFO msg="dispatch: transaction observer covered" process=p1 from=2026-01-01T00:00:07Z observations=0 failures=0
`
	covered := filepath.Join(t.TempDir(), "dispatch.slog")
	if err := os.WriteFile(covered, []byte(lifecycle), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := runSubcommand(context.Background(), append([]string{"long-transactions", "--source", "local"}, append(args, covered)...), envGetter(nil), &out, &errOut); code != 0 ||
		!strings.Contains(out.String(), "long-transactions: PASS from "+from+" to "+to+": 2 records, 0 long transactions, 0 coverage records, 0 gaps, 1 processes, 2 acknowledgements\n") {
		t.Fatalf("covered span: exit=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	incomplete := strings.Replace(lifecycle, "observations=1 failures=0", "observations=1 failures=0 incomplete=1", 1)
	if code := readLongTransactions(args, strings.NewReader(incomplete), &out, &errOut); code != 1 ||
		!strings.Contains(out.String(), "unresolved=0 incomplete=1") ||
		!strings.Contains(out.String(), ": incomplete observation\n") {
		t.Fatalf("incomplete acknowledgement: exit=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}

	long := lifecycle + `time=2026-01-01T00:00:06.000Z level=WARN msg="dispatch: long transaction ended" process=p1 tx=42@1#3/7 path="dispatch/api.run x.go:1" pid=42 backend_start=2026-01-01T00:00:00Z vxid=3/7 xact_start=2026-01-01T00:00:00.5Z earliest_start=2026-01-01T00:00:00.250Z application="" length_min_ms=5400 length_ms=5600 end=commit seen=ready
time=2026-01-01T00:00:05.600Z level=WARN msg="dispatch: transaction open longer than 5s" process=p1 tx=42@1#3/7 path="dispatch/api.run x.go:1" pid=42 backend_start=2026-01-01T00:00:00Z vxid=3/7 xact_start=2026-01-01T00:00:00.5Z earliest_start=2026-01-01T00:00:00.250Z application="" age_ms=5100
`
	file := filepath.Join(t.TempDir(), "dispatch.slog")
	if err := os.WriteFile(file, []byte(long), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	code := readLongTransactions(append([]string{"--source", "local"}, append(args, file)...), nil, &out, &errOut)
	open := strings.Index(out.String(), "2026-01-01T00:00:05.600Z local open process=p1 tx=42@1#3/7 age_ms=5100")
	ended := strings.Index(out.String(), "2026-01-01T00:00:06.000Z local end process=p1 tx=42@1#3/7 length_min_ms=5400 length_ms=5600 end=commit seen=ready closed=false")
	if code != 1 || open < 0 || ended < open || errOut.Len() != 0 ||
		!strings.Contains(out.String(), "long transaction local p1 tx=42@1#3/7 opened=2026-01-01T00:00:00.250Z age_ms=5100 ended 2026-01-01T00:00:06.000Z length_min_ms=5400 length_ms=5600 end=commit") ||
		!strings.Contains(out.String(), "earliest_start=2026-01-01T00:00:00.250Z") ||
		!strings.Contains(out.String(), "long-transactions: FAIL from "+from+" to "+to+": 4 records, 1 long transactions, 0 coverage records, 0 gaps, 1 processes, 2 acknowledgements\n") {
		t.Fatalf("a long transaction: exit=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	if code := readLongTransactions(append([]string{"--source", "local", "--process", "local", "--process", "dispatch-other"}, append(args, covered)...), nil, &out, &errOut); code != 1 ||
		!strings.Contains(out.String(), "gap dispatch-other  "+"2026-01-01T00:00:00.000Z to 2026-01-01T00:00:10.000Z: missing process\n") {
		t.Fatalf("an expected process missing: exit=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	if code := readLongTransactions(append([]string{"--source", "local", "--format", "json"}, append(args, file)...), nil, &out, &errOut); code != 1 {
		t.Fatalf("JSON: exit=%d stderr=%q", code, errOut.String())
	}
	var verdict longtx.Verdict
	if err := json.Unmarshal(out.Bytes(), &verdict); err != nil || verdict.Pass || len(verdict.Transactions) != 1 || verdict.Transactions[0].Tx != "42@1#3/7" {
		t.Fatalf("JSON verdict %+v, %v; want the one long transaction and no pass", verdict, err)
	}

	for _, row := range []struct {
		args  []string
		input string
	}{
		{args: nil},
		{args: []string{"--from", to, "--to", from}},
		{args: []string{"--from", "bad", "--to", to}},
		{args: append([]string{"--format", "yaml"}, args...)},
		{args: append([]string{"--process", ""}, args...)},
		{args: append(args, filepath.Join(t.TempDir(), "missing"))},
		{args: args, input: "[{broken"},
	} {
		out.Reset()
		errOut.Reset()
		if code := readLongTransactions(row.args, strings.NewReader(row.input), &out, &errOut); code != 2 || errOut.Len() == 0 {
			t.Errorf("args=%q input=%q: exit=%d stdout=%q stderr=%q", row.args, row.input, code, out.String(), errOut.String())
		}
	}
}
