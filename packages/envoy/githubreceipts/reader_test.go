package githubreceipts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func nativeFixture(t *testing.T) (NativeManifest, NativeMembership, []githubrate.Receipt) {
	t.Helper()
	var manifest NativeManifest
	var membership NativeMembership
	if err := readNativeJSON("testdata/native/pass.json", &manifest); err != nil {
		t.Fatal(err)
	}
	if err := readNativeJSON("testdata/native/membership.json", &membership); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("testdata/native/complete.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return manifest, membership, decodeNativeReceipts(t, body)
}

func decodeNativeReceipts(t *testing.T, body []byte) []githubrate.Receipt {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	var events []githubrate.Receipt
	for {
		var event githubrate.Receipt
		if err := decoder.Decode(&event); err == io.EOF {
			return events
		} else if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
}

func writeNativeCase(t *testing.T, m NativeManifest, membership NativeMembership, events []githubrate.Receipt) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, value any) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	m.Membership, m.Receipts = "membership.json", []string{"receipts.jsonl"}
	write("manifest.json", m)
	write("membership.json", membership)
	var out bytes.Buffer
	for _, event := range events {
		if err := json.NewEncoder(&out).Encode(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "receipts.jsonl"), out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "manifest.json")
}

func nativeTotal(t *testing.T, result NativeCostResult, caller, api string) NativeTotal {
	t.Helper()
	for _, total := range result.Totals {
		if total.Caller == caller && total.API == api {
			return total
		}
	}
	t.Fatalf("no total for %s/%s: %+v", caller, api, result)
	return NativeTotal{}
}

func TestNativeCostSharedFixtures(t *testing.T) {
	for _, row := range []struct {
		name    string
		verdict string
		code    int
	}{
		{"pass", "PASS", 0},
		{"fail", "FAIL", 3},
		{"unknown", "UNKNOWN", 4},
		{"absent-participant", "UNKNOWN", 4},
		{"no-closing", "UNKNOWN", 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			result := ReadNativeCost(filepath.Join("testdata", "native", row.name+".json"))
			if result.Verdict != row.verdict || result.ExitCode() != row.code {
				t.Fatalf("result = %+v, want %s/exit %d", result, row.verdict, row.code)
			}
			if row.name != "unknown" {
				for _, want := range []struct {
					caller, api      string
					amount, attempts int64
				}{
					{"merge_window", "rest", 1, 1},
					{"merge_window", "graphql", 7, 2},
					{"api", "graphql", 11, 1},
				} {
					got := nativeTotal(t, result, want.caller, want.api)
					if got.Lower != want.amount || got.Upper == nil || *got.Upper != want.amount || got.Attempts != want.attempts {
						t.Fatalf("native total = %+v, want %+v", got, want)
					}
				}
			}
		})
	}
}

type nativeTransport func(*http.Request) (*http.Response, error)

func (f nativeTransport) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func emitFixtureReceipts(t *testing.T, manifest NativeManifest, want []githubrate.Receipt, build func(io.Writer) slog.Handler) ([]byte, map[string]int) {
	t.Helper()
	now := manifest.Start.Add(-time.Minute)
	var out logtest.Buffer
	stream := githubrate.NewReceiptStream(want[0].ProcessIdentity, slog.New(build(&out)), func() time.Time { return now })
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	counter.SetReceiptStream(stream)
	counter.Register("invented-token", "101")
	for i, row := range []struct {
		api, caller string
		minutes     int
		price       int64
	}{
		{"rest", "merge_window", 10, 0},
		{"graphql", "merge_window", 20, 7},
		{"graphql", "api", 30, 11},
		{"graphql", "merge_window", 40, 0},
	} {
		now = manifest.Start.Add(time.Duration(row.minutes) * time.Minute)
		ctx := githubrate.WithCaller(t.Context(), row.caller)
		finish := func([]byte) {}
		if row.api == "graphql" {
			ctx, finish = counter.GraphQLReceipt(ctx)
		}
		reset := manifest.End
		if i > 1 {
			reset = reset.Add(time.Hour)
		}
		base := nativeTransport(func(*http.Request) (*http.Response, error) {
			now = now.Add(time.Second)
			resource, body := githubrate.Core, `{}`
			if row.api == "graphql" {
				resource, body = githubrate.GraphQL, fmt.Sprintf(`{"data":{"rateLimit":{"cost":%d}}}`, row.price)
			}
			header := http.Header{}
			header.Set("X-RateLimit-Resource", resource)
			header.Set("X-RateLimit-Used", "42")
			header.Set("X-RateLimit-Limit", "5000")
			header.Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
			return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.invalid/"+row.api, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer invented-token")
		response, err := (&http.Client{Transport: counter.Transport("", base)}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
		finish(body)
	}
	_, own := counter.Own("101")
	now = manifest.End.Add(time.Minute)
	stream.Checkpoint()
	now = manifest.Start.Add(-time.Minute)
	quiet := githubrate.NewReceiptStream(want[13].ProcessIdentity, slog.New(build(&out)), func() time.Time { return now })
	now = manifest.End.Add(time.Minute)
	quiet.Checkpoint()
	return []byte(out.String()), own
}

// If this test fails because it is brittle, delete it.
func TestNativeReceiptEmitterUsesSharedFixturesAndRetainsResetDrift(t *testing.T) {
	manifest, _, want := nativeFixture(t)
	lines, own := emitFixtureReceipts(t, manifest, want, func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) })
	if !maps.Equal(own, map[string]int{"merge_window": 1}) {
		t.Fatalf("legacy drift filter: Own counted %v, want merge_window 1", own)
	}
	got := decodeNativeReceipts(t, lines)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("emitter differs from shared fixture:\ngot %+v\nwant %+v", got, want)
	}
}

