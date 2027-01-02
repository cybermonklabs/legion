package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const droppedSchemaScript = "../../internal/dispatch/store/testdata/dropped_schema.sql"

const droppedSchemaStamp = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"

const (
	messageTable       = `(?:"?public"?\.)?"?(?:messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys|user_agent_thread_dismissed)\b"?`
	messageColumnTable = `(?:"?public"?\.)?"?(?:post_body_history|going_request_posts|ask_rewrites|outbox_role_undelivered_notes|user_agent_thread_dismissed|item_person_mentions)\b"?`
)

var (
	namesMessage = regexp.MustCompile(`\b(?:from|join|into|update|table|references|using)\s(?:only\s)?` + messageTable +
		`|\bfrom\s(?:"?\w+"?(?:\."?\w+"?)?(?:\s(?:as\s)?\w+)?\s?,\s?)+` + messageTable +
		`|\b\w+\.(?:message_id|question_message)\b|(?:^|[^\w/.])"?messages"?\.\w+`)
	namesColumnTable   = regexp.MustCompile(`\b(?:into|update|from|join)\s(?:only\s)?` + messageColumnTable)
	namesMessageColumn = regexp.MustCompile(`(?:^|[^\w'".])(?:message_id|question_message)(?:$|[^\w'"])`)
)

