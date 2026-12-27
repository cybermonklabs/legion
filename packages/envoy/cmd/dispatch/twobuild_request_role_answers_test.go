//go:build twobuild

package main

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	earlierRoleApplication = "twobuild role earlier"
	currentRoleApplication = "twobuild role current"
	roleSession            = "twobuild-role-session"
	rolePushOrigin         = "https://push.example.test"
)

func roleEnv(application string) map[string]string {
	return map[string]string{
		"PGAPPNAME": application, blockIndexWakeSetting: "1",
		"DISPATCH_PUSH_VAPID_KEY":        "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE",
		"DISPATCH_PUSH_ENDPOINT_ORIGINS": rolePushOrigin,
	}
}

// noteRoleFunction records the role of each statement that writes in a request's transaction, which is one that names its
// viewer. A trigger of its own on each table calls it with the rights of the statement, and before the statement writes a
// row: ran_as_* also count a statement that the database then refuses, since a sequence is not rolled back. They count by
// the setting that the request took, since a function of the owner's changes current_user alone.
const noteRoleFunction = `
	create schema if not exists twobuild_harness;
	grant usage on schema twobuild_harness to dispatch_app;
	create table twobuild_harness.roles (
		seq bigint generated always as identity primary key,
		transaction_id xid8 not null default pg_current_xact_id(),
		application text not null default current_setting('application_name'),
		relation text not null,
		role text not null default current_user,
		setting text not null default current_setting('role')
	);
	grant insert on twobuild_harness.roles to dispatch_app;
	create sequence twobuild_harness.ran_as_owner;
	create sequence twobuild_harness.ran_as_dispatch_app;
	grant usage on sequence twobuild_harness.ran_as_owner, twobuild_harness.ran_as_dispatch_app to dispatch_app;
	create function twobuild_harness.note_role() returns trigger language plpgsql as $$
	begin
		if coalesce(current_setting('dispatch.viewer_person', true), '') <> '' then
			perform nextval(case when current_setting('role') = 'dispatch_app' then 'twobuild_harness.ran_as_dispatch_app'::regclass
				else 'twobuild_harness.ran_as_owner'::regclass end);
			insert into twobuild_harness.roles (relation) values (tg_table_name);
		end if;
		return null;
	end $$`

func noteRoles(t *testing.T, builds *twoBuilds) {
	t.Helper()
	migrateSQL(t, builds.database, noteRoleFunction)
	for _, table := range queryRows(t, builds, "list the tables", `select relname::text from pg_class
		where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and not relispartition order by relname`) {
		migrateSQL(t, builds.database, `create trigger twobuild_note_role before insert or update or delete on public.`+
			pgx.Identifier{table}.Sanitize()+` for each statement execute function twobuild_harness.note_role()`)
	}
}

// roleRequest is one request of the comparison. A name in braces in its path or body is an id that an earlier answer gave.
type roleRequest struct {
	method, path, body string
	status             int
	login, key         string
	asSession          bool
	keep               map[string]string
}

// roleSide sends the same requests to one server, each side on a database of its own, and names the ids of its answers by
// the order in which they came, so that the answers of two sides compare byte for byte.
type roleSide struct {
	builds  *twoBuilds
	process *dispatchProcess
	ids     map[string]string
	named   map[string]string
}

func newRoleSide(t *testing.T, builds *twoBuilds) *roleSide {
	t.Helper()
	side := &roleSide{builds: builds, process: builds.startPrevious(t, roleEnv(earlierRoleApplication)), ids: map[string]string{}, named: map[string]string{}}
	side.process.createProject(t, roleProject, "Written on two schemas")
	return side
}

func (s *roleSide) fill(text string) string {
	pairs := make([]string, 0, 2*len(s.ids))
	for name, id := range s.ids {
		pairs = append(pairs, "{"+name+"}", id)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

func (s *roleSide) placeholders(text string) string {
	text = orderID.ReplaceAllStringFunc(text, func(id string) string {
		if s.named[id] == "" {
			s.named[id] = fmt.Sprintf("<id %d>", len(s.named)+1)
		}
		return s.named[id]
	})
	return orderTime.ReplaceAllString(text, "<time>")
}

func keptMember(body []byte, path string) string {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return ""
	}
	for name := range strings.SplitSeq(path, ".") {
		object, isObject := value.(map[string]any)
		if !isObject {
			return ""
		}
		value = object[name]
	}
	text, _ := value.(string)
	return text
}

func (s *roleSide) send(t *testing.T, request roleRequest) string {
	t.Helper()
	header := asUser(dispatchTestLogin)
	if request.login != "" {
		header = asUser(request.login)
	}
	if request.asSession {
		header = http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	}
	if request.key != "" {
		header.Set("Idempotency-Key", request.key)
	}
	header.Set("Origin", s.process.url(""))
	body := s.fill(request.body)
	if name, isFile := strings.CutPrefix(body, "file:"); isFile {
		upload, contentType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, "text/plain", []byte("The bytes of "+name+"."))
		if err != nil {
			t.Fatal(err)
		}
		body = upload.String()
		header.Set("Content-Type", contentType)
	}
	answer := s.process.send(t, request.method, s.fill(request.path), body, header)
	if answer.status != request.status {
		t.Errorf("%s answers %s %s with %s, want %d", s.process.databaseURL, request.method, request.path, answer, request.status)
	}
	for name, path := range request.keep {
		if s.ids[name] = keptMember(answer.body, path); s.ids[name] == "" {
			t.Fatalf("%s %s answers no %s: %s", request.method, request.path, path, answer)
		}
	}
	return s.placeholders(answer.text())
}