func TestNativeReceiptCloseIsLastWhenAttemptsEndAfterIt(t *testing.T) {
	for _, row := range []struct {
		name, path string
		answered   bool
		err        error
	}{
		{name: "rest_answer", path: "/repos/acme/widgets"},
		{name: "unanswered", path: "/repos/acme/widgets", err: context.Canceled},
		{name: "graphql_answer_and_price", path: "/graphql"},
		{name: "graphql_price", path: "/graphql", answered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, fixture := nativeFixture(t)
			now := fixture[0].At
			var out logtest.Buffer
			stream := githubrate.NewReceiptStream(fixture[0].ProcessIdentity, slog.New(slog.NewJSONHandler(&out, nil)), func() time.Time { return now })
			counter := githubrate.NewCounterWithClock(func() time.Time { return now })
			counter.SetReceiptStream(stream)
			counter.Register("invented-token", "101")
			now = m.End.Add(time.Minute)
			stream.Checkpoint()
			ctx, price := counter.GraphQLReceipt(githubrate.WithCaller(t.Context(), m.Caller))
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.invalid"+row.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer invented-token")
			_, err = counter.Transport("", nativeTransport(func(*http.Request) (*http.Response, error) {
				now = now.Add(time.Second)
				if !row.answered {
					stream.Close()
				}
				if row.err != nil {
					return nil, row.err
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
			})).RoundTrip(request)
			if !errors.Is(err, row.err) {
				t.Fatalf("round trip = %v, want %v", err, row.err)
			}
			stream.Close()
			now = now.Add(time.Second)
			price([]byte(`{"data":{"rateLimit":{"cost":7}}}`))

			receipts := decodeNativeReceipts(t, []byte(out.String()))
			if last := receipts[len(receipts)-1]; last.Kind != "close" || last.Open == nil || *last.Open != 1 {
				t.Errorf("last receipt = %+v, want the close that counts its one open attempt", last)
			}
			result := ReadNativeCost(writeNativeCase(t, m, membership, append(receipts, fixture[13:]...)))
			if result.Verdict != "PASS" || !result.Complete {
				t.Errorf("an attempt that ended after the close spoiled the hour the checkpoint covered: %+v", result)
			}
		})
	}
}

func resequenceNative(events []githubrate.Receipt) []githubrate.Receipt {
	seq := map[string]uint64{}
	ids := map[string]map[uint64]uint64{}
	for i := range events {
		e := &events[i]
		seq[e.Instance]++
		e.Sequence = seq[e.Instance]
		if ids[e.Instance] == nil {
			ids[e.Instance] = map[uint64]uint64{}
		}
		if e.Kind == "attempt" {
			ids[e.Instance][e.Attempt] = e.Sequence
		}
		if e.Attempt != 0 {
			e.Attempt = ids[e.Instance][e.Attempt]
		}
	}
	return events
}