func messageReaders(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'function ' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')', coalesce(pg_get_function_sqlbody(p.oid), p.prosrc)
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'public' and p.prokind in ('f', 'p')
		union all
		select 'view ' || c.relname, pg_get_viewdef(c.oid)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('v', 'm')
		order by 1`)
	if err != nil {
		t.Fatalf("read the catalog's functions and views: %v", err)
	}
	type body struct{ name, text string }
	bodies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (body, error) {
		var b body
		return b, row.Scan(&b.name, &b.text)
	})
	if err != nil {
		t.Fatalf("read the catalog's functions and views: %v", err)
	}
	var readers []string
	for _, b := range bodies {
		text := strings.Join(strings.Fields(strings.ToLower(b.text)), " ")
		match := namesMessage.FindString(text)
		if match == "" && namesColumnTable.MatchString(text) {
			match = namesMessageColumn.FindString(text)
		}
		if match != "" {
			readers = append(readers, fmt.Sprintf("%s (%q)", b.name, strings.TrimSpace(match)))
		}
	}
	return readers
}

func applyDroppedSchema(t *testing.T, database *store.Store) {
	t.Helper()
	script, err := os.ReadFile(droppedSchemaScript)
	if err != nil {
		t.Fatalf("read the dropped schema's script: %v", err)
	}
	if err := storetest.RunScript(context.Background(), database.Pool, string(script)); err != nil {
		t.Fatalf("apply the dropped schema's script: %v", err)
	}
}

// TestTheDroppedSchemaReplacesEveryFunctionThatReadsAMessageTable: on a database at this tree's
// schema, whose catalog holds functions and views that read a message table, the dropped schema's
// script leaves no function and no view whose body names one. A function or view a migration adds that reads a message table, and that the script
// neither replaces nor drops, fails this row, naming it, so the deletion release takes it.
func TestTheDroppedSchemaReplacesEveryFunctionThatReadsAMessageTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if before := messageReaders(t, database); len(before) == 0 {
		t.Fatal("this tree's schema holds no function or view that reads a message table, so the row checks nothing")
	}
	applyDroppedSchema(t, database)
	for _, reader := range messageReaders(t, database) {
		t.Errorf("after the dropped schema's script the catalog still holds %s, which reads a message table: replace or drop it in internal/dispatch/store/testdata/dropped_schema.sql", reader)
	}
}

// TestTheStampedHeadAnnouncesItReadsNoMessageTable: this tree's stamped server reaches its fleet's
// agreement on its build, and its row of server_build_announcements records that it reads no
// message table.
func TestTheStampedHeadAnnouncesItReadsNoMessageTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, nats := multiprocessNATS(t)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-c1", droppedSchemaStamp, serverTag)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: binary,
	})
	process.waitHealthy(t)
	readsNone := testwait.Until(t, "the stamped head to announce its build", func() (withOutput[string], bool) {
		var reads *bool
		err := database.Pool.QueryRow(context.Background(),
			`select reads_no_message_table from server_build_announcements where commit = $1 order by seq desc limit 1`, droppedSchemaStamp).Scan(&reads)
		if err == pgx.ErrNoRows {
			return readWith("no announcement yet", process.Output), false
		}
		if err != nil {
			t.Fatalf("read the announcement: %v", err)
		}
		if reads == nil {
			return readWith("reads_no_message_table=null", process.Output), true
		}
		return readWith(fmt.Sprintf("reads_no_message_table=%t", *reads), process.Output), true
	})
	if readsNone.read != "reads_no_message_table=true" {
		t.Errorf("the stamped head's announcement records %s, want that it reads no message table", readsNone.read)
	}
}

type droppedSchemaSide struct {
	name     string
	database *store.Store
	process  *dispatchProcess
	project  string
	hidden   string
	issue    string
	shapes   storetest.MessageShapes
	sessions [3]string
}

func seedDroppedSchemaSide(t *testing.T, side *droppedSchemaSide, binary string, env map[string]string) {
	t.Helper()
	side.process = startDispatchProcessWith(t, databaseURLOf(t, side.database), dispatchOptions{Binary: binary, Env: env})
	side.process.waitHealthy(t)
	side.project = uniqueProjectKey(t, "DRP")
	side.process.createProject(t, side.project, "Dropped schema")
	side.hidden = uniqueProjectKey(t, "HID")
	side.process.createProject(t, side.hidden, "A private project")
	side.issue, _ = side.process.createIssueIn(t, side.project, "The dropped schema's issue", "# Spec\n\nThe moved posts' issue.\n")
	side.sessions = [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	side.shapes = storetest.SeedMessageShapes(t, side.database, storetest.MessageShapesOn{
		IssueKey: side.issue, Login: dispatchTestLogin, Sessions: side.sessions, Role: "r-dropped",
	})
	releaseOneExecDropped(t, side.database, "queue the window that waits for its vector", `
		insert into embedding_queue (kind, id, text_snapshot, content_hash, covers)
		select kind, id, text_snapshot, content_hash, covers from embeddings
		where kind = 'message_block' and embedded_hash is distinct from content_hash
		on conflict (kind, id) do nothing`)
	releaseOneExecDropped(t, side.database, "start the copy's record at its first step", `update moved_posts_copy set step = '', cursor = null, done = false`)
	if err := copyMovedPosts(testwait.Context(t), side.database); err != nil {
		t.Fatalf("%s: the copy's release pass: %v", side.name, err)
	}
	releaseOneExecDropped(t, side.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	releaseOneExecDropped(t, side.database, "place the sessions",
		`insert into session_projects (session_id, project_key) select unnest($1::text[]), $2 on conflict do nothing`, side.sessions[:], side.project)
	releaseOneExecDropped(t, side.database, "make the other project private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, side.hidden, dispatchTestLogin)
	if releaseOneCountDropped(t, side.database, `select count(*) from moved_posts_copy where done`) != 1 {
		t.Fatalf("%s: the copy's release pass ended and the copy is not done", side.name)
	}
	stop(t, side.process)
	if err := side.database.FillKeysInBackground(testwait.Context(t), slog.New(slog.DiscardHandler), clock.Real(),
		func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
		t.Fatalf("%s: finish the key fill: %v", side.name, err)
	}
}

type droppedSchemaRequest struct {
	what, method, path string
	body               any
	header             http.Header
}

const (
	droppedSchemaDelegatedAnswer = "an answer at the v2 message reply route"
	droppedSchemaSearch          = "a search"
	droppedSchemaSteps           = "the issue's steps"
	droppedSchemaMovedRetry      = "a Retry of a moved message"
)

func droppedSchemaRequests(side *droppedSchemaSide, direct, take string, delegated http.Header) []droppedSchemaRequest {
	moved := side.shapes[storetest.ShapeIssueMessage][0]
	dismissed := side.shapes[storetest.ShapeDismissedDirect]
	s := side.sessions[0]
	answer := map[string]any{"actor": map[string]string{"kind": "session", "id": s}, "attempt": 1, "body": "The session answers on the dropped schema."}
	return []droppedSchemaRequest{
		{"a moved comment by id", http.MethodGet, "/api/v1/comments/" + moved, nil, asUser(dispatchTestLogin)},
		{"a moved comment by reference", http.MethodGet, "/api/v1/references?to=dispatch://" + side.issue + "/comment/" + moved, nil, asUser(dispatchTestLogin)},
		{"an Ask Rewrite side question", http.MethodGet, "/api/v1/comments/" + side.shapes[storetest.ShapeAskRewriteQuestion][0], nil, asUser(dispatchTestLogin)},
		{"a post's history", http.MethodGet, "/api/v1/comments/" + side.shapes[storetest.ShapeEdited][0] + "/history", nil, asUser(dispatchTestLogin)},
		{"a read pinned to a revision", http.MethodGet, "/api/v1/comments/" + side.shapes[storetest.ShapeEdited][0] + "/blocks", nil, asUser(dispatchTestLogin)},
		{"the Agents page list", http.MethodGet, "/api/v2/agents/" + s + "/comments", nil, asUser(dispatchTestLogin)},
		{"the agents list", http.MethodGet, "/api/v2/agents", nil, asUser(dispatchTestLogin)},
		{droppedSchemaSearch, http.MethodGet, "/api/v1/search?q=issue+message", nil, asUser(dispatchTestLogin)},
		{"a direct-thread dismissal", http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{
			"threads":      []string{"agent:" + dismissed[0]},
			"seen_replies": map[string]any{"agent:" + dismissed[0]: map[string]any{"newest_reply": dismissed[1], "unread_replies": []string{}}},
		}, asUser(dispatchTestLogin)},
		{"an issue message", http.MethodPost, "/api/v1/issues/" + side.issue + "/messages",
			map[string]any{"body": "An issue message on the dropped schema.", "target": "session:" + s, "delivery": "steer"}, keyedAs("dropped-issue-message")},
		{"a keyed repeat of the issue message", http.MethodPost, "/api/v1/issues/" + side.issue + "/messages",
			map[string]any{"body": "An issue message on the dropped schema.", "target": "session:" + s, "delivery": "steer"}, keyedAs("dropped-issue-message")},
		{"a direct message", http.MethodPost, "/api/v1/agents/" + s + "/messages", map[string]any{"body": "A direct message on the dropped schema.", "delivery": "steer"}, asUser(dispatchTestLogin)},
		{"a message edit", http.MethodPatch, "/api/v1/messages/" + moved, map[string]any{"body": "Edited on the dropped schema."}, asUser(dispatchTestLogin)},
		{"a broadcast", http.MethodPost, "/api/v2/broadcasts", map[string]any{"body": "A broadcast on the dropped schema.", "delivery": "steer", "session_ids": []string{s}}, keyedAs("dropped-broadcast")},
		{"a message Retry", http.MethodPost, "/api/v1/messages/" + direct + "/deliveries", map[string]any{"delivery": "steer"}, asUser(dispatchTestLogin)},
		{droppedSchemaMovedRetry, http.MethodPost, "/api/v1/messages/" + side.shapes[storetest.ShapePendingDirect][0] + "/deliveries", map[string]any{"delivery": "steer"}, asUser(dispatchTestLogin)},
		{"a take at the comment take route", http.MethodPut, "/api/v2/comments/" + take + "/deliveries/1/state",
			map[string]any{"state": "accepted", "actor": map[string]string{"kind": "session", "id": s}}, agentBearer()},
		{"an answer at direct-replies", http.MethodPost, "/api/v1/comments/" + direct + "/direct-replies", answer, agentBearer()},
		{droppedSchemaDelegatedAnswer, http.MethodPost, "/api/v2/messages/" + take + "/replies",
			map[string]any{"attempt": 1, "body": "The session's delegated answer on the dropped schema."}, delegated},
		{"a message delete", http.MethodDelete, "/api/v1/messages/" + side.shapes[storetest.ShapeDeleted][0], nil, asUser(dispatchTestLogin)},
	}
}

func droppedSchemaReads(side *droppedSchemaSide, take string, asDaemon func(method, path string) http.Header) []droppedSchemaRequest {
	run := "/api/v1/issues/" + side.issue + "/steps/" + uuid.NewString()
	return []droppedSchemaRequest{
		{"a run of the session's", http.MethodPut, run, map[string]any{
			"actor": map[string]string{"kind": "session", "id": "legion-daemon:" + side.project}, "task": "default", "step": 2, "kind": "step",
			"role": "implementer", "type": "implementation", "generation": 1, "agent": "legion-implementer", "session": side.sessions[0],
			"started_at": time.Now().UTC().Truncate(time.Second),
		}, asDaemon(http.MethodPut, run)},
		{droppedSchemaSteps, http.MethodGet, "/api/v1/issues/" + side.issue + "/steps", nil, asUser(dispatchTestLogin)},
		{"the issue's comments after the writes", http.MethodGet, "/api/v1/issues/" + side.issue + "/comments", nil, asUser(dispatchTestLogin)},
		{"the Agents page list after the writes", http.MethodGet, "/api/v2/agents/" + side.sessions[0] + "/comments", nil, asUser(dispatchTestLogin)},
		{"the taken post", http.MethodGet, "/api/v1/comments/" + take, nil, asUser(dispatchTestLogin)},
	}
}

func awaitDroppedSchemaNone(t *testing.T, side *droppedSchemaSide, what, owed string) {
	t.Helper()
	testwait.Until(t, side.name+": the head to "+what, func() (int, bool) {
		count := releaseOneCountDropped(t, side.database, owed)
		return count, count == 0
	})
}

var (
	droppedSchemaIDs       = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	droppedSchemaTimes     = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(Z|[+-][0-9]{2}:[0-9]{2})`)
	droppedSchemaEnvelopes = regexp.MustCompile(`release-one-(envelope|kept)-[0-9]+`)
)

