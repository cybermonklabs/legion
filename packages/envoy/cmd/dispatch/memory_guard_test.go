//go:build memory

package main

import (
	"testing"
	"time"
)

// TestTheBlockIndexGuardPlacesEachPassByItsOwnTime holds the measured window's guard
// (blockIndexPassIn) to each block-index line's own time rather than to where it landed in the
// server's output. A pass that ran before the window opened can still land after the window's
// start offset, as the first tick of a fresh server can where another build serves
// (registerOtherBuild), so its line passes. A line stamped at or after the moment the window
// opened, its first millisecond included, fails, and so does one with no time to place it by.
func TestTheBlockIndexGuardPlacesEachPassByItsOwnTime(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 12, 5, 16, 42, 30, 600_400_000, time.UTC)
	pass := func(stamp string) string {
		return stamp + `level=INFO msg="dispatch: block index" documents=0 items=0 item_blocks=0 texts=0 windows=0 retired=0 events=0 marked=0 comments=0 object_nodes=0 orphans_gone=0 another_build=true owed_documents=0`
	}
	// The server writes each request line as one JSON object, and a build before it wrote slog's
	// text line: neither form of it is a pass.
	request := `time=2026-12-05T16:42:30.700Z level=INFO msg="dispatch: request" method=POST path=/api/v1/artifacts/a/edit status=200`
	requestJSON := `{"time":"2026-12-05T16:42:30.700123456Z","severity":"INFO","message":"dispatch: request","method":"POST","path":"/api/v1/artifacts/a/edit","status":200}`
	for _, row := range []struct {
		name, line string
		found      bool
	}{
		{"a pass stamped before the window opened", pass("time=2026-12-05T16:42:30.500Z "), false},
		{"a pass stamped in the millisecond before the window's", pass("time=2026-12-05T16:42:30.599Z "), false},
		{"a pass stamped in the window's first millisecond", pass("time=2026-12-05T16:42:30.600Z "), true},
		{"a pass stamped inside the window", pass("time=2026-12-05T16:42:30.700Z "), true},
		{"a pass stamped in another zone inside the window", pass("time=2026-12-05T17:42:30.700+01:00 "), true},
		{"a pass with no time", pass(""), true},
		{"a pass whose time does not parse", pass("time=16:42:30 "), true},
		{"no pass", request, false},
		{"no pass, the JSON request line alone", requestJSON, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := request + "\n" + requestJSON + "\n" + row.line + "\n" + requestJSON + "\n" + request + "\n"
			line, found := blockIndexPassIn(window, opened)
			if found != row.found {
				t.Fatalf("blockIndexPassIn found %v (%q), want %v", found, line, row.found)
			}
			if found && line != row.line {
				t.Fatalf("blockIndexPassIn answered %q, want the pass's line %q", line, row.line)
			}
		})
	}
}
