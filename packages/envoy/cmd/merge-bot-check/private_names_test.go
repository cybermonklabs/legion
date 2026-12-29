package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrivateNamesFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		code     int
		contains []string
	}{
		{"clean", 0, []string{"main-based private-names left-outs: 1 read, 0 wrong, 0 UNKNOWN", "stacked heads: 1 staged, 0 left out for private-names, 0 UNKNOWN"}},
		{"success-before-pass", 1, []string{"main-based private-names left-outs: 1 read, 1 wrong, 0 UNKNOWN"}},
		{"success-near-pass", 0, []string{"main-based private-names left-outs: 1 read, 0 wrong, 0 UNKNOWN"}},
		{"success-at-margin", 0, []string{"main-based private-names left-outs: 1 read, 0 wrong, 0 UNKNOWN"}},
		{"new-run-after-pass", 1, []string{"main-based private-names left-outs: 1 read, 1 wrong, 0 UNKNOWN"}},
		{"success-after-pass", 0, []string{"main-based private-names left-outs: 1 read, 0 wrong, 0 UNKNOWN"}},
		{"rerun-after-success", 0, []string{"main-based private-names left-outs: 3 read, 0 wrong, 0 UNKNOWN"}},
		{"no-head", 3, []string{"UNKNOWN", "101"}},
		{"no-pass-at", 3, []string{"UNKNOWN", "101"}},
		{"no-rows", 3, []string{"UNKNOWN: no row read for 2026-12-09"}},
		{"no-group", 3, []string{"UNKNOWN: no row read for 2026-12-09"}},
		{"check-redacted", 3, []string{"UNKNOWN", "101"}},
		{"fail-and-unknown", 1, []string{"main-based private-names left-outs: 1 read, 1 wrong, 1 UNKNOWN", "102"}},
		{"stacked-left-out", 1, []string{"stacked heads: 0 staged, 1 left out for private-names, 0 UNKNOWN"}},
		{"stacked-base-changed-bound", 0, []string{"main-based private-names left-outs: 1 read, 0 wrong, 0 UNKNOWN", "stacked heads: 1 staged, 0 left out for private-names, 0 UNKNOWN"}},
		{"base-unbound", 3, []string{"UNKNOWN", "101", "102"}},
		{"base-change-at-pass-second", 3, []string{"UNKNOWN", "101"}},
		{"base-change-at-pass-subsecond", 3, []string{"UNKNOWN", "101"}},
		{"run-started-in-pass-second", 3, []string{"UNKNOWN", "101"}},
		{"success-margin-edge-subsecond", 0, []string{"1 read, 0 wrong"}},
		{"static-group-should-admit", 1, []string{"main-based #101"}},
		{"head-changed-in-interval", 0, []string{"1 read, 0 wrong"}},
		{"empty-day", 3, []string{"UNKNOWN: no private-names row or stacked member to judge"}},
		{"base-change-inside-margin", 3, []string{"UNKNOWN", "101"}},
		{"retarget-to-main-inside-margin", 0, []string{"1 read, 0 wrong, 0 UNKNOWN", "0 staged, 0 left out for private-names, 0 UNKNOWN"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"private-names", "--check-name", "private-names", "--from-file", filepath.Join("testdata", "private-names", tc.name+".json")}, &stdout, &stderr)
			output := stdout.String() + stderr.String()
			if code != tc.code {
				t.Errorf("exit = %d, want %d; output:\n%s", code, tc.code, output)
			}
			for _, text := range tc.contains {
				if !strings.Contains(output, text) {
					t.Errorf("output does not contain %q:\n%s", text, output)
				}
			}
			if tc.name == "no-rows" || tc.name == "no-group" {
				if strings.TrimSpace(output) != "UNKNOWN: no row read for 2026-12-09" {
					t.Errorf("empty enumeration output = %q", output)
				}
			}
		})
	}
}