func droppedSchemaName(shape storetest.MessageShape, index int) string {
	return fmt.Sprintf("[%s, post %d]", shape, index+1)
}

func droppedSchemaContent(t *testing.T, side *droppedSchemaSide, direct, take string, request droppedSchemaRequest, answer httpAnswer) any {
	t.Helper()
	names := []string{side.project, "[project]", side.hidden, "[private project]", direct, "[direct post]", take, "[taken post]"}
	for index, session := range side.sessions {
		names = append(names, session, fmt.Sprintf("[session %d]", index+1))
	}
	for shape, ids := range side.shapes {
		for index, id := range ids {
			names = append(names, id, droppedSchemaName(shape, index))
		}
	}
	text := strings.NewReplacer(names...).Replace(string(answer.body))
	text = droppedSchemaIDs.ReplaceAllString(text, "[id]")
	text = droppedSchemaTimes.ReplaceAllString(text, "[time]")
	text = droppedSchemaEnvelopes.ReplaceAllString(text, "[envelope]")
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		return text
	}
	written := request.method != http.MethodGet
	if object, ok := value.(map[string]any); ok && written {
		if recipients, ok := object["write_recipients"].(map[string]any); ok {
			nameDroppedSchemaEvents(t, side, recipients)
		}
	}
	return droppedSchemaComparable(value, written)
}

