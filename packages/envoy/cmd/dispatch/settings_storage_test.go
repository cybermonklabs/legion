package main

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MIGRATE_STEP": func(t *testing.T) {
		for _, row := range []struct {
			env  map[string]string
			want bool
		}{
			{nil, false},
			{map[string]string{"DISPATCH_MIGRATE_STEP": "off"}, false},
			{map[string]string{"DISPATCH_MIGRATE_STEP": "on"}, true},
		} {
			if got := resolveWith(t, row.env).MigrateStep; got != row.want {
				t.Errorf("%v: MigrateStep = %t, want %t", row.env, got, row.want)
			}
		}
	},
	"DISPATCH_MIGRATE_END_LOGINS": func(t *testing.T) {
		for _, row := range []struct {
			env  map[string]string
			want []string
		}{
			{nil, nil},
			{map[string]string{"DISPATCH_MIGRATE_END_LOGINS": " "}, nil},
			{map[string]string{"DISPATCH_MIGRATE_END_LOGINS": " example_reader , Example-Reports,example_reader "}, []string{"example_reader", "Example-Reports"}},
		} {
			if got := resolveWith(t, row.env).MigrateEndLogins; !slices.Equal(got, row.want) {
				t.Errorf("%v: MigrateEndLogins = %q, want %q", row.env, got, row.want)
			}
		}
		for _, value := range []string{",", "example_reader,", "example_reader, ,example_reports"} {
			refusedWith(t, map[string]string{"DISPATCH_MIGRATE_END_LOGINS": value}, "DISPATCH_MIGRATE_END_LOGINS")
		}
	},
	"DISPATCH_RECIPIENTS_AT_COMMIT": func(t *testing.T) {
		for _, row := range []struct {
			env  map[string]string
			want bool
		}{
			{nil, false},
			{map[string]string{"DISPATCH_RECIPIENTS_AT_COMMIT": "off"}, true},
			{map[string]string{"DISPATCH_RECIPIENTS_AT_COMMIT": "on"}, false},
		} {
			if got := resolveWith(t, row.env).RecipientsByLookup; got != row.want {
				t.Errorf("%v: RecipientsByLookup = %t, want %t", row.env, got, row.want)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_RECIPIENTS_AT_COMMIT": "yes"}, "DISPATCH_RECIPIENTS_AT_COMMIT")
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), []string{"project-owner", "WID", "olga@example.com"}, envGetter(map[string]string{"DISPATCH_RECIPIENTS_AT_COMMIT": "yes"}), &stdout, &stderr)
		if printed := stdout.String() + stderr.String(); code == 0 || !strings.Contains(printed, `project-owner: DISPATCH_RECIPIENTS_AT_COMMIT="yes"`) {
			t.Errorf("project-owner with the setting yes: exit %d and %q, want a refusal naming the setting", code, printed)
		}
	},
	"DISPATCH_NATIVE_REMOVAL_STEP": func(t *testing.T) {
		t.Parallel()
		requireUnreadRenderedSetting(t, "DISPATCH_NATIVE_REMOVAL_STEP", false, "on", "off")
	},
	"DATABASE_URL": func(t *testing.T) {
		t.Parallel()
		if boot := resolveWith(t, map[string]string{"DATABASE_URL": " postgres://from-the-table "}); boot.DatabaseURL != "postgres://from-the-table" {
			t.Errorf("DatabaseURL = %q", boot.DatabaseURL)
		}
		refusedWith(t, map[string]string{"DATABASE_URL": ""}, "DATABASE_URL")
		var stdout, stderr bytes.Buffer
		unreachable := map[string]string{"DATABASE_URL": "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"}
		if code := runSubcommand(context.Background(), []string{"versions"}, envGetter(unreachable), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "versions: connect") {
			t.Errorf("versions with an unreachable DATABASE_URL: exit %d, stderr %q, want a connect failure", code, stderr.String())
		}
	},
	"DISPATCH_CONNECTION_BUDGET": func(t *testing.T) {
		connectionBudgetReachesTheBoot(t, "DISPATCH_CONNECTION_BUDGET")
	},
	"DISPATCH_CONNECTION_PROCESSES": func(t *testing.T) {
		connectionBudgetReachesTheBoot(t, "DISPATCH_CONNECTION_PROCESSES")
	},
	"DISPATCH_FILE_STORE_BUCKET": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": " example-files-bucket "}); boot.FileStoreBucket != "example-files-bucket" {
			t.Errorf("FileStoreBucket = %q, want the trimmed bucket name", boot.FileStoreBucket)
		}
		if store, err := openFileStore(context.Background(), resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": ""})); err != nil || store != nil {
			t.Errorf("openFileStore with no bucket = %v, %v, want nil, nil", store, err)
		}
		if store, err := openFileStore(context.Background(), resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": "gs://Example_Files"})); err == nil || store != nil || !strings.Contains(err.Error(), "not a Cloud Storage bucket name") {
			t.Errorf("openFileStore with gs://Example_Files = %v, %v, want nil and a refusal of the bucket name", store, err)
		}
		var stdout, stderr bytes.Buffer
		if code := runSubcommand(context.Background(), []string{"backfill-files"}, envGetter(map[string]string{"DISPATCH_FILE_STORE_BUCKET": " "}), &stdout, &stderr); code != 1 || !strings.Contains(stdout.String()+stderr.String(), "DISPATCH_FILE_STORE_BUCKET") {
			t.Errorf("backfill-files with no bucket: exit %d, output %q, want a refusal naming DISPATCH_FILE_STORE_BUCKET", code, stdout.String()+stderr.String())
		}
	},
	largeFileStorageVariable: func(t *testing.T) {
		const place = "gs://example-results/<ISSUE-KEY>/"
		boot := resolveWith(t, map[string]string{largeFileStorageVariable: " " + place + " "})
		if boot.LargeFileStorage != place {
			t.Errorf("LargeFileStorage = %q, want the trimmed place %q", boot.LargeFileStorage, place)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.LargeFileStorage != place {
			t.Errorf("the router is handed LargeFileStorage = %q, want %q", options.LargeFileStorage, place)
		}
		if boot := resolveWith(t, map[string]string{largeFileStorageVariable: ""}); boot.LargeFileStorage != "" {
			t.Errorf("LargeFileStorage with the setting unset = %q, want empty", boot.LargeFileStorage)
		}
		if boot := resolveWith(t, map[string]string{largeFileStorageVariable: strings.Repeat("é", largeFileStorageMaxBytes/2)}); len(boot.LargeFileStorage) != largeFileStorageMaxBytes {
			t.Errorf("LargeFileStorage of exactly %d bytes = %d bytes, want it kept", largeFileStorageMaxBytes, len(boot.LargeFileStorage))
		}
		const mark = "gs://value-marker/"
		for value, naming := range map[string]string{
			mark + strings.Repeat("a", largeFileStorageMaxBytes): largeFileStorageVariable + " holds 218 bytes",
			mark + "\xff":               largeFileStorageVariable + " is not UTF-8",
			mark + "\nput it elsewhere": largeFileStorageVariable + " holds a control character",
			mark + "\x1b[2J\x1b[31mred": largeFileStorageVariable + " holds a control character",
			mark + "\x00b":              largeFileStorageVariable + " holds a control character",
			mark + "\u0085next line":    largeFileStorageVariable + " holds a control character",
		} {
			_, err := resolveBootConfig(bootEnvironment(map[string]string{largeFileStorageVariable: value}))
			if err == nil || !strings.Contains(err.Error(), naming) || strings.Contains(err.Error(), "value-marker") {
				t.Errorf("%s=%q: err = %v, want a refusal naming %q and not holding the value", largeFileStorageVariable, value, err, naming)
			}
		}
	},
})

func requireUnreadRenderedSetting(t *testing.T, name string, secret bool, first string, more ...string) {
	t.Helper()
	without := resolveWith(t, nil)
	for _, value := range append([]string{first}, more...) {
		if with := resolveWith(t, map[string]string{name: value}); !reflect.DeepEqual(with, without) {
			t.Errorf("%s=%s changed the boot configuration:\n%+v\nwant\n%+v", name, value, with, without)
		}
	}
	env := map[string]string{name: first}
	out, errOut := requireConfigCheck(t, env, 0, "config check: OK")
	env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = "invalid-secret"
	migrated := releaseResult(t, env, 1, "DISPATCH_PARENT_STATUS_RULE_PROJECTS: invalid", "migrate")
	if strings.Contains(migrated, name) {
		t.Errorf("migrate refused %s:\n%s", name, migrated)
	}
	if secret && strings.Contains(out+errOut+migrated, first) {
		t.Errorf("config check or migrate printed the value of %s:\n%s%s%s", name, out, errOut, migrated)
	}
}
