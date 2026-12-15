//go:build eventstorelive

package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// historyTablesCopied are the source tables, each with the SQL of its key, its write time, whether
// a reader beyond its parties may read it, and the name of the cut that bounds it, read
// independently of the copy's own statements. A document a session owns, with its versions and
// events, and an event with no owner (a session's message or state) are Dispatch's for their
// parties alone, and the bus never carries them. Three kinds of event with no owner belong to no
// party: a priority's change, a group's change, and the published references of a document that
// no session owns; the bus never carries them either, so their cut is the copy's start. The step,
// run and plan tables are cut where Dispatch's fleet began serving a build that publishes
// step.recorded and plan.recorded, with a window for the rollback below it, which the fixture's
// nodeCut gives.
var historyTablesCopied = []struct{ name, keyTimeSharedCut string }{
	{"events", `SELECT e.id::text, e.created_at, CASE
		WHEN e.issue_key IS NOT NULL OR e.project_key IS NOT NULL THEN true
		WHEN e.artifact_id IS NOT NULL THEN a.session_id IS NULL
		WHEN e.type IN ('priority.updated', 'access_group.changed') THEN true
		WHEN e.type = 'references.published' THEN coalesce((SELECT r.session_id IS NULL FROM artifacts r WHERE r.id::text = e.payload ->> 'artifact_id'), false)
		ELSE false END,
		CASE WHEN e.issue_key IS NULL AND e.project_key IS NULL AND e.artifact_id IS NULL THEN 'start' ELSE 'dispatch' END
		FROM events e LEFT JOIN artifacts a ON a.id = e.artifact_id`},
	// HIST's observations are cut at its first good whole read after its oldest stored state
	// message; HOLD, with no such read, at the copy's start.
	{"legion_observations", "SELECT id::text, observed_at, true, CASE project WHEN 'HIST' THEN 'obs_hist' ELSE 'start' END FROM legion_observations"},
	{"handoffs", "SELECT id::text, created_at, true, 'dispatch' FROM handoffs"},
	{"workflow_nodes", "SELECT kind || '/' || id, made_at, true, 'nodes' FROM workflow_nodes"},
	{"workflow_tuples", "SELECT seq::text, at, true, 'nodes' FROM workflow_tuples"},
	{"artifact_versions", `SELECT v.id::text, v.created_at, a.session_id IS NULL, 'dispatch'
		FROM artifact_versions v JOIN artifacts a ON a.id = v.artifact_id`},
	// Every credit row of either table, as it stands at the copy, so before every cut, under the
	// repository GitHub spelled.
	{"pull_request_heads", `SELECT repo || '#' || number, timestamptz '2000-01-01', true, 'start' FROM pull_request_heads`},
	{"delivery_pull_requests", `SELECT repo || '#' || number, timestamptz '2000-01-01', true, 'start' FROM delivery_pull_requests`},
}

