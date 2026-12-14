//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPreparedBindingsRejectUnverifiedValues(t *testing.T) {
	t.Parallel()
	leftTime := time.Date(2025, 1, 2, 3, 4, 5, 123000000, time.UTC)
	rightTime := leftTime.Add(time.Hour)
	leftID := "11111111-1111-4111-8111-111111111111"
	rightID := "22222222-2222-4222-8222-222222222222"
	makePair := func() (*r4Observation, *r4Observation) {
		left, right := r4PreparedNewObservation("B"), r4PreparedNewObservation("H")
		for _, side := range []struct {
			obs *r4Observation
			id  string
			at  time.Time
		}{{left, leftID, leftTime}, {right, rightID, rightTime}} {
			body, err := json.Marshal(map[string]any{"id": side.id, "created_at": side.at.Format(time.RFC3339Nano), "write_recipients": map[string]any{"known": true, "event_ids": []any{}, "items": []any{map[string]any{"kind": "session", "id": "recipient-a", "state": "delivered", "session_id": "recipient-a"}}}, "error": "diagnostic literal 2025-01-01T01:02:03Z"})
			if err != nil {
				t.Fatal(err)
			}
			side.obs.Answers["created"] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}
			r4PreparedRememberSource(side.obs, "answer:created:$.id", r4PreparedSource{Value: side.id, Source: "artifacts[name=fixture].id"})
			r4PreparedRememberSource(side.obs, "answer:created:$.created_at", r4PreparedSource{Value: side.at.Format(time.RFC3339Nano), Source: "artifacts[name=fixture].created_at", Clock: true})
		}
		return left, right
	}
	compare := func(left, right *r4Observation) identifierComparisonResult {
		var cfg r4ComparisonConfig
		if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
			return identifierComparisonResult{Differences: []string{err.Error()}}
		}
		return compareR4BToH(*left, *right, cfg)
	}
	mutate := func(obs *r4Observation, change func(map[string]any)) {
		answer := obs.Answers["created"]
		body, err := decodeStrictJSON(answer.Body)
		if err != nil {
			t.Fatal(err)
		}
		change(body.(map[string]any))
		answer.Body, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		obs.Answers["created"] = answer
	}
	t.Run("source-verified-values", func(t *testing.T) {
		left, right := makePair()
		result := compare(left, right)
		if !result.Equal || len(result.Bindings) < 2 {
			t.Fatalf("source-verified values did not compare with a path audit: equal=%t bindings=%d differences=%v", result.Equal, len(result.Bindings), result.Differences)
		}
	})
	for _, control := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"unrelated-uuid", func(body map[string]any) { body["id"] = "33333333-3333-4333-8333-333333333333" }},
		{"preexisting-timestamp", func(body map[string]any) { body["created_at"] = rightTime.Add(time.Second).Format(time.RFC3339Nano) }},
		{"changed-recipient", func(body map[string]any) {
			body["write_recipients"].(map[string]any)["items"].([]any)[0].(map[string]any)["session_id"] = "recipient-b"
		}},
		{"timestamp-looking-diagnostic-literal", func(body map[string]any) { body["error"] = "diagnostic literal 2025-01-01T01:02:04Z" }},
		{"unknown-member", func(body map[string]any) { body["unknown"] = "value" }},
	} {
		t.Run(control.name, func(t *testing.T) {
			left, right := makePair()
			mutate(right, control.change)
			if result := compare(left, right); result.Equal {
				t.Fatal("corrupted observation compared equal")
			}
		})
	}
	t.Run("unbound-uuid", func(t *testing.T) {
		left, right := r4PreparedNewObservation("B"), r4PreparedNewObservation("H")
		r4PreparedObserveRow(left, "unrelated", "row", map[string]any{"value": leftID})
		r4PreparedObserveRow(right, "unrelated", "row", map[string]any{"value": rightID})
		if result := compare(left, right); result.Equal {
			t.Fatal("unbound UUIDs compared equal")
		}
	})
	t.Run("stored-timestamp-in-a-read", func(t *testing.T) {
		caseStart := leftTime.Add(-time.Hour)
		stored := leftTime.Add(-30 * time.Minute)
		makeRead := func(role, method string, served time.Time) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: caseStart, End: leftTime.Add(time.Minute)}
			body, err := json.Marshal(map[string]any{"updated_at": served.Format(time.RFC3339Nano)})
			if err != nil {
				t.Fatal(err)
			}
			obs.Answers["read"] = identifierObservedAnswer{Method: method, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
				Window: identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Second)}}
			r4PreparedRememberSource(obs, "answer:read:$.updated_at", r4PreparedSource{Value: stored.Format(time.RFC3339Nano), Source: "delivery_settings.updated_at", Clock: true})
			return obs
		}
		if result := compare(makeRead("B", http.MethodGet, stored), makeRead("H", http.MethodGet, stored)); !result.Equal {
			t.Fatalf("a read's stored source timestamp written before the read did not bind: %v", result.Differences)
		}
		if result := compare(makeRead("B", http.MethodPost, stored), makeRead("H", http.MethodPost, stored)); result.Equal {
			t.Fatal("a write's timestamp written before its own request bound as preexisting")
		}
		if result := compare(makeRead("B", http.MethodGet, stored), makeRead("H", http.MethodGet, stored.Add(time.Second))); result.Equal {
			t.Fatal("a read's timestamp that differs from its stored source bound")
		}
	})
	t.Run("log-time-in-the-observed-window", func(t *testing.T) {
		makeLog := func(role string, at time.Time) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Minute)}
			r4PreparedObserveLog(obs, "dispatch", []string{`{"time":"` + at.Format(time.RFC3339Nano) + `","level":"INFO","msg":"wrote"}`})
			return obs
		}
		inside := leftTime.Add(time.Second)
		if result := compare(makeLog("B", inside), makeLog("H", inside.Add(time.Second))); !result.Equal {
			t.Fatalf("log times inside the observed window did not bind: %v", result.Differences)
		}
		if result := compare(makeLog("B", inside), makeLog("H", leftTime.Add(-time.Second))); result.Equal {
			t.Fatal("a log time before the observed window bound")
		}
	})
	t.Run("watched-write", func(t *testing.T) {
		type side struct {
			written, served time.Time
			writer          identifierTimeWindow
		}
		seeded := func(written time.Time) side {
			return side{written: written, served: written, writer: identifierTimeWindow{Start: written.Add(-time.Millisecond), End: written.Add(time.Millisecond)}}
		}
		// Each control's observations take roles of their own: a role and its window's start key
		// the sources and the writes remembered for an observation.
		makeSync := func(t *testing.T, role string, at side, sourced, watched bool) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime.Add(-time.Hour), End: leftTime.Add(time.Minute)}
			body, err := json.Marshal(map[string]any{"created_at": at.served.Format(time.RFC3339Nano)})
			if err != nil {
				t.Fatal(err)
			}
			obs.Answers["synced"] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
				Window: identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Second)}}
			const column = "architecture_sources[fixture].created_at"
			if sourced {
				r4PreparedRememberSource(obs, "answer:synced:$.created_at", r4PreparedSource{Value: at.written.Format(time.RFC3339Nano), Source: column, Clock: true})
			}
			if watched {
				r4PreparedRememberWrite(t, obs, column, r4PreparedWrite{Operation: "fixture seed", Window: at.writer, Value: at.written.Format(time.RFC3339Nano)})
			}
			return obs
		}
		left, right := seeded(leftTime.Add(-20*time.Minute)), seeded(leftTime.Add(-10*time.Minute))
		changed := right
		changed.served = right.served.Add(time.Second)
		outside := right
		outside.writer = identifierTimeWindow{Start: right.written.Add(time.Millisecond), End: right.written.Add(2 * time.Millisecond)}
		late := right
		late.writer.End = leftTime.Add(time.Millisecond)
		for _, control := range []struct {
			name             string
			right            side
			sourced, watched bool
			equal            bool
		}{
			{"written-before-the-request", right, true, true, true},
			{"value-differs-from-its-source", changed, true, true, false},
			{"no-source", right, false, true, false},
			{"no-watched-write", right, true, false, false},
			{"value-outside-its-writer-window", outside, true, true, false},
			{"writer-ends-after-the-request-began", late, true, true, false},
		} {
			t.Run(control.name, func(t *testing.T) {
				result := compare(makeSync(t, "B "+control.name, left, control.sourced, control.watched), makeSync(t, "H "+control.name, control.right, control.sourced, control.watched))
				if result.Equal != control.equal {
					t.Fatalf("equal=%t, want %t: %v", result.Equal, control.equal, result.Differences)
				}
				preexisting := false
				for _, binding := range result.Bindings {
					preexisting = preexisting || (binding.Kind == "preexisting-timestamp" && strings.HasSuffix(binding.Path, "$.created_at"))
				}
				if control.equal && !preexisting {
					t.Fatalf("the watched value bound without a preexisting-timestamp record: %v", result.Bindings)
				}
			})
		}
	})
	t.Run("payload-copy-of-a-row-a-later-event-reached", func(t *testing.T) {
		// The copied row reads unchanged, as a later event whose created_at is not past it leaves
		// it (events.Broker's greatest), so only its last_seq tells the later write apart.
		makeCopy := func(t *testing.T, role string, at time.Time, lastSeq json.Number) *r4Observation {
			obs := r4PreparedNewObservation(role)
			obs.Window = identifierTimeWindow{Start: leftTime, End: leftTime.Add(time.Minute)}
			stamp := at.Format(time.RFC3339Nano)
			r4PreparedObserveRow(obs, "events", "id=2", map[string]any{"type": "issue.created", "payload": map[string]any{"updated_at": stamp}})
			row := map[string]any{"key": "R4AT-1", "updated_at": stamp, "last_seq": lastSeq}
			sources, err := r4PreparedArchCopySources(r4PreparedSourceCatalog{"issues": {row}}, "issues", row, "last_seq", 1, map[string]string{"updated_at": "updated_at"})
			switch {
			case err == nil:
				r4PreparedRememberSource(obs, "table:events[id=2].payload.updated_at", sources["updated_at"])
			case lastSeq == "1":
				t.Fatalf("the copy of a row its own event's write left was refused: %v", err)
			}
			return obs
		}
		inside := leftTime.Add(time.Second)
		if result := compare(makeCopy(t, "B copy", inside, "1"), makeCopy(t, "H copy", inside.Add(time.Second), "1")); !result.Equal {
			t.Fatalf("a copy of the row its own event's write left did not bind: %v", result.Differences)
		}
		if result := compare(makeCopy(t, "B reached copy", inside, "1"), makeCopy(t, "H reached copy", inside.Add(time.Second), "2")); result.Equal {
			t.Fatal("a copy bound to a row a later event's write had reached")
		}
	})
}

