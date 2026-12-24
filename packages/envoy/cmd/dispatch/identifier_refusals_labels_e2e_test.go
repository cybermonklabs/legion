//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func init() {
	registerIdentifierWritingBuilder(
		"issue-labels-create-v1",
		identifierEntryKey{
			Method:  http.MethodPost,
			Pattern: "/api/v1/issues",
			Field:   "labels[]",
			Branch:  "default",
		},
		[]string{"leading", "interior", "trailing", "only", "ordinary", "lf", "crlf"},
		buildIssueLabelsCreateV1,
	)
}

var identifierIssueCreateTables = []string{
	"artifact_version_counts", "artifact_version_forms", "artifact_versions", "artifacts", "doc_updates", "document_block_versions", "document_indexed_versions",
	"document_search", "embeddings", "issue_resolved", "issue_sessions", "projects",
	"question_document_revisions", "question_owner_revisions", "question_version_revisions",
	"reference_excerpt_freshness", "refs_grammar_owed", "related_checks", "search_coverage_issues",
	"search_items", "search_term_queue", "search_term_stats", "search_term_totals",
	"search_text_versions",
}

var (
	identifierSessionIssueWrites      = []string{"issue_sessions"}
	identifierProjectEventWrites      = []string{"projects"}
	identifierDocumentEventWrites     = []string{"artifacts"}
	identifierSearchIndexWrites       = []string{"search_items_queue", "search_items"}
	identifierTermQueueWrites         = []string{"search_term_queue"}
	identifierKeywordFillWrites       = []string{"search_text_versions"}
	identifierIssueVersionWrites      = []string{"search_text_versions_spec"}
	identifierDisplayTreeWrites       = []string{"text_trees"}
	identifierCommentBlockWrites      = []string{"comment_blocks", "comment_block_texts", "comment_block_state"}
	identifierAskBlockWrites          = []string{"ask_blocks", "ask_block_texts", "ask_block_state"}
	identifierMessageBlockWrites      = []string{"message_blocks", "message_block_state"}
	identifierCommentListWrites       = []string{"comment_watermarks", "comment_list_marks"}
	identifierItemWindowWrites        = []string{"embedding_window_states"}
	identifierOwnerRepairWrites       = []string{"meaning_vectors_owner_repairs"}
	identifierAskFollowerWrites       = []string{"ask_followers"}
	identifierVersionQuestionWrites   = []string{"question_document_revisions", "question_version_revisions"}
	identifierDocumentVersionWrites   = []string{"document_block_versions", "document_indexed_versions", "document_search", "reference_excerpt_freshness", "refs_grammar_owed"}
	identifierVersionCountWrites      = []string{"artifact_version_counts"}
	identifierVersionFormWrites       = []string{"artifact_version_forms"}
	identifierDocumentBlockWrites     = []string{"document_blocks", "document_block_texts"}
	identifierDocumentAppendWrites    = []string{"doc_updates", "doc_compaction_owed"}
	identifierEditNoticeWrites        = []string{"document_edit_notices"}
	identifierRelatedCheckWrites      = []string{"related_checks", "search_term_stats", "search_term_totals"}
	identifierDeliveryChangeWrites    = []string{"delivery_changes"}
	identifierThreadReadWrites        = []string{"user_threads"}
	identifierIssueTextWrites         = []string{"embeddings", "search_coverage_issues"}
	identifierTaskProgressWrites      = []string{"issue_task_progress_rules"}
	identifierDesignGateWrites        = []string{"design_gate_changes", "design_gate_publications"}
	identifierUnrenderedVersionWrites = []string{"reference_excerpt_owed", "refs_forms_owed"}
)