func nameDroppedSchemaEvents(t *testing.T, side *droppedSchemaSide, recipients map[string]any) {
	t.Helper()
	listed, ok := recipients["event_ids"].([]any)
	if !ok {
		return
	}
	ids := make([]int64, len(listed))
	for index, id := range listed {
		number, ok := id.(float64)
		if !ok {
			return
		}
		ids[index] = int64(number)
	}
	types := releaseOneStrings(t, side.database, side.name+": read the types of a write's events",
		`select type from events where id = any($1::bigint[]) and type <> 'comment.delivery' order by id`, ids)
	recipients["event_ids"] = types
	if len(types) == 0 {
		delete(recipients, "items")
	}
}

func droppedSchemaComparable(value any, written bool) any {
	switch value := value.(type) {
	case map[string]any:
		delete(value, "took_ms")
		delete(value, "rank")
		if written && (value["state"] == "pending" || value["state"] == "sent") {
			delete(value, "state")
			delete(value, "session_id")
			delete(value, "envelope_id")
		}
		for name, member := range value {
			value[name] = droppedSchemaComparable(member, written)
		}
	case []any:
		for index, member := range value {
			value[index] = droppedSchemaComparable(member, written)
		}
		slices.SortFunc(value, func(a, b any) int { return cmp.Compare(droppedSchemaText(a), droppedSchemaText(b)) })
	}
	return value
}

