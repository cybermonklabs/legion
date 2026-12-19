package githubrate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

func nativeFixture(t *testing.T) (NativeManifest, NativeMembership, []Receipt) {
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

func decodeNativeReceipts(t *testing.T, body []byte) []Receipt {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	var events []Receipt
	for {
		var event Receipt
		if err := decoder.Decode(&event); err == io.EOF {
			return events
		} else if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
}

func writeNativeCase(t *testing.T, m NativeManifest, membership NativeMembership, events []Receipt) string {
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

// The real shared emitter reproduces the reusable receipts, not a second test
// accumulator. GraphQL reset changes outside the legacy drift bound discard no
// native price, and two callers sharing one token remain separate.
func TestNativeReceiptEmitterUsesSharedFixturesAndRetainsResetDrift(t *testing.T) {
	manifest, membership, want := nativeFixture(t)
	now := manifest.Start.Add(-time.Minute)
	var out logtest.Buffer
	stream := NewReceiptStream(want[0].ProcessIdentity, slog.New(slog.NewJSONHandler(&out, nil)), func() time.Time { return now })
	counter := NewCounterWithClock(func() time.Time { return now })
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
		ctx := WithCaller(t.Context(), row.caller)
		finish := ignoreGraphQLBody
		if row.api == "graphql" {
			ctx, finish = counter.GraphQLReceipt(ctx)
		}
		reset := manifest.End
		if i > 1 {
			reset = reset.Add(time.Hour)
		}
		base := nativeTransport(func(*http.Request) (*http.Response, error) {
			now = now.Add(time.Second)
			resource, body := Core, `{}`
			if row.api == "graphql" {
				resource, body = GraphQL, fmt.Sprintf(`{"data":{"rateLimit":{"cost":%d}}}`, row.price)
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
		response, err := (&http.Client{Transport: counter.Transport(base)}).Do(request)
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
	wantCounts(t, "legacy drift filter", own, map[string]int{"merge_window": 1})
	now = manifest.End.Add(time.Minute)
	stream.Checkpoint()
	now = manifest.Start.Add(-time.Minute)
	quiet := NewReceiptStream(want[13].ProcessIdentity, slog.New(slog.NewJSONHandler(&out, nil)), func() time.Time { return now })
	now = manifest.End.Add(time.Minute)
	quiet.Checkpoint()
	got := decodeNativeReceipts(t, []byte(out.String()))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("emitter differs from shared fixture:\ngot %+v\nwant %+v", got, want)
	}
	path := writeNativeCase(t, manifest, membership, nil)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "receipts.jsonl"), []byte(out.String()), 0600); err != nil {
		t.Fatal(err)
	}
	result := ReadNativeCost(path)
	if result.Verdict != "PASS" {
		t.Fatalf("real emitted receipts: %+v", result)
	}
}

func TestNativeReceiptGraphQLClassificationRequiresPOST(t *testing.T) {
	for _, row := range []struct {
		name, method, path, api string
	}{
		{"rest_get_repository_named_graphql", http.MethodGet, "/repos/acme/graphql", "rest"},
		{"rest_put_content_named_graphql", http.MethodPut, "/repos/acme/widgets/contents/graphql", "rest"},
		{"graphql_post_canonical", http.MethodPost, "/graphql", "graphql"},
		{"graphql_post_proxy_base", http.MethodPost, "/github/api/graphql", "graphql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, membership, fixture := nativeFixture(t)
			want := []Receipt{fixture[0], fixture[1], fixture[2], fixture[12]}
			amount := int64(1)
			if row.api == "graphql" {
				want = []Receipt{fixture[0], fixture[3], fixture[4], fixture[5], fixture[12]}
				amount = 7
			}
			want = resequenceNative(want)
			now := want[0].At
			var out logtest.Buffer
			stream := NewReceiptStream(want[0].ProcessIdentity, slog.New(slog.NewJSONHandler(&out, nil)), func() time.Time { return now })
			counter := NewCounterWithClock(func() time.Time { return now })
			counter.SetReceiptStream(stream)
			counter.Register("invented-token", "101")
			now = want[1].At
			ctx := WithCaller(t.Context(), m.Caller)
			finish := ignoreGraphQLBody
			if row.api == "graphql" {
				ctx, finish = counter.GraphQLReceipt(ctx)
			}
			base := nativeTransport(func(*http.Request) (*http.Response, error) {
				now = now.Add(time.Second)
				resource := Core
				if row.api == "graphql" {
					resource = GraphQL
				}
				header := http.Header{}
				header.Set("X-RateLimit-Resource", resource)
				return &http.Response{StatusCode: 200, Header: header,
					Body: io.NopCloser(strings.NewReader(`{"data":{"rateLimit":{"cost":7}}}`))}, nil
			})
			request, err := http.NewRequestWithContext(ctx, row.method, "https://example.invalid"+row.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer invented-token")
			response, err := (&http.Client{Transport: counter.Transport(base)}).Do(request)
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
			now = m.End.Add(time.Minute)
			stream.Checkpoint()
			got := decodeNativeReceipts(t, []byte(out.String()))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("method/path classification differs from shared receipts:\ngot %+v\nwant %+v", got, want)
			}
			result := ReadNativeCost(writeNativeCase(t, m, membership, append(got, fixture[13:]...)))
			total := nativeTotal(t, result, m.Caller, row.api)
			if result.Verdict != "PASS" || !result.Complete || len(result.Totals) != 1 ||
				total.Lower != amount || total.Upper == nil || *total.Upper != amount || total.Attempts != 1 || total.Answered != 1 {
				t.Fatalf("emitted method/path native total = %+v, result %+v", total, result)
			}
		})
	}
}

type nativePanickingHandler struct {
	slog.Handler
	kind string
}

func (h nativePanickingHandler) Handle(ctx context.Context, record slog.Record) error {
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "kind" && attr.Value.String() == h.kind {
			panic("receipt handler failed")
		}
		return true
	})
	return h.Handler.Handle(ctx, record)
}

