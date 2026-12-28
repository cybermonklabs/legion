package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestIssueRecordsCommandPrintsTheNamedProjectsRecords(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('REC', 'Records', 'alice'), ('OTH', 'Other', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('REC-1', 'REC', 1, 'One', 'todo', '{"kind":"user","id":"alice"}', 'U'),
			       ('OTH-1', 'OTH', 1, 'Other', 'todo', '{"kind":"user","id":"alice"}', 'U');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('REC-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"REC-1","status":"todo"}', false, now()),
			('OTH-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"OTH-1","status":"todo"}', false, now());
	`); err != nil {
		t.Fatalf("seed a project, an issue and its event: %v", err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"issue-records"}, args...), env, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	code, out, errs := run("--project", "REC")
	if code != 0 {
		t.Fatalf("issue-records --project REC: exit %d, want 0:\n%s", code, errs)
	}
	type record struct {
		Record     string `json:"record"`
		Key        string `json:"key"`
		Visibility string `json:"visibility"`
		IssueKey   string `json:"issue_key"`
		Type       string `json:"type"`
		Seq        int    `json:"seq"`
		Payload    struct {
			Key    string `json:"key"`
			Status string `json:"status"`
		} `json:"payload"`
	}
	var records []record
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var got record
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("invalid record %q: %v", line, err)
		}
		records = append(records, got)
	}
	if len(records) != 2 {
		t.Fatalf("issue-records --project REC wrote %d records, want one project and one event", len(records))
	}
	if project := records[0]; project.Record != "project" || project.Key != "REC" || project.Visibility != "public" {
		t.Errorf("project record = %+v, want public project REC", project)
	}
	if event := records[1]; event.Record != "event" || event.IssueKey != "REC-1" || event.Seq != 1 || event.Type != "issue.created" ||
		event.Payload.Key != "REC-1" || event.Payload.Status != "todo" {
		t.Errorf("event record = %+v, want REC-1's creation in todo", event)
	}
	totals := map[string]string{}
	for _, pair := range regexp.MustCompile(`(\d+) (projects|issues|events|handoffs|step runs)\b`).FindAllStringSubmatch(errs, -1) {
		totals[pair[2]] = pair[1]
	}
	want := map[string]string{"projects": "1", "issues": "1", "events": "1", "handoffs": "0", "step runs": "0"}
	if !maps.Equal(totals, want) {
		t.Errorf("record totals = %v, want %v", totals, want)
	}

	for _, args := range [][]string{{"--project", "NONE"}, {"--project", "REC", "--since", "yesterday"}, {"REC"}} {
		if code, out, errs := run(args...); code != 2 || out != "" {
			t.Errorf("issue-records %v: exit %d, stdout %q, stderr %q; want exit 2 and nothing on stdout", args, code, out, errs)
		}
	}
}

func TestIssueRecordsRefusesToRunWithoutDATABASE_URL(t *testing.T) {
	t.Parallel()
	for _, env := range []map[string]string{{}, {"DATABASE_URL": "  "}} {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), []string{"issue-records", "--project", "REC"}, envGetter(env), &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "DATABASE_URL") {
			t.Errorf("issue-records with settings %v: exit %d, stdout %q, stderr %q; want exit 1, no stdout, and the missing setting",
				env, code, stdout.String(), stderr.String())
		}
	}
}