// checkRows compares every stored row with its source: the row's JSON, less the body columns of a
// document version, an event's outbox delivery state and its published_at at or after its cut,
// with a node's attributes as they stood at its cut, each read here from its value tuples, and with
// a whole read's two times on each observation marks names; its write time at milliseconds; and
// its project and issue, derived here from the source rows by the copy's rules.
func checkRows(t *testing.T, dispatch *pgx.Conn, cuts map[string]time.Time, nodeCut func(string) (time.Time, bool),
	marks map[string]map[string]any, query func(string) string) {
	t.Helper()
	ctx := context.Background()
	lookup := func(sql string) map[string][2]string {
		rows, err := dispatch.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string][2]string{}
		for rows.Next() {
			var key, a, b string
			if err := rows.Scan(&key, &a, &b); err != nil {
				t.Fatal(err)
			}
			found[key] = [2]string{a, b}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found
	}
	issues := lookup("SELECT key, project_key, '' FROM issues")
	artifacts := lookup("SELECT id::text, coalesce(project_key, ''), coalesce(issue_key, '') FROM artifacts")
	nodes := lookup("SELECT kind || '/' || id, coalesce(attributes ->> 'project', ''), coalesce(attributes ->> 'issue', '') FROM workflow_nodes")
	settings := attributeSettings(t, dispatch, nodeCut)
	lateCompared, markedCompared := 0, 0
	sources := map[string]string{
		"events":              "SELECT id::text, row_to_json(e)::text FROM events e",
		"legion_observations": "SELECT id::text, row_to_json(o)::text FROM legion_observations o",
		"handoffs":            "SELECT id::text, row_to_json(h)::text FROM handoffs h",
		"workflow_nodes":      "SELECT kind || '/' || id, row_to_json(n)::text FROM workflow_nodes n",
		"workflow_tuples":     "SELECT seq::text, row_to_json(t)::text FROM workflow_tuples t",
		"artifact_versions":   "SELECT id::text, row_to_json(v)::text FROM artifact_versions v",
	}
	compared := 0
	for table, sql := range sources {
		rows, err := dispatch.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		source, dropped := map[string]map[string]any{}, map[string]int{}
		for rows.Next() {
			var key, text string
			if err := rows.Scan(&key, &text); err != nil {
				t.Fatal(err)
			}
			var row map[string]any
			if err := json.Unmarshal([]byte(text), &row); err != nil {
				t.Fatal(err)
			}
			switch table {
			case "artifact_versions":
				for _, column := range []string{"markdown", "content", "search"} {
					delete(row, column)
				}
			case "events":
				// The outbox's delivery state is left out of every event.
				for _, column := range []string{"attempt_count", "next_attempt_at", "published_destinations", "refused_destinations",
					"publish_error", "owed_keys", "owed_seq"} {
					delete(row, column)
				}
				// An event with no owner is cut at the copy's start, after every time the seed
				// writes; an owned one at the dispatch cut.
				owned := row["issue_key"] != nil || row["project_key"] != nil || row["artifact_id"] != nil
				if published, err := time.Parse(time.RFC3339Nano, jsonText(row["published_at"])); err == nil && owned && !published.Before(cuts["dispatch"]) {
					delete(row, "published_at")
					dropped[key]++
				}
			case "legion_observations":
				for field, value := range marks[key] {
					row[field] = value
				}
			case "workflow_nodes":
				attributes, _ := row["attributes"].(map[string]any)
				for attribute, value := range attributes {
					s := settings[key][attribute]
					switch {
					case s == nil || !s.late:
						continue
					case !s.before:
						delete(attributes, attribute)
					default:
						attributes[attribute] = asStoodAtTheCut(t, key, attribute, s.text, value)
					}
					dropped[key]++
				}
			}
			source[key] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		out := query("SELECT source_id, toString(at) AS at_text, project, issue_key, row FROM " + historyTarget + " FINAL WHERE source_table = '" + table + "' FORMAT JSONEachRow")
		decoder := json.NewDecoder(strings.NewReader(out))
		for decoder.More() {
			var got struct {
				SourceID string `json:"source_id"`
				At       string `json:"at_text"`
				Project  string `json:"project"`
				IssueKey string `json:"issue_key"`
				Row      string `json:"row"`
			}
			if err := decoder.Decode(&got); err != nil {
				t.Fatal(err)
			}
			var row map[string]any
			if err := json.Unmarshal([]byte(got.Row), &row); err != nil {
				t.Fatalf("%s %s: the stored row is no JSON: %v", table, got.SourceID, err)
			}
			want := source[got.SourceID]
			if !reflect.DeepEqual(row, want) {
				t.Errorf("%s %s: stored row %v, want %v", table, got.SourceID, row, want)
				continue
			}
			project, issue := storedOwner(table, got.SourceID, want, issues, artifacts, nodes)
			if got.Project != project || got.IssueKey != issue {
				t.Errorf("%s %s: stored project %q and issue %q, want %q and %q", table, got.SourceID, got.Project, got.IssueKey, project, issue)
			}
			written, err := time.Parse(time.RFC3339Nano, jsonText(firstField(want, "created_at", "observed_at", "made_at", "at")))
			if err != nil {
				t.Fatalf("%s %s: %v", table, got.SourceID, err)
			}
			if wantAt := written.UTC().Truncate(time.Millisecond).Format("2006-01-02 15:04:05.000"); got.At != wantAt {
				t.Errorf("%s %s: stored at %s, want %s", table, got.SourceID, got.At, wantAt)
			}
			compared++
			lateCompared += dropped[got.SourceID]
			if table == "legion_observations" && marks[got.SourceID] != nil {
				markedCompared++
			}
		}
	}
	t.Logf("compared %d stored rows with their sources, %d fields set after their cut left out or taken as they stood at it, %d whole-read rows marked",
		compared, lateCompared, markedCompared)
	if compared == 0 || lateCompared == 0 || markedCompared != len(marks) {
		t.Fatalf("compared %d stored rows, %d fields set after their cut and %d whole-read rows: want some of the first two and all %d marked rows",
			compared, lateCompared, markedCompared, len(marks))
	}
}

// setting is one node attribute's settings, from its value tuples: whether one is at or after the
// node's cut, and the text of the newest before it.
type setting struct {
	late   bool
	before bool
	at     time.Time
	seq    int64
	text   string
}

// attributeSettings reads each node attribute's settings, by the node's kind/id and the attribute,
// against the cut of the node nodeCut gives.
func attributeSettings(t *testing.T, dispatch *pgx.Conn, nodeCut func(string) (time.Time, bool)) map[string]map[string]*setting {
	t.Helper()
	settings := map[string]map[string]*setting{}
	setAt, err := dispatch.Query(context.Background(), "SELECT from_kind || '/' || from_id, kind, at, seq, to_id FROM workflow_tuples WHERE to_kind = 'value'")
	if err != nil {
		t.Fatal(err)
	}
	for setAt.Next() {
		var node, attribute, text string
		var at time.Time
		var seq int64
		if err := setAt.Scan(&node, &attribute, &at, &seq, &text); err != nil {
			t.Fatal(err)
		}
		if settings[node] == nil {
			settings[node] = map[string]*setting{}
		}
		s := settings[node][attribute]
		if s == nil {
			s = &setting{}
			settings[node][attribute] = s
		}
		cut, copied := nodeCut(node)
		switch {
		case !copied || !at.Before(cut):
			s.late = true
		case !s.before || at.After(s.at) || at.Equal(s.at) && seq > s.seq:
			s.before, s.at, s.seq, s.text = true, at, seq, text
		}
	}
	if err := setAt.Err(); err != nil {
		t.Fatal(err)
	}
	return settings
}

// storedOwner is the project and issue the copy stores a source row under, by the copy's rules.
func storedOwner(table, sourceID string, row map[string]any, issues, artifacts, nodes map[string][2]string) (project, issue string) {
	switch table {
	case "events":
		owner := artifacts[jsonText(row["artifact_id"])]
		return firstNonEmpty(jsonText(row["project_key"]), issues[jsonText(row["issue_key"])][0], owner[0]), firstNonEmpty(jsonText(row["issue_key"]), owner[1])
	case "legion_observations":
		return jsonText(row["project"]), jsonText(row["issue_key"])
	case "handoffs":
		return issues[jsonText(row["issue_key"])][0], jsonText(row["issue_key"])
	case "workflow_nodes":
		return nodes[sourceID][0], nodes[sourceID][1]
	case "workflow_tuples":
		node := nodes[jsonText(row["from_kind"])+"/"+jsonText(row["from_id"])]
		if node[1] == "" && row["to_kind"] == "issue" {
			return node[0], jsonText(row["to_id"])
		}
		return node[0], node[1]
	case "artifact_versions":
		owner := artifacts[jsonText(row["artifact_id"])]
		return owner[0], owner[1]
	}
	return "", ""
}

// asStoodAtTheCut is an attribute's value from the text of its value tuple, as Dispatch's writer
// makes the text: the text itself for a string attribute, and the JSON the text holds for any
// other. A text that is not JSON for any other is no value the writer makes, and the copy stops on
// it (stopsOnAnAttributeTextThatIsNotJSON), so a stored row carrying one fails here.
func asStoodAtTheCut(t *testing.T, node, attribute, text string, now any) any {
	t.Helper()
	if _, isString := now.(string); isString {
		return text
	}
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("%s: attribute %s, no string, holds the text %q, not JSON, and the copy stored the node: want the copy to stop", node, attribute, text)
	}
	return decoded
}

func jsonText(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstField(row map[string]any, names ...string) any {
	for _, name := range names {
		if v, ok := row[name]; ok {
			return v
		}
	}
	return nil
}