var (
	identifierCommentWrite = [][]string{identifierCommentBlockWrites, identifierCommentListWrites, identifierSessionIssueWrites,
		identifierSearchIndexWrites, identifierTermQueueWrites, identifierKeywordFillWrites, identifierDisplayTreeWrites}
	identifierCommentDelete = [][]string{identifierCommentBlockWrites, identifierCommentListWrites, identifierItemWindowWrites,
		identifierOwnerRepairWrites, identifierSessionIssueWrites, identifierSearchIndexWrites, identifierTermQueueWrites, identifierKeywordFillWrites}
	identifierAskWrite = [][]string{identifierAskBlockWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierDisplayTreeWrites}
	identifierMessageWrite = [][]string{identifierMessageBlockWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierDisplayTreeWrites}
	identifierDirectMessageWrite = [][]string{identifierMessageBlockWrites, identifierTermQueueWrites, identifierDisplayTreeWrites}
	identifierMessageDelete      = [][]string{identifierMessageBlockWrites, identifierItemWindowWrites, identifierOwnerRepairWrites, identifierSessionIssueWrites,
		identifierSearchIndexWrites, identifierTermQueueWrites, identifierKeywordFillWrites}
	identifierDocumentVersion = [][]string{identifierDocumentVersionWrites, identifierVersionQuestionWrites, identifierVersionCountWrites,
		identifierVersionFormWrites, identifierSearchIndexWrites, identifierTermQueueWrites}
	identifierDocumentText = append(slices.Clone(identifierDocumentVersion),
		identifierDocumentBlockWrites, identifierDocumentAppendWrites, identifierDisplayTreeWrites)
	identifierSuggestionSettleWrites = append(slices.Clone(identifierDocumentVersion),
		identifierDocumentBlockWrites, identifierEditNoticeWrites, identifierCommentListWrites, identifierSessionIssueWrites, identifierDisplayTreeWrites,
		identifierIssueTextWrites, identifierTaskProgressWrites, identifierKeywordFillWrites, identifierIssueVersionWrites)
)

