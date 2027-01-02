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

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/envoybus/roleservicetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func execAll(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func startNATSWithPlanner(t *testing.T, holder string) (url string, epoch uint64) {
	t.Helper()
	_, url = testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	roleservicetest.Start(t, roleservicetest.At(url), roleservicetest.ByService)
	epoch = roleservicetest.NewSession(t, roleservicetest.At(url), holder, "process-1", "TT").Take(t, "legion-tt-planner")
	return url, epoch
}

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

func TestSamplerReadsARolesHolderWithTheCapturedMachineID(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	execAll(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
		 values ('TT-1', 'TT', 1, 'Test', 'role:legion-tt-planner', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 values ('TT-1', 1, 'child.status', '{"kind":"session","id":"ses_writer"}', '{"key":"TT-child","status":"done"}', true)`,
		`update issues set last_seq = 1 where key = 'TT-1'`,
	)
	url, _ := startNATSWithPlanner(t, "ses_writer")
	got := firstOwedReading(t, database, url, `{"ENVOY_MACHINE_ID":"dispatch-1"}`)
	if got.Error != nil || got.copiesOf("role_forward") != 0 || got.copiesOf("owner_topic") != 1 || got.ReadDuration == nil || got.ReadDuration.Postgres <= 0 {
		t.Fatalf("sampler's actual reading = %+v, want the topic's copy alone with SQL timing, since the role's holder wrote the event", got)
	}
}

func TestSamplerCountsNoCopyBesideAMentionThatWaitsForItsSessionsRole(t *testing.T) {
	t.Parallel()
	const comment = "00000000-0000-0000-0000-000000000001"
	url, epoch := startNATSWithPlanner(t, "ses_reader")
	database := storetest.Open(t)
	execAll(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
		 values ('TT-1', 'TT', 1, 'Test', 'session:ses_reader', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into comments (id, issue_key, author, body) values ('`+comment+`', 'TT-1', '{"kind":"user","id":"alice"}', 'Who reads it?')`,
		`insert into comment_mentions (comment_id, target, delivery) values ('`+comment+`', 'role:legion-tt-planner', 'steer')`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('`+comment+`', 'role:legion-tt-planner', 1, 'steer', 'queued')`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 values ('TT-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+comment+`","issue_key":"TT-1","author":{"kind":"user","id":"alice"},
		 "body":"Who reads it?","mentions":[{"target":"role:legion-tt-planner","delivery":"steer"}]}', true)`,
		`insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id, state, settled_at,
		 holder_at_send, holder_epoch_at_send)
		 select 'comment', '`+comment+`', 'role:legion-tt-planner', 1, id, 'issue:TT-1', 1, 'legion-tt-planner', 'mention', 'steer', '`+comment+`:role:legion-tt-planner:steer', 'queued', now(), 'ses_reader', `+strconv.FormatUint(epoch, 10)+` from events`,
		`update issues set last_seq = 1 where key = 'TT-1'`,
	)
	got := firstOwedReading(t, database, url, `{"ENVOY_MACHINE_ID":"dispatch-1"}`)
	if got.Error != nil || got.copiesOf("owner_topic") != 1 || got.copiesOf("session") != 0 {
		t.Fatalf("sampler's actual reading = %+v, want the owner's topic and no copy for the session", got)
	}
}