func TestPrivateNamesRejectsConflictingReplaySelectors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		want  string
	}{
		{"repo", []string{"--repo", "other/widgets"}, 3, `UNKNOWN: --repo="other/widgets" differs from recorded "cybermonklabs/legion"`},
		{"day", []string{"--day", "2026-12-10"}, 3, `UNKNOWN: --day "2026-12-10" differs from the recorded day "2026-12-09"`},
		{"day_empty", []string{"--day="}, 2, "--day must be YYYY-MM-DD"},
		{"check_name", []string{"--check-name=other-check"}, 3, `UNKNOWN: --check-name "other-check" differs from the recorded check name "private-names"`},
		{"check_name_empty", []string{"--check-name="}, 2, "--check-name must name the check to audit"},
		{"matching", []string{"--repo", "CYBERMONKLABS/LEGION", "--day", "2026-12-09", "--check-name", "private-names"}, 0, "PASS: private-names"},
		{"omitted", nil, 0, "PASS: private-names"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[privateNamesRecord](t, "private-names", "clean")
			r.CheckName = "private-names"
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(record, b, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			args := []string{"private-names", "--from-file", record}
			code := run(t.Context(), append(args, tc.flags...), &stdout, &stderr)
			text := stdout.String() + stderr.String()
			t.Logf("exit %d\n%s", code, text)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, text)
		})
	}
}

func TestPrivateNamesFillsMissingReplaySelectors(t *testing.T) {
	r := readFixture[privateNamesRecord](t, "private-names", "clean")
	r.Day = ""
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(input, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("day_empty", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"private-names", "--from-file", input, "--day=", "--check-name=private-names"}, &stdout, &stderr)
		text := stdout.String() + stderr.String()
		t.Logf("exit %d\n%s", code, text)
		checkResult(t, fixtureCase{"day_empty", 2, "--day must be YYYY-MM-DD"}, code, text)
	})
	t.Run("matching_legacy_evidence", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		output := filepath.Join(t.TempDir(), "recorded.json")
		code := run(t.Context(), []string{"private-names", "--from-file", input, "--day=2026-12-09", "--check-name=private-names", "--record", output}, &stdout, &stderr)
		text := stdout.String() + stderr.String()
		t.Logf("exit %d\n%s", code, text)
		checkResult(t, fixtureCase{"legacy", 0, "PASS: private-names"}, code, text)
		b, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		var written privateNamesRecord
		if err := json.Unmarshal(b, &written); err != nil {
			t.Fatal(err)
		}
		if written.Day != "2026-12-09" || written.CheckName != "private-names" {
			t.Fatalf("recorded day and check name are %q and %q", written.Day, written.CheckName)
		}
	})
}