var identifierRouteWriteTables = map[string][][]string{
	"POST /api/v1/issues": {identifierIssueCreateTables, identifierTaskProgressWrites},
	"POST /api/v2/issues": {identifierIssueCreateTables, identifierTaskProgressWrites},
	"PATCH /api/v1/issues/{key}": {identifierIssueTextWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierIssueVersionWrites},
	"PATCH /api/v2/issues/{key}": {identifierIssueTextWrites, identifierSessionIssueWrites, identifierSearchIndexWrites,
		identifierTermQueueWrites, identifierKeywordFillWrites, identifierIssueVersionWrites, identifierDesignGateWrites},

	"POST /api/v1/issues/{key}/claim":                       {identifierSessionIssueWrites},
	"DELETE /api/v1/issues/{key}/claim":                     {identifierSessionIssueWrites},
	"PUT /api/v2/issues/{key}/claim":                        {identifierSessionIssueWrites},
	"DELETE /api/v2/issues/{key}/claim":                     {identifierSessionIssueWrites},
	"POST /api/v1/issues/{key}/status-change":               {identifierSessionIssueWrites},
	"POST /api/v1/issues/{key}/handoffs/{phase}":            {identifierSessionIssueWrites},
	"POST /api/v2/issues/{key}/handoffs":                    {identifierSessionIssueWrites},
	"POST /api/v1/results/{id}/retract":                     {identifierSessionIssueWrites},
	"PUT /api/v2/results/{id}/state":                        {identifierSessionIssueWrites},
	"POST /api/v1/artifacts/{id}/plan-reviews":              {identifierSessionIssueWrites},
	"POST /api/v2/artifacts/{id}/plan-reviews":              {identifierSessionIssueWrites},
	"POST /api/v1/messages/{id}/deliveries":                 {identifierSessionIssueWrites},
	"PUT /api/v1/asks/{id}/followers/{session_id}":          {identifierSessionIssueWrites},
	"DELETE /api/v1/asks/{id}/followers/{session_id}":       {identifierSessionIssueWrites},
	"PUT /api/v2/asks/{id}/followers/{session_id}":          {identifierSessionIssueWrites},
	"DELETE /api/v2/asks/{id}/followers/{session_id}":       {identifierSessionIssueWrites},
	"PUT /api/v1/comments/{id}/followers/{session_id}":      {identifierSessionIssueWrites},
	"DELETE /api/v1/comments/{id}/followers/{session_id}":   {identifierSessionIssueWrites},
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}":  {identifierSessionIssueWrites},
	"DELETE /api/v2/issues/{key}/subscribers/{session_id}":  {identifierSessionIssueWrites},
	"POST /api/v1/issues/{key}/results":                     {identifierSessionIssueWrites, identifierDisplayTreeWrites},
	"POST /api/v1/issues/{key}/constraints":                 {identifierDisplayTreeWrites},
	"POST /api/v1/issues/{key}/nodes/{id}/findings":         {identifierDisplayTreeWrites},
	"POST /api/v1/issues/{key}/risks":                       {identifierDisplayTreeWrites},
	"POST /api/v1/artifacts/{id}/reviews":                   {identifierDisplayTreeWrites},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews": {identifierDisplayTreeWrites},
	"POST /api/v2/artifacts/{id}/reviews":                   {identifierDisplayTreeWrites},
	"POST /api/v1/issues/{key}/status-writes":               {identifierSessionIssueWrites, {"event_write_ids"}},
	"POST /api/v2/issues/{key}/status-writes":               {identifierSessionIssueWrites, {"event_write_ids"}},
	"POST /api/v2/messages/{id}/deliveries":                 {identifierSessionIssueWrites},
	"POST /api/v2/issues/{key}/results":                     {identifierSessionIssueWrites, identifierDisplayTreeWrites},
	"PUT /api/v1/issues/{key}/role-holders":                 {identifierSessionIssueWrites, {"project_role_holder_marks"}},
	"PUT /api/v2/issues/{key}/role-holder-set":              {identifierSessionIssueWrites, {"project_role_holder_marks"}},
	"PUT /api/v2/issues/{key}/role-holder-session-set":      {identifierSessionIssueWrites, {"project_role_holder_marks"}},
	"PUT /api/v1/issues/{key}/design-gates":                 {identifierDesignGateWrites},

	"POST /api/v1/issues/{key}/comments":    identifierCommentWrite,
	"POST /api/v2/issues/{key}/comments":    identifierCommentWrite,
	"POST /api/v1/artifacts/{id}/comments":  append(slices.Clone(identifierCommentWrite), identifierDocumentEventWrites),
	"POST /api/v2/artifacts/{id}/comments":  append(slices.Clone(identifierCommentWrite), identifierDocumentEventWrites),
	"PATCH /api/v1/comments/{id}":           identifierCommentWrite,
	"PATCH /api/v2/comments/{id}":           identifierCommentWrite,
	"PUT /api/v2/comments/{id}/body":        identifierCommentWrite,
	"POST /api/v1/comments/{id}/reply":      identifierCommentWrite,
	"POST /api/v2/comments/{id}/replies":    identifierCommentWrite,
	"DELETE /api/v1/comments/{id}":          identifierCommentDelete,
	"DELETE /api/v2/comments/{id}":          identifierCommentDelete,
	"POST /api/v1/comments/{id}/resolve":    {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v1/comments/{id}/deliveries": {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v2/comments/{id}/deliveries": {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v1/comments/{id}/accept":     identifierSuggestionSettleWrites,
	"PUT /api/v2/comments/{id}/state":       identifierSuggestionSettleWrites,
	"POST /api/v1/comments/{id}/reject":     {identifierCommentListWrites, identifierSessionIssueWrites},
	"POST /api/v1/comments/{id}/reopen":     {identifierCommentListWrites, identifierSessionIssueWrites},

	"POST /api/v1/issues/{key}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites),
	"POST /api/v2/issues/{key}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites),
	"POST /api/v1/artifacts/{id}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites,
		identifierDocumentEventWrites, identifierVersionQuestionWrites),
	"POST /api/v2/artifacts/{id}/asks": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites, identifierRelatedCheckWrites,
		identifierDocumentEventWrites, identifierVersionQuestionWrites),
	"POST /api/v1/artifacts/{id}/approval-requests": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites),
	"POST /api/v2/artifacts/{id}/approval-requests": append(slices.Clone(identifierAskWrite), identifierAskFollowerWrites),
	"PATCH /api/v1/asks/{id}":                       identifierAskWrite,
	"PATCH /api/v2/asks/{id}":                       identifierAskWrite,
	"POST /api/v1/asks/{id}/resolve":                identifierAskWrite,
	"POST /api/v1/asks/{id}/decline":                identifierAskWrite,
	"POST /api/v1/asks/{id}/answer":                 append(slices.Clone(identifierAskWrite), identifierThreadReadWrites),
	"PUT /api/v2/asks/{id}/state":                   append(slices.Clone(identifierAskWrite), identifierThreadReadWrites),

	"POST /api/v1/issues/{key}/messages":        identifierMessageWrite,
	"POST /api/v2/issues/{key}/messages":        identifierMessageWrite,
	"PATCH /api/v1/messages/{id}":               identifierMessageWrite,
	"PATCH /api/v2/messages/{id}":               identifierMessageWrite,
	"DELETE /api/v1/messages/{id}":              identifierMessageDelete,
	"DELETE /api/v2/messages/{id}":              identifierMessageDelete,
	"POST /api/v1/agents/{session_id}/messages": identifierDirectMessageWrite,
	"POST /api/v2/agents/{session_id}/messages": identifierDirectMessageWrite,
	"POST /api/v1/broadcasts":                   identifierDirectMessageWrite,
	"POST /api/v2/broadcasts":                   identifierDirectMessageWrite,
	"POST /api/v1/messages/{id}/reply":          append(slices.Clone(identifierMessageWrite), []string{"message_deliveries", "delivery_intents"}),
	"POST /api/v2/messages/{id}/replies":        append(slices.Clone(identifierMessageWrite), []string{"message_deliveries", "delivery_intents"}),

	"POST /api/v1/issues/{key}/artifacts":                   append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites, identifierUnrenderedVersionWrites),
	"POST /api/v2/issues/{key}/artifacts":                   append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites, identifierUnrenderedVersionWrites),
	"POST /api/v1/projects/{key}/artifacts":                 append(slices.Clone(identifierDocumentText), identifierUnrenderedVersionWrites),
	"POST /api/v2/projects/{key}/artifacts":                 append(slices.Clone(identifierDocumentText), identifierUnrenderedVersionWrites),
	"POST /api/v1/artifacts/{id}/edits":                     append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites),
	"POST /api/v2/artifacts/{id}/edits":                     append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":      append(slices.Clone(identifierDocumentText), identifierSessionIssueWrites),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":    append(slices.Clone(identifierDocumentText), identifierDocumentEventWrites),
	"POST /api/v1/artifacts/{id}/versions":                  append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites),
	"POST /api/v2/artifacts/{id}/versions":                  append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites),
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":   append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites),
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions": append(slices.Clone(identifierDocumentVersion), identifierDocumentEventWrites),
	"POST /api/v1/agents/{session_id}/artifacts":            {identifierVersionQuestionWrites, identifierVersionCountWrites},
	"POST /api/v2/agents/{session_id}/artifacts":            {identifierVersionQuestionWrites, identifierVersionCountWrites},
	"DELETE /api/v1/artifacts/{id}": append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites, identifierDocumentEventWrites,
		identifierDocumentAppendWrites, identifierOwnerRepairWrites, identifierItemWindowWrites, []string{"artifact_versions"}),
	"DELETE /api/v2/artifacts/{id}": append(slices.Clone(identifierDocumentVersion), identifierSessionIssueWrites, identifierDocumentEventWrites,
		identifierDocumentAppendWrites, identifierOwnerRepairWrites, identifierItemWindowWrites, []string{"artifact_versions"}),
	"PATCH /api/v1/artifacts/{id}":                           {identifierSearchIndexWrites, identifierSessionIssueWrites},
	"PATCH /api/v2/artifacts/{id}":                           {identifierSearchIndexWrites, identifierSessionIssueWrites},
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": {identifierDocumentEventWrites},
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": {identifierDocumentEventWrites},
	"POST /api/v1/artifacts/{id}/rebuild": append(slices.Clone(identifierDocumentVersion), identifierDocumentBlockWrites, identifierEditNoticeWrites,
		identifierDisplayTreeWrites, []string{"doc_settlements_pending", "refs_forms_owed"}),
	"POST /api/v2/artifacts/{id}/rebuilds": append(slices.Clone(identifierDocumentVersion), identifierDocumentBlockWrites, identifierEditNoticeWrites,
		identifierDisplayTreeWrites, []string{"doc_settlements_pending", "refs_forms_owed"}),
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": {identifierSessionIssueWrites, identifierDocumentEventWrites,
		identifierDisplayTreeWrites, {"artifact_retirements"}},

	"POST /api/v1/delivery/session-groups":        {identifierDeliveryChangeWrites},
	"POST /api/v2/session-groups":                 {identifierDeliveryChangeWrites},
	"PATCH /api/v1/delivery/session-groups/{id}":  {identifierDeliveryChangeWrites},
	"PATCH /api/v2/session-groups/{id}":           {identifierDeliveryChangeWrites},
	"DELETE /api/v1/delivery/session-groups/{id}": {identifierDeliveryChangeWrites},
	"DELETE /api/v2/session-groups/{id}":          {identifierDeliveryChangeWrites},
	"PUT /api/v1/settings/delivery":               {identifierDeliveryChangeWrites},
	"PUT /api/v2/settings/delivery":               {identifierDeliveryChangeWrites},

	"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}":    {identifierProjectEventWrites},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":    {identifierProjectEventWrites},
	"DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}": {identifierProjectEventWrites},
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {identifierProjectEventWrites},
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}":            {identifierProjectEventWrites},
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}":         {identifierProjectEventWrites},
	"PUT /api/v1/projects/{key}/controller":                             {identifierProjectEventWrites},
	"PUT /api/v2/projects/{key}/controller":                             {identifierProjectEventWrites},
	"PUT /api/v1/me/issues/{key}/state":                                 {identifierProjectEventWrites},
	"PUT /api/v1/me/asks/{id}/snooze":                                   {identifierProjectEventWrites},
	"PATCH /api/v2/me/marks":                                            {identifierProjectEventWrites},
	"PATCH /api/v2/me/marks/{kind}/{id}":                                {identifierProjectEventWrites, {"user_agent_pin"}},
	"PUT /api/v1/me/agents/{session_id}/state":                          {{"user_agent_pin"}},
	"POST /api/v1/projects":                                             {{"project_rank_orders", "delivery_rank_project_revisions"}},
	"POST /api/v2/projects":                                             {{"project_rank_orders", "delivery_rank_project_revisions"}},
	"PUT /api/v1/projects/{key}/legion/daemon":                          {{"legion_reads", "legion_event_cursors", "issue_facts_computed"}},
	"PUT /api/v2/projects/{key}/legion/daemon":                          {{"legion_reads", "legion_event_cursors", "issue_facts_computed"}},
}

