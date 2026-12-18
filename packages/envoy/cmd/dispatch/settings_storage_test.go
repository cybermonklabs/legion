package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DATABASE_URL": func(t *testing.T) {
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
	"DISPATCH_FILE_STORE_BUCKET": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": " example-files-bucket "}); boot.FileStoreBucket != "example-files-bucket" {
			t.Errorf("FileStoreBucket = %q, want the trimmed bucket name", boot.FileStoreBucket)
		}
		// Unset, the store is a nil interface: every upload keeps its bytes in Postgres.
		if store, err := openFileStore(context.Background(), resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": ""})); err != nil || store != nil {
			t.Errorf("openFileStore with no bucket = %v, %v, want nil, nil", store, err)
		}
		// gs:// is read by files.Open, the one place the server and backfill-files choose their
		// store: a value that names no Cloud Storage bucket refuses the boot, with no store.
		if store, err := openFileStore(context.Background(), resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": "gs://Example_Files"})); err == nil || store != nil || !strings.Contains(err.Error(), "not a Cloud Storage bucket name") {
			t.Errorf("openFileStore with gs://Example_Files = %v, %v, want nil and a refusal of the bucket name", store, err)
		}
		// backfill-files reads it too, trimmed, and refuses to run without it before it opens the
		// database.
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
		refusedWith(t, map[string]string{largeFileStorageVariable: strings.Repeat("a", largeFileStorageMaxBytes+1)}, largeFileStorageVariable+" holds 201 bytes")
		refusedWith(t, map[string]string{largeFileStorageVariable: "gs://bucket/\xff"}, largeFileStorageVariable+" is not UTF-8")
	},
})