type r4PreparedSource struct {
	Value  any
	Source string
	Clock  bool
	Parts  []r4PreparedClockPart
}

type r4PreparedClockPart struct {
	Needle string
	Source string
}

type r4PreparedSourceKey struct {
	Role  string
	Start time.Time
}

var r4PreparedSourceFacts sync.Map

func r4PreparedSourcesOf(obs *r4Observation) *sync.Map {
	key := r4PreparedSourceKey{obs.Role, obs.Window.Start}
	facts, _ := r4PreparedSourceFacts.LoadOrStore(key, &sync.Map{})
	return facts.(*sync.Map)
}

func r4PreparedRememberSource(obs *r4Observation, path string, source r4PreparedSource) {
	r4PreparedSourcesOf(obs).LoadOrStore(path, source)
}

func r4PreparedSourceAt(obs *r4Observation, path string) (r4PreparedSource, bool) {
	source, ok := r4PreparedSourcesOf(obs).Load(path)
	if !ok {
		return r4PreparedSource{}, false
	}
	return source.(r4PreparedSource), true
}

type r4PreparedSourceCatalog map[string][]map[string]any

var r4PreparedSourceTables = []string{
	"issues", "artifacts", "artifact_versions", "comments", "messages", "message_deliveries",
	"comment_deliveries", "broadcasts", "architecture_sources", "architecture_snapshots",
	"component_facts", "events", "request_keys", "delivery_settings", "github_read_attempts",
	"spec_check_run_reads", "route_roster",
}

