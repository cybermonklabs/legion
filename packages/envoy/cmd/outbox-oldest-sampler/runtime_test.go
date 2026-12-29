package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestSamplerAppliesCapturedWindowsToTheActualRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
		 values ('TT-1', 'TT', 1, 'Test', 'role:reviewer', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 values ('TT-1', 1, 'child.status', '{"kind":"session","id":"ses_writer"}', '{"key":"TT-child","status":"done"}', true)`,
		`update issues set last_seq = 1 where key = 'TT-1'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	stamp := time.Now().Add(-10 * time.Minute).UnixMilli()
	for _, row := range []struct {
		bucket, key string
		value       any
	}{
		{envoybustest.RoleClaimBucket, "reviewer", roleresolution.RoleClaim{HolderSessionID: "ses_writer", ClaimedAt: stamp, RenewedAt: stamp}},
		{envoybustest.SessionBucket, "ses_writer", roleresolution.SessionEntry{SessionID: "ses_writer", MachineID: "test", SelfSubscribed: true, UpdatedAt: stamp}},
	} {
		bucket := envoybustest.OpenTestBucket(t, client, natsgo.KeyValueConfig{Bucket: row.bucket, Storage: natsgo.MemoryStorage})
		value, err := json.Marshal(row.value)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bucket.Put(row.key, value); err != nil {
			t.Fatal(err)
		}
	}
	commit := strings.Repeat("a", 40)
	for _, row := range []struct {
		name, live string
		roleCopies int
	}{
		{"captured override", `"30m"`, 0},
		{"captured unset", "null", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			configPath, pgPath, output := filepath.Join(dir, "outbox-sampler.json"), filepath.Join(dir, "database"), filepath.Join(dir, "readings.jsonl")
			if err := os.WriteFile(configPath, []byte(`{"product_commit":"`+commit+`","product_environment":{"ENVOY_SESSION_LIVE_WINDOW":`+row.live+`,"ENVOY_SESSION_GONE_HORIZON":null}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pgPath, []byte(database.Pool.Config().ConnString()), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			var stdout, stderr bytes.Buffer
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				run(ctx, []string{"-expect-commit", commit, "-product-config", configPath, "-pg-file", pgPath,
					"-nats", url, "-out", output, "-interval", "2s"}, commit, &stdout, &stderr)
			}()
			t.Cleanup(func() { cancel(); testwait.Receive(t, "the sampler to stop", stopped) })
			got := testwait.Until(t, "the sampler's first authoritative reading", func() (reading, bool) {
				raw, err := os.ReadFile(output)
				if err != nil {
					return reading{}, false
				}
				for _, line := range bytes.Split(raw, []byte("\n")) {
					var r reading
					if json.Unmarshal(line, &r) == nil && r.State == "owed" {
						return r, true
					}
				}
				select {
				case <-stopped:
					t.Fatalf("sampler exited before reading: %s", stderr.String())
				default:
				}
				return reading{}, false
			})
			copies := 0
			for _, destination := range got.Destinations {
				if destination.Kind == "role_forward" {
					copies++
				}
			}
			if got.State != "owed" || got.Error != nil || copies != row.roleCopies || got.ReadDuration == nil || got.ReadDuration.Postgres <= 0 {
				t.Fatalf("sampler's actual reading = %+v, want %d role copies with SQL timing", got, row.roleCopies)
			}
		})
	}
}