func TestNativeReceiptAnswerPanicReleasesStreamLock(t *testing.T) {
	for _, kind := range []string{"answer", "unanswered"} {
		t.Run(kind, func(t *testing.T) {
			_, _, fixture := nativeFixture(t)
			handler := nativePanickingHandler{Handler: slog.NewJSONHandler(io.Discard, nil), kind: kind}
			stream := NewReceiptStream(fixture[0].ProcessIdentity, slog.New(handler), time.Now)
			counter := NewCounter()
			counter.SetReceiptStream(stream)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/repos/acme/widgets", nil)
			if err != nil {
				t.Fatal(err)
			}
			transport := counter.Transport(nativeTransport(func(*http.Request) (*http.Response, error) {
				if kind == "unanswered" {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
			}))
			func() {
				defer func() {
					if recover() == nil {
						t.Error("receipt handler did not panic")
					}
				}()
				_, _ = transport.RoundTrip(request)
			}()
			if !stream.mu.TryLock() {
				t.Fatal("receipt handler panic left the stream locked")
			}
			stream.mu.Unlock()
		})
	}
}

// Renumber a deliberately changed scenario, preserving attempt pairing. Cases
// about missing records intentionally do not call this helper.
func resequenceNative(events []Receipt) []Receipt {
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
				events[3].Caller = Other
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
				m.Budgets[1].Unit = RESTRequests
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
				events = append(events[:6], append([]Receipt{events[5]}, events[6:]...)...)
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
					API: "graphql", Unit: GraphQLPoints, Status: "UNKNOWN", Attempts: 2, Answered: 2,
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
			events := []Receipt{fixture[0], fixture[3], fixture[4], fixture[5], fixture[12], fixture[13], fixture[14]}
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

// A census measures a leave by a clock of its own, such as the process's exit, so an orderly close
// lands shortly before it.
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
				// Insert after the REST answer, before all GraphQL charges.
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

// A receipt reaches the reader as a log line, whose time, level and message are its handler's:
// slog's JSON handler (the daemon's, and an earlier Dispatch build's) writes time, level and msg,
// and logging.NewCloudHandler (Dispatch's) writes time, severity and message. The fixture's
// receipts, each written by the stream's own emitter through one of those handlers, read as the
// fixture itself does: complete, with its verdict, totals and budgets.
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
			var lines bytes.Buffer
			streams := map[string]*ReceiptStream{}
			for _, event := range events {
				stream := streams[event.Instance]
				if stream == nil {
					stream = &ReceiptStream{identity: event.ProcessIdentity, log: slog.New(row.handler(&lines)), now: time.Now}
					streams[event.Instance] = stream
				}
				stream.emit(event)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "receipts.jsonl"), lines.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			result := ReadNativeCost(path)
			if result.Verdict != want.Verdict || !result.Complete || len(result.Problems) != 0 ||
				!reflect.DeepEqual(result.Totals, want.Totals) || !reflect.DeepEqual(result.Budgets, want.Budgets) {
				t.Fatalf("the receipts as %s lines read %+v, want %+v\n%s", row.name, result, want, lines.String())
			}
			broken := bytes.Replace(lines.Bytes(), []byte(`"kind":`), []byte(`"time":"2030-01-01T00:59:00Z","kind":`), 1)
			if bytes.Equal(broken, lines.Bytes()) {
				t.Fatal("the emitted receipts hold no kind member")
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "receipts.jsonl"), broken, 0600); err != nil {
				t.Fatal(err)
			}
			refused := ReadNativeCost(path)
			if refused.Complete || refused.Verdict != "UNKNOWN" || !slices.ContainsFunc(refused.Problems, func(problem string) bool {
				return strings.Contains(problem, "malformed receipt")
			}) {
				t.Errorf("a receipt with a duplicate time member was not refused: %+v", refused)
			}
		})
	}
}

