package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const testedReportSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const reportTestPlaceholder = "agent-secrets-placeholder-result-0123456789abcdefghijklmnopqrstuv"
const reportTestMeta = `{"run_id":42,"run_attempt":2,"commit":"` + testedReportSHA + `"}`
const reportTestTag = "dispatch-check:ACME-12#v-check@v17"
const reportTestComplete = `{"id":{"buildToolLogs":{}},"lastMessage":true,"buildToolLogs":{}}` + "\n"

type reportTestFixture struct {
	input, output, summary string
}

func newReportTestFixture(t *testing.T, inventory, bep string) reportTestFixture {
	t.Helper()
	dir := t.TempDir()
	f := reportTestFixture{t.TempDir(), filepath.Join(dir, "prepared"), filepath.Join(dir, "summary")}
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	t.Setenv("GITHUB_RUN_ID", "42")
	t.Setenv("GITHUB_RUN_ATTEMPT", "2")
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("GITHUB_REF", "refs/pull/42/merge")
	t.Setenv("GITHUB_SHA", otherSHA)
	t.Setenv("GITHUB_STEP_SUMMARY", f.summary)
	t.Setenv("DISPATCH_URL", "https://dispatch.example.test")
	t.Setenv("DISPATCH_RESULTS_TOKEN", reportTestPlaceholder)
	f.writeInput(t, "meta.json", reportTestMeta)
	f.writeInput(t, "inventory.xml", inventory)
	f.writeInput(t, "bep.json", bep)
	return f
}

func (f reportTestFixture) writeInput(t *testing.T, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.input, name), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f reportTestFixture) prepare(t *testing.T, mode string) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	code := run([]string{"tests", "prepare", "--input-dir", f.input, "--output-dir", f.output,
		"--commit", testedReportSHA, "--mode", mode}, io.Discard, &stderr)
	return code, stderr.String()
}

func (f reportTestFixture) requirePrepared(t *testing.T, mode string) {
	t.Helper()
	if code, stderr := f.prepare(t, mode); code != 0 {
		t.Fatalf("prepare exited %d: %s", code, stderr)
	}
}

func (f reportTestFixture) send(ctx context.Context, client *http.Client, stderr io.Writer) int {
	return runTests(ctx, []string{"send", "--output-dir", f.output, "--project", "ACME"}, stderr, client)
}

func reportTestRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (f reportTestFixture) report(t *testing.T) []byte {
	t.Helper()
	return reportTestRead(t, filepath.Join(f.output, "report.json"))
}

func reportTestInventory(rules ...string) string {
	return `<?xml version="1.1" encoding="UTF-8" standalone="no"?><query version="2">` + strings.Join(rules, "") + `</query>`
}

func reportTestRule(label string, tags ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<rule class="go_test" name="%s"><list name="tags">`, label)
	for _, tag := range tags {
		fmt.Fprintf(&b, `<string value="%s"/>`, tag)
	}
	b.WriteString(`</list></rule>`)
	return b.String()
}

func reportTestSummary(label, configuration, status string) string {
	return fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":%q}}},"testSummary":{"overallStatus":%q}}`+"\n", label, configuration, status)
}

