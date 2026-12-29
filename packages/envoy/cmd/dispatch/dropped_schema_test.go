// This tree's server on the schema the release after release 1 of the comment-backed posts leaves
// (internal/dispatch/store/testdata/dropped_schema.sql): every message table and column dropped,
// the bridge gone, and each shared function and view that read a message table reading comments
// alone. The server reads and writes no message table, so it serves there as on the full schema.
// Its own run on a build Job is dispatch_test --test_filter='^TestTheHeadServesOnTheDroppedSchema$'.

package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// droppedSchemaScript is the dropped schema's script, from this package's directory.
const droppedSchemaScript = "../../internal/dispatch/store/testdata/dropped_schema.sql"

// droppedSchemaStamp is the commit the stamped head carries: dispatch_test's envoy-dispatch-c1
// (_STAMPED in BUILD.bazel), as the fleet rows of the multiprocess tag stamp it.
const droppedSchemaStamp = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"

const (
	messageTable = `(?:"?public"?\.)?"?(?:messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys|user_agent_thread_dismissed)\b"?`
	// messageColumnTable is each table that holds a column naming a message beside the rows of other posts.
	messageColumnTable = `(?:"?public"?\.)?"?(?:post_body_history|going_request_posts|ask_rewrites|outbox_role_undelivered_notes|user_agent_thread_dismissed|item_person_mentions)\b"?`
)

var (
	namesMessage = regexp.MustCompile(`\b(?:from|join|into|update|table|references|using)\s(?:only\s)?` + messageTable +
		`|\bfrom\s(?:"?\w+"?(?:\."?\w+"?)?(?:\s(?:as\s)?\w+)?\s?,\s?)+` + messageTable +
		`|\b\w+\.(?:message_id|question_message)\b|(?:^|[^\w/.])"?messages"?\.\w+`)
	namesColumnTable   = regexp.MustCompile(`\b(?:into|update|from|join)\s(?:only\s)?` + messageColumnTable)
	namesMessageColumn = regexp.MustCompile(`(?:^|[^\w'".])(?:message_id|question_message)(?:$|[^\w'"])`)
)