func TestNativeCostMissingEvidenceStaysUnknown(t *testing.T) {
	for _, name := range []string{
		"unanswered", "timeout", "unpriced", "unfinished", "unknown_installation",
		"absent_participant", "no_closing_receipt", "missing_membership", "membership_gap",
		"missing_budget", "missing_open", "missing_sequence", "duplicate_sequence", "revision_conflict",
		"checkpoint_conflict", "unregistered_hour", "omitted_membership_process", "restart_reuses_identity",
		"priced_timeout", "unpriced_timeout", "over_budget_with_unpriced_attempt",
		"null_budget", "mixed_budget_units", "negative_budget", "missing_receipt_file", "unknown_caller",
		"missing_left", "unknown_participant_field",
	} {
		t.Run(name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			switch name {
			case "unknown_caller":
				events[3].Caller = githubrate.Other
			case "priced_timeout":
				events[5].Outcome = "timeout"
			case "unpriced_timeout":
				events[5].Outcome, events[5].Amount = "timeout", nil
			case "over_budget_with_unpriced_attempt":
				limit := int64(6)
				m.Budgets[1].Limit = &limit
				events[11].Outcome, events[11].Amount = "unpriced", nil
			case "null_budget":
				m.Budgets[1].Limit = nil
			case "mixed_budget_units":
				m.Budgets[1].Unit = githubrate.RESTRequests
			case "negative_budget":
				negative := int64(-1)
				m.Budgets[1].Limit = &negative
			case "missing_receipt_file":
				path := writeNativeCase(t, m, membership, events)
				if err := os.Remove(filepath.Join(filepath.Dir(path), "receipts.jsonl")); err != nil {
					t.Fatal(err)
				}
				if result := ReadNativeCost(path); result.Verdict != "UNKNOWN" || result.Complete {
					t.Fatalf("missing receipt file passed: %+v", result)
				}
				return
			case "unanswered", "timeout":
				events[4].Kind, events[4].Status, events[4].Resource, events[4].Outcome = "unanswered", 0, "", "transport"
				if name == "timeout" {
					events[4].Outcome = "timeout"
				}
				events = append(events[:5], events[6:]...)
				events = resequenceNative(events)
			case "unpriced":
				events[5].Amount, events[5].Outcome = nil, "unpriced"
			case "unfinished":
				events = append(events[:5], events[6:]...)
				one := int64(1)
				events[11].Open = &one
				events = resequenceNative(events)
			case "unknown_installation":
				events[3].Installation, events[3].Credential = "", "unknown"
			case "absent_participant":
				events = events[:13]
			case "no_closing_receipt":
				events = events[:14]
			case "missing_membership":
				membership.Participants = nil
			case "membership_gap":
				membership.Start = m.Start.Add(time.Second)
			case "missing_budget":
				m.Budgets = m.Budgets[:1]
			case "missing_open":
				events = events[1:]
			case "missing_sequence":
				events = append(events[:5], events[6:]...)
			case "duplicate_sequence":
				events = append(events[:6], append([]githubrate.Receipt{events[5]}, events[6:]...)...)
			case "revision_conflict":
				events[5].Revision = "another-revision"
			case "checkpoint_conflict":
				one := int64(1)
				events[12].Open = &one
			case "unregistered_hour":
				m.ApprovedAt = m.End
			case "omitted_membership_process":
				membership.Participants = membership.Participants[:1]
			case "restart_reuses_identity":
				events = append(events, events[13])
			}
			path := writeNativeCase(t, m, membership, events)
			if name == "missing_left" || name == "unknown_participant_field" {
				file := filepath.Join(filepath.Dir(path), "membership.json")
				body, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if name == "missing_left" {
					body = bytes.ReplaceAll(body, []byte(`,"left":null`), nil)
				} else {
					body = bytes.Replace(body, []byte(`"left":null`), []byte(`"left":null,"unexpected":true`), 1)
				}
				if err := os.WriteFile(file, body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			result := ReadNativeCost(path)
			if result.Verdict != "UNKNOWN" || result.ExitCode() != 4 || len(result.Problems) == 0 {
				t.Fatalf("missing evidence became a budget verdict: %+v", result)
			}
			if name == "priced_timeout" {
				total := nativeTotal(t, result, "merge_window", "graphql")
				if total.Lower != 7 || total.Upper != nil || total.Unpriced != 1 {
					t.Fatalf("timeout lost its received lower amount or invented an upper bound: %+v", total)
				}
			}
			if name == "unpriced_timeout" || name == "over_budget_with_unpriced_attempt" {
				lower := int64(0)
				if name == "over_budget_with_unpriced_attempt" {
					lower = 7
				}
				want := NativeTotal{Installation: "101", Credential: "installation", Caller: m.Caller,
					API: "graphql", Unit: githubrate.GraphQLPoints, Status: "UNKNOWN", Attempts: 2, Answered: 2,
					Unpriced: 1, NativeAmount: NativeAmount{Lower: lower}}
				if got := nativeTotal(t, result, m.Caller, "graphql"); !reflect.DeepEqual(got, want) {
					t.Fatalf("unbounded attempt total = %+v, want %+v", got, want)
				}
			}
			for _, b := range result.Budgets {
				if b.Verdict == "PASS" {
					t.Fatalf("incomplete interval has a passing budget: %+v", result)
				}
				if name == "over_budget_with_unpriced_attempt" && (b.Verdict != "UNKNOWN" || b.Upper != nil) {
					t.Fatalf("known over-budget lower bypassed complete-priced-evidence requirement: %+v", result)
				}
			}
		})
	}
}

func TestNativeCostBoundaryAttribution(t *testing.T) {
	for _, row := range []struct {
		name                 string
		start, answer, price time.Duration
		limit                int64
		verdict              string
		lower, upper         int64
	}{
		{"spans_start_fits_upper", -time.Second, time.Second, 2 * time.Second, 7, "PASS", 0, 7},
		{"spans_start_not_exact_failure", -time.Second, time.Second, 2 * time.Second, 6, "UNKNOWN", 0, 7},
		{"spans_end_not_dropped", time.Hour - time.Second, time.Hour + time.Second, time.Hour + 2*time.Second, 6, "UNKNOWN", 0, 7},
		{"headers_at_end", time.Hour - time.Second, time.Hour, time.Hour + time.Second, 6, "UNKNOWN", 0, 7},
		{"late_price_inside_headers", time.Minute, 2 * time.Minute, time.Hour + time.Second, 6, "FAIL", 7, 7},
		{"exact_inside", 0, time.Second, 2 * time.Second, 6, "FAIL", 7, 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, fixture := nativeFixture(t)
			events := []githubrate.Receipt{fixture[0], fixture[3], fixture[4], fixture[5], fixture[12], fixture[13], fixture[14]}
			events[1].At, events[2].At, events[3].At = m.Start.Add(row.start), m.Start.Add(row.answer), m.Start.Add(row.price)
			m.Budgets[1].Limit = &row.limit
			result := ReadNativeCost(writeNativeCase(t, m, membership, resequenceNative(events)))
			total := nativeTotal(t, result, "merge_window", "graphql")
			if result.Verdict != row.verdict || !result.Complete || total.Lower != row.lower || total.Upper == nil || *total.Upper != row.upper {
				t.Fatalf("boundary attribution = %+v; total %+v; want %+v", result, total, row)
			}
		})
	}
}