func TestPrivateNamesLivePaginatesAndReplaysOneReadPerKey(t *testing.T) {
	fixture := readFixture[privateNamesRecord](t, "private-names", "clean")
	const checkName = "repository privacy"
	for i := range fixture.Groups {
		for j := range fixture.Groups[i].LeftOut {
			fixture.Groups[i].LeftOut[j].Check = checkName
		}
	}
	fixture.Groups = append(fixture.Groups, fixture.Groups[0])
	counts := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/cybermonklabs/legion":
			counts["repo"]++
			_, _ = fmt.Fprint(w, `{"default_branch":"main"}`)
		case "/api/v2/merge-bot/groups":
			counts["groups"]++
			if r.URL.Query().Get("repo") != "cybermonklabs/legion" {
				t.Errorf("groups query = %s", r.URL.RawQuery)
			}
			switch r.URL.Query().Get("day") {
			case "2026-12-09":
				_ = json.NewEncoder(w).Encode(map[string]any{"groups": fixture.Groups})
			case "2026-12-10":
				next := fixture.Groups[0]
				next.PassAt = next.PassAt.AddDate(0, 0, 1)
				_ = json.NewEncoder(w).Encode(map[string]any{"groups": []privateNamesGroup{next}})
			default:
				t.Errorf("unexpected groups day %s", r.URL.RawQuery)
			}
		case "/graphql":
			var body struct {
				Query     string `json:"query"`
				Variables struct {
					Number int     `json:"number"`
					After  *string `json:"after"`
				} `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if body.Variables.Number != 101 && body.Variables.Number != 102 {
				t.Errorf("unexpected timeline for #%d", body.Variables.Number)
			}
			if !strings.Contains(body.Query, "BASE_REF_CHANGED_EVENT") || !strings.Contains(body.Query, "AUTOMATIC_BASE_CHANGE_SUCCEEDED_EVENT") || !strings.Contains(body.Query, "HEAD_REF_FORCE_PUSHED_EVENT") {
				t.Errorf("missing base-change types: %s", body.Query)
			}
			counts[fmt.Sprintf("timeline-%d", body.Variables.Number)]++
			if body.Variables.After == nil {
				_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"baseRefName":"main","timelineItems":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[]}}}}}`)
			} else if *body.Variables.After == "next" {
				old := "main"
				if body.Variables.Number == 102 {
					old = "legion/INFRA-8632"
				}
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"baseRefName":"main","timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"__typename":"AutomaticBaseChangeSucceededEvent","createdAt":"2026-12-09T12:01:00Z","oldBase":%q}]}}}}}`, old)
			} else {
				t.Errorf("unexpected cursor %q", *body.Variables.After)
			}
		case "/repos/cybermonklabs/legion/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/check-runs":
			counts["checks"]++
			q := r.URL.Query()
			if q.Get("check_name") != checkName || q.Get("filter") != "all" || q.Get("per_page") != "100" {
				t.Errorf("checks query = %s", r.URL.RawQuery)
			}
			switch q.Get("page") {
			case "1":
				q.Set("page", "2")
				w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, r.Host, r.URL.Path, q.Encode()))
				_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":1001,"name":%q,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"completed","conclusion":"success","started_at":"2026-12-09T11:30:00Z","completed_at":"2026-12-09T11:40:00Z","app":{"id":15368}}]}`, checkName)
			case "2":
				_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":1002,"name":%q,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"completed","conclusion":"failure","started_at":"2026-12-09T11:59:00Z","completed_at":"2026-12-09T11:59:30Z","app":{"id":15368}}]}`, checkName)
			default:
				t.Errorf("unexpected page %q", q.Get("page"))
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	record := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"private-names", "--repo", "cybermonklabs/legion", "--check-name", checkName, "--day", "2026-12-09", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("live exit %d: %s%s", code, &stdout, &stderr)
	}
	live := stdout.String() + stderr.String()
	for _, want := range []string{"main-based repository privacy left-outs: 2 read, 0 wrong, 0 UNKNOWN", "stacked heads: 2 staged, 0 left out for repository privacy, 0 UNKNOWN"} {
		if !strings.Contains(live, want) {
			t.Errorf("live output lacks %q: %s", want, live)
		}
	}
	for key, want := range map[string]int{"repo": 1, "groups": 2, "timeline-101": 2, "timeline-102": 2, "checks": 2} {
		if counts[key] != want {
			t.Errorf("%s requests = %d, want %d", key, counts[key], want)
		}
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var saved privateNamesRecord
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Bases) != 2 || len(saved.CheckRuns) != 1 || len(saved.CheckRuns["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"]) != 2 || len(saved.LaterGroups) != 1 {
		t.Errorf("record did not retain each paginated read once: %s", b)
	}
	stdout.Reset()
	stderr.Reset()
	code = run(t.Context(), []string{"private-names", "--from-file", record}, &stdout, &stderr)
	if code != 0 || stdout.String()+stderr.String() != live {
		t.Errorf("replay exit %d: %s%s; live: %s", code, &stdout, &stderr, live)
	}
	stdout.Reset()
	stderr.Reset()
	code = run(t.Context(), []string{"private-names", "--from-file", record, "--check-name", "another check"}, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), "recorded check name") {
		t.Errorf("replay with another check: exit %d, %s%s", code, &stdout, &stderr)
	}
}