func droppedSchemaText(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

const droppedSchemaNothing = "(nothing)"

func droppedSchemaDifferences(path string, dropped, full any) []string {
	var differences []string
	switch got := dropped.(type) {
	case map[string]any:
		want, ok := full.(map[string]any)
		if !ok {
			break
		}
		member := func(object map[string]any, name string) any {
			if value, held := object[name]; held {
				return value
			}
			return droppedSchemaNothing
		}
		names := maps.Clone(got)
		maps.Copy(names, want)
		for _, name := range slices.Sorted(maps.Keys(names)) {
			differences = append(differences, droppedSchemaDifferences(path+"."+name, member(got, name), member(want, name))...)
		}
		return differences
	case []any:
		want, ok := full.([]any)
		if !ok {
			break
		}
		element := func(list []any, index int) any {
			if index < len(list) {
				return list[index]
			}
			return droppedSchemaNothing
		}
		onlyGot, onlyWant := droppedSchemaWithout(got, want), droppedSchemaWithout(want, got)
		for index := range max(len(onlyGot), len(onlyWant)) {
			differences = append(differences, droppedSchemaDifferences(path+"[]", element(onlyGot, index), element(onlyWant, index))...)
		}
		return differences
	}
	if got, want := droppedSchemaText(dropped), droppedSchemaText(full); got != want {
		differences = append(differences, fmt.Sprintf("%s: the dropped schema %s, the full schema %s", path, got, want))
	}
	return differences
}

func droppedSchemaWithout(list, other []any) []any {
	held := map[string]int{}
	for _, element := range other {
		held[droppedSchemaText(element)]++
	}
	var without []any
	for _, element := range list {
		if text := droppedSchemaText(element); held[text] > 0 {
			held[text]--
			continue
		}
		without = append(without, element)
	}
	return without
}

func keyedAs(key string) http.Header {
	header := asUser(dispatchTestLogin)
	header.Set("Idempotency-Key", key)
	return header
}

// droppedSchemaDaemonToken signs method and path with a broker token that proves the session
// legion-daemon:<project>, the only credential Dispatch takes a daemon's runs from.
func droppedSchemaDaemonToken(t *testing.T, broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, project, method, path string) http.Header {
	t.Helper()
	token := "daemon-" + project + "-" + caller.JKT()
	broker.Says(token, ciphertoken.Introspection{
		Active: true, ClientID: cipheroauth.ExchangeClientID, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
		Person: dispatchTestLogin, Session: cipheroauth.LegionDaemonSessionPrefix + project, Scope: cipheroauth.ScopeLegionStatus,
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{project}, Thumbprint: caller.JKT(),
	})
	signed := caller.Signed(t, method, releaseOneBrokerOrigin+path, token)
	return http.Header{"Authorization": signed.Header.Values("Authorization"), "Dpop": signed.Header.Values("DPoP")}
}

func droppedSchemaDelegatedToken(t *testing.T, broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project, method, path string) http.Header {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"active": true, "sub": session, "session": session,
		"act":    map[string]any{"sub": "legion-daemon:" + project},
		"person": dispatchTestLogin, "project_scope": "delegated", "projects": []string{project},
		"scope": "", "exp": time.Now().Add(time.Hour).Unix(), "valid_for": 8,
		"client_id": cipheroauth.ExchangeClientID, "jkt": caller.JKT(),
	})
	if err != nil {
		t.Fatal(err)
	}
	token := "delegated-" + session
	broker.SaysRaw(token, string(body))
	signed := caller.Signed(t, method, releaseOneBrokerOrigin+path, token)
	return http.Header{"Authorization": signed.Header.Values("Authorization"), "Dpop": signed.Header.Values("DPoP")}
}