// messageReaders is each function and view of the public schema whose body, lower-cased with its
// whitespace collapsed, names a message table or a column that names a message, with that place.
func messageReaders(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'function ' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')', p.prosrc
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

// applyDroppedSchema runs the dropped schema's script on database in one transaction.
func applyDroppedSchema(t *testing.T, database *store.Store) {
	t.Helper()
	script, err := os.ReadFile(droppedSchemaScript)
	if err != nil {
		t.Fatalf("read the dropped schema's script: %v", err)
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, string(script)); err != nil {
		t.Fatalf("apply the dropped schema's script: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the dropped schema: %v", err)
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

// droppedSchemaSide is one database the dropped-schema row seeds and serves: the full schema, or
// the dropped one.
type droppedSchemaSide struct {
	name     string
	database *store.Store
	process  *dispatchProcess
	project  string
	issue    string
	shapes   storetest.MessageShapes
	sessions [3]string
}

// seedDroppedSchemaSide makes the side's issue through a process of the stamped head, writes one
// post of each message shape by SQL as the base leaves them (storetest.SeedMessageShapes), which
// the bridge carries, and runs the copy's release pass to done (copyMovedPosts: the copy, the drain
// of the block texts it queued, and its done mark), so the copy is done before any message table is
// dropped. The shapes are written after the side's migrations, where the copy's record starts done;
// a deployment's messages precede them, so the record starts at the copy's first step, as it is set
// here before the pass.
func seedDroppedSchemaSide(t *testing.T, side *droppedSchemaSide, binary string, env map[string]string) {
	t.Helper()
	side.process = startDispatchProcessWith(t, databaseURLOf(t, side.database), dispatchOptions{Binary: binary, Env: env})
	side.process.waitHealthy(t)
	side.project = uniqueProjectKey(t, "DRP")
	side.process.createProject(t, side.project, "Dropped schema")
	side.issue, _ = side.process.createIssueIn(t, side.project, "The dropped schema's issue", "# Spec\n\nThe moved posts' issue.\n")
	side.sessions = [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	side.shapes = storetest.SeedMessageShapes(t, side.database, storetest.MessageShapesOn{
		IssueKey: side.issue, Login: dispatchTestLogin, Sessions: side.sessions, Role: "r-dropped",
	})
	releaseOneExecDropped(t, side.database, "start the copy's record at its first step", `update moved_posts_copy set step = '', cursor = null, done = false`)
	if err := copyMovedPosts(testwait.Context(t), side.database); err != nil {
		t.Fatalf("%s: the copy's release pass: %v", side.name, err)
	}
	if releaseOneCountDropped(t, side.database, `select count(*) from moved_posts_copy where done`) != 1 {
		t.Fatalf("%s: the copy's release pass ended and the copy is not done", side.name)
	}
	stop(t, side.process)
}

// droppedSchemaRequest is one request the row sends both sides, built from each side's own ids.
type droppedSchemaRequest struct {
	what, method, path string
	body               any
	header             http.Header
}

// droppedSchemaDelegatedAnswer is the request of droppedSchemaRequests that answers under the
// session's delegated token, which both sides must store. droppedSchemaSearch is its search, which
// must find the moved issue message on both.
const (
	droppedSchemaDelegatedAnswer = "an answer at the v2 message reply route"
	droppedSchemaSearch          = "a search"
)

// droppedSchemaRequests is every read and write the row sends a side, in order: the reads of a
// moved post, a side question, a history, the Agents page and a search, and each write of the
// comment-backed message routes, a keyed repeat, a take, a direct answer, a message-route answer
// under delegated, the headers of the session's delegated token (droppedSchemaDelegatedToken),
// and a Retry.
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
		{"the Agents page list", http.MethodGet, "/api/v1/agents/" + s + "/comments", nil, asUser(dispatchTestLogin)},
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
		{"a broadcast", http.MethodPost, "/api/v1/broadcasts", map[string]any{"body": "A broadcast on the dropped schema.", "delivery": "steer", "session_ids": []string{s}}, keyedAs("dropped-broadcast")},
		{"a message Retry", http.MethodPost, "/api/v1/messages/" + direct + "/deliveries", map[string]any{"delivery": "steer"}, asUser(dispatchTestLogin)},
		{"a take at the comment take route", http.MethodPut, "/api/v1/comments/" + take + "/deliveries/1/state",
			map[string]any{"state": "accepted", "actor": map[string]string{"kind": "session", "id": s}}, agentBearer()},
		{"an answer at direct-replies", http.MethodPost, "/api/v1/comments/" + direct + "/direct-replies", answer, agentBearer()},
		{droppedSchemaDelegatedAnswer, http.MethodPost, "/api/v2/messages/" + take + "/replies",
			map[string]any{"attempt": 1, "body": "The session's delegated answer on the dropped schema."}, delegated},
		{"a message delete", http.MethodDelete, "/api/v1/messages/" + side.shapes[storetest.ShapeDeleted][0], nil, asUser(dispatchTestLogin)},
	}
}

// droppedSchemaReads is what the row reads of a side once the writes of droppedSchemaRequests and
// their deliveries are done: each comment of the issue, the session's conversations with the
// attempts, the taken post among them, and the taken post by itself.
func droppedSchemaReads(side *droppedSchemaSide, take string) []droppedSchemaRequest {
	return []droppedSchemaRequest{
		{"the issue's comments after the writes", http.MethodGet, "/api/v1/issues/" + side.issue + "/comments", nil, asUser(dispatchTestLogin)},
		{"the Agents page list after the writes", http.MethodGet, "/api/v1/agents/" + side.sessions[0] + "/comments", nil, asUser(dispatchTestLogin)},
		{"the taken post", http.MethodGet, "/api/v1/comments/" + take, nil, asUser(dispatchTestLogin)},
	}
}

// awaitDroppedSchemaNone waits until owed, a count on side's database, is 0: until then an answer
// shows how far the head has come with its own work.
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

// droppedSchemaName is what a side's answers call the index-th post of shape in place of its id.
func droppedSchemaName(shape storetest.MessageShape, index int) string {
	return fmt.Sprintf("[%s, post %d]", shape, index+1)
}

// droppedSchemaContent is the content of what side answered request, in a form that two sides share:
// the ids of the seed, of direct and of take by name, any other id, time and envelope by its kind
// alone, and a write's events by their types (nameDroppedSchemaEvents).
func droppedSchemaContent(t *testing.T, side *droppedSchemaSide, direct, take string, request droppedSchemaRequest, answer httpAnswer) any {
	t.Helper()
	names := []string{side.project, "[project]", direct, "[direct post]", take, "[taken post]"}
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

// nameDroppedSchemaEvents puts the types of the events that recipients, the write_recipients of a
// write's answer, names in place of their ids, which count every event of the database. An attempt's
// receipt (comment.delivery) is among them only where the relay was done within the request's wait.
// So it is left out, and so are the items of an answer that names no other event; the row compares
// the receipts once the relay is done.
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

// droppedSchemaComparable is value without what differs between two runs of one build: how long a
// search took and its scores, and the order of a list, which can go by a time or an id. The answer
// to a write (written) shows an attempt as sent only where the relay was done within the request's
// wait, so it keeps no state of one that is pending or sent; droppedSchemaReads show it.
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

// droppedSchemaText is value, decoded from JSON, as JSON.
func droppedSchemaText(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

// droppedSchemaNothing stands for a member or an element that one side's content does not hold.
const droppedSchemaNothing = "(nothing)"

// droppedSchemaDifferences is a line for each member below path in which dropped and full, the
// contents of the two sides' answers, differ. An element of a list that both hold is no difference,
// wherever it stands.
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

// droppedSchemaWithout is list without the elements that other holds too, one for one.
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

// keyedAs is the test's person under the Idempotency-Key key.
func keyedAs(key string) http.Header {
	header := asUser(dispatchTestLogin)
	header.Set("Idempotency-Key", key)
	return header
}

// droppedSchemaDelegatedToken is the token the stub broker answers, as the real broker issues one
// (ciphertest.NewDelegationRig), for a Legion daemon of project acting for session on the
// person's behalf, bound to caller's key, and the headers a request presents it with to path: its
// Authorization and a fresh DPoP proof of it.
func droppedSchemaDelegatedToken(t *testing.T, broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project, method, path string) http.Header {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"active": true, "sub": session, "session": session,
		"act":    map[string]any{"sub": "legion-daemon:" + project},
		"person": dispatchTestLogin, "project_scope": "delegated", "projects": []string{project},
		"scope": "", "exp": time.Now().Add(time.Hour).Unix(), "valid_for": 8,
		"client_id": ciphertoken.ExchangeClientID, "jkt": caller.JKT(),
	})
	if err != nil {
		t.Fatal(err)
	}
	token := "delegated-" + session
	broker.SaysRaw(token, string(body))
	signed := caller.Signed(t, method, releaseOneBrokerOrigin+path, token)
	return http.Header{"Authorization": signed.Header.Values("Authorization"), "Dpop": signed.Header.Values("DPoP")}
}

// droppedSchemaPostgresLog is the test server's Postgres log (bazel/postgres/pg_server.sh), and
// the line it holds now, so a read names only what was written after.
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

// droppedSchemaLogLines is every line of the log at path; it fails the test where there is none.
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
// status and the content it answers on the full one, its search finding the moved issue message and
// the session's answer at the v2 message reply route under its broker-delegated token stored on
// both; each delivery intent ends with the receipt it ends with on the full schema; the
// forms-index settle, the path of refs_result_forms_relay, runs with no error; the head
// holds the block-index lease and the moved posts' (docs.MovedPostsLease) for a tick each, which log
// no error; and no undefined_table error for comment_block_texts_owed joins the test server's
// Postgres log. Production changes that fail it: a copy pass that reads a message table before its
// done record, whose step-off boot fails on the dropped schema; a read that gives less where no
// message table stands.
func TestTheHeadServesOnTheDroppedSchema(t *testing.T) {
	t.Parallel()
	// The two sides' heads serve at once while the row sends its requests.
	dispatchSlots.reserve(t, 2)
	full := &droppedSchemaSide{name: "the full schema", database: storetest.Open(t)}
	dropped := &droppedSchemaSide{name: "the dropped schema", database: storetest.Open(t)}
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-c1", droppedSchemaStamp, serverTag)
	logPath, logFrom := droppedSchemaPostgresLog(t, dropped.database)
	sides := []*droppedSchemaSide{full, dropped}
	listener := startReleaseOneListener(t, nil, "full", "dropped")
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	for _, side := range sides {
		env := listener.env(map[*droppedSchemaSide]string{full: "full", dropped: "dropped"}[side])
		seedDroppedSchemaSide(t, side, binary, env)
	}
	applyDroppedSchema(t, dropped.database)
	releaseOneExecDropped(t, dropped.database, "drop the texts queue", `drop table comment_block_texts_owed`)
	for _, side := range sides {
		releaseOneExecDropped(t, side.database, "owe a forms pass of a moved post",
			`insert into refs_forms_owed (kind, id) values ('comment', $1::uuid) on conflict do nothing`, side.shapes[storetest.ShapeIssueMessage][0])
		// The seed's process served this period of each leased loop, so the head's loops would skip
		// their first pass and wait out a whole interval.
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
		ask(droppedSchemaReads(side, take))
	}
	for index, request := range append(droppedSchemaRequests(dropped, "", "", nil), droppedSchemaReads(dropped, "")...) {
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

	settled := dropped.shapes[storetest.ShapeIssueMessage][0]
	testwait.Until(t, "the forms duty to settle the moved post", func() (int, bool) {
		owed := releaseOneCountDropped(t, dropped.database, `select count(*) from refs_forms_owed where kind = 'comment' and id = '`+settled+`'::uuid`)
		return owed, owed == 0
	})
	awaitReleaseOnePassRecorded(t, dropped.database, docs.BlockIndexLease, "the head's index tick on the dropped schema")
	awaitReleaseOnePassRecorded(t, dropped.database, docs.MovedPostsLease, "the head's moved posts' tick on the dropped schema")
	releaseOneAwaitPasses(t, dropped.database, "suggestion-outcomes", 2, "the head's maintenance sweeps on the dropped schema")
	releaseOneAwaitPasses(t, dropped.database, releaseOneDeliverySweepLease, 2, "the head's delivery sweeps on the dropped schema")
	if lines := releaseOneErrorLines(dropped.process); len(lines) > 0 {
		t.Errorf("the head on the dropped schema logged errors:\n%s", strings.Join(lines, "\n"))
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

// releaseOneExecDropped runs sql on database, failing the test on an error.
func releaseOneExecDropped(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// releaseOneCountDropped is the one number sql answers on database.
func releaseOneCountDropped(t *testing.T, database *store.Store, sql string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), sql).Scan(&count); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return count
}
