package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestStagingUsesAttemptOne(t *testing.T) {
	r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	r.Run.Attempt = 2
	out := checkStaging(&r, options{})
	if len(out.failures) == 0 && len(out.unknown) == 0 {
		t.Fatal("a re-run attempt passed as staging evidence")
	}
}

// goal's evidence is the attempt of the staging push run that the bot judged, attempt 1, with its
// jobs. A run whose run_attempt is not 1, here attempt 1 failed and attempt 2 passed, is an error
// naming its latest attempt: GitHub deletes a re-run
// job's earlier artifacts, so attempt 1's failed-target files may be gone. It leaves the landing's
// week UNKNOWN, and no attempt is read. A run never re-run gives attempt 1 and its jobs.
func TestGoalEvidenceReadsTheAttemptTheBotJudged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		attempt int
		err     string
	}{
		{"never re-run", 1, ""},
		{"attempt 1 failed and attempt 2 passed", 2, "staging run 201's latest attempt is 2; the bot judged attempt 1, whose failed-target files a re-run may have deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				switch r.URL.Path {
				case "/repos/acme/widgets/actions/runs/201":
					_, _ = fmt.Fprintf(w, `{"id":201,"run_attempt":%d,"status":"completed","conclusion":"success","head_sha":"staged-c"}`, tc.attempt)
				case "/repos/acme/widgets/actions/runs/201/attempts/1":
					_, _ = fmt.Fprint(w, `{"id":201,"run_attempt":1,"status":"completed","conclusion":"success","head_sha":"staged-c"}`)
				case "/repos/acme/widgets/actions/runs/201/attempts/1/jobs":
					_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":11,"name":"test-x86_64 (1)","status":"completed","conclusion":"success","check_run_url":"https://api.github.com/check-runs/11"}]}`)
				case "/repos/acme/widgets/actions/runs/201/attempts/2":
					_, _ = fmt.Fprint(w, `{"id":201,"run_attempt":2,"status":"completed","conclusion":"success","head_sha":"staged-c"}`)
				case "/repos/acme/widgets/actions/runs/201/attempts/2/jobs":
					_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":21,"name":"test-x86_64 (1)","status":"completed","conclusion":"success","check_run_url":"https://api.github.com/check-runs/21"}]}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			e, err := client.evidence(t.Context(), "acme/widgets", 201)
			switch {
			case tc.err != "":
				if err == nil || err.Error() != tc.err || slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, "/attempts/") }) {
					t.Fatalf("evidence %+v, %v after %v; want %q and no attempt read", e, err, paths, tc.err)
				}
			case err != nil || e.Run.Attempt != 1 || len(e.Jobs) != 1 || e.Jobs[0].ID != 11:
				t.Fatalf("evidence %+v, %v; want attempt 1 and its job 11", e, err)
			case slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, "/attempts/2") }):
				t.Fatalf("evidence read attempt 2: %v", paths)
			}
		})
	}
}

// A run whose answer carries no run_attempt has no attempt goal can read: an error naming it, never
// a read of some attempt.
func TestGoalEvidenceRefusesARunWithNoAttempt(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/runs/201" {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"id":201,"status":"completed"}`)
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL}
	if _, err := client.evidence(t.Context(), "acme/widgets", 201); err == nil || err.Error() != "evidence run 201 gives no run_attempt" {
		t.Fatalf("evidence of a run with no run_attempt: %v; want an error naming it", err)
	}
}

func TestGoalUnknownForAnEmptyFailedInputKey(t *testing.T) {
	r := goalWeekRecord(t)
	goalKnownFailure(r)
	r.Landed[0].Evidence.FailedTargets["31"].Targets[0].FailedInputKeys = []string{""}
	out := checkGoal(r, options{})
	if len(out.unknown) == 0 {
		t.Fatalf("empty input key is not UNKNOWN: %+v", out)
	}
}

// A landing's failed target that failed to build for a cause of infrastructure, or with no log
// line, shows no failure main's record can hold, as FindCause names no member from it: the goal
// reads it as unread, whatever input keys main's record holds. The same target failing on its
// action's own error, with its log line, reads as the known failure it is.
func TestGoalUnknownForAnInfrastructureBuildFailure(t *testing.T) {
	for _, tc := range []struct {
		name, class, log string
		infrastructure   bool
		unknown          bool
	}{
		{"an infrastructure class", "spawn.REMOTE_CACHE_EVICTED", "pkg/a.go:1: cache miss", true, true},
		{"no log line", "spawn.NON_ZERO_EXIT", "", false, true},
		{"control: the action's own error", "spawn.NON_ZERO_EXIT", "tests/new.go:3: undefined: x", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := goalWeekRecord(t)
			goalKnownFailure(r)
			target := &r.Landed[0].Evidence.FailedTargets["31"].Targets[0]
			target.Status, target.Class, target.Log, target.Infrastructure = "FAILED_TO_BUILD", tc.class, tc.log, tc.infrastructure
			out := checkGoal(r, options{})
			named := false
			for _, line := range out.unknown {
				named = named || strings.Contains(line, "evidence target //tests:new failed to build")
			}
			if named != tc.unknown {
				t.Fatalf("unknown %q; want the build failure unread: %t", out.unknown, tc.unknown)
			}
		})
	}
}

