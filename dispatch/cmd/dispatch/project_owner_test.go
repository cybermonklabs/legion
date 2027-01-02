package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

//nolint:paralleltest // it installs pmdoc's process-wide block schema (the command's openMigrated).
func TestProjectOwnerCommandGivesTheProject(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	settings := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()}
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values
			('olga@example.com', 'full'), ('carol@example.com', 'full'), ('bob@other.example', 'restricted');
		insert into projects (key, name, default_assignee) values ('WID', 'Widgets', 'olga@example.com');
	`); err != nil {
		t.Fatalf("seed people and a project: %v", err)
	}
	run := func(args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"project-owner"}, args...), envGetter(settings), &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	owner := func() string {
		t.Helper()
		var owner string
		if err := database.Pool.QueryRow(ctx, `select owner from projects where key = 'WID'`).Scan(&owner); err != nil {
			t.Fatalf("read WID's owner: %v", err)
		}
		return owner
	}
	eventCount := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&count); err != nil {
			t.Fatalf("count events: %v", err)
		}
		return count
	}

	lastEventMarks := func() int {
		t.Helper()
		var marks int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from event_recipients_written where event_id = (select max(id) from events where project_key = 'WID')
		`).Scan(&marks); err != nil {
			t.Fatalf("count the recipients' marks of WID's last event: %v", err)
		}
		return marks
	}

	if got := owner(); got != "olga@example.com" {
		t.Fatalf("WID's owner before the command = %q, want olga@example.com, its default assignee", got)
	}
	before := eventCount()
	if code, out := run("WID", " Carol@Example.com "); code != 0 {
		t.Fatalf("project-owner WID carol: exit %d, want 0:\n%s", code, out)
	}
	if got := owner(); got != "carol@example.com" {
		t.Fatalf("WID's owner after the command = %q, want carol@example.com", got)
	}
	if after := eventCount(); after != before+1 {
		t.Fatalf("events moved from %d to %d, want one project.access_changed", before, after)
	}
	if marks := lastEventMarks(); marks != 1 {
		t.Errorf("with DISPATCH_RECIPIENTS_AT_COMMIT unset, WID's last event has %d recipients' marks, want 1", marks)
	}
	var eventType string
	var actorJSON, payloadJSON []byte
	if err := database.Pool.QueryRow(ctx, `
		select type, actor, payload from events where project_key = 'WID' order by id desc limit 1
	`).Scan(&eventType, &actorJSON, &payloadJSON); err != nil {
		t.Fatalf("read WID's last event: %v", err)
	}
	var actor model.Actor
	var payload model.ProjectAccessEventPayload
	if err := json.Unmarshal(actorJSON, &actor); err != nil {
		t.Fatalf("decode the event's actor %s: %v", actorJSON, err)
	}
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		t.Fatalf("decode the event's payload %s: %v", payloadJSON, err)
	}
	var revision int64
	if err := database.Pool.QueryRow(ctx, `select `+store.ProjectRankRevisionOf("'WID'")).Scan(&revision); err != nil {
		t.Fatalf("read WID's rank revision: %v", err)
	}
	carried := payload.RankRevision
	payload.RankRevision = nil
	if want := (model.ProjectAccessEventPayload{Project: "WID", Change: model.AccessOwnerChanged, Visibility: model.ProjectPublic}); eventType != "project.access_changed" ||
		actor.Kind != "system" || actor.ID != "envoy-dispatch project-owner" || payload != want || carried == nil || *carried != revision {
		t.Fatalf("WID's last event = %s by %s, payload %s; want project.access_changed by the system actor envoy-dispatch project-owner, carrying %+v and the rank revision %d WID holds",
			eventType, actorJSON, payloadJSON, want, revision)
	}

	for _, refused := range []struct {
		name   string
		args   []string
		naming string
	}{
		{"a key no project holds", []string{"NOPE", "olga@example.com"}, "NOPE"},
		{"a restricted member", []string{"WID", "bob@other.example"}, "bob@other.example"},
		{"a login no people row holds", []string{"WID", "newbie@example.com"}, "newbie@example.com"},
		{"no argument", nil, "envoy-dispatch project-owner <KEY> <email>"},
		{"a key alone", []string{"WID"}, "envoy-dispatch project-owner <KEY> <email>"},
		{"an argument too many", []string{"WID", "olga@example.com", "again"}, "envoy-dispatch project-owner <KEY> <email>"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			before := eventCount()
			code, out := run(refused.args...)
			if code != 2 || !strings.Contains(out, refused.naming) {
				t.Errorf("project-owner %q: exit %d, want 2 naming %q:\n%s", refused.args, code, refused.naming, out)
			}
			if got := owner(); got != "carol@example.com" {
				t.Errorf("project-owner %q moved WID's owner to %q", refused.args, got)
			}
			if after := eventCount(); after != before {
				t.Errorf("project-owner %q moved events from %d to %d", refused.args, before, after)
			}
		})
	}

	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'WID'`); err != nil {
		t.Fatalf("make WID private: %v", err)
	}
	settings["DISPATCH_RECIPIENTS_AT_COMMIT"] = "off"
	before = eventCount()
	if code, out := run("WID", "olga@example.com"); code != 0 {
		t.Fatalf("project-owner WID olga: exit %d, want 0:\n%s", code, out)
	}
	if after, marks := eventCount(), lastEventMarks(); after != before+1 || marks != 0 {
		t.Errorf("with DISPATCH_RECIPIENTS_AT_COMMIT off, the command wrote %d events and the last has %d recipients' marks, want 1 and 0", after-before, marks)
	}
	var notes string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(string_agg(person || ' ' || project, ', '), '') from access_losses`).Scan(&notes); err != nil {
		t.Fatalf("read the notes of lost access: %v", err)
	}
	if want := "carol@example.com WID"; notes != want {
		t.Errorf("the notes after carol lost the private WID to olga = %q, want %q alone: olga still saw the public WID", notes, want)
	}
}
