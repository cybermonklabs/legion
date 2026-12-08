//go:build e2e

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// INV1 checks the operator's inventory, not the driver's source or its prose.
func TestForkRouteRowInventory(t *testing.T) {
	t.Parallel()
	parts, err := readForkRouteManifest(forkRouteManifestPath(t))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Fields(`S1 S2 S3 S4 S5 S6 S7 S8 S9 S10 S11 S12 S13 S14 S15 S16 S17 S17b S18 S19 S20 S20d S20e S21 S22 S23 S24 S25 S26 S27 S28 S29 S30 S31 S32 S33 S34 S35 S36 S36b S36c S37 S38 S39 S40 S41 S42 S43 S44 S45 S46 S47 S48 S49 S50 S51 S52 S53 S54 S55 S56 S57 S58 S59 S60 S61 S62 S63 S64 S65 S66 S67 S68 S69 S70 S70b S70c c-api-input`)
	var got []string
	for _, part := range parts {
		got = append(got, part.row)
	}
	slices.Sort(got)
	got = slices.Compact(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("manifest ids = %v; state-table ids = %v", got, want)
	}
	// These are separate observations in v17, including both facts of S9.
	readonly := strings.Fields(`S2/held-approval S9/current-approval S9/superseded-negative S10/refused-approval S16/held-edit S21/held-negative S30/reopen-approval S37/held-edit S39/held-ready S43/held-premise S44/held-premise S48/held-branch S48/harness-approved-branch S52/held-branch S52/harness-approved-branch S54/held-branch S54/harness-approved-branch S57/held-branch S57/harness-approved-branch S51/held-cancel S53/approval-recovery S55/other-account-approval S56/held-premise S58/incomplete-held S63/held-edit S64/held-ready S3/no-approval S17/no-approval S22/no-approval S28/no-approval`)
	for _, key := range readonly {
		row, name, _ := strings.Cut(key, "/")
		if !slices.ContainsFunc(parts, func(p forkRoutePart) bool { return p.row == row && p.part == name && p.mode == "read-only" }) {
			t.Errorf("missing separate read-only part %s", key)
		}
	}
	for _, row := range strings.Fields("S3 S17 S21 S22 S28 S30 S43 S44 S48 S52 S54 S56 S57") {
		if !slices.ContainsFunc(parts, func(p forkRoutePart) bool { return p.row == row && p.mode == "live" }) {
			t.Errorf("%s lost its live part", row)
		}
	}
}

// INV2 calls the same pure selection function that startup calls before starting a rig.
func TestForkRouteRowSelection(t *testing.T) {
	t.Parallel()
	parts := []forkRoutePart{
		{row: "S3", c: "controller", part: "refusal", mode: "live"},
		{row: "S3", c: "controller", part: "no-approval", mode: "read-only"},
		{row: "S4", c: "controller", part: "repeat", mode: "live", prerequisites: []string{"row:S3"}},
	}
	for _, selector := range []string{"^S70$", "^S4$", "["} {
		if _, err := selectForkRouteRows(parts, "controller", selector); err == nil {
			t.Errorf("selector %q accepted without its rows/prerequisites", selector)
		}
	}
	selected, err := selectForkRouteRows(parts, "controller", "^(S3|S4)$")
	if err != nil || len(selected) != 3 {
		t.Fatalf("selection = %+v, %v; want all three parts", selected, err)
	}
	for _, result := range []string{"READ-ONLY", "WAIT"} {
		if err := forkPartResult("read-only", result); err != nil {
			t.Error(err)
		}
	}
	if err := forkPartResult("live", "PASS"); err != nil {
		t.Fatal(err)
	}
	if err := forkPartResult("read-only", "PASS"); err == nil {
		t.Fatal("a live sibling's pass allowed a read-only part to PASS")
	}
	// No callback, rig, process or API client is an input to selection.
	// Reading a malformed manifest likewise has no execution side effect.
	file := filepath.Join(t.TempDir(), "rows.txt")
	if err := os.WriteFile(file, []byte("S3\tcontroller\tx\tlive\t-\nS3\tcontroller\tx\tlive\t-\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readForkRouteManifest(file); err == nil {
		t.Fatal("duplicate part accepted")
	}
}

const forkRouteManifest = "scripts/e2e/fork-route-rows.txt"

type forkRoutePart struct {
	row, c, part, mode string
	prerequisites      []string
}

func (p forkRoutePart) key() string { return p.c + "/" + p.row + "/" + p.part }

func readForkRouteManifest(path string) ([]forkRoutePart, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var parts []forkRoutePart
	keys, rows := map[string]bool{}, map[string]bool{}
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Split(text, "\t")
		if len(fields) != 5 {
			return nil, fmt.Errorf("manifest line %d needs five tab-separated fields", line)
		}
		p := forkRoutePart{row: fields[0], c: fields[1], part: fields[2], mode: fields[3]}
		if p.row == "" || p.part == "" || !slices.Contains([]string{"controller", "review", "brief"}, p.c) ||
			!slices.Contains([]string{"live", "read-only", "captured", "history"}, p.mode) {
			return nil, fmt.Errorf("invalid manifest part at line %d", line)
		}
		if keys[p.key()] {
			return nil, fmt.Errorf("duplicate manifest key %s", p.key())
		}
		keys[p.key()], rows[p.c+"/"+p.row] = true, true
		if fields[4] != "-" {
			p.prerequisites = strings.Split(fields[4], ",")
		}
		parts = append(parts, p)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("empty row manifest")
	}
	for _, p := range parts {
		for _, prerequisite := range p.prerequisites {
			kind, value, ok := strings.Cut(prerequisite, ":")
			if !ok || value == "" || !slices.Contains([]string{"row", "env", "owner", "base", "production"}, kind) ||
				(kind == "row" && !rows[p.c+"/"+value]) ||
				(kind == "env" && !slices.Contains(strings.Fields("FORK_ROUTE_S8_PR FORK_ROUTE_S8_EXPIRED_FIXTURE FORK_ROUTE_OWNER_WAIT FORK_ROUTE_NOENTRY_BASE FORK_ROUTE_READER FORK_ROUTE_READER_INPUT FORK_ROUTE_FAILURE_FILE"), value)) ||
				(kind == "base" && !slices.Contains([]string{"entry", "denial"}, value)) ||
				(kind == "owner" && value != "approval") || (kind == "production" && value != "expiry") {
				return nil, fmt.Errorf("%s has unknown prerequisite %q", p.key(), prerequisite)
			}
		}
	}
	return parts, nil
}