func (catalog r4PreparedSourceCatalog) find(table string, selectors map[string]any) map[string]any {
	var found map[string]any
	for _, row := range catalog[table] {
		matches := len(selectors) != 0
		for key, value := range selectors {
			if !reflect.DeepEqual(row[key], value) {
				matches = false
				break
			}
		}
		if matches {
			if found != nil {
				return nil
			}
			found = row
		}
	}
	return found
}

func (catalog r4PreparedSourceCatalog) identity(table string, row map[string]any) string {
	var keys []string
	switch table {
	case "issues":
		keys = []string{"key"}
	case "artifacts":
		keys = []string{"issue_key", "project_key", "session_id", "name", "slug"}
	case "artifact_versions":
		parent := catalog.find("artifacts", map[string]any{"id": row["artifact_id"]})
		if parent == nil {
			return ""
		}
		return catalog.identity("artifacts", parent) + "/version=" + fmt.Sprint(row["number"])
	case "comments", "messages":
		keys = []string{"issue_key", "session_id", "body"}
	case "message_deliveries":
		parent := catalog.find("messages", map[string]any{"id": row["message_id"]})
		if parent == nil {
			return ""
		}
		return catalog.identity("messages", parent) + "/attempt=" + fmt.Sprint(row["attempt"])
	case "comment_deliveries":
		parent := catalog.find("comments", map[string]any{"id": row["comment_id"]})
		if parent == nil {
			return ""
		}
		return catalog.identity("comments", parent) + "/route=" + fmt.Sprint(row["route"])
	case "broadcasts":
		keys = []string{"body", "created_by"}
	case "architecture_sources":
		keys = []string{"project_key", "repo", "branch"}
	case "architecture_snapshots":
		keys = []string{"project_key", "commit"}
	case "component_facts":
		keys = []string{"project_key", "id"}
	case "events":
		keys = []string{"issue_key", "project_key", "type", "seq"}
		if strings.HasPrefix(fmt.Sprint(row["type"]), "architecture.") {
			payload, _ := row["payload"].(map[string]any)
			identity := map[string]any{"type": row["type"], "project_key": row["project_key"],
				"repo": payload["repo"], "branch": payload["branch"], "commit": payload["commit"]}
			matches := 0
			for _, candidate := range catalog[table] {
				other, _ := candidate["payload"].(map[string]any)
				if reflect.DeepEqual(candidate["type"], row["type"]) && reflect.DeepEqual(candidate["project_key"], row["project_key"]) &&
					reflect.DeepEqual(other["repo"], payload["repo"]) && reflect.DeepEqual(other["branch"], payload["branch"]) &&
					reflect.DeepEqual(other["commit"], payload["commit"]) {
					matches++
				}
			}
			if matches != 1 {
				return ""
			}
			raw, _ := json.Marshal(identity)
			return "events[architecture-source-sha256=" + sha256HexString(string(raw)) + "]"
		}
	case "request_keys":
		keys = []string{"login", "idempotency_key"}
	case "github_read_attempts":
		keys = []string{"read"}
	case "spec_check_run_reads":
		keys = []string{"repository", "run_id", "attempt"}
	case "delivery_settings", "route_roster":
		return table + "[singleton]"
	case "native_sessions":
		keys = []string{"session_id"}
	default:
		return ""
	}
	selector := map[string]any{}
	for _, key := range keys {
		if row[key] != nil {
			selector[key] = row[key]
		}
	}
	if len(selector) == 0 || catalog.find(table, selector) == nil {
		return ""
	}
	raw, _ := json.Marshal(selector)
	return table + "[selector-sha256=" + sha256HexString(string(raw)) + "]"
}

