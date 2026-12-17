package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// DISPATCH_CLICKHOUSE_URL's description quotes the ERROR line a failed run writes, word for word,
// so an operator who reads the line finds the setting. Control: a description that paraphrased
// telemetry.FailedLine would fail.
func TestTheClickHouseURLDescriptionQuotesTheFailedRunLine(t *testing.T) {
	t.Parallel()
	url := clickHouseSettingGroup.Settings[0]
	if url.Name != "DISPATCH_CLICKHOUSE_URL" {
		t.Fatalf("the group's first setting is %s, want DISPATCH_CLICKHOUSE_URL", url.Name)
	}
	if quoted := "`" + telemetry.FailedLine + "`"; !strings.Contains(url.Description, quoted) {
		t.Errorf("DISPATCH_CLICKHOUSE_URL's description does not quote %s", quoted)
	}
}

// clickHouseSettings is a whole, valid set of the DISPATCH_CLICKHOUSE_* settings, each case's
// starting point.
var clickHouseSettings = map[string]string{
	"DISPATCH_CLICKHOUSE_URL":             "http://clickhouse.example:8123/",
	"DISPATCH_CLICKHOUSE_SCHEMA_USER":     "legion_schema",
	"DISPATCH_CLICKHOUSE_NATS_COLLECTION": "legion_nats",
}

// withClickHouse is clickHouseSettings with overrides on top, an empty value unsetting a setting.
func withClickHouse(overrides map[string]string) map[string]string {
	values := maps.Clone(clickHouseSettings)
	for name, value := range overrides {
		if value == "" {
			delete(values, name)
			continue
		}
		values[name] = value
	}
	return values
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CLICKHOUSE_URL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.ClickHouse.Enabled() {
			t.Errorf("no DISPATCH_CLICKHOUSE_URL: ClickHouse = %+v, want none", boot.ClickHouse)
		}
		if boot := resolveWith(t, withClickHouse(nil)); boot.ClickHouse.URL != "http://clickhouse.example:8123" {
			t.Errorf("DISPATCH_CLICKHOUSE_URL: URL = %q, want the URL with no trailing slash", boot.ClickHouse.URL)
		}
		for _, value := range []string{"clickhouse.example:8123", "ftp://clickhouse.example", "http://user:secret@clickhouse.example:8123"} {
			refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_URL": value}), "DISPATCH_CLICKHOUSE_URL")
		}
	},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER": func(t *testing.T) {
		if boot := resolveWith(t, withClickHouse(nil)); boot.ClickHouse.Schema.User != "legion_schema" {
			t.Errorf("DISPATCH_CLICKHOUSE_SCHEMA_USER: user = %q, want legion_schema", boot.ClickHouse.Schema.User)
		}
		refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": ""}), "DISPATCH_CLICKHOUSE_SCHEMA_USER is required")
		refusedWith(t, map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"}, "read only beside DISPATCH_CLICKHOUSE_URL")
	},
	"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": func(t *testing.T) {
		if boot := resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": "inline"})); boot.ClickHouse.Schema.Password != "inline" {
			t.Errorf("DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD: password = %q, want the value", boot.ClickHouse.Schema.Password)
		}
		path := filepath.Join(t.TempDir(), "password")
		if err := os.WriteFile(path, []byte("from-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		boot := resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": "inline", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE": path}))
		if boot.ClickHouse.Schema.Password != "from-file" {
			t.Errorf("DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE: password = %q, want the file's trimmed text ahead of the bare variable", boot.ClickHouse.Schema.Password)
		}
		refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE": filepath.Join(t.TempDir(), "missing")}), "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE")
	},
	"DISPATCH_CLICKHOUSE_NATS_COLLECTION": func(t *testing.T) {
		if boot := resolveWith(t, withClickHouse(nil)); boot.ClickHouse.NATSCollection != "legion_nats" {
			t.Errorf("DISPATCH_CLICKHOUSE_NATS_COLLECTION: collection = %q, want legion_nats", boot.ClickHouse.NATSCollection)
		}
		for _, value := range []string{"", "1nats", "legion-nats", "legion_nats; DROP TABLE events.bus"} {
			refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_NATS_COLLECTION": value}), "DISPATCH_CLICKHOUSE_NATS_COLLECTION is required")
		}
		refusedWith(t, map[string]string{"DISPATCH_CLICKHOUSE_NATS_COLLECTION": "legion_nats"}, "read only beside DISPATCH_CLICKHOUSE_URL")
	},
})