func identifierRouteWrites(method, pattern string) []string {
	var tables []string
	for _, set := range identifierRouteWriteTables[method+" "+pattern] {
		tables = identifierWithTables(tables, set)
	}
	return tables
}

func identifierWithTables(have, more []string) []string {
	tables := slices.Clone(have)
	for _, table := range more {
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	return tables
}

var identifierWritingBuilders = map[string][]string{}

func registerIdentifierWritingBuilder(id string, key identifierEntryKey, forms []string, build identifierEntryBuilder) {
	writes := identifierRouteWrites(key.Method, key.Pattern)
	identifierWritingBuilders[id] = writes
	registerIdentifierEntryBuilder(id, key, identifierCleanFormsFirst(forms), identifierAddingTables(build, writes))
}

func identifierCleanFormsFirst(forms []string) []string {
	var clean, rest []string
	for _, form := range forms {
		if identifierCleanForm(form) {
			clean = append(clean, form)
		} else {
			rest = append(rest, form)
		}
	}
	return append(clean, rest...)
}

func identifierCleanForm(form string) bool {
	return form == "ordinary" || form == "lf" || form == "crlf"
}

func identifierAddingTables(build identifierEntryBuilder, tables []string) identifierEntryBuilder {
	return func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
		req := build(t, env, entry, form)
		req.ExtraTables = identifierWithTables(req.ExtraTables, tables)
		return req
	}
}