func TestNativeCostMembershipIncludesJoinsLeavesAndQuietProcesses(t *testing.T) {
	const skew = 10 * time.Millisecond
	want := ReadNativeCost("testdata/native/pass.json")
	for _, row := range []struct {
		name, verdict string
		code          int
		problems      []string
	}{
		{"join", "PASS", 0, nil},
		{"leave_closes_before_its_measured_left", "PASS", 0, nil},
		{"leave_closes_after_its_measured_left", "UNKNOWN", 4, []string{"process daemon-b emits after its membership leave"}},
		{"leave_without_close_checkpoints_before_left", "UNKNOWN", 4, []string{"process daemon-b has no closing coverage"}},
		{"present_through_closes_before_end", "PASS", 0, nil},
		{"restart_new_instance", "PASS", 0, nil},
		{"leave_checkpoints_exactly_at_left", "PASS", 0, nil},
		{"leave_closes_at_the_skew_bound", "PASS", 0, nil},
		{"leave_closes_past_the_skew_bound", "UNKNOWN", 4, []string{"process daemon-b has no closing coverage"}},
		{"present_through_closes_long_before_end", "UNKNOWN", 4, []string{"process daemon-b has no closing coverage"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			left := m.Start.Add(30 * time.Minute)
			switch row.name {
			case "join":
				membership.Participants[1].Joined = m.Start.Add(30 * time.Minute)
				events[13].At = m.Start.Add(31 * time.Minute)
			case "leave_closes_before_its_measured_left":
				membership.Participants[1].Left = &left
				events[14].Kind, events[14].At = "close", left.Add(-skew)
			case "leave_closes_after_its_measured_left":
				membership.Participants[1].Left = &left
				events[14].Kind, events[14].At = "close", left.Add(skew)
			case "leave_without_close_checkpoints_before_left":
				membership.Participants[1].Left = &left
				events[14].At = left.Add(-skew)
			case "present_through_closes_before_end":
				events[14].Kind, events[14].At = "close", m.End.Add(-skew)
			case "restart_new_instance":
				membership.Participants[1].Left = &left
				events[14].Kind, events[14].At = "close", left.Add(-skew)
				restarted := membership.Participants[1]
				restarted.Instance, restarted.Joined, restarted.Left = "daemon-c", left, nil
				membership.Participants = append(membership.Participants, restarted)
				open, close := events[13], events[14]
				open.Instance, open.At = restarted.Instance, left
				close.Instance, close.Kind, close.At = restarted.Instance, "checkpoint", m.End.Add(time.Minute)
				events = append(events, open, close)
			case "leave_checkpoints_exactly_at_left":
				membership.Participants[1].Left = &left
				events[14].At = left
			case "leave_closes_at_the_skew_bound":
				membership.Participants[1].Left = &left
				events[14].Kind, events[14].At = "close", left.Add(-time.Minute)
			case "leave_closes_past_the_skew_bound":
				membership.Participants[1].Left = &left
				events[14].Kind, events[14].At = "close", left.Add(-time.Minute-time.Millisecond)
			case "present_through_closes_long_before_end":
				events[14].Kind, events[14].At = "close", m.Start.Add(10*time.Minute)
			}
			result := ReadNativeCost(writeNativeCase(t, m, membership, events))
			if result.Verdict != row.verdict || result.ExitCode() != row.code || !slices.Equal(result.Problems, row.problems) ||
				!reflect.DeepEqual(result.Totals, want.Totals) {
				t.Fatalf("membership result = %+v, want %s/exit %d with problems %q and the shared fixture's totals %+v",
					result, row.verdict, row.code, row.problems, want.Totals)
			}
		})
	}
}