func reportTestOutcomes(t *testing.T, data []byte, want map[string]string) {
	t.Helper()
	var report struct {
		Tests []struct {
			TestID  string `json:"test_id"`
			Outcome string `json:"outcome"`
		} `json:"tests"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string, len(report.Tests))
	for _, test := range report.Tests {
		got[test.TestID] = test.Outcome
	}
	if len(report.Tests) != len(want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("outcomes = %v (%d rows), want %v", got, len(report.Tests), want)
	}
}

func TestTheTestsReportMapsEachBazelOutcome(t *testing.T) {
	const label = "//pkg:test"
	for _, row := range []struct{ name, events, want string }{
		{"passed", reportTestSummary(label, "a", "PASSED"), "pass"},
		{"cached passed", `{"id":{"testResult":{"label":"//pkg:test","configuration":{"id":"a"},"run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","cachedLocally":true}}` + "\n" + reportTestSummary(label, "a", "PASSED"), "pass"},
		{"failed", reportTestSummary(label, "a", "FAILED"), "fail"},
		{"timeout", reportTestSummary(label, "a", "TIMEOUT"), "fail"},
		{"flaky", reportTestSummary(label, "a", "FLAKY"), "fail"},
		{"failed to build", reportTestSummary(label, "a", "FAILED_TO_BUILD"), "fail"},
		{"failed completion", `{"id":{"targetCompleted":{"label":"//pkg:test","configuration":{"id":"a"}}},"completed":{"success":false}}` + "\n", "fail"},
		{"failed completion with default false", `{"id":{"targetCompleted":{"label":"//pkg:test","configuration":{"id":"a"}}},"completed":{}}` + "\n", "fail"},
		{"summary outranks completion", `{"id":{"targetCompleted":{"label":"//pkg:test","configuration":{"id":"a"}}},"completed":{}}` + "\n" + reportTestSummary(label, "a", "REMOTE_FAILURE"), "not_run"},
		{"analysis failure", `{"id":{"targetConfigured":{"label":"//pkg:test"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}` + "\n", "fail"},
		{"other abort", `{"id":{"targetConfigured":{"label":"//pkg:test"}},"aborted":{"reason":"USER_INTERRUPTED"}}` + "\n", "not_run"},
		{"no status", reportTestSummary(label, "a", "NO_STATUS"), "not_run"},
		{"incomplete", reportTestSummary(label, "a", "INCOMPLETE"), "not_run"},
		{"remote failure", reportTestSummary(label, "a", "REMOTE_FAILURE"), "not_run"},
		{"tool halted", reportTestSummary(label, "a", "TOOL_HALTED_BEFORE_TESTING"), "not_run"},
		{"no outcome", `{"id":{"targetCompleted":{"label":"//pkg:test","configuration":{"id":"a"}}},"completed":{"success":true}}` + "\n", "not_run"},
		{"no event", "", "not_run"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(reportTestRule(label, reportTestTag)), row.events+reportTestComplete)
			f.requirePrepared(t, "")
			reportTestOutcomes(t, f.report(t), map[string]string{label: row.want})
		})
	}
}

func TestConfigurationsRankFailOverNotRunOverPass(t *testing.T) {
	const label = "//pkg:test"
	for _, row := range []struct{ left, right, want string }{
		{"PASSED", "FAILED", "fail"}, {"FAILED", "PASSED", "fail"},
		{"REMOTE_FAILURE", "FAILED", "fail"}, {"FAILED", "REMOTE_FAILURE", "fail"},
		{"PASSED", "INCOMPLETE", "not_run"}, {"INCOMPLETE", "PASSED", "not_run"},
		{"PASSED", "PASSED", "pass"},
	} {
		t.Run(row.left+"-"+row.right, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(reportTestRule(label, reportTestTag)),
				reportTestSummary(label, "a", row.left)+reportTestSummary(label, "b", row.right)+reportTestComplete)
			f.requirePrepared(t, "")
			reportTestOutcomes(t, f.report(t), map[string]string{label: row.want})
		})
	}
	t.Run("a built configuration has no summary", func(t *testing.T) {
		f := newReportTestFixture(t, reportTestInventory(reportTestRule(label, reportTestTag)),
			reportTestSummary(label, "a", "PASSED")+
				`{"id":{"targetCompleted":{"label":"//pkg:test","configuration":{"id":"b"}}},"completed":{"success":true}}`+"\n"+reportTestComplete)
		f.requirePrepared(t, "")
		reportTestOutcomes(t, f.report(t), map[string]string{label: "not_run"})
	})
}

func TestARunThatSelectedNoTestSendsTheInventoryAsNotRun(t *testing.T) {
	f := newReportTestFixture(t, reportTestInventory(reportTestRule("//a:test", reportTestTag), reportTestRule("//b:test", reportTestTag)), "")
	f.requirePrepared(t, "")
	count := 0
	client := &http.Client{Transport: reportRoundTrip(func(r *http.Request) (*http.Response, error) {
		count++
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		reportTestOutcomes(t, data, map[string]string{"//a:test": "not_run", "//b:test": "not_run"})
		return reportTestResponse(201, `{"report_id":9,"refused":[]}`), nil
	})}
	if got := f.send(t.Context(), client, io.Discard); got != 0 || count != 1 {
		t.Fatalf("send exited %d after %d requests, want success and one request", got, count)
	}
}

func (f reportTestFixture) requireRefused(t *testing.T, message string) {
	t.Helper()
	if code, stderr := f.prepare(t, ""); code == 0 || !strings.Contains(stderr, message) {
		t.Fatalf("prepare exited %d: %q; want refusal containing %q", code, stderr, message)
	}
	if _, err := os.Stat(filepath.Join(f.output, "report.json")); !os.IsNotExist(err) {
		t.Fatalf("refused prepare left a report: %v", err)
	}
	client := &http.Client{Transport: reportRoundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("refused prepare still sent a request")
		return nil, nil
	})}
	if f.send(t.Context(), client, io.Discard) == 0 {
		t.Fatal("send succeeded without a prepared report")
	}
}

func TestAnUnreadableInventorySendsNothing(t *testing.T) {
	for _, row := range []struct{ name, xml string }{
		{"missing", ""},
		{"truncated", `<query><rule name="//pkg:test">`},
		{"wrong root", `<results/>`},
		{"trailing data", `<query></query><query></query>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReportTestFixture(t, row.xml, reportTestComplete)
			if row.name == "missing" {
				if err := os.Remove(filepath.Join(f.input, "inventory.xml")); err != nil {
					t.Fatal(err)
				}
			}
			f.requireRefused(t, "inventory.xml")
		})
	}
}

func TestAMalformedTagFailsTheRunOutsideTheSelection(t *testing.T) {
	for _, tag := range []string{"dispatch-check:", "dispatch-check:ACME-12#v-check", "dispatch-check:ACME-12#v-check@v0",
		"dispatch-check:not-an-issue#v-check@v1", "dispatch-check:ACME-12#@v1", "dispatch-check:ACME-12#v-check@v2147483648"} {
		t.Run(tag, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(reportTestRule("//pkg:selected", reportTestTag), reportTestRule("//pkg:not_selected", tag)),
				reportTestSummary("//pkg:selected", "a", "PASSED")+reportTestComplete)
			f.requireRefused(t, "//pkg:not_selected")
		})
	}
}

