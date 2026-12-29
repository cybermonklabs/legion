//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var createProofBindings = map[string][]map[string]string{
	"agent_read_tokens": {{"id": "answer:id"}},
	"agent_tokens":      {{"id": "answer:id"}},
	"architecture_snapshots": {
		{"project_key": "path:key", "commit": "answer:last_commit"},
		{"project_key": "path:key", "commit": "answer:items.*.last_commit"},
		{"project_key": "path:key", "commit": "answer:value.*.last_commit"},
	},
	"architecture_sources": {{"project_key": "path:key", "repo": "answer:repo"}},
	"artifact_reviews": {
		{"id": "answer:id", "artifact_id": "path:id", "version": "answer:version"},
		{"id": "answer:reviews.*.id", "artifact_id": "answer:reviews.*.artifact_id", "version": "body:spec_version"},
		{"ask_id": "path:id", "artifact_id": "answer:approval.documents.*.artifact_id", "version": "answer:approval.documents.*.version"},
	},
	"artifact_versions": {
		{"artifact_id": "answer:artifact.id", "number": "answer:version.number"},
		{"artifact_id": "answer:primary_artifact_id", "number": "=1"},
		{"artifact_id": "path:id", "number": "answer:version.number"},
		{"artifact_id": "path:id", "number": "answer:number"},
		{"artifact_id": "answer:anchor.artifact_id", "accepted_from": "path:id"},
		{"artifact_id": "event artifact.version:artifact_id", "number": "event artifact.version:version.number"},
	},
	"artifacts":     {{"id": "answer:artifact.id", "slug": "answer:artifact.slug"}, {"id": "answer:primary_artifact_id", "issue_key": "answer:key"}},
	"ask_followers": {{"ask_id": "path:id", "session_id": "path:session_id"}},
	"ask_rewrites":  {{"ask_id": "path:id"}},
	"asks": {
		{"id": "answer:id"},
		{"id": "answer:ask.id"},
		{"id": "event ask.opened:id", "block_artifact_id": "event ask.opened:block_artifact.id", "block_id": "event ask.opened:block_id"},
	},
	"broadcasts":                  {{"id": "answer:id"}},
	"broker.launcher_credentials": {{"record_id": "path:id", "credential_id": "answer:credential_id"}, {"record_id": "path:id", "credential_id": "answer:decided.credential_id"}},
	"check_result_retractions":    {{"result_id": "path:id"}},
	"check_result_supersessions":  {{"later_result_id": "path:id", "earlier_result_id": "body:supersedes"}},
	"check_results":               {{"id": "answer:result.id", "check_issue_key": "path:key", "check_block_id": "body:check"}},
	"comment_deliveries":          {{"comment_id": "path:id", "target": "event comment.delivery:target", "attempt": "event comment.delivery:attempt"}},
	"comment_mentions":            {{"comment_id": "path:id", "target": "event comment.delivery:target"}},
	"comments":                    {{"id": "answer:id"}, {"id": "event comment.created:id", "issue_key": "event comment.created:issue_key"}},
	"components":                  {{"project_key": "path:key", "snapshot_id": "created architecture_snapshots:id"}},
	"core_outage_effects":         {{"project": "path:key", "item": "body:item", "effect": "body:effect"}},
	"core_outage_items":           {{"project": "path:key", "item": "body:item", "dispatch_issue": "answer:issue"}},
	"decision_keeps":              {{"artifact_id": "event decision.kept:artifact_id", "block_id": "path:block_id", "kept_by": "=alice"}},
	"definitions":                 {{"id": "answer:id", "ask_id": "body:ask_id"}},
	"delivery_intents":            {{"post_id": "path:id", "event_id": "event comment.edited:#id", "target": "created comment_mentions:target"}},
	"deploys":                     {{"id": "answer:id"}, {"id": "answer:deploy.id"}},
	"doc_updates": {
		{"artifact_id": "path:id", "version": "answer:head"},
		{"artifact_id": "answer:anchor.artifact_id", "version": "next:"},
		{"artifact_id": "event artifact.version:artifact_id", "version": "next:"},
		{"artifact_id": "event suggestion.rejected:anchor.artifact_id", "version": "next:"},
	},
	"event_write_ids": {{"issue_key": "path:key", "write_id": "event issue.updated:write_id", "event_id": "event issue.updated:#id"}, {"issue_key": "path:key", "write_id": "event issue.closed:write_id", "event_id": "event issue.closed:#id"}},
	"events": {
		{"id": "answer:write_recipients.event_ids.*", "issue_key": "path:key"},
		{"id": "answer:write_recipients.event_ids.*", "artifact_id": "path:id"},
	},
	"going_requests":             {{"id": "answer:id"}},
	"going_run_steps":            {{"run_id": "path:id", "kind": "=person"}},
	"going_runs":                 {{"id": "answer:id"}},
	"handoffs":                   {{"id": "answer:id", "issue_key": "path:key"}, {"id": "answer:handoff_id", "issue_key": "path:key"}},
	"issue_links":                {{"issue_key": "path:key", "kind": "=blocked_by", "target_key": "body:needs_add.*"}},
	"issue_role_holders":         {{"issue_key": "path:key", "role": "answer:holders.*.role", "session": "answer:holders.*.session"}},
	"issue_role_session_holders": {{"issue_key": "path:key", "role": "answer:holders.*.role", "session": "answer:holders.*.session"}},
	"issues":                     {{"key": "answer:key"}, {"key": "answer:issue"}},
	"message_deliveries":         {{"message_id": "path:id", "attempt": "answer:attempt"}},
	"messages":                   {{"id": "answer:id"}, {"id": "answer:recipients.*.message.id", "broadcast_id": "answer:id"}},
	"post_body_history":          {{"comment_id": "path:id", "body": "prior:body"}, {"message_id": "path:id", "body": "prior:body"}},
	"priority_nodes":             {{"id": "answer:id"}},
	"project_access":             {{"project_key": "path:key", "principal": "path:email", "principal_kind": "=person"}},
	"projects":                   {{"key": "answer:key"}},
	"push_subscriptions":         {{"endpoint": "body:endpoint", "endpoint_id": "answer:id"}},
	"search_opened_hits":         {{"search_id": "path:id", "kind": "body:kind", "item_id": "body:id", "rank": "body:rank"}},
	"spec_check_results":         {{"id": "answer:id", "project_key": "path:key"}},
	"workflow_nodes": {
		{"kind": "=step", "id": "path:id"},
		{"kind": "=plan", "id": "path:id"},
		{"kind": "=plan", "id": "answer:plan_id"},
		{"kind": "=attestation", "id": "derived:attestation"},
		{"kind": "=pull_request_attestation", "id": "derived:attestation"},
		{"kind": "=attestation_run", "id": "derived:attestation_run"},
	},
	"workflow_people_waits": {{"issue_key": "path:key", "id": "path:id", "ask_id": "body:ask_id"}},
	"workflow_run_launches": {{"issue_key": "path:key", "run_id": "answer:run", "launch": "body:attempt.launches.*.number", "session": "body:attempt.launches.*.session"}},
	"workflow_run_reports":  {{"id": "answer:id", "run_id": "path:run", "launch": "body:launch"}},
	"workflow_task_attempts": {
		{"issue_key": "path:key", "id": "body:attempts.*.id", "plan_id": "answer:plan_id"},
		{"issue_key": "path:key", "id": "answer:run", "plan_id": "body:plan_id"},
	},
	"workflow_task_import_continuations": {{"issue_key": "path:key", "run_id": "answer:run"}},
	"workflow_task_imports":              {{"issue_key": "path:key", "import_id": "answer:import_id", "plan_id": "answer:plan_id"}},
	"workflow_task_waits":                {{"issue_key": "path:key", "id": "path:id", "attempt": "body:task_wait.attempt", "launch": "body:task_wait.launch"}},
}