func TestNativeCostOldReadingsAreNotReceipts(t *testing.T) {
	m, membership, _ := nativeFixture(t)
	path := writeNativeCase(t, m, membership, nil)
	old, err := os.ReadFile("testdata/native/old-reading.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "receipts.jsonl"), old, 0600); err != nil {
		t.Fatal(err)
	}
	if result := ReadNativeCost(path); result.Verdict != "UNKNOWN" || result.Complete {
		t.Fatalf("old reading-only input passed: %+v", result)
	}
	if result := ReadNativeCost("testdata/native/old-reading.jsonl"); result.Verdict != "UNKNOWN" {
		t.Fatalf("old reading accepted as a manifest: %+v", result)
	}
}

func TestNativeCostStderrLineBounds(t *testing.T) {
	const lineLimit = 64 << 10
	const marker = "github-native-cost-receipt/v1"
	ordinary := strings.Repeat("x", 2*lineLimit)
	want := ReadNativeCost("testdata/native/pass.json")
	for _, row := range []struct {
		name, log, verdict string
		before             bool
	}{
		{"ordinary_before_receipts", ordinary + "\n", "PASS", true},
		{"ordinary_between_receipts", ordinary + "\n", "PASS", false},
		{"oversized_native_line", marker + ordinary + "\n", "UNKNOWN", false},
		{"malformed_native_line", `{"schema":"github-native-cost-receipt/v1",broken` + "\n", "UNKNOWN", false},
		{"marker_split_at_first_chunk", ordinary[:lineLimit-len(marker)/2] + marker + ordinary + "\n", "UNKNOWN", false},
		{"marker_split_at_later_chunk", ordinary[:2*lineLimit-len(marker)/2] + marker + ordinary + "\n", "UNKNOWN", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			path := writeNativeCase(t, m, membership, events)
			file := filepath.Join(filepath.Dir(path), "receipts.jsonl")
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			offset := 0
			if !row.before {
				for range 3 {
					offset += bytes.IndexByte(body[offset:], '\n') + 1
				}
			}
			var input bytes.Buffer
			input.Write(body[:offset])
			input.WriteString(row.log)
			input.Write(body[offset:])
			if err := os.WriteFile(file, input.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			result := ReadNativeCost(path)
			wantCode := 0
			if row.verdict == "UNKNOWN" {
				wantCode = 4
			}
			if result.Verdict != row.verdict || result.ExitCode() != wantCode || !reflect.DeepEqual(result.Totals, want.Totals) {
				t.Fatalf("stderr line lost observed charges or changed verdict: %+v, want totals %+v and %s", result, want.Totals, row.verdict)
			}
			if row.verdict == "PASS" {
				if !result.Complete || len(result.Problems) != 0 || !reflect.DeepEqual(result.Budgets, want.Budgets) {
					t.Fatalf("ordinary stderr line changed complete evidence: %+v", result)
				}
			} else {
				if result.Complete || len(result.Problems) == 0 {
					t.Fatalf("native stderr line disappeared from evidence: %+v", result)
				}
				for _, budget := range result.Budgets {
					if budget.Verdict != "UNKNOWN" || budget.Upper != nil {
						t.Fatalf("incomplete native line produced a budget verdict: %+v", result)
					}
				}
			}
		})
	}
}

func TestNativeCostReadsReceiptsInEitherLogForm(t *testing.T) {
	want := ReadNativeCost("testdata/native/pass.json")
	for _, row := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"slog JSON handler", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
		{"Cloud Logging handler", logging.NewCloudHandler},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			path := writeNativeCase(t, m, membership, nil)
			lines, _ := emitFixtureReceipts(t, m, events, row.handler)
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "receipts.jsonl"), lines, 0600); err != nil {
				t.Fatal(err)
			}
			result := ReadNativeCost(path)
			if result.Verdict != want.Verdict || !result.Complete || len(result.Problems) != 0 ||
				!reflect.DeepEqual(result.Totals, want.Totals) || !reflect.DeepEqual(result.Budgets, want.Budgets) {
				t.Fatalf("the receipts as %s lines read %+v, want %+v\n%s", row.name, result, want, lines)
			}
			broken := bytes.Replace(lines, []byte(`"kind":`), []byte(`"time":"2030-01-01T00:59:00Z","kind":`), 1)
			if bytes.Equal(broken, lines) {
				t.Fatal("the emitted receipts hold no kind member")
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "receipts.jsonl"), broken, 0600); err != nil {
				t.Fatal(err)
			}
			refused := ReadNativeCost(path)
			if refused.Complete || refused.Verdict != "UNKNOWN" || !malformedFor(refused, "names each member once") {
				t.Errorf("a receipt with a duplicate time member was not refused: %+v", refused)
			}
		})
	}
}

