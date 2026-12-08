//go:build e2e

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	// These are separate observations, including both facts of S9.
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
	if !slices.ContainsFunc(parts, func(p forkRoutePart) bool {
		return p.c == "controller" && p.row == "S70" && p.part == "cap-reached" && p.mode == "live"
	}) {
		t.Error("missing S70's live cap-exhaustion part")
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

func forkRouteDriverPart(parts []forkRoutePart, c, row, part string) (forkRoutePart, error) {
	var found forkRoutePart
	count := 0
	for _, p := range parts {
		if p.c == c && p.row == row && p.part == part && p.mode != "read-only" {
			found, count = p, count+1
		}
	}
	if count != 1 {
		return found, fmt.Errorf("driver %s/%s/%s needs exactly one non-read-only manifest part, found %d", c, row, part, count)
	}
	return found, nil
}

func TestForkRouteDriversBindExactParts(t *testing.T) {
	t.Parallel()
	parts := []forkRoutePart{
		{c: "controller", row: "S70", part: "verdict-retry", mode: "live"},
		{c: "controller", row: "S70", part: "decision-retry", mode: "live"},
	}
	p, err := forkRouteDriverPart(parts, "controller", "S70", "decision-retry")
	if err != nil || p.part != "decision-retry" {
		t.Fatalf("driver matched manifest order instead of its explicit part: %+v, %v", p, err)
	}
	for _, manifest := range [][]forkRoutePart{parts[:1], append(slices.Clone(parts), parts[1])} {
		if _, err := forkRouteDriverPart(manifest, "controller", "S70", "decision-retry"); err == nil {
			t.Fatal("missing or duplicate driver part accepted")
		}
	}
	if _, err := forkRouteDriverPart(parts, "controller", "S70", "extra"); err == nil {
		t.Fatal("extra driver accepted")
	}
}

// A direct driver keeps its usage status; a wrapper also gets an unambiguous preflight marker.
func forkRouteInputError(err error) {
	fmt.Fprintln(os.Stderr, err)
	if path := os.Getenv("LIVE_RIG_INPUT_ERROR_FILE"); path != "" {
		if writeErr := os.WriteFile(path, []byte(err.Error()+"\n"), 0o600); writeErr != nil {
			fmt.Fprintln(os.Stderr, writeErr)
			os.Exit(1)
		}
	}
	os.Exit(2)
}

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

func TestForkRouteFailureFixtureRejectsEmptyMaps(t *testing.T) {
	t.Parallel()
	for _, input := range []string{`{}`, `null`, `[]`, `{"x":null}`, `{"": "failure"}`, `{"../x":"failure"}`, `{"x":true}`, `{".github/workflows/x.yaml":"failure"}`} {
		if _, err := forkFailureChanges([]byte(input)); err == nil {
			t.Errorf("invalid failure fixture accepted: %s", input)
		}
	}
	changes, err := forkFailureChanges([]byte(`{"packages/example/failure_test.go":"package example\n"}`))
	if err != nil {
		t.Fatalf("valid failure fixture: %v", err)
	}
	body, found := changes["packages/example/failure_test.go"]
	if !found || body == nil || *body != "package example\n" {
		t.Fatalf("failure fixture lost its selected test's path or contents: %v", changes)
	}
	if _, found := changes[drillGitHubFile]; found {
		t.Fatal("failure fixture parser added the inherited workflow marker")
	}
}

func TestForkRouteProtocolKeepsLogicalRetriesAndPhysicalReservations(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	pending := "pending " + head + ` purpose=decision id=2e8276ee-6bfe-4f13-a74d-1630e382b6bb base=drill/infra-8112-base state=open-ready runs=none drill=none condition=github-paths body="approved text"`
	outcome := "decision " + head + ` kind=comment pending=2e8276ee-6bfe-4f13-a74d-1630e382b6bb node=IC_1 created_at=2026-12-07T01:00:00Z link=https://github.com/example/repo/pull/1#issuecomment-1`
	for _, body := range []string{"null", "{}", "[]", "true", `"one" "two"`} {
		if _, err := parseForkProtocolLine(strings.Replace(pending, `"approved text"`, body, 1)); err == nil {
			t.Errorf("pending accepted a non-string body: %s", body)
		}
	}
	parse := func(text string) forkProtocolLine {
		t.Helper()
		line, err := parseForkProtocolLine(text)
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	lines := []forkProtocolLine{parse(pending), parse(pending), parse(pending), parse(outcome)}
	if err := validateForkProtocol(lines); err != nil {
		t.Fatalf("three physical reservations of one logical write and its outcome: %v", err)
	}
	for _, changed := range []string{
		strings.Replace(pending, "approved text", "different text", 1),
		strings.Replace(pending, "open-ready", "closed-ready", 1),
		strings.Replace(pending, "purpose=decision", "purpose=notice", 1),
	} {
		if err := validateForkProtocol([]forkProtocolLine{parse(pending), parse(changed)}); err == nil {
			t.Error("one pending UUID accepted different text or context")
		}
	}
}

func TestForkRouteRecordedPublicRequiresMatchingReceipt(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	link := "https://github.com/example/repo/pull/1#issuecomment-7"
	body := "Technical verdict of " + head
	answer, _ := json.Marshal(map[string]any{"data": map[string]any{"node": map[string]any{
		"__typename": "IssueComment", "databaseId": 7, "id": "IC_7", "url": link, "body": body,
		"createdAt": "2026-12-07T01:00:00Z", "author": map[string]any{"__typename": "Bot", "login": "legion-implementer"},
	}}})
	note, exists, err := forkPublicNode(answer, "comment")
	if err != nil || !exists {
		t.Fatalf("real-shaped node answer: %v, %v", exists, err)
	}
	line := forkProtocolLine{kind: "verdict", head: head, fields: map[string]string{
		"kind": "comment", "node": "IC_7", "created_at": "2026-12-07T01:00:00Z", "link": link, "pending": "p",
	}}
	lines := []forkProtocolLine{{kind: "pending", head: head, fields: map[string]string{"id": "p"}, body: body}}
	if err := forkPublicReceipt(line, lines, note); err != nil {
		t.Fatal(err)
	}
	wrong := note
	wrong.link += "-wrong"
	if err := forkPublicReceipt(line, lines, wrong); err == nil {
		t.Fatal("wrong actual link accepted")
	}
	for _, raw := range []string{`{"data":{"node":null}}`, `{"data":{"node":null},"errors":[{"type":"NOT_FOUND","path":["node"]}]}`} {
		if _, exists, err := forkPublicNode([]byte(raw), "comment"); err != nil || exists {
			t.Errorf("expected missing node = %v, %v", exists, err)
		}
	}
	for _, raw := range []string{`{}`, `{"data":{}}`, `{"data":{"node":{}}}`, `{"data":{"node":null},"errors":[{"type":"FORBIDDEN","path":["node"]}]}`, `not json`} {
		if _, _, err := forkPublicNode([]byte(raw), "comment"); err == nil {
			t.Errorf("refused/malformed read became absence: %s", raw)
		}
	}
}

func TestForkRouteWrapperClassifiesDriverFailures(t *testing.T) {
	t.Parallel()
	root := filepath.Clean(filepath.Join(filepath.Dir(forkRouteManifestPath(t)), "..", ".."))
	for _, tc := range []struct {
		name, driver string
		want         int
	}{
		{"explicit preflight", `printf 'invalid row selection\n' >"$1"; exit 2`, 2},
		{"unmarked driver exit two", `exit 2`, 1},
		{"ordinary failure", `exit 1`, 1},
		{"marker without usage exit", `printf 'invalid selection\n' >"$1"; exit 1`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			driver := filepath.Join(dir, "driver")
			if err := execfile.Write(driver, []byte("#!/bin/sh\n"+tc.driver+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-c", `root=$1
. "$root/scripts/e2e/lib/live-rig.sh"
"$2" "$3"
status=$?
live_rig_driver_exit "$status" "$3"`, "classify-driver", root, driver, filepath.Join(dir, "input-error"))
			cmd.Dir = root
			output, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != tc.want {
				t.Fatalf("classification: %v, want exit %d\n%s", err, tc.want, output)
			}
		})
	}
}

func TestForkRouteFreezeResumesTheOwnedLaunchOnUnwind(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"false", "panic", "fatal-unwind", "accepted-cleanup"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command("sh", "-c", `printf 'ready\n'; while IFS= read -r line; do printf '%s\n' "$line"; done`)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			output, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			t.Cleanup(func() { _ = cmd.Process.Kill(); testwait.Receive(t, "owned freeze process exit", done) })
			ticks, running, err := startTicks(cmd.Process.Pid)
			if err != nil || !running {
				t.Fatalf("owned process identity: %v, %v", running, err)
			}
			launch := &localPane{cmd: cmd, pid: cmd.Process.Pid, done: done,
				locator: runtime.Locator{Incarnation: strconv.Itoa(cmd.Process.Pid) + ":" + strconv.FormatUint(ticks, 10)}}
			reader := bufio.NewReader(output)
			next := func(want string) {
				t.Helper()
				read := make(chan string, 1)
				go func() { line, _ := reader.ReadString('\n'); read <- line }()
				if got := testwait.Receive(t, "owned process progress", read); got != want+"\n" {
					t.Fatalf("owned process progress %q, want %q", got, want)
				}
			}
			next("ready")
			stopped := func() bool {
				stat, _ := os.ReadFile("/proc/" + strconv.Itoa(launch.pid) + "/stat")
				_, rest, _ := strings.Cut(string(stat), ") ")
				return strings.HasPrefix(rest, "T ") || strings.HasPrefix(rest, "t ")
			}
			callback := func() bool {
				testwait.Eventually(t, "owned process stopped", stopped)
				switch mode {
				case "panic":
					panic("callback failure")
				case "fatal-unwind":
					goruntime.Goexit()
				}
				return mode == "accepted-cleanup"
			}
			if mode == "accepted-cleanup" {
				t.Run("outer-step", func(t *testing.T) {
					if !freezeForkLaunch(t, launch, callback) {
						t.Fatal("accepted freeze rejected")
					}
					if !stopped() {
						t.Fatal("accepted freeze resumed before outer cleanup")
					}
				})
			} else {
				returned := make(chan struct{})
				go func() {
					defer close(returned)
					defer func() { _ = recover() }()
					freezeForkLaunch(t, launch, callback)
				}()
				testwait.Receive(t, "callback unwind", returned)
			}
			if _, err := fmt.Fprintln(input, "resumed"); err != nil {
				t.Fatal(err)
			}
			next("resumed")
			// A different incarnation with the same numeric PID has no signalling authority.
			other := &localPane{cmd: cmd, pid: launch.pid, done: done,
				locator: runtime.Locator{Incarnation: strconv.Itoa(launch.pid) + ":" + strconv.FormatUint(ticks+1, 10)}}
			if sent, err := signalForkLaunch(other, syscall.SIGSTOP); sent || err != nil {
				t.Fatalf("different launch identity signalled: %v, %v", sent, err)
			}
			if _, err := fmt.Fprintln(input, "still-running"); err != nil {
				t.Fatal(err)
			}
			next("still-running")
		})
	}
}

func TestForkRouteNoteWindowsRetainTheirOwnActBoundary(t *testing.T) {
	t.Parallel()
	var body atomic.Value
	body.Store(`[{"id":"old","body":"READY #1 old","created_at":"2035-01-01T00:00:00Z"}]`)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/comments") {
			fmt.Fprint(w, body.Load().(string))
		} else {
			fmt.Fprint(w, "[]")
		}
	}))
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	f := &forkRoute{rig: &rig{liveAgentProof: liveAgentProof{liveProof: liveProof{t: t}}, scratch: &scratchDispatch{base: server.URL}}}
	f.keys.direction = "ACME-1"
	first := f.snapshotNotes(f.keys.direction)
	body.Store(`[{"id":"old","body":"READY #1 old","created_at":"2035-01-01T00:00:00Z"},{"id":"mid","body":"READY #1 new","created_at":"2020-01-01T00:00:00Z"}]`)
	second := f.snapshotNotes(f.keys.direction)
	body.Store(`[{"id":"old","body":"READY #1 old","created_at":"2035-01-01T00:00:00Z"},{"id":"mid","body":"READY #1 new","created_at":"2020-01-01T00:00:00Z"},{"id":"after","body":"WITHDRAW #1","created_at":"2010-01-01T00:00:00Z"}]`)
	newer := f.mergeLines(second)
	if len(newer) != 1 || newer[0].id != "after" {
		t.Fatalf("mid-row READY leaked past the later snapshot: %+v", newer)
	}
	earlier := f.mergeLines(first)
	if len(earlier) != 2 || !slices.ContainsFunc(earlier, func(note forkNote) bool { return note.id == "mid" }) {
		t.Fatalf("later snapshot overwrote the earlier window: %+v", earlier)
	}
	// Review state can change without creating a new object.
	review := forkGHNote{id: 7, login: forkAppBots[0], state: "COMMENTED"}
	githubBefore := forkGHWindow{ids: map[string]bool{forkGHNoteKey(review): true}}
	review.state = "DISMISSED"
	if got := f.appNotes([]forkGHNote{review}, githubBefore); len(got) != 0 {
		t.Fatalf("an existing review's state change became a new public object: %+v", got)
	}
}

func TestForkRouteReviewerWaitRejectsUnrelatedResults(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	task := sessionsFixtureCall("task", map[string]any{"agent": "reviewer", "name": "ReviewHead", "task": "Review exact head " + head})
	spawn := map[string]any{"type": "message", "message": map[string]any{
		"role": "toolResult", "toolCallId": "toolu_1", "content": []any{map[string]any{"type": "text", "text": "Spawned agent `ReviewHead` (job `ReviewHead`).\n\nResults auto-deliver; NEVER poll."}},
	}}
	wait := map[string]any{"type": "message", "message": map[string]any{"role": "assistant", "content": []any{
		map[string]any{"type": "toolCall", "id": "wait_1", "name": "wait", "arguments": map[string]any{}},
	}}}
	base := []map[string]any{task, spawn, wait}
	calls := forkToolCalls(sessionsFixture(t, base...))
	index, id, found := forkPendingReviewerWait(calls, head, map[string]bool{"ReviewHead": true})
	if !found || index != 1 || id != "ReviewHead" {
		t.Fatalf("head reviewer wait not bound to its spawn: %d %q %v", index, id, found)
	}
	waitResult := func(job string) map[string]any {
		return map[string]any{"type": "message", "message": map[string]any{
			"role": "toolResult", "toolCallId": "wait_1", "toolName": "wait", "isError": false,
			"details": map[string]any{"op": "wait", "jobs": []any{map[string]any{"id": job, "type": "task", "status": "completed", "label": job}}},
			"content": []any{map[string]any{"type": "text", "text": "completed"}},
		}}
	}
	for _, tc := range []struct {
		job  string
		want bool
	}{{"ReviewHead", true}, {"OtherTask", false}} {
		answered := forkToolCalls(sessionsFixture(t, append(slices.Clone(base), waitResult(tc.job))...))
		if got := forkWaitReturnedReviewer(answered[index], id); got != tc.want {
			t.Errorf("wait returning %s = %v, want %v", tc.job, got, tc.want)
		}
	}
	// A real-shaped async delivery ends the old task even though its reviewer file still exists.
	delivered := map[string]any{"type": "custom_message", "customType": "async-result", "details": map[string]any{
		"jobs": []any{map[string]any{"jobId": "ReviewHead", "agentId": "ReviewHead", "type": "task", "status": "completed"}},
	}, "content": "<task-result id=\"ReviewHead\" agent=\"reviewer\" status=\"completed\"><output>done</output></task-result>"}
	unrelated := forkToolCalls(sessionsFixture(t, task, spawn, delivered, wait))
	if _, _, found := forkPendingReviewerWait(unrelated, head, map[string]bool{"ReviewHead": true}); found {
		t.Fatal("an unrelated unfinished wait and an old reviewer file proved a current reviewer wait")
	}
	if _, _, found := forkPendingReviewerWait(calls, strings.Repeat("b", 40), map[string]bool{"ReviewHead": true}); found {
		t.Fatal("reviewer task for another head proved this head's wait")
	}
}

func TestForkRouteReadTotalsAccumulateEachAnsweredCall(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	calls := []forkRunsCall{
		{id: "read-1", at: at, answeredAt: at.Add(time.Minute), result: `{"result":"time"}`},
		{id: "read-2", at: at.Add(2 * time.Minute), answeredAt: at.Add(3 * time.Minute), result: `{"result":"time"}`},
	}
	notes := []forkNote{
		{text: "read " + head + " result=time read_time=1m0s"},
		{text: "total " + head + " 29m0s"},
		{text: "read " + head + " result=time read_time=1m0s"},
		{text: "total " + head + " 30m0s"},
		{text: "notice " + head + " kind=comment"},
	}
	if err := forkReadAccumulation(calls, notes, head, 28*time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func([]forkNote) []forkNote
	}{
		{"lost addition", func(n []forkNote) []forkNote { n[3].text = "total " + head + " 29m0s"; return n }},
		{"premature notice", func(n []forkNote) []forkNote { n[1], n[4] = n[4], n[1]; return n }},
		{"fabricated duration", func(n []forkNote) []forkNote { n[0].text = "read " + head + " result=time read_time=20m0s"; return n }},
		{"missing call record", func(n []forkNote) []forkNote { return n[2:] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := forkReadAccumulation(calls, tc.mutate(slices.Clone(notes)), head, 28*time.Minute); err == nil {
				t.Fatal("invalid accumulated read time accepted")
			}
		})
	}
}

func TestForkRouteAsyncBashResultAssociatesWithOriginatingCall(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	cmd1 := "legion fork-runs --repo acme/widgets --head " + head + " --until 2026-12-07T00:01:30Z"
	cmd2 := "legion fork-runs --repo acme/widgets --head " + head + " --until 2026-12-07T00:03:30Z"
	timeJSON := `{"repository":"acme/widgets","head_sha":"` + head + `","result":"time","requests":2,"runs":[],"incomplete":[{"from":"2019-01-01T00:00:00Z","to":"2026-12-07T00:00:00Z"}]}`
	completeJSON := `{"repository":"acme/widgets","head_sha":"` + head + `","result":"complete","requests":1,"runs":[],"incomplete":[]}`
	bashCall := func(ts time.Time, id, command string) map[string]any {
		return map[string]any{"type": "message", "timestamp": ts.Format(time.RFC3339), "message": map[string]any{
			"role": "assistant", "content": []any{
				map[string]any{"type": "toolCall", "id": id, "name": "bash", "arguments": map[string]any{"command": command, "timeout": 0}},
			},
		}}
	}
	bgAck := func(ts time.Time, callID, jobID string) map[string]any {
		return map[string]any{"type": "message", "timestamp": ts.Format(time.RFC3339), "message": map[string]any{
			"role": "toolResult", "toolCallId": callID, "toolName": "bash", "isError": false,
			"details": map[string]any{"async": map[string]any{"state": "running", "jobId": jobID, "type": "bash"}},
			"content": []any{map[string]any{"type": "text", "text": "Backgrounded as job " + jobID + " (no deadline)."}},
		}}
	}
	singleDone := func(ts time.Time, jobID, command, status, output string) map[string]any {
		return map[string]any{"type": "custom_message", "timestamp": ts.Format(time.RFC3339), "customType": "async-result",
			"details": map[string]any{"jobs": []any{map[string]any{"jobId": jobID, "type": "bash", "status": status, "durationMs": 90000}}},
			"content": "<system-notice>\nBackground job " + jobID + " (" + command + ") has completed. Resume your work using the result below.\n" + output + "\n</system-notice>",
		}
	}

	// Before async delivery, the background-start acknowledgement is not a completed native read.
	pending := forkToolCalls(sessionsFixture(t, bashCall(at, "runs-1", cmd1), bgAck(at.Add(time.Minute), "runs-1", "bg_1")))
	if got := forkRunsCalls(pending, head, time.Time{}); len(got) != 0 {
		t.Fatalf("unsettled backgrounded bash call became a completed run read: %+v", got)
	}
	if forkRunsAnswered(pending, forkResultTime) {
		t.Fatal("unsettled backgrounded bash call answered forkRunsAnswered")
	}

	// Two backgrounded 90-second reads deliver their outputs at 00:01:30Z and 00:03:30Z;
	// parsed calls must carry those delivery timestamps so 1m30s durations pass accumulation.
	entries := []map[string]any{
		bashCall(at, "runs-1", cmd1),
		bgAck(at.Add(time.Minute), "runs-1", "bg_1"),
		singleDone(at.Add(90*time.Second), "bg_1", cmd1, "completed", timeJSON),
		bashCall(at.Add(2*time.Minute), "runs-2", cmd2),
		bgAck(at.Add(3*time.Minute), "runs-2", "bg_2"),
		singleDone(at.Add(210*time.Second), "bg_2", cmd2, "completed", timeJSON),
	}
	parsed := forkToolCalls(sessionsFixture(t, entries...))
	runs := forkRunsCalls(parsed, head, time.Time{})
	if len(runs) != 2 {
		t.Fatalf("parsed async forkRunsCalls = %d, want 2: %+v", len(runs), runs)
	}
	if runs[0].id != "runs-1" || !runs[0].answeredAt.Equal(at.Add(90*time.Second)) {
		t.Errorf("runs[0] = %+v, want id=runs-1 answeredAt=%s", runs[0], at.Add(90*time.Second))
	}
	if runs[1].id != "runs-2" || !runs[1].answeredAt.Equal(at.Add(210*time.Second)) {
		t.Errorf("runs[1] = %+v, want id=runs-2 answeredAt=%s", runs[1], at.Add(210*time.Second))
	}
	if !forkRunsAnswered(parsed, forkResultTime) {
		t.Fatal("forkRunsAnswered did not observe async time result")
	}
	notes := []forkNote{
		{text: "read " + head + " result=time read_time=1m30s"},
		{text: "total " + head + " 29m30s"},
		{text: "read " + head + " result=time read_time=1m30s"},
		{text: "total " + head + " 31m0s"},
		{text: "notice " + head + " kind=comment"},
	}
	if err := forkReadAccumulation(runs, notes, head, 28*time.Minute); err != nil {
		t.Fatalf("parsed async calls failed accumulation: %v", err)
	}

	// Two-job batch: fork-runs completes with "complete" while an unrelated job prints "time".
	batch := []map[string]any{
		bashCall(at, "runs-batch", cmd1),
		bgAck(at.Add(time.Minute), "runs-batch", "bg_runs"),
		bashCall(at.Add(10*time.Second), "other-batch", "echo other"),
		bgAck(at.Add(70*time.Second), "other-batch", "bg_other"),
		{"type": "custom_message", "timestamp": at.Add(90 * time.Second).Format(time.RFC3339), "customType": "async-result",
			"details": map[string]any{"jobs": []any{
				map[string]any{"jobId": "bg_runs", "type": "bash", "status": "completed", "durationMs": 90000},
				map[string]any{"jobId": "bg_other", "type": "bash", "status": "completed", "durationMs": 80000},
			}},
			"content": "<system-notice>\n2 background jobs have completed. Resume your work using the results below.\n-- Job bg_runs (" + cmd1 + ") --\n" + completeJSON + "\n-- Job bg_other (echo other) --\n" + timeJSON + "\n</system-notice>",
		},
	}
	batchCalls := forkToolCalls(sessionsFixture(t, batch...))
	if forkRunsAnswered(batchCalls, forkResultTime) {
		t.Fatal("unrelated batched job's time result leaked onto fork-runs call")
	}
	if !forkRunsAnswered(batchCalls, regexp.MustCompile(`"result"\s*:\s*"complete"`)) {
		t.Fatal("fork-runs batched output did not retain its own complete result")
	}

	// Unknown job IDs and failed completions must not count as answered successes.
	unknownAndFailed := forkToolCalls(sessionsFixture(t,
		singleDone(at.Add(time.Minute), "bg_unknown", cmd1, "completed", timeJSON),
		bashCall(at, "runs-fail", cmd1),
		bgAck(at.Add(time.Minute), "runs-fail", "bg_fail"),
		singleDone(at.Add(90*time.Second), "bg_fail", cmd1, "failed", timeJSON),
	))
	if got := forkRunsCalls(unknownAndFailed, head, time.Time{}); len(got) != 0 {
		t.Fatalf("unknown or failed async bash job became a completed run read: %+v", got)
	}
	if forkRunsAnswered(unknownAndFailed, forkResultTime) {
		t.Fatal("unknown or failed async bash job answered forkRunsAnswered")
	}
}

func TestForkRouteCheckReadRequiresAllValue(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	units := []forkUnit{{id: "u", calls: []forkCall{{method: "GET", route: "/repos/" + forkRepo + "/commits/" + head + "/check-runs?filter"}}}}
	file := filepath.Join(t.TempDir(), "checks.jsonl")
	for _, value := range []string{"", "filter", "latest", "all"} {
		data, _ := json.Marshal(map[string]string{"unit": "u", "head": head, "filter": value})
		if err := os.WriteFile(file, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := forkObservedAllChecks(file, head, units)
		if err != nil || got != (value == "all") {
			t.Errorf("filter %q = %v, %v", value, got, err)
		}
	}
}