var roleMovingHeaders = []string{"Date", "Etag", "Content-Length", "Last-Modified", "X-Request-Id"}

func (a httpAnswer) text() string {
	header := a.header.Clone()
	for _, name := range roleMovingHeaders {
		header.Del(name)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%d\n", a.status)
	_ = header.Write(&text)
	text.WriteString("\n")
	text.Write(a.body)
	return text.String()
}

func rolePushKeys(t *testing.T) string {
	t.Helper()
	secret := make([]byte, 32)
	secret[31] = 1
	key, err := ecdh.P256().NewPrivateKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	return jsonBody(t, map[string]string{"p256dh": encode(key.PublicKey().Bytes()), "auth": encode(make([]byte, 16))})
}

// writesOfEachKind files one item of each kind, uploads a file, keeps a push device and sends a write twice under one key.
func writesOfEachKind(t *testing.T, name string) []roleRequest {
	t.Helper()
	const issue = "/api/v1/issues/{issue}"
	session := `"actor":{"kind":"session","id":"` + roleSession + `"}`
	said := roleRequest{method: http.MethodPost, path: issue + "/comments", body: `{"body":"Said once by ` + name + `."}`, status: http.StatusCreated, key: name + "-once"}
	return []roleRequest{
		{method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated, keep: map[string]string{"issue": "key", "spec": "primary_artifact_id"},
			body: `{"project":"` + roleProject + `","title":"An issue by ` + name + `","spec":"# Spec\n\nThe lighthouse of ` + name + `.\n","force":true}`},
		{method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated, keep: map[string]string{"child": "key"},
			body: `{"project":"` + roleProject + `","title":"A child by ` + name + `","parent":"{issue}","force":true}`},
		{method: http.MethodPost, path: issue + "/comments", body: `{"body":"A comment by ` + name + ` on {child}."}`, status: http.StatusCreated, keep: map[string]string{"comment": "id"}},
		{method: http.MethodPost, path: issue + "/messages", body: `{"body":"A message by ` + name + `."}`, status: http.StatusCreated, keep: map[string]string{"message": "id"}},
		{method: http.MethodPost, path: issue + "/asks", status: http.StatusCreated, keep: map[string]string{"ask": "id"},
			body: `{"question":"Which way does ` + name + ` go?","options":[{"label":"Yes"},{"label":"No"}]}`},
		{method: http.MethodPost, path: "/api/v1/projects/" + roleProject + "/artifacts", status: http.StatusCreated, keep: map[string]string{"document": "artifact.id"},
			body: `{"name":"handbook-` + name + `.md","content":"# Handbook\n\nWritten by ` + name + `.\n"}`},
		{method: http.MethodPost, path: issue + "/artifacts", body: "file:brief-" + name + ".txt", status: http.StatusCreated, keep: map[string]string{"file": "artifact.id"}},
		{method: http.MethodPost, path: issue + "/handoffs/planning", asSession: true, status: http.StatusCreated, keep: map[string]string{"handoff": "id"},
			body: `{"body":"{\"plan\":\"Of ` + name + `.\"}",` + session + `}`},
		{method: http.MethodPost, path: "/api/v1/priorities", body: `{"id":"priority-` + name + `","title":"A priority by ` + name + `"}`, status: http.StatusCreated, keep: map[string]string{"priority": "id"}},
		{method: http.MethodPost, path: "/api/v2/me/push-subscriptions", status: http.StatusOK, keep: map[string]string{"device": "id"},
			body: `{"endpoint":"` + rolePushOrigin + `/` + name + `","keys":` + rolePushKeys(t) + `,"device_label":"The device of ` + name + `"}`},
		said, said,
	}
}

// changesOfEachKind reads and changes each item that writesOfEachKind filed last.
func changesOfEachKind(name string) []roleRequest {
	const issue = "/api/v1/issues/{issue}"
	session := `"actor":{"kind":"session","id":"` + roleSession + `"}`
	read := func(paths ...string) []roleRequest {
		requests := make([]roleRequest, len(paths))
		for at, path := range paths {
			requests[at] = roleRequest{method: http.MethodGet, path: path, status: http.StatusOK}
		}
		return requests
	}
	reads := read(issue, issue+"/comments", issue+"/messages", issue+"/asks", issue+"/artifacts", "/api/v1/comments/{comment}", "/api/v1/messages/{message}",
		"/api/v1/asks/{ask}", "/api/v1/artifacts/{spec}/text", "/api/v1/artifacts/{document}", "/api/v1/artifacts/{document}/text",
		"/api/v1/artifacts/{file}/versions/1", issue+"/handoffs/planning", "/api/v1/priorities/{priority}")
	changes := []roleRequest{
		{method: http.MethodPatch, path: issue, body: `{"title":"An issue that ` + name + ` changed","labels":["rolled"]}`, status: http.StatusOK},
		{method: http.MethodPatch, path: "/api/v2/issues/{child}", body: `{"status":"todo"}`, status: http.StatusOK, key: name + "-status"},
		{method: http.MethodPatch, path: "/api/v1/comments/{comment}", body: `{"body":"A comment that ` + name + ` changed."}`, status: http.StatusOK},
		{method: http.MethodPatch, path: "/api/v1/messages/{message}", body: `{"body":"A message that ` + name + ` changed."}`, status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/asks/{ask}/answer", body: `{"selected":["Yes"],"expected_edited_at":null}`, status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/artifacts/{document}/edits", body: `{"ops":[{"op":"insert","after":"end","markdown":"Added by ` + name + `.\n"}]}`, status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/artifacts/{spec}/edits", body: `{"ops":[{"op":"insert","after":"end","markdown":"Added by ` + name + `.\n"}]}`, status: http.StatusOK},
		{method: http.MethodPost, path: issue + "/handoffs/planning", asSession: true, body: `{"body":"{\"plan\":\"Changed by ` + name + `.\"}",` + session + `}`, status: http.StatusCreated},
		{method: http.MethodPatch, path: "/api/v1/priorities/{priority}", body: `{"title":"A priority that ` + name + ` changed"}`, status: http.StatusOK},
		{method: http.MethodPut, path: "/api/v1/me/issues/{issue}/state", body: `{"pinned":true}`, status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/comments/{comment}/resolve", body: `{}`, status: http.StatusOK},
		{method: http.MethodDelete, path: "/api/v2/me/push-subscriptions/{device}", status: http.StatusNoContent},
	}
	return slices.Concat(reads, changes, reads)
}

type rolePair struct{ own, rolled *roleSide }

func (p rolePair) compare(t *testing.T, what string, requests []roleRequest) {
	t.Helper()
	for at, request := range requests {
		own, rolled := p.own.send(t, request), p.rolled.send(t, request)
		if own != rolled {
			t.Errorf("%s, request %d, %s %s: the answer on this release's schema is\n%s\n\nwhere on its own schema the build answers\n%s", what, at+1, request.method, request.path, rolled, own)
		}
	}
}

func (p rolePair) each(do func(side *roleSide)) {
	do(p.own)
	do(p.rolled)
}

// compareSearches searches on both sides and compares what another person may do with the record and with a run of the
// command bar: both are refused while every project is public.
func (p rolePair) compareSearches(t *testing.T) {
	t.Helper()
	p.each(func(side *roleSide) { awaitNothingOwed(t, side.builds.database) })
	search := roleRequest{method: http.MethodGet, path: "/api/v1/search?q=lighthouse&project=" + roleProject, status: http.StatusOK, keep: map[string]string{"search": "search_id"}}
	p.compare(t, "the search", []roleRequest{search})
	p.each(func(side *roleSide) {
		side.ids["hit"] = awaitStoredID(t, side.builds, "the record of the search, with its results", `
			select jsonb_build_object('kind', result_kinds[1], 'id', result_ids[1], 'rank', page_offset + 1)::text
			from search_records where id = $1::uuid and cardinality(result_ids) > 0`, side.ids["search"])
		side.ids["run"] = uuid.NewString()
		migrateSQL(t, side.builds.database, `insert into going_runs (id, author_login, words, level, mode, state, shape)
			values ($1::uuid, $2, 'What does the lighthouse say?', 'standard', 'ask', 'done', 1)`, side.ids["run"], dispatchTestLogin)
	})
	const hits, run = "/api/v2/search-records/{search}/opened-hits", "/api/v2/going-runs/{run}"
	p.compare(t, "another person's search and run", []roleRequest{
		{method: http.MethodPost, path: hits, body: "{hit}", login: readBackReviewer, status: http.StatusForbidden},
		{method: http.MethodGet, path: run, login: readBackReviewer, status: http.StatusNotFound},
		{method: http.MethodPost, path: hits, body: "{hit}", status: http.StatusCreated},
		{method: http.MethodGet, path: run, status: http.StatusOK},
	})
}

func (s *roleSide) requireSaidOnce(t *testing.T, name string) {
	t.Helper()
	if rows := queryRows(t, s.builds, "count a comment sent twice", `select count(*)::text from comments where body = $1`, "Said once by "+name+"."); rows[0] != "1" {
		t.Errorf("a comment that was sent twice under one key stands %s times on %s, want once", rows[0], s.process.databaseURL)
	}
}

// requireRoles holds each side's requests to their role. On its own schema the build works as dispatch_app, with steps as
// the owner in between and back. The same requests on this release's schema work as the owner from first to last.
func (p rolePair) requireRoles(t *testing.T) {
	t.Helper()
	const back = `select exists (select from twobuild_harness.roles a join twobuild_harness.roles b using (transaction_id)
		join twobuild_harness.roles c using (transaction_id)
		where a.seq < b.seq and b.seq < c.seq and a.setting = $1 and b.setting = 'none' and c.setting = $1)`
	if !migrateRead[bool](t, p.own.builds.database, back, store.RequestRole) {
		t.Errorf("no transaction of the build works as %s, then as the owner, then as %s again on its own schema, so the requests hold no step as the owner", store.RequestRole, store.RequestRole)
	}
	owner := migrateRead[string](t, p.rolled.builds.database, `select tableowner::text from pg_tables where schemaname = 'public' and tablename = 'comments'`)
	seen := queryRows(t, p.rolled.builds, "read the roles of the earlier build", `select distinct role || ' ' || setting from twobuild_harness.roles where application = $1 order by 1`, earlierRoleApplication)
	if len(seen) != 1 || seen[0] != owner+" none" {
		t.Errorf("on this release's schema the earlier build works as %q, want %q alone", seen, owner+" none")
	}
}

// TestTheEarlierBuildAnswersOnThisReleasesSchemaAsOnItsOwn: while nothing is private, a server of the build before answers
// each request on this release's schema as on its own, whether it or a server of this release wrote the rows. For that it
// works as the tables' owner, and a server of this release beside it as dispatch_app.
func TestTheEarlierBuildAnswersOnThisReleasesSchemaAsOnItsOwn(t *testing.T) {
	t.Parallel()
	own, rolled := newRoleBuilds(t), newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 3)
	pair := rolePair{newRoleSide(t, own), newRoleSide(t, rolled)}
	pair.compare(t, "before the release", writesOfEachKind(t, "before"))

	rolled.migrateLane(t, rolled.executable)
	if paused := queryRows(t, rolled, "read whether the key fill is paused", `select paused::text from key_fill_control`); !slices.Equal(paused, []string{"true"}) {
		t.Fatalf("after the release key_fill_control holds %v, want the fill paused", paused)
	}
	pair.each(func(side *roleSide) { noteRoles(t, side.builds) })
	pair.compare(t, "the rows from before the release", changesOfEachKind("after"))
	pair.compare(t, "new rows", writesOfEachKind(t, "after"))
	pair.compareSearches(t)
	pair.each(func(side *roleSide) { side.requireSaidOnce(t, "after") })
	pair.requireRoles(t)

	earlier := pair.rolled.process
	pair.rolled.process = rolled.startCurrent(t, roleEnv(currentRoleApplication))
	for _, request := range writesOfEachKind(t, "current") {
		pair.own.send(t, request)
		pair.rolled.send(t, request)
	}
	if began := queryRows(t, rolled, "read the roles of this release's build", `select distinct setting from (
			select distinct on (transaction_id) setting from twobuild_harness.roles where application = $1 order by transaction_id, seq) first
		order by 1`, currentRoleApplication); !slices.Equal(began, []string{store.RequestRole}) {
		t.Errorf("beside the earlier build this release's requests begin as %q, want %s alone", began, store.RequestRole)
	}
	stop(t, earlier, pair.rolled.process)
	pair.rolled.process = rolled.startPrevious(t, roleEnv(earlierRoleApplication))
	pair.each(func(side *roleSide) { side.named = map[string]string{} })
	pair.compare(t, "the rows of this release's build", changesOfEachKind("again"))
	pair.requireRoles(t)

	for what, process := range map[string]*dispatchProcess{"the build that stopped": earlier, "the build that came back": pair.rolled.process} {
		if refused := refusedStatements(process.Output.String()); len(refused) > 0 {
			t.Errorf("the log of %s names refused statements:\n%s", what, strings.Join(refused, "\n"))
		}
	}
	finishKeyFill(t, rolled)
	pair.compare(t, "once the key fill has ended", writesOfEachKind(t, "filled"))
	pair.compare(t, "the rows from after the key fill", changesOfEachKind("filled"))
}