func TestMainRecordArchiveHasExactlyItsContractFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		z := zip.NewWriter(w)
		for _, name := range []string{"main-record.json", "other.json"} {
			f, _ := z.Create(name)
			_, _ = fmt.Fprint(f, `{}`)
		}
		_ = z.Close()
	}))
	defer server.Close()
	c := apiClient{http: server.Client(), github: server.URL}
	if _, err := c.artifactFile(t.Context(), "acme/widgets", artifact{ID: 1, Name: "main-record"}, "main-record.json"); err == nil {
		t.Fatal("record archive with an extra file was accepted")
	}
}

func TestLiveEmptyEnumerationsAreUnknown(t *testing.T) {
	for _, sub := range []string{"staging", "writer", "required-set"} {
		t.Run(sub, func(t *testing.T) {
			fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
			writer := readFixture[writerRecord](t, "writer", "day-pass")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/rulesets/"):
					if sub == "required-set" {
						_, _ = fmt.Fprint(w, `{}`)
					} else {
						_ = json.NewEncoder(w).Encode(writer.Ruleset)
					}
				case strings.Contains(r.URL.Path, "/contents/"):
					_, _ = fmt.Fprintf(w, `{"path":".github/workflows/ci.yaml","sha":"ba154fdda5941261502365df99bc12b9557332ab","encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte("on: pull_request\njobs: {}\n")))
				case strings.HasSuffix(r.URL.Path, "/rules/branches/main"):
					_, _ = fmt.Fprint(w, `[]`)
				case strings.HasSuffix(r.URL.Path, "/branches/main/protection"):
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"message":"Branch not protected","status":"404"}`)
				case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
					_, _ = fmt.Fprint(w, `{"jobs":[]}`)
				case strings.HasSuffix(r.URL.Path, "/attempts/1"), r.URL.Path == "/repos/acme/widgets/actions/runs/101":
					_ = json.NewEncoder(w).Encode(fixture.Run)
				case r.URL.Path == "/search/issues":
					_, _ = fmt.Fprint(w, `{"total_count":1,"items":[{"number":1}]}`)
				case r.URL.Path == "/api/v2/merge-bot/journal":
					_, _ = fmt.Fprint(w, `{"entries":[]}`)
				case r.URL.Path == "/api/v2/merge-bot/shadow":
					_, _ = fmt.Fprint(w, `{"queue_reads":[]}`)
				case r.URL.Path == "/graphql":
					_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			args := []string{sub, "--repo", "acme/widgets", "--github-api", server.URL}
			if sub == "staging" {
				args = append(args, "--run", "101", "--sha", fixture.ExpectedSHA)
			}
			if sub == "writer" {
				args = append(args, "--day", "2026-12-09")
			}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != 3 || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
			if sub == "required-set" && !strings.Contains(stderr.String(), "enumerated no rules") {
				t.Fatalf("an empty ruleset is not reported as such: %s", &stderr)
			}
		})
	}
}

func TestGoalPassesOverTheVerdictJob(t *testing.T) {
	var downloaded []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []any{
				map[string]any{"id": 10, "name": "ci-ok", "conclusion": "failure", "check_run_url": "https://api.github.com/check-runs/10"},
				map[string]any{"id": 20, "name": "test-arm64 (1)", "conclusion": "failure", "check_run_url": "https://api.github.com/check-runs/20"},
			}})
		case strings.HasSuffix(r.URL.Path, "/actions/runs/1"), strings.HasSuffix(r.URL.Path, "/attempts/1"):
			_, _ = fmt.Fprint(w, `{"id":1,"run_attempt":1}`)
		case strings.HasSuffix(r.URL.Path, "/artifacts"):
			_, _ = fmt.Fprint(w, `{"artifacts":[{"id":10,"name":"bazel-failed-10"},{"id":20,"name":"bazel-failed-20"}]}`)
		case strings.HasSuffix(r.URL.Path, "/zip"):
			downloaded = append(downloaded, r.URL.Path)
			z := zip.NewWriter(w)
			f, _ := z.Create("failed-targets.json")
			_, _ = fmt.Fprint(f, `{"version":1,"complete":true}`)
			_ = z.Close()
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := apiClient{http: server.Client(), github: server.URL}
	evidence, err := c.evidence(t.Context(), "acme/widgets", 1)
	if err != nil || len(evidence.FailedTargets) != 1 || evidence.FailedTargets["20"] == nil ||
		len(downloaded) != 1 || !strings.Contains(downloaded[0], "/20/zip") {
		t.Fatalf("evidence=%+v downloads=%v err=%v; want only leg 20", evidence, downloaded, err)
	}
}
