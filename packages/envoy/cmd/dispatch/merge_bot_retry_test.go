package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestMergeBotCISetting(t *testing.T) {
	for _, tc := range []struct {
		value, want string
		valid       bool
	}{
		{"", "staging", true},
		{"staging", "staging", true},
		{"dispatch", "dispatch", true},
		{"other", "", false},
	} {
		t.Run(tc.value, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_BOT_CI": tc.value}))
			if !tc.valid {
				if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_CI") {
					t.Fatalf("setting %q: error %v, want refusal naming setting", tc.value, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if boot.MergeBotCI != tc.want {
				t.Fatalf("setting %q: CI mode %q, want %q", tc.value, boot.MergeBotCI, tc.want)
			}
		})
	}
}

func TestMergeBotRetryRecordSetting(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "off", "on", "ON", "true", " on "} {
		t.Run(value, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_BOT_RETRY_RECORD": value}))
			valid := value == "" || value == "off" || value == "on"
			if valid && err != nil {
				t.Fatal(err)
			}
			if valid {
				want := "off"
				if value == "on" {
					want = "on"
				}
				if boot.MergeBotRetryRecord != want {
					t.Fatalf("setting %q resolves to %q; want %q", value, boot.MergeBotRetryRecord, want)
				}
			}
			if !valid && (err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_RETRY_RECORD")) {
				t.Fatalf("setting %q: error = %v; want refusal naming setting", value, err)
			}
		})
	}
}