func droppedSchemaPostgresLog(t *testing.T, database *store.Store) (string, int) {
	t.Helper()
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		t.Fatal("TEST_UNDECLARED_OUTPUTS_DIR is unset: the row reads the test server's Postgres log there (bazel/postgres/pg_server.sh), so it runs under dispatch_test")
	}
	path := filepath.Join(outputs, "postgres-"+strconv.Itoa(int(database.Pool.Config().ConnConfig.Port))+".log")
	lines := droppedSchemaLogLines(t, path)
	return path, len(lines)
}

func droppedSchemaLogLines(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("read the test server's Postgres log %s: %v", path, err)
	}
	defer file.Close()
	var lines []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines
}

// TestTheHeadServesOnTheDroppedSchema: two databases at this tree's schema hold one post of each
// message shape, which the bridge carried, with the copy of the moved posts
// done; on one of them the dropped schema's script runs, and comment_block_texts_owed is dropped
// too, before any read. On each, before the head boots, a forms pass of a moved post is owed. The
// stamped head's step-off boot runs its release passes on each, the copy's among them, which reads
// its done record and sends nothing more, and the head answers each read and write of
// droppedSchemaRequests, and then each read of droppedSchemaReads, on the dropped schema with the
// status and the content it answers on the full one, its search finding the moved issue message,
// the issue's steps naming the conversation of the session whose direct posts are comments, and
// the session's answer at the v2 message reply route under its broker-delegated token stored on
// both; each delivery intent ends with the receipt it ends with on the full schema, a Retry of a moved message's among
// them, while another project is private; the
// forms-index settle, the path of refs_result_forms_relay, runs with no error; the head
// holds the block-index lease and the moved posts' (docs.MovedPostsLease) for a tick each, which log
// no error; the only errors the head logs are the failed builds of the indexes that its set still
// owes on a dropped message table (store.OwableIndexes), and that such a build is overdue
// (api.IndexBuildOverdueAfter), which a release before the deletion release retires; and no
// undefined_table error for comment_block_texts_owed joins the test server's
// Postgres log. Production changes that fail it: a copy pass that reads a message table before its
// done record, whose step-off boot fails on the dropped schema; a read that gives less where no
// message table stands.
func TestTheHeadServesOnTheDroppedSchema(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	full := &droppedSchemaSide{name: "the full schema", database: storetest.Open(t)}
	dropped := &droppedSchemaSide{name: "the dropped schema", database: storetest.Open(t)}
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-c1", droppedSchemaStamp, serverTag)
	logPath, logFrom := droppedSchemaPostgresLog(t, dropped.database)
	sides := []*droppedSchemaSide{full, dropped}
	listener := startReleaseOneListener(t, nil, "full", "dropped")
	broker := ciphertokentest.NewStubBroker(t)
	caller, daemon := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
	for _, side := range sides {
		env := listener.env(map[*droppedSchemaSide]string{full: "full", dropped: "dropped"}[side])
		seedDroppedSchemaSide(t, side, binary, env)
	}
	applyDroppedSchema(t, dropped.database)
	releaseOneExecDropped(t, dropped.database, "drop the texts queue", `drop table comment_block_texts_owed`)
	for _, side := range sides {
		releaseOneExecDropped(t, side.database, "owe a forms pass of a moved post",
			`insert into refs_forms_owed (kind, id) values ('comment', $1::uuid) on conflict do nothing`, side.shapes[storetest.ShapeIssueMessage][0])
		forgetReleaseOnePasses(t, side.database)
	}

	answers, contents := map[string][]httpAnswer{}, map[string][]any{}
	for _, side := range sides {
		env := releaseOneEnv(listener.env(map[*droppedSchemaSide]string{full: "full", dropped: "dropped"}[side]), releaseOneBrokerEnv(t, broker))
		side.process = startDispatchProcessWith(t, databaseURLOf(t, side.database), dispatchOptions{Binary: binary, Env: env})
		side.process.waitHealthy(t)
		awaitDroppedSchemaNone(t, side, "index the edited post",
			`select count(*) from comment_block_state where owed_at is not null and comment_id = '`+side.shapes[storetest.ShapeEdited][0]+`'::uuid`)
		awaitDroppedSchemaNone(t, side, "bring its search up to date", `select count(*) from search_items_queue where kind <> 'message'`)
		direct := releaseOneDirectPost(t, side.process, side.sessions[0], "A direct post.", "steer", nil)
		take := releaseOneDirectPost(t, side.process, side.sessions[0], "A direct post the session takes.", "steer", nil)
		for _, post := range []string{direct, take} {
			listener.awaitSends(t, post, 1, releaseOneRelayWait, side.name+": the direct post's send")
		}
		awaitDroppedSchemaNone(t, side, "end the attempt of the moved message it retries",
			`select count(*) from comment_deliveries where state = 'pending' and comment_id = '`+side.shapes[storetest.ShapePendingDirect][0]+`'::uuid`)
		ask := func(requests []droppedSchemaRequest) {
			awaitDroppedSchemaNone(t, side, "send or fail each delivery it owes", `select count(*) from delivery_intents where state = 'pending'`)
			for _, request := range requests {
				answer := releaseOneCall(t, side.process, request.method, request.path, request.body, request.header)
				answers[side.name] = append(answers[side.name], answer)
				contents[side.name] = append(contents[side.name], droppedSchemaContent(t, side, direct, take, request, answer))
			}
		}
		delegated := droppedSchemaDelegatedToken(t, broker, caller, side.sessions[0], side.project, http.MethodPost, "/api/v2/messages/"+take+"/replies")
		ask(droppedSchemaRequests(side, direct, take, delegated))
		ask(droppedSchemaReads(side, take, func(method, path string) http.Header {
			return droppedSchemaDaemonToken(t, broker, daemon, side.project, method, path)
		}))
	}
	for index, request := range append(droppedSchemaRequests(dropped, "", "", nil), droppedSchemaReads(dropped, "", func(string, string) http.Header { return nil })...) {
		got, want := answers[dropped.name][index], answers[full.name][index]
		if got.status != want.status {
			t.Errorf("%s: the dropped schema answered %s, the full schema %s", request.what, got, want)
		} else {
			for _, difference := range droppedSchemaDifferences("answer", contents[dropped.name][index], contents[full.name][index]) {
				t.Errorf("%s: %s", request.what, difference)
			}
		}
		if request.what == droppedSchemaDelegatedAnswer && want.status != http.StatusCreated {
			t.Errorf("%s: the full schema answered the session's delegated answer %s, want 201", request.what, want)
		}
		if request.what == droppedSchemaMovedRetry && want.status != http.StatusCreated {
			t.Errorf("%s: the full schema answered %s, want 201", request.what, want)
		}
		if request.what == droppedSchemaSteps && !strings.Contains(droppedSchemaText(contents[full.name][index]), `"conversation_sessions":["[session 1]"]`) {
			t.Errorf("%s on the full schema do not name the conversation of the session's direct posts: %s", request.what, want)
		}
		if moved, found := droppedSchemaName(storetest.ShapeIssueMessage, 0), droppedSchemaText(contents[full.name][index]); request.what == droppedSchemaSearch && !strings.Contains(found, moved) {
			t.Errorf("%s on the full schema does not find %s: %s", request.what, moved, found)
		}
	}
	receipts := func(side *droppedSchemaSide) []string {
		return releaseOneStrings(t, side.database, side.name+": read the receipt of each delivery intent", `
			select coalesce(e.type || ' ' || (e.payload ->> 'state'), 'none')
			from delivery_intents i left join events e on e.id = i.receipt_event_id
			order by 1`)
	}
	if got, want := receipts(dropped), receipts(full); !slices.Equal(got, want) {
		t.Errorf("the receipts of the delivery intents: the dropped schema %q, the full schema %q", got, want)
	}
	for _, side := range sides {
		moved := side.shapes[storetest.ShapePendingDirect][0]
		sent := releaseOneStrings(t, side.database, side.name+": read how the Retry of the moved message ended",
			`select state from comment_deliveries where comment_id = $1::uuid order by attempt desc limit 1`, moved)
		if !slices.Equal(sent, []string{"sent"}) {
			t.Errorf("%s: the Retry of a moved message ended %q, want sent", side.name, sent)
		}
	}

	settled := dropped.shapes[storetest.ShapeIssueMessage][0]
	testwait.Until(t, "the forms duty to settle the moved post", func() (int, bool) {
		owed := releaseOneCountDropped(t, dropped.database, `select count(*) from refs_forms_owed where kind = 'comment' and id = '`+settled+`'::uuid`)
		return owed, owed == 0
	})
	awaitReleaseOnePassRecorded(t, dropped.database, docs.BlockIndexLease, "the head's index tick on the dropped schema")
	awaitReleaseOnePassRecorded(t, dropped.database, docs.MovedPostsLease, "the head's moved posts' tick on the dropped schema")
	releaseOneAwaitPasses(t, dropped.database, "suggestion-outcomes", 2, "the head's maintenance sweeps on the dropped schema")
	releaseOneAwaitPasses(t, dropped.database, releaseOneDeliverySweepLease, 2, "the head's delivery sweeps on the dropped schema")
	owed := droppedSchemaOwedBuilds(t, dropped.database)
	if lines := slices.DeleteFunc(releaseOneErrorLines(dropped.process), func(line dispatchlog.Line) bool {
		return slices.ContainsFunc(owed, func(build lineWant) bool { return build.holds(line) })
	}); len(lines) > 0 {
		t.Errorf("the head on the dropped schema logged errors:\n%s", rawLines(lines))
	}
	lines := droppedSchemaLogLines(t, logPath)
	if logFrom > len(lines) {
		logFrom = 0
	}
	for _, line := range lines[logFrom:] {
		if strings.Contains(line, `relation "comment_block_texts_owed" does not exist`) {
			t.Errorf("the test server's Postgres log records a read of the dropped texts queue: %s", line)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal(answers[dropped.name][0].body, &decoded); err != nil || answers[dropped.name][0].status != http.StatusOK {
		t.Errorf("the moved comment's read on the dropped schema answered %s", answers[dropped.name][0])
	}
	if slices.ContainsFunc(answers[dropped.name], func(a httpAnswer) bool { return a.status >= 500 }) {
		t.Errorf("the head on the dropped schema answered a 5xx: %v", answers[dropped.name])
	}
}

func droppedSchemaOwedBuilds(t *testing.T, database *store.Store) []lineWant {
	t.Helper()
	owable, err := database.OwableIndexes()
	if err != nil {
		t.Fatalf("read the indexes that this tree's set owes: %v", err)
	}
	dropped := regexp.MustCompile(`^` + messageTable + `$`)
	var builds []lineWant
	for _, index := range owable {
		if dropped.MatchString(index.Table) {
			build := []string{"index", index.Name().String(), "table", index.Schema + "." + index.Table}
			builds = append(builds, logLine(indexBuildFailedLine, append(build, "sqlstate", "42P01")...), logLine(indexBuildOverdueLine, build...))
		}
	}
	return builds
}

func releaseOneExecDropped(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func releaseOneCountDropped(t *testing.T, database *store.Store, sql string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), sql).Scan(&count); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return count
}