// selectForkRouteRows is pure: a rejected selection cannot start setup or send a write.
func selectForkRouteRows(parts []forkRoutePart, c, selector string) ([]forkRoutePart, error) {
	match, err := regexp.Compile(selector)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", forkRowsEnv, err)
	}
	var selected []forkRoutePart
	ids := map[string]bool{}
	for _, p := range parts {
		if p.c == c && match.MatchString(p.row) {
			selected = append(selected, p)
			ids[p.row] = true
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("%s=%q matches no row id in case %s", forkRowsEnv, selector, c)
	}
	for _, p := range selected {
		for _, prerequisite := range p.prerequisites {
			if row, ok := strings.CutPrefix(prerequisite, "row:"); ok && !ids[row] {
				return nil, fmt.Errorf("%s selects %s but leaves out prerequisite row %s", forkRowsEnv, p.row, row)
			}
		}
	}
	return selected, nil
}

func forkPartResult(mode, result string) error {
	if result == "FAIL" || result == "WAIT" || result == "NOT SELECTED" ||
		(result == "PASS" && mode != "read-only") || (result == "READ-ONLY" && mode == "read-only") {
		return nil
	}
	return fmt.Errorf("%s part cannot report %s", mode, result)
}

func TestForkRouteApproveResponseTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, raw, body, at string
		known               bool
	}{
		{"HTTP2", "HTTP/2 201\r\nDate: Thu, 01 Jan 2026 00:00:00 GMT\r\nContent-Type: application/json\r\n\r\n{\"ok\":true}\n", "{\"ok\":true}\n", "2026-01-01T00:00:00Z", true},
		{"proxy and interim headers", "HTTP/1.1 200 Connection established\r\n\r\nHTTP/1.1 100 Continue\r\n\r\nHTTP/2 201\r\nDate: Thu, 01 Jan 2026 03:00:00 +0300\r\n\r\n{}", "{}", "2026-01-01T00:00:00Z", true},
		{"missing Date", "HTTP/2 201\r\nContent-Type: application/json\r\n\r\n{}", "{}", "", false},
		{"proxy Date is not approval Date", "HTTP/1.1 200 Connection established\r\nDate: Thu, 01 Jan 2026 00:00:00 GMT\r\n\r\nHTTP/2 201\r\n\r\n{}", "{}", "", false},
		{"no included headers", "{}", "{}", "", false},
		{"LF headers", "HTTP/2 201\nDate: Thu, 01 Jan 2026 00:00:00 GMT\n\n{}", "{}", "2026-01-01T00:00:00Z", true},
		{"refusal is no approval time", "HTTP/2 403\r\nDate: Thu, 01 Jan 2026 00:00:00 GMT\r\n\r\n{}", "{}", "", false},
		{"invalid final Date", "HTTP/2 201\r\nDate: not-a-date\r\n\r\n{}", "{}", "", false},
		{"final header wins", "HTTP/1.1 100 Continue\r\nDate: Wed, 31 Dec 2025 23:00:00 GMT\r\n\r\nHTTP/2 201\r\nDate: Thu, 01 Jan 2026 00:00:00 GMT\r\n\r\n{}", "{}", "2026-01-01T00:00:00Z", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, at, reason := forkApproveResponse([]byte(tc.raw))
			if string(body) != tc.body || (!at.IsZero()) != tc.known ||
				(tc.known && at.Format(time.RFC3339) != tc.at) || (!tc.known && reason == "") {
				t.Fatalf("split=%q at=%s reason=%q", body, at, reason)
			}
		})
	}
}