func TestATagOnAManualTargetFailsTheRun(t *testing.T) {
	f := newReportTestFixture(t, reportTestInventory(reportTestRule("//pkg:manual", "manual", reportTestTag)), "")
	f.requireRefused(t, "//pkg:manual")
}

func TestTheRevisionIsCopiedFromTheTag(t *testing.T) {
	f := newReportTestFixture(t, reportTestInventory(reportTestRule("//pkg:test", reportTestTag, "dispatch-check:OTHER-40#v-other@v5")), "")
	f.requirePrepared(t, "")
	reportTestJSON(t, f.report(t), `{"repository":"owner/repo","commit":"`+testedReportSHA+`","run_id":42,"run_attempt":2,"run_kind":"pull_request","tests":[{"test_id":"//pkg:test","checks":[{"issue":"ACME-12","block":"v-check","revision":17},{"issue":"OTHER-40","block":"v-other","revision":5}],"outcome":"not_run"}]}`)
}

func TestTheLabelIsNormalized(t *testing.T) {
	for _, row := range []struct{ inventory, event string }{{"@@//pkg:test", "//pkg:test"}, {"//pkg:test", "@@//pkg:test"}} {
		t.Run(row.inventory, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(reportTestRule(row.inventory, reportTestTag)), reportTestSummary(row.event, "a", "PASSED")+reportTestComplete)
			f.requirePrepared(t, "")
			reportTestOutcomes(t, f.report(t), map[string]string{"//pkg:test": "pass"})
		})
	}
}

