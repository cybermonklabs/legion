package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func buildTesterFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	job := filepath.Join(dir, "native.json")
	if err := os.WriteFile(job, []byte(`{"spec":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{
		"namespace": "builds", "worker": "dispatch", "token_label": "example.invalid/run-token", "bucket": "bucket", "prefix": "out/legion/",
		"native_job_file": job, "manager": map[string]any{"server": "https://manager.example.invalid"},
		"workers": map[string]any{"dispatch": map[string]any{"server": "https://dispatch.example.invalid"}},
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

// TestMergeBotGetsTheBuildTesterOfItsSettings builds the bot as startup does: from a settings file
// and application default credentials, the bot holds the build-service tester and chooses it.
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
	bot := newMergeBot(boot, nil, nil, api.Deps{}, nil, mergeBotWriter{})
	if bot.NewStagingTester != mergebot.TesterBuild || bot.BuildTester == nil || bot.BuildTester.Settings.Worker != "dispatch" ||
		bot.BuildTester.Manager == nil || bot.BuildTester.Worker == nil || bot.BuildTester.Bucket == nil || bot.BuildTester.Journal == nil {
		t.Fatalf("the bot's tester %q, build tester %+v", bot.NewStagingTester, bot.BuildTester)
	}
	// With no credentials the tester is not built, and the bot, set to it, starts no staging.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "absent.json"))
	bot = newMergeBot(boot, nil, nil, api.Deps{}, nil, mergeBotWriter{})
	if bot.BuildTester != nil || bot.NewStagingTester != mergebot.TesterBuild {
		t.Fatalf("with no credentials the bot holds tester %+v, chosen %q; want none, and the build tester still chosen", bot.BuildTester, bot.NewStagingTester)
	}
}