func identifierUnwrittenTables(builders map[string]registeredEntryBuilder, added map[string][]string) []string {
	var problems []string
	for _, id := range slices.Sorted(maps.Keys(builders)) {
		key := builders[id].Key
		for _, table := range identifierRouteWrites(key.Method, key.Pattern) {
			if !slices.Contains(added[id], table) {
				problems = append(problems, fmt.Sprintf("entry %s (%s %s) does not name %s, which its route's writer writes", id, key.Method, key.Pattern, table))
			}
		}
	}
	return problems
}

// TestIdentifierBuildersNameTheirWritersTables holds every registered entry builder to its route's
// writers: a builder registered without them is named with each table it leaves out, a request of
// a registered builder carries its own tables and its route's, each once, and every route the
// writers name is a route of the inventory.
func TestIdentifierBuildersNameTheirWritersTables(t *testing.T) {
	t.Parallel()
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	idRefRegistryMu.Unlock()
	for _, problem := range identifierUnwrittenTables(builders, identifierWritingBuilders) {
		t.Error(problem)
	}

	const id = "r01-delete-api-v1-comments-id-actor-id"
	writes := identifierRouteWrites(http.MethodDelete, "/api/v1/comments/{id}")
	omitted := map[string]registeredEntryBuilder{id: {ID: id, Key: identifierEntryKey{Method: http.MethodDelete, Pattern: "/api/v1/comments/{id}"}}}
	added := map[string][]string{id: slices.DeleteFunc(slices.Clone(writes), func(table string) bool { return table == "embedding_window_states" })}
	if got := identifierUnwrittenTables(omitted, added); len(got) != 1 || !strings.Contains(got[0], id) || !strings.Contains(got[0], "embedding_window_states") {
		t.Errorf("a builder that leaves out a table its writer writes must be named with the entry and the table, got %q", got)
	}
	if got := identifierUnwrittenTables(omitted, map[string][]string{id: writes}); len(got) != 0 {
		t.Errorf("a builder that names every table its writer writes must pass, got %q", got)
	}

	build := identifierAddingTables(func(*testing.T, *identifierCaseEnv, identifierInventoryEntry, string) identifierBuiltRequest {
		return identifierBuiltRequest{ExtraTables: []string{"comment_blocks", "messages"}}
	}, writes)
	req := build(t, nil, identifierInventoryEntry{}, "ordinary")
	for _, table := range append([]string{"messages"}, writes...) {
		if n := len(slices.DeleteFunc(slices.Clone(req.ExtraTables), func(have string) bool { return have != table })); n != 1 {
			t.Errorf("a registered builder's request names %s %d times, want once: %q", table, n, req.ExtraTables)
		}
	}

	routes := map[string]bool{}
	for _, entry := range actorRowLoadInventory() {
		routes[entry.Method+" "+entry.Pattern] = true
	}
	for _, route := range slices.Sorted(maps.Keys(identifierRouteWriteTables)) {
		if !routes[route] {
			t.Errorf("identifierRouteWriteTables names %s, which no inventory entry serves", route)
		}
	}
}

