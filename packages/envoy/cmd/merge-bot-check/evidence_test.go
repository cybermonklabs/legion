package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// legion#10566 lets a failed run be re-run ("Re-run failed jobs"): goal's evidence is the run's
// latest attempt, read from the run's run_attempt, with that attempt's jobs, and the record says
// which attempt it read. Attempt 1 failed a test and attempt 2 passed: the evidence is attempt 2,
// with no failed target, and attempt 1 is never read.
func TestGoalEvidenceReadsTheRunsLatestAttempt(t *testing.T) {
	t.Parallel()
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/runs/201":
			_, _ = fmt.Fprint(w, `{"id":201,"run_attempt":2,"status":"completed","conclusion":"success","head_sha":"staged-c"}`)
		case "/repos/acme/widgets/actions/runs/201/attempts/2":
			_, _ = fmt.Fprint(w, `{"id":201,"run_attempt":2,"status":"completed","conclusion":"success","head_sha":"staged-c"}`)
		case "/repos/acme/widgets/actions/runs/201/attempts/2/jobs":
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":21,"name":"test-x86_64 (1)","status":"completed","conclusion":"success","check_run_url":"https://api.github.com/check-runs/21"}]}`)
		case "/repos/acme/widgets/actions/runs/201/attempts/1":
			_, _ = fmt.Fprint(w, `{"id":201,"run_attempt":1,"status":"completed","conclusion":"failure","head_sha":"staged-c"}`)
		case "/repos/acme/widgets/actions/runs/201/attempts/1/jobs":
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":11,"name":"test-x86_64 (1)","status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/check-runs/11"}]}`)
		case "/repos/acme/widgets/actions/runs/201/artifacts":
			_, _ = fmt.Fprint(w, `{"total_count":1,"artifacts":[{"id":31,"name":"bazel-failed-11"}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL}
	e, err := client.evidence(t.Context(), "acme/widgets", 201)
	if err != nil || e.Run.Attempt != 2 || e.Run.Conclusion != "success" || len(e.Jobs) != 1 || e.Jobs[0].ID != 21 || len(e.FailedTargets) != 0 {
		t.Fatalf("evidence %+v, %v; want attempt 2, its passing job 21 and no failed target", e, err)
	}
	for _, path := range paths {
		if strings.Contains(path, "/attempts/1") {
			t.Errorf("evidence read the superseded attempt 1: %s", path)
		}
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
	r := readFixture[goalRecord](t, "goal", "known-failure")
	r.Landed[0].Evidence.FailedTargets["31"].Targets[0].FailedInputKeys = []string{""}
	out := checkGoal(&r, options{})
	if len(out.unknown) == 0 {
		t.Fatalf("empty input key is not UNKNOWN: %+v", out)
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
				case strings.HasSuffix(r.URL.Path, "/attempts/1"):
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

func TestGoalPassesOverEachVerdictJob(t *testing.T) {
	for _, verdict := range []string{"ci-ok", "ci-ok (staging)", "ci-ok (dispatch)"} {
		t.Run(verdict, func(t *testing.T) {
			var downloaded []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
					_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []any{
						map[string]any{"id": 10, "name": verdict, "conclusion": "failure", "check_run_url": "https://api.github.com/check-runs/10"},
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
		})
	}
}