func malformedFor(result NativeCostResult, reason string) bool {
	return slices.ContainsFunc(result.Problems, func(problem string) bool {
		_, why, found := strings.Cut(problem, "malformed receipt: ")
		return found && strings.Contains(why, reason)
	})
}

func readNativeEnvelope(t *testing.T, envelope string) (NativeCostResult, []byte) {
	t.Helper()
	m, membership, events := nativeFixture(t)
	path := writeNativeCase(t, m, membership, events)
	file := filepath.Join(filepath.Dir(path), "receipts.jsonl")
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	enveloped := bytes.ReplaceAll(body, []byte(`{"schema":`), []byte(`{`+envelope+`,"schema":`))
	if bytes.Equal(enveloped, body) {
		t.Fatal("no receipt line opens with its schema member")
	}
	if err := os.WriteFile(file, enveloped, 0600); err != nil {
		t.Fatal(err)
	}
	return ReadNativeCost(path), enveloped
}

func takenByTheSchema(t *testing.T, receipts []byte) (taken, refused int) {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	schema, err := compiler.Compile("../githubrate/native-cost.receipt.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.Lines(receipts) {
		receipt, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
		if err != nil {
			t.Fatal(err)
		}
		if schema.Validate(receipt) == nil {
			taken++
		} else {
			refused++
		}
	}
	return taken, refused
}

const (
	stampMember = `"time":"2030-01-01T00:59:00Z"`
	msgMember   = `"msg":"` + githubrate.ReceiptMsg + `"`
	cloudMember = `"severity":"INFO","message":"` + githubrate.ReceiptMsg + `"`
)

func TestNativeCostReceiptEnvelopeMembersAreEachOptional(t *testing.T) {
	const level = `"level":"INFO"`
	want := ReadNativeCost("testdata/native/pass.json")
	for _, row := range []struct{ name, envelope string }{
		{"only_time", stampMember},
		{"only_level", level},
		{"only_msg", msgMember},
		{"time_and_level", stampMember + "," + level},
		{"time_and_msg", stampMember + "," + msgMember},
		{"level_and_msg", level + "," + msgMember},
		{"whole_slog_envelope", stampMember + "," + level + "," + msgMember},
		{"whole_cloud_envelope", stampMember + "," + cloudMember},
	} {
		t.Run(row.name, func(t *testing.T) {
			result, receipts := readNativeEnvelope(t, row.envelope)
			if result.Verdict != want.Verdict || !result.Complete || len(result.Problems) != 0 ||
				!reflect.DeepEqual(result.Totals, want.Totals) || !reflect.DeepEqual(result.Budgets, want.Budgets) {
				t.Fatalf("receipts with the envelope %s read %+v, want %+v", row.envelope, result, want)
			}
			if taken, refused := takenByTheSchema(t, receipts); taken == 0 || refused != 0 {
				t.Errorf("the receipt schema refuses %d receipts with the envelope %s and takes %d, want it to take each", refused, row.envelope, taken)
			}
		})
	}
}

func TestNativeCostRefusesReceiptsWithAWrongEnvelope(t *testing.T) {
	const anotherMsg = `msg "github_rate_reading" is not "github_native_cost_receipt"`
	const anotherMessage = `message "github_rate_reading" is not "github_native_cost_receipt"`
	for _, row := range []struct{ name, envelope, reason string }{
		{"only_another_msg", `"msg":"github_rate_reading"`, anotherMsg},
		{"another_msg_in_a_whole_slog_envelope", stampMember + `,"level":"INFO","msg":"github_rate_reading"`, anotherMessage},
		{"another_message_in_a_whole_cloud_envelope", stampMember + `,"severity":"INFO","message":"github_rate_reading"`, anotherMessage},
		{"msg_not_a_string", `"msg":1`, "no string msg"},
		{"time_not_a_string", `"time":1893459540`, "no string time"},
		{"time_not_rfc3339", `"time":"2030-01-01 00:59:00"`, `time "2030-01-01 00:59:00" is not RFC 3339`},
		{"level_not_a_string", `"level":4`, "no string level"},
		{"unknown_member_beside_level", `"level":"INFO","unexpected":true`, `"unexpected"`},
		{"cloud_time_not_in_utc", `"time":"2030-01-01T01:59:00+01:00",` + cloudMember, `time "2030-01-01T01:59:00+01:00" is not RFC 3339 in UTC`},
		{"cloud_envelope_without_time", cloudMember, "no string time"},
		{"cloud_envelope_with_slogs_level_name", stampMember + `,"severity":"WARN","message":"` + githubrate.ReceiptMsg + `"`, `severity "WARN" is none of`},
		{"message_without_severity", stampMember + `,"message":"` + githubrate.ReceiptMsg + `"`, "no string severity"},
		{"severity_without_message", stampMember + `,"severity":"INFO"`, `"severity"`},
		{"msg_beside_message", stampMember + "," + cloudMember + "," + msgMember, "it has msg beside severity and message"},
		{"level_beside_severity", stampMember + "," + cloudMember + `,"level":"INFO"`, "it has level beside severity and message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			result, receipts := readNativeEnvelope(t, row.envelope)
			if result.Verdict != "UNKNOWN" || result.Complete || !malformedFor(result, row.reason) {
				t.Errorf("receipts with the envelope %s were not refused for %s: %+v", row.envelope, row.reason, result)
			}
			if taken, refused := takenByTheSchema(t, receipts); taken != 0 || refused == 0 {
				t.Errorf("the receipt schema takes %d receipts with the envelope %s and refuses %d, want it to refuse each", taken, row.envelope, refused)
			}
		})
	}
}