func retryArtifact(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	file, err := writer.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestMergeBotRetryRecordOffAdmitsNothing(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	key := strings.Repeat("a", 64)
	record := []byte(`{"version":1,"repository":"acme/widgets","read_from":"2026-12-02T00:00:00Z","read_through":"2026-12-09T00:00:00Z","complete":true,"confirmed_flaky":[{"target":"//pkg:x_test","input_key":"` + key + `","main_commit":"1111111111111111111111111111111111111111","excluded_runs":[1,2,5],"confirmation":{"at":"2026-12-09T00:00:00Z","run":4,"attempt":1},"failed":{"run":1,"attempt":1},"passed":{"run":2,"attempt":1}}],"confirmed_cases":[],"failing_on_main":[]}`)
	zipped := retryArtifact(t, "main-record.json", record)
	failed, err := json.Marshal(cievidence.FailedTargetsFile{
		Version: cievidence.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"}, GlobalDirs: []string{}, Packages: []string{"pkg"},
		Targets: []cievidence.FailedTarget{{Label: "//pkg:x_test", Status: "FAILED", Inputs: []string{"pkg/BUILD.bazel", "pkg/x.go"}, FailedInputKeys: []string{key}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	failedZip := retryArtifact(t, cievidence.FailedTargetsName, failed)
	var stagingReads atomic.Int32
	var artifactReads atomic.Int32
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
		switch r.URL.Path {
		case "/repos/" + repo + "/installation", "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "permissions": permissions})
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_retry_record", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
		case "/repos/" + repo + "/actions/artifacts":
			artifactReads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{
				"id": 1, "name": "main-record", "created_at": "2026-12-09T02:00:00Z", "size_in_bytes": len(zipped),
				"digest": fmt.Sprintf("sha256:%x", sha256.Sum256(zipped)), "workflow_run": map[string]any{"id": 10},
			}}})
		case "/repos/" + repo + "/actions/runs/10":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 10, "path": mergebotgithub.MainRecordWorkflow,
				"head_branch": "main", "head_repository": map[string]any{"full_name": repo}, "status": "completed", "conclusion": "success"})
		case "/repos/" + repo + "/actions/artifacts/1/zip":
			w.Header().Set("Location", "http://"+r.Host+"/retry-record")
			w.WriteHeader(http.StatusFound)
		case "/retry-record":
			_, _ = w.Write(zipped)
		case "/repos/" + repo + "/actions/workflows/ci.yaml/runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{
				"id": 99, "run_attempt": 1, "head_sha": strings.Repeat("a", 40), "head_branch": "automation/merge-bot/019404f0-0000-7000-8000-000000000099/1",
				"event": "push", "path": ".github/workflows/ci.yaml", "status": "completed", "conclusion": "failure", "updated_at": "2026-12-09T02:00:00Z",
			}}})
		case "/repos/" + repo + "/actions/runs/99/attempts/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 99, "run_attempt": 1, "head_sha": strings.Repeat("a", 40), "status": "completed",
				"conclusion": "failure", "run_started_at": "2026-12-09T01:00:00Z", "updated_at": "2026-12-09T02:00:00Z"})
		case "/repos/" + repo + "/actions/runs/99/attempts/1/jobs":
			stagingReads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "jobs": []any{
				map[string]any{"name": "test-arm64 (1)", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "failure",
					"completed_at": "2026-12-09T02:00:00Z", "steps": []any{map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": mergebot.StagingCIOKCheck, "status": "completed", "conclusion": "failure",
					"steps": []any{map[string]any{"name": "Check every job", "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": mergebot.StagingPrivateNamesCheck, "status": "completed", "conclusion": "success"},
			}})
		case "/repos/" + repo + "/actions/runs/99/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 2, "name": cievidence.FailedTargetsArtifactPrefix + "501",
				"size_in_bytes": len(failedZip), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(failedZip)), "workflow_run": map[string]any{"id": 99}}}})
		case "/repos/" + repo + "/actions/artifacts/2/zip":
			w.Header().Set("Location", "http://"+r.Host+"/failed-targets")
			w.WriteHeader(http.StatusFound)
		case "/failed-targets":
			_, _ = w.Write(failedZip)
		case "/repos/" + repo + "/pulls/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "state": "open", "changed_files": 1,
				"head": map[string]any{"sha": strings.Repeat("2", 40), "ref": "feature", "repo": map[string]any{"full_name": repo}},
				"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": repo, "archived": false}}})
		case "/repos/" + repo + "/pulls/1/files":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"filename": "pkg/x.go", "status": "modified"}})
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.retry-policy", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	failedAt, err := time.Parse(time.RFC3339, "2026-12-09T01:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	// First prove the boot's enabled policy admits this actual HTTP record.
	enabledBoot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_BOT_RETRY_RECORD": "on"}))
	if err != nil {
		t.Fatal(err)
	}
	enabled := newMergeBot(enabledBoot, nil, client, api.Deps{}, nil)
	if enabled.Flaky == nil {
		t.Fatal("the enabled boot wires no retry policy")
	}
	if admitted, err := enabled.Flaky.Confirmed(t.Context(), repo, "//pkg:x_test", key, 99, failedAt); err != nil || !admitted {
		t.Fatalf("confirming record control = %t, %v", admitted, err)
	}
	before := artifactReads.Load()
	if before == 0 {
		t.Fatal("positive control did not read a record artifact")
	}
	boot, err := resolveBootConfig(bootEnvironment(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	bot := newMergeBot(boot, nil, client, api.Deps{}, nil)
	if bot.Flaky == nil {
		t.Fatal("the boot wires no retry policy")
	}
	admitted, err := bot.Flaky.Confirmed(t.Context(), repo, "//pkg:x_test", key, 99, failedAt)
	if admitted || !errors.Is(err, mergebotgithub.ErrRetryRecordOff) || artifactReads.Load() != before {
		t.Fatalf("unset retry policy = %t, %v; record reads before=%d after=%d", admitted, err, before, artifactReads.Load())
	}
	t.Run("red staging", func(t *testing.T) {
		database := storetest.Open(t)
		const staging = "019404f0-0000-7000-8000-000000000099"
		id := uuid.MustParse(staging)
		stagings := mergebotstore.New(database.Pool)
		if ok, err := stagings.StartStaging(t.Context(), mergebot.Staging{
			Repo: repo, ID: id, Group: id, BaseSHA: strings.Repeat("c", 40),
			Members: []mergebot.Member{{Number: 1, Head: strings.Repeat("2", 40)}},
		}); err != nil || !ok {
			t.Fatalf("seed retry staging: %t, %v", ok, err)
		}
		if ok, err := stagings.RecordStagingBuild(t.Context(), repo, id, strings.Repeat("a", 40), strings.Repeat("b", 40), []string{strings.Repeat("a", 40)}); err != nil || !ok {
			t.Fatalf("seed retry build: %t, %v", ok, err)
		}
		_, err := database.Pool.Exec(t.Context(), `insert into merge_bot_staging_pushes
			(repo,staging,n,ref,reason,sent_at,run) values ($1,$2,1,$3,'first',now(),99)`,
			repo, staging, "automation/merge-bot/"+staging+"/1")
		if err != nil {
			t.Fatal(err)
		}
		boot.MergeBotModes = mergebot.Modes{repo: mergebot.ModeStage}
		boot.MergeBotGroupSizes = mergebot.GroupSizes{repo: 4}
		boot.MergeWindowWorkerURL = base
		bot := newMergeBot(boot, database.Pool, client, api.Deps{Store: database}, conflicts.NewClient(boot.MergeWindowWorkerURL, nil))
		var passAt time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
			t.Fatal(err)
		}
		head := strings.Repeat("2", 40)
		pr := mergewindow.PullRequest{Number: 1, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "feature", BaseRef: "main",
			Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}},
			SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"}, Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true}}
		const inputFingerprint = "retry-fixture-input"
		if _, err := database.Pool.Exec(t.Context(), `insert into merge_window_passes(repo,completed) values($1,$2)`, repo, inputFingerprint); err != nil {
			t.Fatal(err)
		}
		bot.OnEvaluation(t.Context(), repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: strings.Repeat("c", 40),
			PullRequests: []mergewindow.PullRequest{pr}}, mergewindow.Evaluation{Judgement: storetest.Judgement(t, database.Pool, passAt), PassAt: passAt, InputFingerprint: inputFingerprint,
			Admissions: []mergewindow.Admission{{Number: 1, Head: head, Kind: mergewindow.Free}}})
		bot.OnPass(t.Context(), repo)
		bot.Step(t.Context())
		var verdict string
		var ended bool
		var pushes, tells int
		err = database.Pool.QueryRow(t.Context(), `select coalesce(verdict,''),ended_at is not null,
			(select count(*) from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id),
			(select count(*) from merge_bot_tells t where t.repo=s.repo and t.staging=s.id)
			from merge_bot_stagings s where repo=$1 and id=$2`, repo, staging).Scan(&verdict, &ended, &pushes, &tells)
		if err != nil {
			t.Fatal(err)
		}
		if verdict != "leaves" || !ended || pushes != 1 || tells != 1 || stagingReads.Load() == 0 || artifactReads.Load() != before {
			t.Fatalf("unset retry record: verdict=%q ended=%t pushes=%d tells=%d staging reads=%d record reads before=%d after=%d",
				verdict, ended, pushes, tells, stagingReads.Load(), before, artifactReads.Load())
		}
	})
}