func TestPrivateNamesNullCheckRunsAreUnknown(t *testing.T) {
	fixture := readFixture[privateNamesRecord](t, "private-names", "success-before-pass")
	checkRuns := `{"total_count":0,"check_runs":null}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/cybermonklabs/legion":
			_, _ = fmt.Fprint(w, `{"default_branch":"main"}`)
		case r.URL.Path == "/api/v2/merge-bot/groups":
			_ = json.NewEncoder(w).Encode(map[string]any{"groups": fixture.Groups})
		case r.URL.Path == "/graphql":
			_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"baseRefName":"main","timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}`)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = fmt.Fprint(w, checkRuns)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"private-names", "--repo", "cybermonklabs/legion", "--check-name", "private-names", "--day", "2026-12-09", "--github-api", server.URL}, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), "UNKNOWN") {
		t.Fatalf("null check-runs exit=%d stdout=%s stderr=%s; want UNKNOWN", code, &stdout, &stderr)
	}
	checkRuns = `{"total_count":0,"check_runs":[]}`
	stdout.Reset()
	stderr.Reset()
	code = run(t.Context(), []string{"private-names", "--repo", "cybermonklabs/legion", "--check-name", "private-names", "--day", "2026-12-09", "--github-api", server.URL}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "PASS: private-names") {
		t.Fatalf("empty check-runs exit=%d stdout=%s stderr=%s; want PASS", code, &stdout, &stderr)
	}
}

func TestPrivateNamesLiveRecordsFailedReadsAsUnknown(t *testing.T) {
	fixture := readFixture[privateNamesRecord](t, "private-names", "success-before-pass")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/cybermonklabs/legion":
			_, _ = fmt.Fprint(w, `{"default_branch":"main"}`)
		case "/api/v2/merge-bot/groups":
			_ = json.NewEncoder(w).Encode(map[string]any{"groups": fixture.Groups})
		default:
			http.Error(w, "forbidden", http.StatusForbidden)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	record := filepath.Join(t.TempDir(), "failed.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"private-names", "--repo", "cybermonklabs/legion", "--check-name", "private-names", "--day", "2026-12-09", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), "UNKNOWN") {
		t.Fatalf("live exit %d: %s%s", code, &stdout, &stderr)
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var saved privateNamesRecord
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Bases["101"].Error == "" || saved.CheckRunErrors["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"] == "" {
		t.Errorf("failed reads not preserved: %s", b)
	}
	stdout.Reset()
	stderr.Reset()
	code = run(t.Context(), []string{"private-names", "--from-file", record}, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), "UNKNOWN") {
		t.Errorf("replay exit %d: %s%s", code, &stdout, &stderr)
	}
}

func TestPrivateNamesHelpAndDayValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"private-names", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit %d: %s%s", code, &stdout, &stderr)
	}
	for _, text := range []string{"Evidence:", "-day", "-from-file", "-record"} {
		if !strings.Contains(stdout.String()+stderr.String(), text) {
			t.Errorf("help lacks %q", text)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"private-names", "--repo", "cybermonklabs/legion", "--day", "not-a-day"}, &stdout, &stderr); code != 2 {
		t.Errorf("invalid day exit %d: %s%s", code, &stdout, &stderr)
	}
}

func TestPrivateNamesUnstartedNewerRunIsNotAnOldSuccess(t *testing.T) {
	for _, status := range []string{"queued", "requested", "waiting", "pending"} {
		t.Run(status, func(t *testing.T) {
			record := readFixture[privateNamesRecord](t, "private-names", "rerun-after-success")
			runs := record.CheckRuns[strings.Repeat("c", 40)]
			runs[1].Status = status
			wrong, err := privateNamesWrong(runs, "private-names", strings.Repeat("c", 40), record.Groups[0].PassAt)
			if err != nil || wrong {
				t.Fatalf("unstarted %s run = wrong %t, error %v; want no wrong row", status, wrong, err)
			}
		})
	}
}

func TestPrivateNamesRejectsForeignRunIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, runName, head string
		want                int
	}{
		{"matching", "private-names", strings.Repeat("a", 40), 1},
		{"foreign check", "other-check", strings.Repeat("a", 40), 3},
		{"foreign head", "private-names", strings.Repeat("b", 40), 3},
		{"missing name", "", strings.Repeat("a", 40), 3},
		{"missing head", "private-names", "", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := readFixture[privateNamesRecord](t, "private-names", "success-before-pass")
			checkRun := &record.CheckRuns[strings.Repeat("a", 40)][0]
			checkRun.Name, checkRun.HeadSHA = tc.runName, tc.head
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"private-names", "--check-name", "private-names", "--from-file", path}, &stdout, &stderr)
			if code != tc.want || tc.want == 3 && !strings.Contains(stderr.String(), "UNKNOWN") {
				t.Fatalf("exit=%d stdout=%s stderr=%s; want exit %d", code, &stdout, &stderr, tc.want)
			}
		})
	}
}

func TestPrivateNamesBoundRequiresAnUnchangedHeadAndBase(t *testing.T) {
	for _, typ := range []string{"BaseRefChangedEvent", "HeadRefForcePushedEvent"} {
		t.Run(typ, func(t *testing.T) {
			r := readFixture[privateNamesRecord](t, "private-names", "static-group-should-admit")
			base := r.Bases["101"]
			base.Events = append(base.Events, privateNamesBaseEvent{
				Type: typ, CreatedAt: time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC),
				PreviousRefName: "main", CurrentRefName: "stack",
			})
			if typ == "BaseRefChangedEvent" {
				base.BaseRefName = "stack"
			}
			r.Bases["101"] = base
			r.CheckName = "private-names"
			out := checkPrivateNames(&r, options{})
			if len(out.failures) != 0 || len(out.unknown) != 0 {
				t.Fatalf("%s between passes: %+v; want no fault", typ, out)
			}
			if !strings.Contains(strings.Join(out.summary, "\n"), "rows with no bounding row: 1") {
				t.Fatalf("%s did not remove the bound: %+v", typ, out)
			}
		})
	}
}

func TestPrivateNamesBoundStopsAtTheNextRecordedGroup(t *testing.T) {
	for _, offset := range []time.Duration{0, -time.Second} {
		t.Run(offset.String(), func(t *testing.T) {
			r := readFixture[privateNamesRecord](t, "private-names", "static-group-should-admit")
			third := r.Groups[1]
			intervening := third
			intervening.Members = append(intervening.Members[:0:0], intervening.Members...)
			intervening.PassAt = r.Groups[0].PassAt.Add(offset)
			intervening.Members[0].Head = "different"
			r.Groups = []privateNamesGroup{r.Groups[0], intervening, third}
			r.CheckName = "private-names"
			out := checkPrivateNames(&r, options{})
			if len(out.failures) != 0 || len(out.unknown) != 0 {
				t.Fatalf("intervening group at %s: %+v; want no fault", offset, out)
			}
		})
	}
}

func TestPrivateNamesCountsConsecutiveOmissionOnce(t *testing.T) {
	for _, early := range []bool{false, true} {
		t.Run(fmt.Sprintf("already_wrong=%t", early), func(t *testing.T) {
			r := readFixture[privateNamesRecord](t, "private-names", "static-group-should-admit")
			r.Groups[1].Members = nil
			r.Groups[1].LeftOut = r.Groups[0].LeftOut
			third := r.Groups[1]
			third.ID = "g3"
			third.PassAt = third.PassAt.Add(time.Hour)
			r.Groups = append(r.Groups, third)
			if early {
				start := r.Groups[0].PassAt.Add(-30 * time.Minute)
				end := r.Groups[0].PassAt.Add(-20 * time.Minute)
				runs := r.CheckRuns["aaa"]
				runs[0].StartedAt, runs[0].CompletedAt = &start, &end
			}
			r.CheckName = "private-names"
			out := checkPrivateNames(&r, options{})
			if len(out.failures) != 1 || !strings.Contains(strings.Join(out.summary, "\n"), "3 read, 1 wrong") {
				t.Fatalf("consecutive omission: %+v; want one wrong omission", out)
			}
		})
	}
}