type r4PreparedResource struct {
	Table string
	Row   map[string]any
}

func (catalog r4PreparedSourceCatalog) resource(object map[string]any, parent r4PreparedResource) r4PreparedResource {
	table, selectors := "", map[string]any{}
	if claim, ok := object["claim"].(map[string]any); ok {
		at, _ := claim["at"].(string)
		for _, row := range catalog["issues"] {
			if reflect.DeepEqual(row["claimed_by"], claim["actor"]) && r4PreparedSameTime(row["claimed_at"], at) {
				return r4PreparedResource{"issues", row}
			}
		}
	}
	switch {
	case object["repo"] != nil && object["branch"] != nil:
		table, selectors = "architecture_sources", map[string]any{"repo": object["repo"], "branch": object["branch"]}
	case object["type"] != nil && object["payload"] != nil && object["id"] != nil:
		table, selectors = "events", map[string]any{"id": object["id"]}
	case object["session_id"] != nil && object["last_seen"] != nil:
		table, selectors = "native_sessions", map[string]any{"session_id": object["session_id"]}
	case object["repository"] != nil && object["run_id"] != nil && object["attempt"] != nil:
		table, selectors = "spec_check_run_reads", map[string]any{"repository": object["repository"], "run_id": object["run_id"], "attempt": object["attempt"]}
	default:
		resource := fieldRowObjectResource(object, fieldRowBindingResource{})
		table = resource.Table
		if table != "" && resource.Key != "" {
			selectors[resource.Key] = resource.Value
		}
	}
	if table == "delivery_settings" && len(catalog[table]) == 1 {
		return r4PreparedResource{table, catalog[table][0]}
	}
	if row := catalog.find(table, selectors); row != nil {
		return r4PreparedResource{table, row}
	}
	return parent
}

func r4PreparedSameTime(left, right any) bool {
	ls, lok := left.(string)
	rs, rok := right.(string)
	if !lok || !rok {
		return false
	}
	lt, le := time.Parse(time.RFC3339Nano, ls)
	rt, re := time.Parse(time.RFC3339Nano, rs)
	return le == nil && re == nil && lt.Equal(rt)
}

func (catalog r4PreparedSourceCatalog) scalar(key string, value any, resource r4PreparedResource) (r4PreparedSource, bool) {
	table, column, row := resource.Table, key, resource.Row
	switch key {
	case "event_ids", "event_id":
		table, column, row = "events", "id", catalog.find("events", map[string]any{"id": value})
	case "primary_artifact_id", "artifact_id", "verification_artifact_id", "plan_artifact_id", "check_artifact_id":
		table, column, row = "artifacts", "id", catalog.find("artifacts", map[string]any{"id": value})
	case "comment_id":
		table, column, row = "comments", "id", catalog.find("comments", map[string]any{"id": value})
	case "message_id":
		table, column, row = "messages", "id", catalog.find("messages", map[string]any{"id": value})
	case "broadcast_id":
		table, column, row = "broadcasts", "id", catalog.find("broadcasts", map[string]any{"id": value})
	case "made_at_value":
		if table == "component_facts" {
			column = "made_at"
		}
	case "changed_at_value":
		if table == "component_facts" {
			column = "changed_at"
		}
	case "at":
		if table == "issues" {
			column = "claimed_at"
		}
	}
	if row == nil {
		return r4PreparedSource{}, false
	}
	source := catalog.identity(table, row)
	if source == "" {
		return r4PreparedSource{}, false
	}
	actual := row[column]
	if key == "last_seen" && table == "native_sessions" && reflect.DeepEqual(actual, value) {
		return r4PreparedSource{Value: actual, Source: source + ".last_seen"}, true
	}
	if r4PreparedSameTime(actual, value) {
		return r4PreparedSource{Value: actual, Source: source + "." + column, Clock: true}, true
	}
	if column == "id" && reflect.DeepEqual(actual, value) {
		return r4PreparedSource{Value: actual, Source: source + ".id"}, true
	}
	return r4PreparedSource{}, false
}