var identifierFileVersionRoutes = []string{"POST /api/v1/agents/{session_id}/artifacts", "POST /api/v2/agents/{session_id}/artifacts"}

func identifierUnformedVersionRoutes(writes map[string][][]string) []string {
	var problems []string
	for _, route := range slices.Sorted(maps.Keys(writes)) {
		var tables []string
		for _, set := range writes[route] {
			tables = identifierWithTables(tables, set)
		}
		if slices.Contains(tables, "artifact_version_counts") && !slices.Contains(tables, "artifact_version_forms") && !slices.Contains(identifierFileVersionRoutes, route) {
			problems = append(problems, route+" writes versions and does not name artifact_version_forms")
		}
	}
	return problems
}

// TestIdentifierVersionWritersNameTheFormTable holds every route that writes a document version to
// the form table its insert or delete writes beside the version (identifierVersionFormWrites), with
// a must-fail control for a version route and for an issue's create that leave it out.
func TestIdentifierVersionWritersNameTheFormTable(t *testing.T) {
	t.Parallel()
	for _, problem := range identifierUnformedVersionRoutes(identifierRouteWriteTables) {
		t.Error(problem)
	}
	withoutForms := func(set []string) []string {
		return slices.DeleteFunc(slices.Clone(set), func(table string) bool { return table == "artifact_version_forms" })
	}
	for route, sets := range map[string][][]string{
		"POST /api/v1/artifacts/{id}/versions": {identifierDocumentVersionWrites, identifierVersionCountWrites, identifierSessionIssueWrites},
		"POST /api/v1/issues":                  {withoutForms(identifierIssueCreateTables), identifierTaskProgressWrites},
	} {
		unformed := maps.Clone(identifierRouteWriteTables)
		unformed[route] = sets
		got := identifierUnformedVersionRoutes(unformed)
		if len(got) != 1 || got[0] != route+" writes versions and does not name artifact_version_forms" {
			t.Errorf("%s without the form table must fail naming it alone, got %q", route, got)
			continue
		}
		t.Logf("must-fail control %s", got[0])
	}
}