type createProofWrite struct {
	path         map[string]string
	body, answer any
	derived      map[string]string
	prior        createProofPrior
	created      []createProofRow
	events       []createProofEvent
}

type createProofPrior struct {
	body  string
	heads map[string]int
}

func createProofReadPrior(t *testing.T, database *store.Store, request tourRequest, rows []createProofRow) createProofPrior {
	t.Helper()
	prior := createProofPrior{heads: map[string]int{}}
	for _, row := range rows {
		if row.Table == "doc_updates" {
			artifact := createProofText(row.Body["artifact_id"])
			prior.heads[artifact] = max(prior.heads[artifact], int(row.Body["version"].(float64)))
		}
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select body from comments where id::text = $1), (select body from messages where id::text = $1), '')`,
		request.Path["id"]).Scan(&prior.body); err != nil {
		t.Fatal(err)
	}
	return prior
}

func createProofReadWrite(t *testing.T, request tourRequest, answer []byte, prior createProofPrior, created []createProofRow, committed []createProofEvent) createProofWrite {
	t.Helper()
	write := createProofWrite{path: request.Path, prior: prior, created: created, events: committed, derived: map[string]string{}}
	body, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &write.body); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(answer, &write.answer); err != nil {
		t.Fatal(err)
	}
	if request.Path["attester"] != "" {
		var record model.AttestationRecord
		if err := json.Unmarshal(answer, &record); err != nil {
			t.Fatal(err)
		}
		var pull *workflowstore.StepPullRequest
		if record.Repo != nil && record.PullRequest != nil {
			pull = &workflowstore.StepPullRequest{Repo: *record.Repo, Number: *record.PullRequest}
		}
		id := workflowstore.AttestationID(record.Issue, record.Generation, record.Task, record.Attester, record.Place, record.TaskBlockID, record.AttesterBlockID, pull)
		write.derived["attestation"] = id
		write.derived["attestation_run"] = fmt.Sprintf("%s/%d/%d", id, record.Attempt, record.Entry)
	}
	return write
}

func (write createProofWrite) bind(t *testing.T, row createProofRow) map[string]string {
	t.Helper()
	if row.Table == "graph_nodes" {
		return write.bindNode(t, row)
	}
	events := append([]createProofEvent{{}}, write.events...)
	elements := max(createProofLongest(write.answer), createProofLongest(write.body), 1)
	for _, rule := range createProofBindings[row.Table] {
		for _, event := range events {
			for element := range elements {
				if write.matches(row, rule, event, strconv.Itoa(element)) {
					return rule
				}
			}
		}
	}
	return nil
}

func (write createProofWrite) matches(row createProofRow, rule map[string]string, event createProofEvent, element string) bool {
	for column, source := range rule {
		stored := row.Body[column]
		if stored == nil || !slices.Contains(write.values(row, source, event, element), createProofText(stored)) {
			return false
		}
	}
	return true
}

func (write createProofWrite) values(row createProofRow, source string, event createProofEvent, element string) []string {
	if literal, ok := strings.CutPrefix(source, "="); ok {
		return []string{literal}
	}
	kind, path, _ := strings.Cut(source, ":")
	path = strings.ReplaceAll(path, "*", element)
	member := func(document any) []string {
		if value, present := createProofJSONPath(document, path); present && value != nil {
			return []string{createProofText(value)}
		}
		return nil
	}
	switch kind {
	case "path":
		return []string{write.path[path]}
	case "body":
		return member(write.body)
	case "answer":
		return member(write.answer)
	case "derived":
		return []string{write.derived[path]}
	case "prior":
		return []string{write.prior.body}
	case "next":
		artifact := createProofText(row.Body["artifact_id"])
		var versions []string
		for _, other := range write.created {
			if other.Table == row.Table && createProofText(other.Body["artifact_id"]) == artifact {
				versions = append(versions, strconv.Itoa(write.prior.heads[artifact]+len(versions)+1))
			}
		}
		return versions
	}
	if table, ok := strings.CutPrefix(kind, "created "); ok {
		var values []string
		for _, other := range write.created {
			if other.Table == table && other.Body[path] != nil {
				values = append(values, createProofText(other.Body[path]))
			}
		}
		return values
	}
	if event.Type == "" || kind != "event "+event.Type {
		return nil
	}
	if path == "#id" {
		return []string{strconv.FormatInt(event.ID, 10)}
	}
	var payload any
	if json.Unmarshal(event.Payload, &payload) != nil {
		return nil
	}
	return member(payload)
}

func createProofLongest(value any) int {
	longest := 0
	switch item := value.(type) {
	case []any:
		longest = len(item)
		for _, child := range item {
			longest = max(longest, createProofLongest(child))
		}
	case map[string]any:
		for child := range maps.Values(item) {
			longest = max(longest, createProofLongest(child))
		}
	}
	return longest
}

func (write createProofWrite) bindNode(t *testing.T, row createProofRow) map[string]string {
	t.Helper()
	kind, id := createProofText(row.Body["kind"]), createProofText(row.Body["id"])
	if kind != graphstore.KindPerson && kind != graphstore.KindSession {
		if createProofAddresses(write.answer, kind, id) {
			return map[string]string{"kind": "answer address", "id": "answer address"}
		}
		return nil
	}
	for _, item := range write.created {
		if item.Table != "graph_nodes" || !createProofAddresses(write.answer, createProofText(item.Body["kind"]), createProofText(item.Body["id"])) {
			continue
		}
		var actor model.Actor
		raw, err := json.Marshal(item.Body["made_by"])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &actor); err != nil {
			t.Fatal(err)
		}
		if authorKind, authorID, ok := graphstore.AuthorOf(actor); ok && authorKind == kind && authorID == id {
			return map[string]string{"kind": "created graph_nodes:made_by", "id": "created graph_nodes:made_by"}
		}
	}
	return nil
}

func createProofAddresses(value any, kind, id string) bool {
	switch item := value.(type) {
	case []any:
		return slices.ContainsFunc(item, func(child any) bool { return createProofAddresses(child, kind, id) })
	case map[string]any:
		for child := range maps.Values(item) {
			if createProofAddresses(child, kind, id) {
				return true
			}
		}
	case string:
		ref, parsed := text.ParseRef(item, text.Origins{})
		return parsed && ref.Kind == kind && text.TargetID(ref) == id
	}
	return false
}