func TestNativeGraphQLPriceRequiresAnExplicitInteger(t *testing.T) {
	for _, row := range []struct {
		name, body string
		price      int64
		ok         bool
	}{
		{"zero", `{"data":{"rateLimit":{"cost":0}}}`, 0, true},
		{"multiple_points", `{"data":{"rateLimit":{"cost":7}}}`, 7, true},
		{"missing", `{"data":{"rateLimit":{}}}`, 0, false},
		{"null", `{"data":{"rateLimit":{"cost":null}}}`, 0, false},
		{"negative", `{"data":{"rateLimit":{"cost":-1}}}`, 0, false},
		{"fractional", `{"data":{"rateLimit":{"cost":1.5}}}`, 0, false},
		{"malformed", `{"data":`, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			price, ok := GraphQLCost([]byte(row.body))
			if price != row.price || ok != row.ok {
				t.Fatalf("price = %d/%t, want %d/%t", price, ok, row.price, row.ok)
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
			extra := append([]Receipt(nil), events[1:6]...)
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
			if result := ReadNativeCost(path); result.Verdict != "UNKNOWN" || result.Complete {
				t.Fatalf("malformed evidence passed: %+v", result)
			}
		})
	}
}

// A linked person's user-token calls by the judged caller, one priced REST read and one GraphQL
// read left unpriced, spend no installation's budget: the interval stays complete and its verdict
// stands, and those calls are totalled apart. The same calls made with a token no registration
// names still make it UNKNOWN.
func TestNativeCostUserTokenCallsSpendNoInstallation(t *testing.T) {
	for _, row := range []struct{ credential, verdict string }{{"user", "PASS"}, {"unknown", "UNKNOWN"}} {
		t.Run(row.credential, func(t *testing.T) {
			m, membership, events := nativeFixture(t)
			at := func(minutes, seconds int) time.Time {
				return m.Start.Add(time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second)
			}
			one := int64(1)
			process := events[1].ProcessIdentity
			calls := []Receipt{
				{Kind: "attempt", At: at(45, 0), Attempt: 1, Caller: m.Caller, Credential: row.credential, API: "rest"},
				{Kind: "answer", At: at(45, 1), Attempt: 1, Status: 200, Resource: "core", Amount: &one},
				{Kind: "attempt", At: at(46, 0), Attempt: 2, Caller: m.Caller, Credential: row.credential, API: "graphql"},
				{Kind: "answer", At: at(46, 1), Attempt: 2, Status: 200, Resource: "graphql"},
				{Kind: "price", At: at(46, 2), Attempt: 2, Outcome: "unpriced"},
			}
			for i := range calls {
				calls[i].Schema, calls[i].ProcessIdentity = ReceiptSchema, process
			}
			checkpoint := slices.IndexFunc(events, func(e Receipt) bool { return e.Kind == "checkpoint" && e.ProcessIdentity == process })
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
