package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func execAll(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// reviewerEpoch is the epoch under which startNATSWithReviewer's holder has the role.
const reviewerEpoch = 3

// startNATSWithReviewer starts NATS with holder's claim of the role reviewer and its session record, both last
// renewed at stamp.
func startNATSWithReviewer(t *testing.T, holder string, stamp time.Time) string {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	at := stamp.UnixMilli()
	for _, row := range []struct {
		bucket, key string
		value       any
	}{
		{envoybustest.RoleClaimBucket, "reviewer", roleresolution.RoleClaim{
			HolderSessionID: holder, GrantID: "grant", BoundGrantID: "grant", BoundEpoch: reviewerEpoch, ClaimedAt: at, RenewedAt: at,
		}},
		{envoybustest.SessionBucket, holder, roleresolution.SessionEntry{SessionID: holder, MachineID: "test", SelfSubscribed: true, Capabilities: []string{"steer"}, UpdatedAt: at}},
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
	return url
}

// firstOwedReading runs the sampler with the product environment captured, until it reads something owed.
func firstOwedReading(t *testing.T, database *store.Store, url, captured string) reading {
	t.Helper()
	commit := strings.Repeat("a", 40)
	dir := t.TempDir()
	configPath, pgPath, output := filepath.Join(dir, "outbox-sampler.json"), filepath.Join(dir, "database"), filepath.Join(dir, "readings.jsonl")
	if err := os.WriteFile(configPath, []byte(`{"product_commit":"`+commit+`","product_environment":`+captured+`}`), 0o600); err != nil {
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
	return testwait.Until(t, "the sampler's first authoritative reading", func() (reading, bool) {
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
}

func (r reading) copiesOf(kind string) int {
	copies := 0
	for _, destination := range r.Destinations {
		if destination.Kind == kind {
			copies++
		}
	}
	return copies
}

func TestSamplerAppliesCapturedWindowsToTheActualRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	execAll(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
		 values ('TT-1', 'TT', 1, 'Test', 'role:reviewer', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 values ('TT-1', 1, 'child.status', '{"kind":"session","id":"ses_writer"}', '{"key":"TT-child","status":"done"}', true)`,
		`update issues set last_seq = 1 where key = 'TT-1'`,
	)
	url := startNATSWithReviewer(t, "ses_writer", time.Now().Add(-10*time.Minute))
	for _, row := range []struct {
		name, live string
		roleCopies int
	}{
		{"captured override", `"30m"`, 0},
		{"captured unset", "null", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := firstOwedReading(t, database, url, `{"ENVOY_SESSION_LIVE_WINDOW":`+row.live+`,"ENVOY_SESSION_GONE_HORIZON":null,"DISPATCH_ROLE_DELIVERY":null}`)
			if got.Error != nil || got.copiesOf("role_forward") != row.roleCopies || got.ReadDuration == nil || got.ReadDuration.Postgres <= 0 {
				t.Fatalf("sampler's actual reading = %+v, want %d role copies with SQL timing", got, row.roleCopies)
			}
		})
	}
}

// The mention of a comment is kept for a role, and the session that the issue's route names has held that role
// since the send. Where the product sends to roles through the role service, that mention comes to the session
// and its copy of the comment is skipped. Through the listener the copy is still owed.
func TestSamplerAppliesTheCapturedRoleDeliveryToTheActualRead(t *testing.T) {
	t.Parallel()
	const comment = "00000000-0000-0000-0000-000000000001"
	database := storetest.Open(t)
	execAll(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
		 values ('TT-1', 'TT', 1, 'Test', 'session:ses_reader', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into comments (id, issue_key, author, body) values ('`+comment+`', 'TT-1', '{"kind":"user","id":"alice"}', 'Who reads it?')`,
		`insert into comment_mentions (comment_id, target, delivery) values ('`+comment+`', 'role:reviewer', 'steer')`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('`+comment+`', 'role:reviewer', 1, 'steer', 'queued')`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 values ('TT-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+comment+`","issue_key":"TT-1","author":{"kind":"user","id":"alice"},
		 "body":"Who reads it?","mentions":[{"target":"role:reviewer","delivery":"steer"}]}', true)`,
		`insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id, state, settled_at,
		 holder_at_send, holder_epoch_at_send)
		 select 'comment', '`+comment+`', 'role:reviewer', 1, id, 'issue:TT-1', 1, 'reviewer', 'mention', 'steer', '`+comment+`:role:reviewer:steer', 'queued', now(), 'ses_reader', `+strconv.Itoa(reviewerEpoch)+` from events`,
		`update issues set last_seq = 1 where key = 'TT-1'`,
	)
	url := startNATSWithReviewer(t, "ses_reader", time.Now())
	for _, row := range []struct {
		name, delivery string
		copies         int
	}{
		{"captured unset", "null", 1},
		{"captured service", `"service"`, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := firstOwedReading(t, database, url, `{"ENVOY_SESSION_LIVE_WINDOW":null,"ENVOY_SESSION_GONE_HORIZON":null,"DISPATCH_ROLE_DELIVERY":`+row.delivery+`}`)
			if got.Error != nil || got.copiesOf("owner_topic") != 1 || got.copiesOf("session") != row.copies {
				t.Fatalf("sampler's actual reading = %+v, want the owner's topic and %d copies for the session", got, row.copies)
			}
		})
	}
}