func TestForkRouteApprovalRecoveryKeepsGitHubTime(t *testing.T) {
	t.Parallel()
	deadline := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	date := "Thu, 01 Jan 2026 00:00:00 GMT"
	for _, tc := range []struct {
		name, retained string
		jobs           []map[string]any
		premise        bool
		kind, timely   string
	}{
		{"retained Date", date, nil, false, "exact", "on-time"},
		{"bound before D", "", []map[string]any{{"created_at": "2026-01-01T00:30:00Z", "started_at": "2026-01-01T02:00:00Z"}}, true, "upper-bound", "on-time"},
		{"bound at D", "", []map[string]any{{"created_at": deadline.Format(time.RFC3339)}}, true, "upper-bound", "on-time"},
		{"bound after D", "", []map[string]any{{"created_at": "2026-01-01T01:00:01Z"}}, true, "upper-bound", "unknown"},
		{"earliest job", "", []map[string]any{{"created_at": "2026-01-01T02:00:00Z"}, {"created_at": "2026-01-01T00:59:00Z"}}, true, "upper-bound", "on-time"},
		{"no jobs", "", nil, true, "unknown", "unknown"},
		{"failed held-zero-jobs premise", "", []map[string]any{{"created_at": "2026-01-01T00:30:00Z"}}, false, "unknown", "unknown"},
		{"started_at is no bound", "", []map[string]any{{"started_at": "2026-01-01T00:30:00Z"}}, true, "unknown", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := forkRecoveredApprovalTime(tc.retained, tc.jobs, tc.premise, deadline)
			if got.Kind != tc.kind || got.Timeliness != tc.timely || (got.Kind == "unknown" && got.Reason == "") {
				t.Fatalf("recovery=%+v, want %s/%s", got, tc.kind, tc.timely)
			}
			if tc.retained != "" && !got.At.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
				t.Fatalf("retained Date was replaced: %+v", got)
			}
			head := strings.Repeat("a", 40)
			line := got.recordLine(head, "7")
			parsed, err := parseForkProtocolLine(line)
			if err != nil || parsed.fields["time"] != tc.kind {
				t.Fatalf("approval record failed to parse: %s (%v)", line, err)
			}
			if tc.kind == "upper-bound" && (!got.At.IsZero() || parsed.fields["at"] != "" || parsed.fields["no_later_than"] == "") {
				t.Fatalf("upper bound was encoded as an exact at: %s", line)
			}
			recovered := forkApprovalRecoveryFromRecord([]string{line}, "7", tc.jobs, tc.premise, deadline)
			if recovered.Kind != got.Kind || !recovered.At.Equal(got.At) || !recovered.NoLaterThan.Equal(got.NoLaterThan) || recovered.Timeliness != got.Timeliness {
				t.Fatalf("S53 recovery changed the retained time: got %+v from %s, want %+v", recovered, line, got)
			}
			encoded, err := json.Marshal(got)
			var object map[string]any
			if err != nil || json.Unmarshal(encoded, &object) != nil {
				t.Fatalf("approval evidence is not JSON: %v", err)
			}
			if _, present := object["at"]; present != (got.Kind == "exact") {
				t.Fatalf("non-exact approval contains an exact timestamp: %s", encoded)
			}
		})
	}
	for _, at := range []string{date, "Thu, 01 Jan 2026 02:00:00 GMT"} {
		got := forkRecoveredApprovalTime(at, nil, false, deadline)
		if got.Kind != "exact" || (got.Timeliness == "late") != got.At.After(deadline) {
			t.Fatalf("exact Date did not decide timeliness: %+v", got)
		}
	}
	if got := forkRecoveredApprovalTime(date, nil, false, time.Time{}); got.Timeliness != "unknown" {
		t.Fatalf("missing D was classified: %+v", got)
	}
	head := strings.Repeat("a", 40)
	for _, fields := range []string{
		"kind=approval runs=7 time=exact at=2026-01-01T00:00:00Z reason=held-zero-jobs-created-at",
		"kind=approval runs=7 time=upper-bound at=2026-01-01T00:00:00Z reason=held-zero-jobs-created-at",
		"kind=approval runs=7 time=unknown reason=response-date",
	} {
		if _, err := parseForkProtocolLine("decision " + head + " " + fields); err == nil {
			t.Fatalf("invalid approval time accepted: %s", fields)
		}
	}
	exact := forkRecoveredApprovalTime(date, nil, false, deadline)
	bound := forkApprovalTime{Kind: "upper-bound", NoLaterThan: deadline.Add(time.Hour), Reason: "held-zero-jobs-created-at"}
	recovered := forkApprovalRecoveryFromRecord([]string{exact.recordLine(head, "7"), bound.recordLine(head, "7")}, "7", nil, true, deadline)
	if recovered.Kind != "exact" || !recovered.At.Equal(exact.At) {
		t.Fatalf("a later bound replaced the retained response Date: %+v", recovered)
	}
}

func forkRouteManifestPath(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		path := filepath.Join(root, "_main", forkRouteManifest)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("manifest is absent from runfiles: %v", err)
		}
		return path
	}
	return filepath.Join(proofCheckoutRoot(t), forkRouteManifest)
}
