package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func natsKVOpensDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, source := range map[string]string{
		"go.mod": "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\n" + natsResourceDeps + "\n",
		"internal/bus/bus.go": `package bus

import "github.com/nats-io/nats.go"

const FixedBucket = "fixture_bus_fixed"

func OpenKeyValue(js nats.JetStreamContext, bucket string) (nats.KeyValue, error) {
	return js.KeyValue(bucket)
}

func OpenFixed(js nats.JetStreamContext) (nats.KeyValue, error) {
	return js.KeyValue(FixedBucket)
}
`,
		"cmd/app/app.go": `package main

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

func open(js nats.JetStreamContext, bucket string) nats.KeyValue {
	kv, _ := bus.OpenKeyValue(js, bucket)
	return kv
}

func roles(js nats.JetStreamContext) { kv := open(js, "fixture_roles"); kv.Put("role.a", nil) }

func leases(js nats.JetStreamContext) { kv := open(js, "fixture_leases"); kv.Get("lease.b") }

func made(js nats.JetStreamContext) { js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "fixture_made"}) }

func fixed(js nats.JetStreamContext) {
	kv, _ := bus.OpenFixed(js)
	kv.Get("fixed.c")
}

type store struct{ bucket string }

func (s store) open(js nats.JetStreamContext) { js.KeyValue(s.bucket) }

func stores(js nats.JetStreamContext) {
	store{bucket: "fixture_field_a"}.open(js)
	store{bucket: "fixture_field_b"}.open(js)
}

func main() {
	var js nats.JetStreamContext
	roles(js)
	leases(js)
	made(js)
	fixed(js)
	stores(js)
}
`,
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
	}
	return dir
}

func natsKVOpensRows(t *testing.T, dir string, on bool) []row {
	t.Helper()
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	was := *natsKVOpensOnly
	*natsKVOpensOnly = on
	defer func() { *natsKVOpensOnly = was }()
	return natsRows(w)
}

func natsRowsAtExpr(rows []row, expr string) []row {
	var out []row
	for _, r := range rows {
		if len(r.From) > 0 && r.From[0].Expr == expr {
			out = append(out, r)
		}
	}
	return out
}

func natsOpenVias(r row) []string {
	var out []string
	for _, v := range r.Via {
		opener := "-"
		if v.Opened != nil {
			opener = v.Opened.Symbol[strings.LastIndex(v.Opened.Symbol, "/")+1:]
		}
		out = append(out, v.Store+"/"+v.Role+"/"+opener)
	}
	slices.Sort(out)
	return out
}

// With --nats-kv-opens-only, a key-value line comes only from a call that opens a bucket: a row at
// each open call outside the shared bus, one via per bucket with the code that names it as its
// opener, and a row inside the bus only for a bucket the bus names itself. Every read, write and
// watch names no bucket and has an open end. Without the flag, open calls make no row and the
// reads and writes keep their buckets.
func TestNATSKVOpensOnlyDrawsOnlyBucketOpens(t *testing.T) {
	dir := natsKVOpensDir(t)
	const (
		helperOpen = "bus.OpenKeyValue(js, bucket)"
		directOpen = `js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "fixture_made"})`
		busFixed   = "js.KeyValue(FixedBucket)"
		busInner   = "js.KeyValue(bucket)"
		fieldOpen  = "js.KeyValue(s.bucket)"
	)
	off := natsKVOpensRows(t, dir, false)
	for _, expr := range []string{helperOpen, directOpen, busFixed, busInner, fieldOpen} {
		if got := natsRowsAtExpr(off, expr); len(got) != 0 {
			t.Errorf("without the flag, the open call %s makes %d rows, want none", expr, len(got))
		}
	}
	if put := natsRowAt(t, off, `kv.Put("role.a", nil)`); len(put.Via) != 1 || put.Via[0].Store != "fixture_roles" {
		t.Errorf("without the flag, the write has vias %+v, want one that names its bucket fixture_roles", put.Via)
	}

	on := natsKVOpensRows(t, dir, true)
	for expr, want := range map[string][]string{
		helperOpen: {"fixture_leases/read/app.leases", "fixture_roles/read/app.roles"},
		directOpen: {"fixture_made/create/app.made"},
		busFixed:   {"fixture_bus_fixed/read/bus.OpenFixed"},
	} {
		if got := natsOpenVias(natsRowAt(t, on, expr)); !slices.Equal(got, want) {
			t.Errorf("the open call %s opens %q, want %q", expr, got, want)
		}
	}
	if got := natsRowsAtExpr(on, busInner); len(got) != 0 {
		t.Errorf("the bus's open of the bucket its caller names makes %d rows, want none: the caller's open call is the row", len(got))
	}
	if field := natsRowAt(t, on, fieldOpen); len(field.Via) == 0 || slices.ContainsFunc(field.Via, func(v via) bool { return v.Store != "" }) {
		t.Errorf("the open of a bucket read from a field has vias %+v, want at least one and none that names a bucket", field.Via)
	}
	for expr, bucket := range map[string]string{`kv.Put("role.a", nil)`: "fixture_roles", `kv.Get("lease.b")`: "fixture_leases", `kv.Get("fixed.c")`: "fixture_bus_fixed"} {
		r := natsRowAt(t, on, expr)
		if to, ok := r.To.(openEnd); !ok || to.Reason != natsKVHeldReason {
			t.Errorf("%s ends at %+v, want the held reason", expr, r.To)
		}
		for _, v := range r.Via {
			if v.Store != "" || !strings.Contains(v.Open, `"`+bucket+`"`) {
				t.Errorf("%s keeps via store %q open %q, want no store and the bucket %s named in its open reason", expr, v.Store, v.Open, bucket)
			}
		}
	}
}

// (ax) A key-value via's opener is the call that names its bucket, not a helper that only hands
// the name on. The opener was the first function outside the shared bus on the way in, so a
// helper that opens buckets for several stores (roles.Buckets.bucket at roles/buckets.go:63, for
// envoy_roles and envoy_sessions) placed each bucket in every program that runs the helper.
func TestNATSFaultKeyValueOpenerIsTheCallThatNamesTheBucket(t *testing.T) {
	rows := natsKVOpensRows(t, natsKVOpensDir(t), false)
	for expr, want := range map[string][]string{
		`kv.Put("role.a", nil)`: {"fixture_roles/write/app.roles"},
		`kv.Get("lease.b")`:     {"fixture_leases/read/app.leases"},
	} {
		if got := natsOpenVias(natsRowAt(t, rows, expr)); !slices.Equal(got, want) {
			t.Errorf("%s: vias %q, want %q", expr, got, want)
		}
	}
}