func TestPrivateNamesCountsSeparatedOmissionsIndependently(t *testing.T) {
	r := readFixture[privateNamesRecord](t, "private-names", "static-group-should-admit")
	start := r.Groups[0].PassAt.Add(-30 * time.Minute)
	end := r.Groups[0].PassAt.Add(-20 * time.Minute)
	runs := r.CheckRuns["aaa"]
	runs[0].StartedAt, runs[0].CompletedAt = &start, &end
	third := r.Groups[0]
	third.ID = "g3"
	third.PassAt = r.Groups[1].PassAt.Add(time.Hour)
	r.Groups = append(r.Groups, third)
	r.CheckName = "private-names"
	out := checkPrivateNames(&r, options{})
	if len(out.failures) != 2 || !strings.Contains(strings.Join(out.summary, "\n"), "2 read, 2 wrong") {
		t.Fatalf("separated omissions: %+v; want two wrong omissions", out)
	}
}

func TestPrivateNamesCountsOmissionsAcrossForcePushIndependently(t *testing.T) {
	r := readFixture[privateNamesRecord](t, "private-names", "static-group-should-admit")
	r.Groups[1].Members = nil
	r.Groups[1].LeftOut = r.Groups[0].LeftOut
	start := r.Groups[0].PassAt.Add(-30 * time.Minute)
	end := r.Groups[0].PassAt.Add(-20 * time.Minute)
	runs := r.CheckRuns["aaa"]
	runs[0].StartedAt, runs[0].CompletedAt = &start, &end
	base := r.Bases["101"]
	base.Events = append(base.Events, privateNamesBaseEvent{Type: "HeadRefForcePushedEvent", CreatedAt: r.Groups[0].PassAt.Add(time.Hour)})
	r.Bases["101"] = base
	r.CheckName = "private-names"
	out := checkPrivateNames(&r, options{})
	if len(out.failures) != 2 || !strings.Contains(strings.Join(out.summary, "\n"), "2 read, 2 wrong") {
		t.Fatalf("force-pushed omissions: %+v; want two wrong omissions", out)
	}
}

func TestPrivateNamesDoesNotReadLaterDaysWhenLastGroupNeedsNoBound(t *testing.T) {
	r := readFixture[privateNamesRecord](t, "private-names", "static-group-should-admit")
	var days []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/api/v2/merge-bot/groups":
			day := req.URL.Query().Get("day")
			days = append(days, day)
			if day != r.Day {
				http.Error(w, "unexpected later day", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"groups": r.Groups})
		case req.URL.Path == "/repos/cybermonklabs/legion":
			_, _ = fmt.Fprint(w, `{"default_branch":"main"}`)
		case req.URL.Path == "/graphql":
			_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"baseRefName":"main","timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}`)
		case strings.HasSuffix(req.URL.Path, "/check-runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(r.CheckRuns["aaa"]), "check_runs": r.CheckRuns["aaa"]})
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"private-names", "--repo", "cybermonklabs/legion", "--check-name", "private-names", "--day", r.Day, "--github-api", server.URL}, &stdout, &stderr)
	if code != 1 || len(days) != 1 || days[0] != r.Day {
		t.Fatalf("exit=%d days=%v stdout=%s stderr=%s; want one day and the detected omission", code, days, &stdout, &stderr)
	}
}