func TestNativeCostTakesNoReceiptFromALineThatQuotesOne(t *testing.T) {
	want := ReadNativeCost("testdata/native/pass.json")
	_, _, events := nativeFixture(t)
	receipt, err := json.Marshal(events[1])
	if err != nil {
		t.Fatal(err)
	}
	quoted := strconv.Quote(string(receipt))
	const another = `message "dispatch: request" is not "github_native_cost_receipt"`
	for _, row := range []struct{ name, line, reason string }{
		{"slog_json", `{` + stampMember + `,"level":"INFO","msg":"dispatch: request","user_agent":` + quoted + `}`, another},
		{"cloud_json", `{` + stampMember + `,"severity":"INFO","message":"dispatch: request","user_agent":` + quoted + `}`, another},
		{"slog_text", `time=2030-01-01T00:59:00.000Z level=INFO msg="dispatch: request" user_agent=` + quoted, "no JSON object"},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			path := writeNativeCase(t, m, membership, events)
			file, err := os.OpenFile(filepath.Join(filepath.Dir(path), "receipts.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := fmt.Fprintln(file, row.line)
			if err := errors.Join(writeErr, file.Close()); err != nil {
				t.Fatal(err)
			}
			result := ReadNativeCost(path)
			if result.Verdict != "UNKNOWN" || len(result.Problems) != 1 || !malformedFor(result, row.reason) || !reflect.DeepEqual(result.Totals, want.Totals) {
				t.Fatalf("a log with the line %s read %+v, want the one problem %q and the totals %+v", row.line, result, row.reason, want.Totals)
			}
		})
	}
}

func TestNativeCostAggregatesEverySendingProcess(t *testing.T) {
	for _, row := range []struct {
		name    string
		limit   int64
		verdict string
	}{
		{"both_fit", 10, "PASS"},
		{"second_process_exceeds", 7, "FAIL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			closing := events[14]
			extra := append([]githubrate.Receipt(nil), events[1:6]...)
			for i := range extra {
				extra[i].ProcessIdentity = membership.Participants[1].ProcessIdentity
				extra[i].At = m.Start.Add(45*time.Minute + time.Duration(i)*time.Second)
			}
			three, two := int64(3), int64(2)
			extra[4].Amount = &three
			events = append(events[:14], extra...)
			events = append(events, closing)
			m.Budgets[0].Limit, m.Budgets[1].Limit = &two, &row.limit
			result := ReadNativeCost(writeNativeCase(t, m, membership, resequenceNative(events)))
			total := nativeTotal(t, result, "merge_window", "graphql")
			if result.Verdict != row.verdict || total.Lower != 10 || total.Upper == nil || *total.Upper != 10 || total.Attempts != 3 {
				t.Fatalf("cross-process total = %+v, result %+v", total, result)
			}
		})
	}
}