func (catalog r4PreparedSourceCatalog) observe(obs *r4Observation, path, key string, value any, resource r4PreparedResource) {
	switch node := value.(type) {
	case map[string]any:
		resource = catalog.resource(node, resource)
		for member, child := range node {
			childResource := resource
			switch member {
			case "actor", "author", "created_by", "updated_by", "origin":
				childResource = r4PreparedResource{}
			case "freshness":
				if len(catalog["delivery_settings"]) == 1 {
					childResource = r4PreparedResource{"delivery_settings", catalog["delivery_settings"][0]}
				}
			}
			catalog.observe(obs, path+"."+member, member, child, childResource)
		}
	case []any:
		for index, child := range node {
			catalog.observe(obs, fmt.Sprintf("%s[%d]", path, index), key, child, resource)
		}
	default:
		if source, ok := catalog.scalar(key, value, resource); ok {
			r4PreparedRememberSource(obs, path, source)
		} else if source, ok := catalog.diagnostic(value, resource); ok {
			r4PreparedRememberSource(obs, path, source)
		}
	}
}

func r4PreparedObserveSources(t *testing.T, obs *r4Observation, stack *r4PreparedStack) {
	t.Helper()
	catalog := r4PreparedSourceCatalog{}
	for _, table := range r4PreparedSourceTables {
		var exists bool
		if err := stack.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			continue
		}
		rows, err := stack.Pool.Query(context.Background(), `select row_to_json(r)::text from `+table+` r`)
		if err != nil {
			t.Fatalf("%s source catalog %s: %v", stack.Role, table, err)
		}
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			value, err := decodeStrictJSON([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			catalog[table] = append(catalog[table], value.(map[string]any))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if stack.Listener != nil {
		answer := r4PreparedListenerRead(t, stack, "/v1/sessions")
		if answer.status != http.StatusOK {
			t.Fatalf("%s native session source status=%d", stack.Role, answer.status)
		}
		value, err := decodeStrictJSON(answer.body)
		if err != nil {
			t.Fatal(err)
		}
		var collect func(any)
		collect = func(value any) {
			switch node := value.(type) {
			case map[string]any:
				if node["session_id"] != nil && node["last_seen"] != nil {
					catalog["native_sessions"] = append(catalog["native_sessions"], node)
				} else {
					for _, child := range node {
						collect(child)
					}
				}
			case []any:
				for _, child := range node {
					collect(child)
				}
			}
		}
		collect(value)
	}
	for name, answer := range obs.Answers {
		if value, err := decodeStrictJSON(answer.Body); err == nil {
			catalog.observe(obs, "answer:"+name+":$", "", value, r4PreparedResource{})
		}
	}
	for table, rows := range obs.Tables {
		actualTable := table[strings.LastIndex(table, "|")+1:]
		for _, row := range rows {
			selectors := map[string]any{}
			for _, part := range strings.Split(row.Key, ",") {
				column, raw, ok := strings.Cut(part, "=")
				if !ok {
					continue
				}
				if value, present := row.Columns[column]; present {
					selectors[column] = value
				} else {
					selectors[column] = raw
				}
			}
			if (actualTable == "delivery_settings" || actualTable == "route_roster") && len(catalog[actualTable]) == 1 {
				selectors = map[string]any{"id": catalog[actualTable][0]["id"]}
			}
			resource := r4PreparedResource{actualTable, catalog.find(actualTable, selectors)}
			catalog.observe(obs, fmt.Sprintf("table:%s[%s]", table, row.Key), "", row.Columns, resource)
		}
	}
	for stream, entries := range obs.Logs {
		for index, entry := range entries {
			for attr, value := range entry.Attrs {
				path := fmt.Sprintf("log:%s[%d].%s", stream, index, attr)
				if source, ok := catalog.diagnostic(value, r4PreparedResource{}); ok {
					r4PreparedRememberSource(obs, path, source)
				}
			}
		}
	}
	key := r4PreparedSourceKey{obs.Role, obs.Window.Start}
	t.Cleanup(func() { r4PreparedSourceFacts.Delete(key) })
}

func r4PreparedBindSources(cfg *r4ComparisonConfig, left, right *r4Observation) error {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	if cfg.TableIDPaths == nil {
		cfg.TableIDPaths = map[string]string{}
	}
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	bind := func(path, rightPath string, lv, rv any, ids map[string]string, times map[string]identifierTimestampBinding, lStart, rStart, lOp, rOp time.Time) error {
		for _, permission := range cfg.TablePermissions {
			if permission.Location.canonicalPath() == path {
				return nil
			}
		}
		for name, answerCfg := range cfg.AnswerConfigs {
			for _, permission := range answerCfg.R4Permissions {
				if path == "answer:"+name+":"+permission.Path {
					return nil
				}
			}
		}
		ls, lok := r4PreparedSourceAt(left, path)
		rs, rok := r4PreparedSourceAt(right, rightPath)
		if lok != rok {
			return fmt.Errorf("%s lacks one side's source evidence", path)
		}
		if !lok || !rok {
			return nil
		}
		if ls.Source != rs.Source || ls.Clock != rs.Clock {
			return fmt.Errorf("%s does not refer to corresponding source resources", path)
		}
		if len(ls.Parts) != 0 || len(rs.Parts) != 0 {
			if !reflect.DeepEqual(ls.Value, lv) || !reflect.DeepEqual(rs.Value, rv) {
				return fmt.Errorf("%s diagnostic changed after its source capture", path)
			}
			want, ok := lv.(string)
			if !ok || len(ls.Parts) != len(rs.Parts) {
				return fmt.Errorf("%s has incompatible diagnostic source slots", path)
			}
			for index := range cfg.Permitted {
				permission := cfg.Permitted[index]
				if permission.Location.canonicalPath() != path {
					continue
				}
				var err error
				want, err = computeR4Expected(permission, want)
				if err != nil {
					return fmt.Errorf("%s source transform: %w", path, err)
				}
				cfg.Permitted = append(cfg.Permitted[:index:index], cfg.Permitted[index+1:]...)
				break
			}
			for index, part := range ls.Parts {
				other := rs.Parts[index]
				if part.Source != other.Source || strings.Count(want, part.Needle) != 1 {
					return fmt.Errorf("%s diagnostic source slot is ambiguous", path)
				}
				want = strings.Replace(want, part.Needle, other.Needle, 1)
			}
			if want != rv {
				return fmt.Errorf("%s differs outside its exact source-clock and declared text transformation", path)
			}
			lid, _ := lv.(string)
			rid, _ := rv.(string)
			ids[path] = ls.Source
			return cfg.IDBinder.BindPair(lid, rid, ls.Source)
		}
		if ls.Clock {
			if !r4PreparedSameTime(ls.Value, lv) || !r4PreparedSameTime(rs.Value, rv) {
				return fmt.Errorf("%s timestamp differs from its source column", path)
			}
			lt, _ := time.Parse(time.RFC3339Nano, ls.Value.(string))
			rt, _ := time.Parse(time.RFC3339Nano, rs.Value.(string))
			lWritten, err := r4PreparedWrittenBefore(left, ls, lt, lOp)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			rWritten, err := r4PreparedWrittenBefore(right, rs, rt, rOp)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			times[path] = identifierTimestampBinding{SourceColumn: ls.Source, LeftExpected: lt, RightExpected: rt,
				Preexisting: lt.Before(lStart) || rt.Before(rStart) || (lWritten && rWritten)}
			return nil
		}
		if !reflect.DeepEqual(ls.Value, lv) || !reflect.DeepEqual(rs.Value, rv) {
			return fmt.Errorf("%s identity differs from its source column", path)
		}
		lid, lok := jsonScalarString(lv)
		rid, rok := jsonScalarString(rv)
		if !lok || !rok {
			return fmt.Errorf("%s source identity is not scalar", path)
		}
		ids[path] = ls.Source
		return cfg.IDBinder.BindPair(lid, rid, ls.Source)
	}
	var walk func(string, string, any, any, map[string]string, map[string]identifierTimestampBinding, time.Time, time.Time, time.Time, time.Time) error
	walk = func(path, rightPath string, lv, rv any, ids map[string]string, times map[string]identifierTimestampBinding, lStart, rStart, lOp, rOp time.Time) error {
		switch node := lv.(type) {
		case map[string]any:
			other, ok := rv.(map[string]any)
			if !ok {
				return nil
			}
			for key, value := range node {
				if err := walk(path+"."+key, rightPath+"."+key, value, other[key], ids, times, lStart, rStart, lOp, rOp); err != nil {
					return err
				}
			}
		case []any:
			other, ok := rv.([]any)
			if !ok || len(node) != len(other) {
				return nil
			}
			for index := range node {
				suffix := "[" + strconv.Itoa(index) + "]"
				if err := walk(path+suffix, rightPath+suffix, node[index], other[index], ids, times, lStart, rStart, lOp, rOp); err != nil {
					return err
				}
			}
		default:
			return bind(path, rightPath, lv, rv, ids, times, lStart, rStart, lOp, rOp)
		}
		return nil
	}
	for name, answer := range left.Answers {
		other, ok := right.Answers[name]
		if !ok {
			continue
		}
		lv, le := decodeStrictJSON(answer.Body)
		rv, re := decodeStrictJSON(other.Body)
		if le != nil || re != nil {
			continue
		}
		answerCfg := cfg.AnswerConfigs[name]
		if answerCfg.IDPaths == nil {
			answerCfg.IDPaths = map[string]string{}
		}
		if answerCfg.TimestampPaths == nil {
			answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		ids, times := map[string]string{}, map[string]identifierTimestampBinding{}
		prefix := "answer:" + name + ":"
		// A read stores nothing, so a stored timestamp it returns was written before the read began.
		lStart, rStart := left.Window.Start, right.Window.Start
		if reads := func(method string) bool { return method == http.MethodGet || method == http.MethodHead }; reads(answer.Method) && reads(other.Method) &&
			!answer.Window.Start.IsZero() && !other.Window.Start.IsZero() {
			lStart, rStart = answer.Window.Start, other.Window.Start
		}
		if err := walk(prefix+"$", prefix+"$", lv, rv, ids, times, lStart, rStart, answer.Window.Start, other.Window.Start); err != nil {
			return err
		}
		for path, source := range ids {
			answerCfg.IDPaths[strings.TrimPrefix(path, prefix)] = source
		}
		for path, source := range times {
			answerCfg.TimestampPaths[strings.TrimPrefix(path, prefix)] = source
		}
		cfg.AnswerConfigs[name] = answerCfg
	}
	for table, rows := range left.Tables {
		others := right.Tables[table]
		for _, row := range rows {
			root := fmt.Sprintf("table:%s[%s]", table, row.Key)
			var other *r4TableRow
			for index := range others {
				if others[index].Key == row.Key {
					other = &others[index]
					break
				}
			}
			if other == nil {
				for index := range others {
					candidate := &others[index]
					matches := false
					for key, value := range row.Columns {
						ls, lok := r4PreparedSourceAt(left, root+"."+key)
						rs, rok := r4PreparedSourceAt(right, fmt.Sprintf("table:%s[%s].%s", table, candidate.Key, key))
						if key == "id" && lok && rok && ls.Source == rs.Source && reflect.DeepEqual(ls.Value, value) {
							matches = true
						}
						if key == "event" {
							if event, ok := value.(map[string]any); ok {
								ls, lok := r4PreparedSourceAt(left, root+".event.id")
								rs, rok := r4PreparedSourceAt(right, fmt.Sprintf("table:%s[%s].event.id", table, candidate.Key))
								if lok && rok && ls.Source == rs.Source && reflect.DeepEqual(ls.Value, event["id"]) {
									matches = true
								}
							}
						}
					}
					if matches {
						if other != nil {
							return fmt.Errorf("%s has ambiguous source rows", root)
						}
						other = candidate
					}
				}
			}
			if other == nil {
				continue
			}
			rightRoot := fmt.Sprintf("table:%s[%s]", table, other.Key)
			if err := walk(root, rightRoot, row.Columns, other.Columns, cfg.TableIDPaths, cfg.TableTimestamps, left.Window.Start, right.Window.Start, left.Window.Start, right.Window.Start); err != nil {
				return err
			}
		}
	}
	if cfg.LogIDAttrs == nil {
		cfg.LogIDAttrs = map[string]string{}
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	if cfg.LogTimestampAttrs == nil {
		cfg.LogTimestampAttrs = map[string]identifierTimestampBinding{}
	}
	for stream, entries := range left.Logs {
		others := right.Logs[stream]
		// No stored column holds a log line's time, so it binds to the window the case observed.
		if _, declared := cfg.LogTimestampAttrs[stream+".time"]; !declared {
			cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{}
		}
		bound := map[string]int{}
		for index := range min(len(entries), len(others)) {
			for attr, value := range entries[index].Attrs {
				if attr == "time" {
					continue
				}
				path := fmt.Sprintf("log:%s[%d].%s", stream, index, attr)
				ids := map[string]string{}
				if err := bind(path, path, value, others[index].Attrs[attr], ids, map[string]identifierTimestampBinding{}, left.Window.Start, right.Window.Start, left.Window.Start, right.Window.Start); err != nil {
					return err
				}
				if source, ok := ids[path]; ok {
					cfg.LogIDAttrs[stream+"."+attr] = source
					bound[attr]++
				}
			}
		}
		for attr, count := range bound {
			if count != min(len(entries), len(others)) {
				return fmt.Errorf("log:%s.%s mixes source-bound and unbound lines", stream, attr)
			}
		}
	}
	return nil
}

func (catalog r4PreparedSourceCatalog) diagnostic(value any, resource r4PreparedResource) (r4PreparedSource, bool) {
	text, ok := value.(string)
	if !ok {
		return r4PreparedSource{}, false
	}
	var parts []r4PreparedClockPart
	if resource.Table == "issues" && resource.Row != nil {
		if raw, ok := resource.Row["claimed_at"].(string); ok {
			at, err := time.Parse(time.RFC3339Nano, raw)
			if err == nil {
				needle := " claimed this issue at " + at.UTC().Format(time.RFC3339)
				if strings.Count(text, needle) == 1 {
					parts = append(parts, r4PreparedClockPart{needle, catalog.identity("issues", resource.Row) + ".claimed_at/RFC3339"})
				}
			}
		}
	}
	if len(parts) == 0 {
		return r4PreparedSource{}, false
	}
	for index := 1; index < len(parts); index++ {
		for at := index; at > 0 && parts[at].Source < parts[at-1].Source; at-- {
			parts[at], parts[at-1] = parts[at-1], parts[at]
		}
	}
	sources := make([]string, len(parts))
	for index, part := range parts {
		sources[index] = part.Source
	}
	return r4PreparedSource{Value: value, Source: "generated-value-binding/" + strings.Join(sources, "+"), Parts: parts}, true
}

func r4PreparedBindProjectedAnswer(cfg *r4ComparisonConfig, left, right *r4Observation, answerName, memberPath string, value any) error {
	projection := *right
	projection.Role = right.Role + "|projection:" + memberPath
	defer r4PreparedSourceFacts.Delete(r4PreparedSourceKey{projection.Role, projection.Window.Start})
	projection.Answers = map[string]identifierObservedAnswer{}
	answer := right.Answers[answerName]
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	answer.Body = body
	projection.Answers[answerName] = answer
	prefix := "answer:" + answerName + ":" + memberPath
	r4PreparedSourcesOf(right).Range(func(key, value any) bool {
		path := key.(string)
		if suffix, ok := strings.CutPrefix(path, prefix); ok {
			r4PreparedRememberSource(&projection, "answer:"+answerName+":$"+suffix, value.(r4PreparedSource))
		}
		return true
	})
	leftProjection := *left
	leftProjection.Answers = map[string]identifierObservedAnswer{answerName: left.Answers[answerName]}
	return r4PreparedBindSources(cfg, &leftProjection, &projection)
}

// r4PreparedWrite is a stored timestamp a case watched one of its own operations write: the
// operation, the window the case observed it over, and the value its column held once the
// operation returned.
type r4PreparedWrite struct {
	Operation string
	Window    identifierTimeWindow
	Value     string
}

var r4PreparedWriteFacts sync.Map

// r4PreparedRememberWrite records that write put its value into the stored column source names,
// as r4PreparedSource.Source names a column.
func r4PreparedRememberWrite(t *testing.T, obs *r4Observation, source string, write r4PreparedWrite) {
	key := r4PreparedSourceKey{obs.Role, obs.Window.Start}
	facts, _ := r4PreparedWriteFacts.LoadOrStore(key, &sync.Map{})
	prior, _ := facts.(*sync.Map).Load(source)
	writes, _ := prior.([]r4PreparedWrite)
	facts.(*sync.Map).Store(source, append(append([]r4PreparedWrite(nil), writes...), write))
	t.Cleanup(func() { r4PreparedWriteFacts.Delete(key) })
}

// r4PreparedWriteOf is the latest watched write that put source's value into its column.
func r4PreparedWriteOf(obs *r4Observation, source r4PreparedSource) (r4PreparedWrite, bool) {
	facts, ok := r4PreparedWriteFacts.Load(r4PreparedSourceKey{obs.Role, obs.Window.Start})
	if !ok {
		return r4PreparedWrite{}, false
	}
	stored, _ := facts.(*sync.Map).Load(source.Source)
	writes, _ := stored.([]r4PreparedWrite)
	for index := len(writes) - 1; index >= 0; index-- {
		if r4PreparedSameTime(writes[index].Value, source.Value) {
			return writes[index], true
		}
	}
	return r4PreparedWrite{}, false
}

// r4PreparedWrittenBefore reports whether the watched write of source's value, at, ended before
// op, the start of the operation whose bytes hold the value, which then found it stored. A watched
// write whose window does not hold at did not generate it, and is refused.
func r4PreparedWrittenBefore(obs *r4Observation, source r4PreparedSource, at, op time.Time) (bool, error) {
	write, ok := r4PreparedWriteOf(obs, source)
	if !ok {
		return false, nil
	}
	if write.Window.Start.IsZero() || write.Window.End.IsZero() || !write.Window.contains(at) {
		return false, fmt.Errorf("%s holds a value outside the window of %s, which wrote it", source.Source, write.Operation)
	}
	return !op.IsZero() && write.Window.End.Before(op), nil
}
