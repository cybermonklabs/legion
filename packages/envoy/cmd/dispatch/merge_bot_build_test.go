//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func buildTesterFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	job := filepath.Join(dir, "native.json")
	if err := os.WriteFile(job, []byte(`{"spec":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{
		"namespace": "builds", "token_label": "example.invalid/run-token", "bucket": "bucket", "prefix": "out/legion/",
		"native_job_file": job, "manager": map[string]any{"server": "https://manager.example.invalid"},
		"workers": map[string]any{
			"dispatch":            map[string]any{"server": "https://worker.example.invalid"},
			"theorem-us-central1": map[string]any{"server": "https://second-worker.example.invalid"},
		},
	})
	path := filepath.Join(dir, "tester.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMergeBotBuildTesterSettings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		env     map[string]string
		refusal string
		tester  string
		file    bool
	}{
		{name: "unset", tester: mergebot.TesterGitHub},
		{name: "build with no file", env: map[string]string{"DISPATCH_MERGE_BOT_NEW_STAGING_TESTER": "build"}, refusal: "DISPATCH_MERGE_BOT_BUILD_TESTER_FILE"},
		{name: "another tester", env: map[string]string{"DISPATCH_MERGE_BOT_NEW_STAGING_TESTER": "buildkite"}, refusal: "DISPATCH_MERGE_BOT_NEW_STAGING_TESTER"},
		{name: "an unreadable file", env: map[string]string{"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE": "/nonexistent/tester.json"}, refusal: "DISPATCH_MERGE_BOT_BUILD_TESTER_FILE"},
		{name: "a file, the GitHub tester", env: map[string]string{"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE": "FILE"}, tester: mergebot.TesterGitHub, file: true},
		{name: "a file, the build tester", env: map[string]string{"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE": "FILE", "DISPATCH_MERGE_BOT_NEW_STAGING_TESTER": "build"}, tester: mergebot.TesterBuild, file: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{}
			for k, v := range row.env {
				if v == "FILE" {
					v = buildTesterFile(t)
				}
				env[k] = v
			}
			boot, err := resolveBootConfig(bootEnvironment(env))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig: %v, want a refusal naming %s", err, row.refusal)
				}
				return
			}
			if err != nil || boot.MergeBotNewStagingTester != row.tester || (boot.MergeBotBuildTester != nil) != row.file {
				t.Fatalf("boot tester %q, build settings %v (%v); want %q and a file %v", boot.MergeBotNewStagingTester, boot.MergeBotBuildTester, err, row.tester, row.file)
			}
			if row.file && boot.MergeBotBuildTester.Settings.Namespace != "builds" {
				t.Fatalf("build settings %+v", boot.MergeBotBuildTester.Settings)
			}
		})
	}
}

func TestMergeBotMainFailureDocumentSetting(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const setting = "DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT"
	const document = "f77818d5-a754-4034-bdcb-3fb928cf572a"
	file := buildTesterFile(t)
	for _, row := range []struct {
		name, mode, tester, document, wantProblem string
		keepBuildFile                             bool
	}{
		{name: "build_land_missing", mode: mergebot.ModeLand, tester: mergebot.TesterBuild, wantProblem: "required"},
		{name: "build_land_valid", mode: mergebot.ModeLand, tester: mergebot.TesterBuild, document: document},
		{name: "build_land_zero", mode: mergebot.ModeLand, tester: mergebot.TesterBuild, document: "00000000-0000-0000-0000-000000000000", wantProblem: "invalid"},
		{name: "build_land_malformed", mode: mergebot.ModeLand, tester: mergebot.TesterBuild, document: "not-a-uuid", wantProblem: "invalid"},
		{name: "build_stage_missing", mode: mergebot.ModeStage, tester: mergebot.TesterBuild},
		{name: "github_stage_missing", mode: mergebot.ModeStage, tester: mergebot.TesterGitHub},
		{name: "github_land_recover_build_missing", mode: mergebot.ModeLand, tester: mergebot.TesterGitHub, keepBuildFile: true, wantProblem: "required"},
		{name: "github_land_recover_build_valid", mode: mergebot.ModeLand, tester: mergebot.TesterGitHub, keepBuildFile: true, document: document},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      repo,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MODES":         repo + "=" + row.mode,
				"DISPATCH_MERGE_BOT_GROUP_SIZES":   repo + "=4",
			}
			build := row.tester == mergebot.TesterBuild || row.keepBuildFile
			env["DISPATCH_MERGE_BOT_NEW_STAGING_TESTER"] = row.tester
			if build {
				env["DISPATCH_MERGE_BOT_BUILD_TESTER_FILE"] = file
			}
			if row.document != "" {
				env[setting] = row.document
			}
			problems := settingProblems{logger: slog.New(slog.DiscardHandler)}
			boot := collectBootConfig(bootEnvironment(env), &problems)
			if row.wantProblem != "" {
				if got := problems.found; len(got) != 1 || got[0].Name != setting || got[0].Class != row.wantProblem {
					t.Fatalf("collectBootConfig reported %d problems (first error: %v); want one %s problem for %s", len(got), problems.first(), row.wantProblem, setting)
				}
				return
			}
			if err := problems.first(); err != nil {
				t.Fatal(err)
			}
			if boot.MergeBotModes.Of(repo) != row.mode || boot.MergeBotNewStagingTester != row.tester || (boot.MergeBotBuildTester != nil) != build {
				t.Fatalf("collectBootConfig gave mode %q, tester %q and build settings present: %t; want %q, %q and %t",
					boot.MergeBotModes.Of(repo), boot.MergeBotNewStagingTester, boot.MergeBotBuildTester != nil, row.mode, row.tester, build)
			}
			if boot.MergeBotMainFailureDocument != row.document {
				t.Fatalf("main failure document = %q, want %q", boot.MergeBotMainFailureDocument, row.document)
			}
		})
	}
}

func TestMergeBotGetsTheBuildTesterOfItsSettings(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(credentials, []byte(`{"type":"authorized_user","client_id":"id","client_secret":"secret","refresh_token":"token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentials)
	boot, err := resolveBootConfig(bootEnvironment(map[string]string{
		"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE": buildTesterFile(t), "DISPATCH_MERGE_BOT_NEW_STAGING_TESTER": "build",
	}))
	if err != nil {
		t.Fatal(err)
	}
	requireGroupProofDatabase(t)
	db := storetest.Open(t)
	bot := newMergeBot(boot, db.Pool, nil, core.Deps{}, nil, mergeBotWriter{}, nil)
	if bot.NewStagingTester != mergebot.TesterBuild || bot.BuildTester == nil || bot.BuildTester.Settings.Namespace != "builds" ||
		len(bot.BuildTester.Workers) != 2 || bot.BuildTester.Workers["dispatch"] == nil || bot.BuildTester.Workers["theorem-us-central1"] == nil ||
		bot.BuildTester.Settings.RemoteCache != "" || bot.BuildTester.Manager == nil || bot.BuildTester.Bucket == nil || bot.BuildTester.Journal == nil {
		t.Fatalf("the bot's tester %q, build tester %+v", bot.NewStagingTester, bot.BuildTester)
	}
	if bot.BuildTester.MainRunsAt == nil {
		t.Fatal("the configured build tester cannot read its recorded base results")
	}
	if bot.BuildTester.SecondRuns {
		t.Fatal("the build tester runs failed tests a second time with DISPATCH_MERGE_BOT_SECOND_RUN unset")
	}
	on, err := resolveBootConfig(bootEnvironment(map[string]string{
		"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE": buildTesterFile(t), "DISPATCH_MERGE_BOT_NEW_STAGING_TESTER": "build", "DISPATCH_MERGE_BOT_SECOND_RUN": "on",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if second := newMergeBot(on, db.Pool, nil, core.Deps{}, nil, mergeBotWriter{}, nil); second.BuildTester == nil || !second.BuildTester.SecondRuns {
		t.Fatal("the build tester does not run failed tests a second time with DISPATCH_MERGE_BOT_SECOND_RUN on")
	}
	withDocument, err := resolveBootConfig(bootEnvironment(map[string]string{
		"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE": buildTesterFile(t), "DISPATCH_MERGE_BOT_NEW_STAGING_TESTER": "build",
		"DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT": uuid.NewString(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	flakyRecords, ok := newMergeBot(withDocument, db.Pool, nil, core.Deps{}, nil, mergeBotWriter{}, nil).Stagings.(interface {
		RecordMainFailures(context.Context, string, mergebot.MainFailureBatch, map[string]string) error
	})
	if !ok {
		t.Fatal("the configured bot cannot record flaky tests")
	}
	flaky := mergebot.MainFailureBatch{Run: mergebot.BuildRunRef{Staging: uuid.Must(uuid.NewV7()), Push: 2}, Commit: "staged-sha", Flaky: true, FirstRun: 1}
	if err := flakyRecords.RecordMainFailures(t.Context(), "acme/widgets", flaky,
		map[string]string{"//a:a_test": "https://example.invalid/evidence"}); err == nil || !strings.Contains(err.Error(), "needs the staging's base") {
		t.Fatalf("a flaky test through the configured bot: %v; want the document writer's refusal of a staging with no base", err)
	}
	const repo = "acme/widgets"
	const landed = "627f62a5d6c7b2c7c4eca5d3fea748c2180d0859"
	const parent = "b8f576130e0d37560566ce59d981cf00644bfcaf"
	const tree = "cccccccccccccccccccccccccccccccccccccccc"
	run := mergebot.BuildRunRef{Staging: uuid.Must(uuid.NewV7()), Push: 2}
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `insert into merge_bot_stagings
		(repo,id,group_id,base_sha,members,sha,tree,commits,started_mode,ended_mode,ended_at,verdict,tester)
		values ($1,$2,$3,$4,'[{"number":1,"head":"head"}]','staged-sha',$5,'["staged-sha"]','land','land',null,'passed','build')`,
		repo, run.Staging, uuid.New(), parent, tree); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at)
		values ($1,$2,1,$3,'first',now())`, repo, run.Staging, "automation/merge-bot-build/"+run.Staging.String()+"/1"); err != nil {
		t.Fatal(err)
	}
	records, ok := bot.Stagings.(mergebot.LandStore)
	if !ok {
		t.Fatal("the configured bot cannot confirm a merge")
	}
	merge, err := records.IntendMerge(ctx, repo, run.Staging, []mergebot.Member{{Number: 1, Head: "head"}}, parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.PostedSuccess(ctx, merge); err != nil {
		t.Fatal(err)
	}
	if err := records.ConfirmMerge(ctx, merge, []mergebot.MergeLayer{{
		Commit: landed, Parent: parent, Tree: tree, LandedAt: time.Now(),
	}}, false); err != nil {
		t.Fatal(err)
	}
	if closed, err := records.FinishLanding(ctx, repo, run.Staging); err != nil || !closed {
		t.Fatalf("finish the staging's landing: %t, %v", closed, err)
	}
	if err := bot.BuildTester.Journal.AppendBuildEvent(ctx, mergebot.BuildEvent{
		Repo: repo, Staging: run.Staging, Push: run.Push, Kind: mergebot.BuildResult, Result: "failed", Bound: true,
		MainCommit: landed, MainBase: parent, MainTree: tree,
	}); err != nil {
		t.Fatal(err)
	}
	found, err := bot.BuildTester.MainRunsAt(ctx, repo, landed)
	if err != nil || len(found) != 1 || found[0] != run {
		t.Fatalf("accepted full run of %s = %v, %v; want %v", landed, found, err, run)
	}
	if found, err = bot.BuildTester.MainRunsAt(ctx, "acme/other", landed); err != nil || len(found) != 0 {
		t.Fatalf("another repository's base runs = %v, %v; want none", found, err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
	bot = newMergeBot(boot, nil, nil, core.Deps{}, nil, mergeBotWriter{}, nil)
	if bot.BuildTester != nil || bot.NewStagingTester != mergebot.TesterBuild {
		t.Fatalf("with no credentials the bot holds tester %+v, chosen %q; want none, and the build tester still chosen", bot.BuildTester, bot.NewStagingTester)
	}
}