func TestAFailedTestRunStillPublishes(t *testing.T) {
	f := newReportTestFixture(t, reportTestInventory(reportTestRule("//pkg:test", reportTestTag)),
		reportTestSummary("//pkg:test", "a", "FAILED")+`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`+"\n"+reportTestComplete)
	f.requirePrepared(t, "")
	want := f.report(t)
	reportTestOutcomes(t, want, map[string]string{"//pkg:test": "fail"})
	if err := os.Remove(filepath.Join(f.input, "bep.json")); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(data, want) || r.Method != "POST" || r.URL.Path != "/api/v2/projects/ACME/test-reports" ||
			r.Header.Get("Authorization") != "DPoP "+reportTestPlaceholder || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s, body %s, read error %v", r.Method, r.URL.Path, data, err)
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(201)
		fmt.Fprint(w, `{"report_id":9,"refused":[{"issue":"ACME-12","block":"v-check","test_id":"//pkg:test"}],"stale":[{"issue":"ACME-13","block":"v-old","test_id":"//pkg:old","revision":4,"current_revision":5}]}`)
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	var stderr bytes.Buffer
	if got := f.send(t.Context(), server.Client(), &stderr); got != 0 {
		t.Fatalf("send exited %d: %s", got, &stderr)
	}
	summary := string(reportTestRead(t, f.summary))
	for _, part := range []string{"report_id: 9", "attempt 2", "Refused", "ACME-12", "v-check", "//pkg:test", "Stale", "ACME-13", "v-old", "//pkg:old", "revision 4", "current revision 5"} {
		if !strings.Contains(summary, part) {
			t.Errorf("summary %q lacks %q", summary, part)
		}
	}
}

func TestDeliveryRetriesForTwoMinutesThenKeepsTheArtifact(t *testing.T) {
	for _, row := range []struct {
		name        string
		status      int
		earlier     time.Duration
		wantElapsed time.Duration
	}{
		{"temporary", 503, 0, 2 * time.Minute},
		{"earlier job deadline", 503, 9 * time.Second, 9 * time.Second},
		{"permanent client refusal", 403, 0, 0},
		{"proxy grant not live", 503, 0, 0},
		{"conflict", 409, 0, 0},
		{"endpoint not implemented", 501, 0, 0},
		{"redirect", 307, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(), "")
			f.requirePrepared(t, "")
			want := f.report(t)
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx := t.Context()
				if row.earlier != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, row.earlier)
					defer cancel()
				}
				var attempts []time.Duration
				client := &http.Client{Transport: reportRoundTrip(func(r *http.Request) (*http.Response, error) {
					attempts = append(attempts, time.Since(start))
					data, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Equal(data, want) {
						t.Fatalf("retry changed prepared report: %s (%v)", data, err)
					}
					response := reportTestResponse(row.status, `{"code":"DECLINED","message":"`+reportTestPlaceholder+`"}`)
					if row.name == "proxy grant not live" {
						response.Header.Set("Cipher-Proxy-Code", "GRANT_NOT_LIVE")
					}
					if row.status == 307 {
						response.Header.Set("Location", "https://other.example.test")
					}
					return response, nil
				})}
				var stderr bytes.Buffer
				if got := f.send(ctx, client, &stderr); got != 1 {
					t.Fatalf("send = %d; want delivery failure: %s", got, &stderr)
				}
				if elapsed := time.Since(start); elapsed != row.wantElapsed {
					t.Errorf("elapsed = %s, want %s (attempts %v)", elapsed, row.wantElapsed, attempts)
				}
				if row.wantElapsed != 0 {
					if len(attempts) < 3 || attempts[2]-attempts[1] <= attempts[1]-attempts[0] || attempts[len(attempts)-1] >= row.wantElapsed {
						t.Errorf("retry schedule = %v; want growing delays and no request at/past the bound", attempts)
					}
				} else if len(attempts) != 1 {
					t.Errorf("permanent error sent %d requests, want 1", len(attempts))
				}
				if !bytes.Equal(f.report(t), want) {
					t.Error("send changed the retained report")
				}
				summary := string(reportTestRead(t, f.summary))
				if !strings.Contains(summary, fmt.Sprintf("HTTP %d", row.status)) || strings.Count(summary, "Delivery attempt") != len(attempts) ||
					strings.Contains(summary+stderr.String(), reportTestPlaceholder) {
					t.Errorf("summary does not show each failure without leaking the placeholder: %s", summary)
				}
			})
		})
	}
}