// TestIdentifierBuildersRunCleanFormsFirst holds every registered entry builder to running each of
// its ordinary, LF and CRLF forms before each of its lone-CR forms (identifierCleanFormsFirst).
func TestIdentifierBuildersRunCleanFormsFirst(t *testing.T) {
	t.Parallel()
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	idRefRegistryMu.Unlock()
	if len(builders) == 0 {
		t.Fatal("no entry builder is registered")
	}
	for _, id := range slices.Sorted(maps.Keys(builders)) {
		forms := builders[id].Forms
		loneCR := slices.IndexFunc(forms, func(form string) bool { return !identifierCleanForm(form) })
		if loneCR >= 0 && slices.ContainsFunc(forms[loneCR:], identifierCleanForm) {
			t.Errorf("entry %s runs its forms as %v: its lone-CR form %s runs before a clean form", id, forms, forms[loneCR])
		}
	}
}

func buildIssueLabelsCreateV1(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	const (
		leftTok      = "LBLCRLEFTA"
		rightTok     = "LBLCRRIGHTB"
		controlLeft  = "LBLOKLEFTA"
		controlRight = "LBLOKRIGHTB"
	)

	project := identifierLabelCreateProjectKey(entry.ID, form, env.Seq)
	env.Stack.ensureSeedProject(t, project)

	var label string
	var sideTokens []identifierSideTokenPair
	expectWarn := false
	idemKey := ""

	switch form {
	case "leading":
		label = "\r" + leftTok + "-" + rightTok
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "interior":
		label = leftTok + "\r" + rightTok
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "trailing":
		label = leftTok + "-" + rightTok + "\r"
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "only":
		label = "\r"
		expectWarn = true
		idemKey = fmt.Sprintf("idref-labels-v1-only-%d", env.Seq)
	case "ordinary":
		label = controlLeft + "-clean-" + controlRight
	case "lf":
		label = controlLeft + "\n" + controlRight
	case "crlf":
		label = controlLeft + "\r\n" + controlRight
	default:
		t.Fatalf("buildIssueLabelsCreateV1: unsupported form %q", form)
	}

	payload, err := json.Marshal(map[string]any{
		"project": project,
		"title":   fmt.Sprintf("Identifier label create %s %d", form, env.Seq),
		"labels":  []string{label},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 "/api/v1/issues",
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       idemKey,
		SideTokens:           sideTokens,
		ExtraTables:          []string{"issues", "artifacts", "near_copy_checks"},
		ExpectWarning:        expectWarn,
		ExpectedWarningRoute: "POST /api/v1/issues",
		ExpectedWarningField: "labels",
		IDPaths: map[string]string{
			"$.primary_artifact_id": "artifacts.id",
		},
		TimestampPaths: map[string]identifierTimestampBinding{
			"$.created_at": {SourceColumn: "issues.created_at"},
			"$.updated_at": {SourceColumn: "issues.updated_at"},
		},
	}

	switch form {
	case "leading", "interior", "trailing":
		wantStored := strings.TrimSpace(label)
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			var created struct {
				Key    string   `json:"key"`
				Labels []string `json:"labels"`
			}
			if err := json.Unmarshal(ans.body, &created); err != nil {
				t.Fatalf("decode W created issue: %v", err)
			}
			if created.Key == "" {
				t.Fatalf("W created issue missing key: %s", string(ans.body))
			}
			if !slices.Contains(created.Labels, wantStored) {
				t.Fatalf("W response did not retain expected label for form %s", form)
			}
			var stored []string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT labels FROM issues WHERE key = $1`, created.Key).Scan(&stored); err != nil {
				t.Fatalf("query W stored labels for %s: %v", created.Key, err)
			}
			if !slices.Contains(stored, wantStored) {
				t.Fatalf("W database did not store expected label for %s (%s)", created.Key, form)
			}
		}

	case "ordinary", "lf", "crlf":
		req.AfterComparison = func(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
			t.Helper()
			type createdResp struct {
				Key               string `json:"key"`
				PrimaryArtifactID string `json:"primary_artifact_id"`
				WriteRecipients   struct {
					EventIDs []int64 `json:"event_ids"`
				} `json:"write_recipients"`
			}
			var l, r createdResp
			if err := json.Unmarshal(leftAns.body, &l); err != nil {
				t.Fatalf("decode B created issue: %v", err)
			}
			if err := json.Unmarshal(rightAns.body, &r); err != nil {
				t.Fatalf("decode H created issue: %v", err)
			}

			var lArtID, rArtID string
			if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM artifacts WHERE issue_key = $1 AND is_primary = true`, l.Key).Scan(&lArtID); err != nil {
				t.Fatalf("verify B primary artifact for %s: %v", l.Key, err)
			}
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM artifacts WHERE issue_key = $1 AND is_primary = true`, r.Key).Scan(&rArtID); err != nil {
				t.Fatalf("verify H primary artifact for %s: %v", r.Key, err)
			}
			if lArtID != l.PrimaryArtifactID || rArtID != r.PrimaryArtifactID {
				t.Fatalf("returned primary_artifact_id does not match DB row")
			}
			if err := binder.BindPair(l.PrimaryArtifactID, r.PrimaryArtifactID, "artifacts.id"); err != nil {
				t.Fatal(err)
			}

			var lCreated, lUpdated, rCreated, rUpdated time.Time
			if err := leftStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, l.Key).Scan(&lCreated, &lUpdated); err != nil {
				t.Fatalf("query B timestamps for %s: %v", l.Key, err)
			}
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, r.Key).Scan(&rCreated, &rUpdated); err != nil {
				t.Fatalf("query H timestamps for %s: %v", r.Key, err)
			}
			built.TimestampPaths["$.created_at"] = identifierTimestampBinding{
				SourceColumn:  "issues.created_at",
				LeftExpected:  lCreated,
				RightExpected: rCreated,
			}
			built.TimestampPaths["$.updated_at"] = identifierTimestampBinding{
				SourceColumn:  "issues.updated_at",
				LeftExpected:  lUpdated,
				RightExpected: rUpdated,
			}
		}
	}

	return req
}

func identifierLabelCreateProjectKey(entryID, form string, seq int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d", entryID, form, seq)))
	return "LB" + strings.ToUpper(hex.EncodeToString(sum[:4]))
}