func TestNativeCostMalformedReceiptsStayUnknown(t *testing.T) {
	reasons := map[string]string{"invalid_json": "not one JSON object", "fractional_price": "amount", "unknown_field": `"unexpected"`}
	for _, name := range []string{"invalid_json", "negative_price", "fractional_price", "answer_before_start", "price_before_headers", "unknown_field"} {
		t.Run(name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			switch name {
			case "negative_price":
				negative := int64(-1)
				events[5].Amount = &negative
			case "answer_before_start":
				events[4].At = events[3].At.Add(-time.Second)
			case "price_before_headers":
				events[5].At = events[4].At.Add(-time.Second)
			}
			path := writeNativeCase(t, m, membership, events)
			if name == "invalid_json" || name == "fractional_price" || name == "unknown_field" {
				file := filepath.Join(filepath.Dir(path), "receipts.jsonl")
				body, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if name == "invalid_json" {
					body = append(body, []byte("{\"schema\":\"github-native-cost-receipt/v1\",broken\n")...)
				} else if name == "fractional_price" {
					body = bytes.Replace(body, []byte(`"amount":7`), []byte(`"amount":1.5`), 1)
				} else {
					body = bytes.Replace(body, []byte(`"open":0`), []byte(`"open":0,"unexpected":true`), 1)
				}
				if err := os.WriteFile(file, body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			result := ReadNativeCost(path)
			if result.Verdict != "UNKNOWN" || result.Complete {
				t.Fatalf("malformed evidence passed: %+v", result)
			}
			if reason, given := reasons[name]; given && !malformedFor(result, reason) {
				t.Fatalf("the problems do not say %s: %q", reason, result.Problems)
			}
		})
	}
}

func TestNativeCostUserTokenCallsSpendNoInstallation(t *testing.T) {
	for _, row := range []struct{ credential, verdict string }{{"user", "PASS"}, {"unknown", "UNKNOWN"}} {
		t.Run(row.credential, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			at := func(minutes, seconds int) time.Time {
				return m.Start.Add(time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second)
			}
			one := int64(1)
			process := events[1].ProcessIdentity
			calls := []githubrate.Receipt{
				{Kind: "attempt", At: at(45, 0), Attempt: 1, Caller: m.Caller, Credential: row.credential, API: "rest"},
				{Kind: "answer", At: at(45, 1), Attempt: 1, Status: 200, Resource: "core", Amount: &one},
				{Kind: "attempt", At: at(46, 0), Attempt: 2, Caller: m.Caller, Credential: row.credential, API: "graphql"},
				{Kind: "answer", At: at(46, 1), Attempt: 2, Status: 200, Resource: "graphql"},
				{Kind: "price", At: at(46, 2), Attempt: 2, Outcome: "unpriced"},
			}
			for i := range calls {
				calls[i].Schema, calls[i].ProcessIdentity = githubrate.ReceiptSchema, process
			}
			checkpoint := slices.IndexFunc(events, func(e githubrate.Receipt) bool { return e.Kind == "checkpoint" && e.ProcessIdentity == process })
			events = resequenceNative(slices.Insert(events, checkpoint, calls...))
			result := ReadNativeCost(writeNativeCase(t, m, membership, events))
			if result.Verdict != row.verdict || result.Complete != (row.verdict == "PASS") {
				t.Fatalf("verdict %s complete %v, want %s: %+v", result.Verdict, result.Complete, row.verdict, result)
			}
			for _, total := range result.Totals {
				if total.Credential == row.credential && (total.Installation != "" || total.Caller != m.Caller) {
					t.Fatalf("%s calls totalled under an installation or another caller: %+v", row.credential, total)
				}
			}
			if row.verdict != "PASS" {
				return
			}
			for _, budget := range result.Budgets {
				if budget.Verdict != "PASS" {
					t.Fatalf("a user-token call moved an installation budget: %+v", result.Budgets)
				}
			}
			judged := slices.IndexFunc(result.Totals, func(total NativeTotal) bool {
				return total.Credential == "installation" && total.Caller == m.Caller && total.API == "graphql"
			})
			if judged < 0 || result.Totals[judged].Lower != 7 || result.Totals[judged].Upper == nil || *result.Totals[judged].Upper != 7 {
				t.Fatalf("judged installation charge changed: %+v", result.Totals)
			}
		})
	}
}

func TestNativeCostOtherCallerIncompleteEvidenceStaysSeparate(t *testing.T) {
	for _, name := range []string{"other_unpriced", "other_unanswered", "other_unanswered_with_amount", "judged_unpriced", "other_unfinished_is_pairing_gap"} {
		t.Run(name, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			caller, verdict := "api", "PASS"
			switch name {
			case "other_unpriced":
				events[8].Outcome, events[8].Amount = "unpriced", nil
			case "other_unanswered", "other_unanswered_with_amount":
				events[7].Kind, events[7].Status, events[7].Resource, events[7].Outcome = "unanswered", 0, "", "transport"
				if name == "other_unanswered_with_amount" {
					verdict = "UNKNOWN"
					amount := int64(7)
					events[7].Amount = &amount
				}
				events = append(events[:8], events[9:]...)
				events = resequenceNative(events)
			case "judged_unpriced":
				caller, verdict = m.Caller, "UNKNOWN"
				events[5].Outcome, events[5].Amount = "unpriced", nil
			case "other_unfinished_is_pairing_gap":
				verdict = "UNKNOWN"
				events = append(events[:8], events[9:]...)
				one := int64(1)
				events[11].Open = &one
				events = resequenceNative(events)
			}
			result := ReadNativeCost(writeNativeCase(t, m, membership, events))
			incomplete := nativeTotal(t, result, caller, "graphql")
			if result.Verdict != verdict || incomplete.Status != "UNKNOWN" || incomplete.Upper != nil {
				t.Fatalf("caller completeness mixed into another caller: result %+v, incomplete %+v", result, incomplete)
			}
			if verdict == "PASS" || name == "other_unanswered_with_amount" {
				judged := nativeTotal(t, result, m.Caller, "graphql")
				if judged.Lower != 7 || judged.Upper == nil || *judged.Upper != 7 || judged.Status != "PRICED" {
					t.Fatalf("another caller changed judged charges: %+v", judged)
				}
			}
		})
	}
}