func TestManualTestReportWritesOnlyItsEventFields(t *testing.T) {
	for _, mode := range []string{"full", "labels"} {
		t.Run(mode, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(), "")
			t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
			t.Setenv("GITHUB_REF", "refs/heads/main")
			f.requirePrepared(t, mode)
			reportTestJSON(t, reportTestRead(t, filepath.Join(f.output, "event-fields", "event-fields.json")),
				`{"run_id":42,"run_attempt":2,"event":"workflow_dispatch","ref":"refs/heads/main","sha":"`+otherSHA+`","commit":"`+testedReportSHA+`","mode":"`+mode+`"}`)
			reportTestJSON(t, f.report(t), `{"repository":"owner/repo","commit":"`+testedReportSHA+`","run_id":42,"run_attempt":2,"run_kind":"main","tests":[]}`)
		})
	}
}

func TestTestReportClassifiesPushes(t *testing.T) {
	for _, row := range []struct{ ref, want string }{
		{"refs/heads/main", "main"},
		{"refs/heads/automation/merge-bot/123/1", "group"},
		{"refs/heads/anything-else", ""},
	} {
		t.Run(row.ref, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(), "")
			t.Setenv("GITHUB_EVENT_NAME", "push")
			t.Setenv("GITHUB_REF", row.ref)
			t.Setenv("GITHUB_SHA", testedReportSHA)
			if row.want == "" {
				f.requireRefused(t, "only pull requests, staging pushes")
				return
			}
			f.requirePrepared(t, "")
			reportTestJSON(t, f.report(t), `{"repository":"owner/repo","commit":"`+testedReportSHA+`","run_id":42,"run_attempt":2,"run_kind":"`+row.want+`","tests":[]}`)
			if _, err := os.Stat(filepath.Join(f.output, "event-fields")); !os.IsNotExist(err) {
				t.Fatalf("push prepared unexpected manual event fields: %v", err)
			}
		})
	}
}

func TestTheReportReadsOnlyItsOwnRunsAttemptInput(t *testing.T) {
	for _, row := range []struct{ name, meta, want string }{
		{"matching", reportTestMeta, ""},
		{"missing", "", "meta.json"},
		{"run", strings.Replace(reportTestMeta, `"run_id":42`, `"run_id":41`, 1), "run_id"},
		{"attempt", strings.Replace(reportTestMeta, `"run_attempt":2`, `"run_attempt":1`, 1), "run_attempt"},
		{"commit", strings.Replace(reportTestMeta, testedReportSHA, otherSHA, 1), "checkout " + otherSHA + ", requested " + testedReportSHA},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReportTestFixture(t, reportTestInventory(), "")
			if row.meta != "" {
				f.writeInput(t, "meta.json", row.meta)
			} else if err := os.Remove(filepath.Join(f.input, "meta.json")); err != nil {
				t.Fatal(err)
			}
			if row.want != "" {
				f.requireRefused(t, row.want)
				if row.name == "commit" {
					client := &http.Client{Transport: reportRoundTrip(func(*http.Request) (*http.Response, error) {
						t.Fatal("a mismatched checkout reached the report route")
						return nil, nil
					})}
					if code := f.send(t.Context(), client, io.Discard); code != 1 {
						t.Fatalf("send after refused preparation exited %d, want 1", code)
					}
				}
				return
			}
			f.requirePrepared(t, "")
			count := 0
			client := &http.Client{Transport: reportRoundTrip(func(r *http.Request) (*http.Response, error) {
				count++
				var sent struct {
					RunID   int64  `json:"run_id"`
					Attempt int    `json:"run_attempt"`
					Commit  string `json:"commit"`
				}
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent.RunID != 42 || sent.Attempt != 2 || sent.Commit != testedReportSHA {
					t.Fatalf("sent the wrong identity: %+v (%v)", sent, err)
				}
				return reportTestResponse(201, `{"report_id":9,"refused":[]}`), nil
			})}
			if got := f.send(t.Context(), client, io.Discard); got != 0 || count != 1 {
				t.Fatalf("send = %d, %d requests; want success and one request", got, count)
			}
		})
	}
}

func reportTestJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var actual, expected any
	if err := json.Unmarshal(got, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("got %s, want %s", got, want)
	}
}

type reportRoundTrip func(*http.Request) (*http.Response, error)

func (f reportRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reportTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}
