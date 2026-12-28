//go:build twobuild

package main

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file is the frame of a test that rolls one release out beside servers of the build before it. The release's test
// gives it the older build, the release's role step, and any requests of its own.

const (
	rolloutProject            = "ROLE"
	rolloutSession            = "twobuild-rollout-session"
	rolloutPushOrigin         = "https://push.example.test"
	earlierRolloutApplication = "twobuild rollout earlier"
	currentRolloutApplication = "twobuild rollout current"
)

// rolloutStep is how a release takes rights from the request role while servers of earlier builds still serve. Its own
// servers ask for their role by the step own and get ownOpen while nothing is hidden; servers that may still run beside
// them ask by one of older and then get the owner's. The migration
// replaces has the database name another role for those, waits lets each transaction under the old name end, and closes is
// the first that takes a right: it closes table, and write is an insert into it.
type rolloutStep struct {
	own                     int
	ownOpen                 string
	older                   []int
	replaces, waits, closes int
	table, write            string
}

// stepFaults asks the database for the role of each step, as a transaction that has a reader. Where something could be
// hidden each gets the request role, and a step that no release has taken, or none at all, gets it always.
func (step rolloutStep) stepFaults(t *testing.T, database *store.Store, when string, hidden bool) []string {
	t.Helper()
	want := map[string]string{strconv.Itoa(step.own): step.ownOpen, strconv.Itoa(step.own + 1): store.RequestRole, "0": store.RequestRole, "null": store.RequestRole}
	for _, older := range step.older {
		want[strconv.Itoa(older)] = "none"
	}
	if hidden {
		for asked := range want {
			want[asked] = store.RequestRole
		}
	}
	var faults []string
	for _, asked := range slices.Sorted(maps.Keys(want)) {
		if role := migrateRead[string](t, database, `select coalesce(public.dispatch_role_for_build(`+asked+`), 'null')
			from (select set_config('dispatch.viewer_open', 'true', true)) reader`); role != want[asked] {
			faults = append(faults, fmt.Sprintf("%s, a call with step %s answers %s, want %s", when, asked, role, want[asked]))
		}
	}
	return faults
}

func rolloutEnv(application string) map[string]string {
	return map[string]string{
		"PGAPPNAME": application, blockIndexWakeSetting: "1",
		"DISPATCH_PUSH_VAPID_KEY":        "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE",
		"DISPATCH_PUSH_ENDPOINT_ORIGINS": rolloutPushOrigin,
	}
}

// rolloutBuilds takes a build of any release, also of one that asks for no role. It starts no server, so a test can write
// rows of its own before startRollout.
func rolloutBuilds(t *testing.T, older previousBuild) *twoBuilds {
	t.Helper()
	builds := twoBuildsOn(t, older, twoBuildCurrentBeside(t, older), previousOnlyDatabase(t, older))
	requireEarlierBuildAlone(t, builds.database, older.commit)
	return builds
}

// requireMigrations refuses a step whose numbers name no migration, or one that does something else. A test that waits for
// such a number would pass without having seen anything.
func (step rolloutStep) requireMigrations(t *testing.T) {
	t.Helper()
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for version, holds := range map[int]string{step.replaces: "function public.dispatch_role_for_build(", step.waits: "pg_sleep(", step.closes: step.table} {
		if !slices.ContainsFunc(set, func(migration pgmigrate.Migration) bool {
			return migration.Version == version && strings.Contains(migration.SQL, holds)
		}) {
			t.Fatalf("the step names migration %d for its %q, and no migration of this tree has that number and that text", version, holds)
		}
	}
}

// newRolloutBuilds skips beside a build that is not of the release right before this one, since the step that the test is
// about then does nothing: such a build works as the tables' owner anyway, or has the step already.
func newRolloutBuilds(t *testing.T, older previousBuild, step rolloutStep) *twoBuilds {
	t.Helper()
	step.requireMigrations(t)
	builds := rolloutBuilds(t, older)
	needs := fmt.Sprintf("NOT RUN, so this proves nothing: name the release right before this one with legion-remote-test --two-builds-previous <commit>. Its servers ask public.dispatch_role_for_build for their role by the step %v, and its schema lacks migration %d", step.older, step.replaces)
	if migrateRead[bool](t, builds.database, `select exists (select from schema_migrations where version = $1)`, step.replaces) {
		t.Skipf("%s; the %s has that migration already", needs, builds.previousName())
	}
	if !migrateRead[bool](t, builds.database, `select to_regprocedure('public.dispatch_role_for_build(integer)') is not null`) {
		t.Skipf("%s; the %s has no such function and works as the tables' owner, whom nothing of this release refuses", needs, builds.previousName())
	}
	return builds
}

// sqlState finds the state in the text of an error, SQLSTATE 42501, and in the attribute that a failed request is logged
// with, error.sqlstate=42501.
var sqlState = regexp.MustCompile(`(?:SQLSTATE |sqlstate=)([0-9A-Z]{5})`)

// refusedStatements are the lines of log that name a statement which the database refused. Not among them is a lost race,
// a lock that did not come in time or a statement that was cancelled: the server tries those again. For a missing right the
// server logs no SQLSTATE, and for a refusal by a policy nothing at all: that one shows in the answer alone.
func refusedStatements(log string) []string {
	var refused []string
	for line := range strings.Lines(log) {
		if strings.Contains(line, "the request role lacks a privilege") || slices.ContainsFunc(sqlState.FindAllStringSubmatch(line, -1), func(state []string) bool {
			return !slices.Contains([]string{"40", "55", "57"}, state[1][:2])
		}) {
			refused = append(refused, strings.TrimSpace(line))
		}
	}
	return refused
}

// rolloutRequest is one request to a server. A name in braces in its path, body or key is an id that an earlier answer
// gave, which keep names by the member that holds it. A fault names the table that the request is for, where it has one.
type rolloutRequest struct {
	method, path, body string
	status             int
	login, key         string
	asSession          bool
	keep               map[string]string
	table              string
}

func (r rolloutRequest) route() string {
	route := r.method + " " + r.path
	if r.key != "" {
		route += " under an Idempotency-Key"
	}
	if r.table != "" {
		route += ", for the table " + r.table
	}
	return route
}

// rolloutSide sends requests to one server at a time over one database, and names the ids of its answers by the order in
// which they came, so that the answers of two sides compare byte for byte.
type rolloutSide struct {
	builds  *twoBuilds
	process *dispatchProcess
	ids     map[string]string
	named   map[string]string
}

func newRolloutSide(t *testing.T, builds *twoBuilds) *rolloutSide {
	t.Helper()
	side := &rolloutSide{builds: builds, process: builds.startPrevious(t, rolloutEnv(earlierRolloutApplication)), ids: map[string]string{}, named: map[string]string{}}
	side.process.createProject(t, rolloutProject, "Written while a release rolls out")
	return side
}

func (s *rolloutSide) fill(text string) string {
	pairs := make([]string, 0, 2*len(s.ids))
	for name, id := range s.ids {
		pairs = append(pairs, "{"+name+"}", id)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

var (
	rolloutEventIDs = regexp.MustCompile(`"\w*event_ids?":(?:\d+|\[[\d,]*\])`)
	rolloutNumber   = regexp.MustCompile(`\d+`)
	rolloutDuration = regexp.MustCompile(`"took_ms":\d+`)
)

func (s *rolloutSide) placeholders(text string) string {
	name := func(id string) string {
		if s.named[id] == "" {
			s.named[id] = fmt.Sprintf("<id %d>", len(s.named)+1)
		}
		return s.named[id]
	}
	text = rolloutEventIDs.ReplaceAllStringFunc(text, func(member string) string {
		return rolloutNumber.ReplaceAllStringFunc(member, func(id string) string { return name("event " + id) })
	})
	text = rolloutDuration.ReplaceAllString(text, `"took_ms":"<time>"`)
	return orderTime.ReplaceAllString(orderID.ReplaceAllStringFunc(text, name), "<time>")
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

// request sends r and keeps the ids of its answer, whatever the answer is.
func (s *rolloutSide) request(t *testing.T, r rolloutRequest) httpAnswer {
	t.Helper()
	header := asUser(dispatchTestLogin)
	if r.login != "" {
		header = asUser(r.login)
	}
	if r.asSession {
		header = http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	}
	if r.key != "" {
		header.Set("Idempotency-Key", s.fill(r.key))
	}
	header.Set("Origin", s.process.url(""))
	body := s.fill(r.body)
	if name, isFile := strings.CutPrefix(body, "file:"); isFile {
		upload, contentType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, "text/plain", []byte("The bytes of "+name+"."))
		if err != nil {
			t.Fatal(err)
		}
		body = upload.String()
		header.Set("Content-Type", contentType)
	}
	answer := s.process.send(t, r.method, s.fill(r.path), body, header)
	for name, path := range r.keep {
		s.ids[name] = keptMember(answer.body, path)
	}
	return answer
}

// send sends r, requires its status and its ids, and answers the text that compares with another side's.
func (s *rolloutSide) send(t *testing.T, r rolloutRequest) string {
	t.Helper()
	answer := s.request(t, r)
	if answer.status != r.status {
		t.Errorf("the %s answers %s with %s, want %d", s.builds.buildName(s.process), r.route(), answer, r.status)
	}
	for name := range maps.Keys(r.keep) {
		if s.ids[name] == "" {
			t.Fatalf("the answer of %s names no %s: %s", r.route(), r.keep[name], answer)
		}
	}
	answer.body = relatedByOwner(answer.body)
	return s.placeholders(answer.text())
}

// relatedByOwner leaves of each related item in an answer the issue or document that holds it. The answer shows one item
// of each owner, and where several rank alike it takes the one with the lowest id, which each database draws for itself.
func relatedByOwner(body []byte) []byte {
	var answer struct {
		Advice struct {
			Suggestions struct {
				Related json.RawMessage `json:"related"`
			} `json:"suggestions"`
		} `json:"advice"`
	}
	var items []struct {
		Owner json.RawMessage `json:"owner"`
	}
	if json.Unmarshal(body, &answer) != nil || json.Unmarshal(answer.Advice.Suggestions.Related, &items) != nil || len(items) == 0 {
		return body
	}
	owners := make([][]byte, len(items))
	for at, item := range items {
		owners[at] = item.Owner
	}
	return bytes.Replace(body, answer.Advice.Suggestions.Related, bytes.Join(owners, []byte("\n")), 1)
}

var rolloutMovingHeaders = []string{"Date", "Etag", "Content-Length", "Last-Modified", "X-Request-Id"}

func (a httpAnswer) text() string {
	header := a.header.Clone()
	for _, name := range rolloutMovingHeaders {
		header.Del(name)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%d\n", a.status)
	_ = header.Write(&text)
	text.WriteString("\n")
	text.Write(a.body)
	return text.String()
}

func rolloutPushKeys(t *testing.T) string {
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
func writesOfEachKind(t *testing.T, name string) []rolloutRequest {
	t.Helper()
	const issue = "/api/v1/issues/{issue}"
	session := `"actor":{"kind":"session","id":"` + rolloutSession + `"}`
	said := rolloutRequest{method: http.MethodPost, path: issue + "/comments", body: `{"body":"Said once by ` + name + `."}`, status: http.StatusCreated, key: name + "-once"}
	return []rolloutRequest{
		{method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated, keep: map[string]string{"issue": "key", "spec": "primary_artifact_id"},
			body: `{"project":"` + rolloutProject + `","title":"An issue by ` + name + `","spec":"# Spec\n\nThe lighthouse of ` + name + `.\n","force":true}`},
		{method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated, keep: map[string]string{"child": "key"},
			body: `{"project":"` + rolloutProject + `","title":"A child by ` + name + `","parent":"{issue}","force":true}`},
		{method: http.MethodPost, path: issue + "/comments", body: `{"body":"A comment by ` + name + ` on {child}."}`, status: http.StatusCreated, keep: map[string]string{"comment": "id"}},
		{method: http.MethodPost, path: issue + "/messages", body: `{"body":"A message by ` + name + `."}`, status: http.StatusCreated, keep: map[string]string{"message": "id"}},
		{method: http.MethodPost, path: issue + "/asks", status: http.StatusCreated, keep: map[string]string{"ask": "id"},
			body: `{"question":"Which way does ` + name + ` go?","options":[{"label":"Yes"},{"label":"No"}]}`},
		{method: http.MethodPost, path: "/api/v1/projects/" + rolloutProject + "/artifacts", status: http.StatusCreated, keep: map[string]string{"document": "artifact.id"},
			body: `{"name":"handbook-` + name + `.md","content":"# Handbook\n\nWritten by ` + name + `.\n"}`},
		{method: http.MethodPost, path: issue + "/artifacts", body: "file:brief-" + name + ".txt", status: http.StatusCreated, keep: map[string]string{"file": "artifact.id"}},
		{method: http.MethodPost, path: issue + "/handoffs/planning", asSession: true, status: http.StatusCreated, keep: map[string]string{"handoff": "id"},
			body: `{"body":"{\"plan\":\"Of ` + name + `.\"}",` + session + `}`},
		{method: http.MethodPost, path: "/api/v1/priorities", body: `{"id":"priority-` + name + `","title":"A priority by ` + name + `"}`, status: http.StatusCreated, keep: map[string]string{"priority": "id"}},
		{method: http.MethodPost, path: "/api/v2/me/push-subscriptions", status: http.StatusOK, keep: map[string]string{"device": "id"},
			body: `{"endpoint":"` + rolloutPushOrigin + `/` + name + `","keys":` + rolloutPushKeys(t) + `,"device_label":"The device of ` + name + `"}`},
		said, said,
	}
}

// changesOfEachKind reads and changes each item that writesOfEachKind filed last.
func changesOfEachKind(name string) []rolloutRequest {
	const issue = "/api/v1/issues/{issue}"
	session := `"actor":{"kind":"session","id":"` + rolloutSession + `"}`
	read := func(paths ...string) []rolloutRequest {
		requests := make([]rolloutRequest, len(paths))
		for at, path := range paths {
			requests[at] = rolloutRequest{method: http.MethodGet, path: path, status: http.StatusOK}
		}
		return requests
	}
	reads := read(issue, issue+"/comments", issue+"/messages", issue+"/asks", issue+"/artifacts", "/api/v1/comments/{comment}", "/api/v1/messages/{message}",
		"/api/v1/asks/{ask}", "/api/v1/artifacts/{spec}/text", "/api/v1/artifacts/{document}", "/api/v1/artifacts/{document}/text",
		"/api/v1/artifacts/{file}/versions/1", issue+"/handoffs/planning/latest", "/api/v1/priorities", "/api/v1/priorities/{priority}/history")
	changes := []rolloutRequest{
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

type rolloutPair struct{ own, rolled *rolloutSide }

// awaitSearchable brings the search up to date with the writes before: the answer to a new issue or question names what a
// search finds, in an order that depends on how many items hold each word. One worker enters the writes and another counts
// the words, each at a time of its own.
func (s *rolloutSide) awaitSearchable(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the search to hold the writes before and to count their words (the rows still queued for each)", func() (string, bool) {
		api.RefreshEverySearchTermStats(testwait.Context(t), s.builds.database.Pool)
		queued := queryRows(t, s.builds, "count the queued search rows",
			`select (select count(*) from search_items_queue) || ' and ' || (select count(*) from search_term_queue)`)[0]
		return queued, queued == "0 and 0"
	})
}

func (p rolloutPair) compare(t *testing.T, what string, requests []rolloutRequest) {
	t.Helper()
	for at, request := range requests {
		if request.method != http.MethodGet {
			p.each(func(side *rolloutSide) { side.awaitSearchable(t) })
		}
		own, rolled := p.own.send(t, request), p.rolled.send(t, request)
		if own != rolled {
			t.Errorf("%s, request %d, %s: the answer on this release's schema is\n%s\n\nwhere on its own schema the build answers\n%s", what, at+1, request.route(), rolled, own)
		}
	}
}

func (p rolloutPair) each(do func(side *rolloutSide)) {
	do(p.own)
	do(p.rolled)
}

func (s *rolloutSide) requireSaidOnce(t *testing.T, name string) {
	t.Helper()
	if rows := queryRows(t, s.builds, "count a comment sent twice", `select count(*)::text from comments where body = $1`, "Said once by "+name+"."); rows[0] != "1" {
		t.Errorf("a comment that was sent twice under one key stands %s times on %s, want once", rows[0], s.process.databaseURL)
	}
}

// noteRoleFunction records the role of each statement that writes in a request's transaction, which is one that names its
// viewer. A trigger of its own on each table calls it with the rights of the statement, and before the statement writes a
// row: ran_as_* also count a statement that the database then refuses, since a sequence is not rolled back. They count by
// the setting that the request took, since a function of the owner's changes current_user alone. began is the role that the
// transaction was given at its start, which only this release's build keeps. The rights go to public, since the role that the
// build before works as depends on its release.
const noteRoleFunction = `
	create schema if not exists twobuild_harness;
	grant usage on schema twobuild_harness to public;
	create table twobuild_harness.roles (
		seq bigint generated always as identity primary key,
		transaction_id xid8 not null default pg_current_xact_id(),
		application text not null default current_setting('application_name'),
		relation text not null,
		role text not null default current_user,
		setting text not null default current_setting('role'),
		began text not null default coalesce(current_setting('dispatch.request_role', true), '')
	);
	grant insert on twobuild_harness.roles to public;
	create sequence twobuild_harness.ran_as_none;
	create sequence twobuild_harness.ran_as_dispatch_app;
	create sequence twobuild_harness.ran_as_dispatch_open;
	grant usage on all sequences in schema twobuild_harness to public;
	create function twobuild_harness.note_role() returns trigger language plpgsql as $$
	begin
		if coalesce(current_setting('dispatch.viewer_person', true), '') <> '' then
			perform nextval(('twobuild_harness.ran_as_' || current_setting('role'))::regclass);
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

// requireRoles holds each side's requests to their role. On its own schema the build works as dispatch_app, with steps as
// the owner in between and back. The same requests on this release's schema work as the owner from first to last.
func (p rolloutPair) requireRoles(t *testing.T) {
	t.Helper()
	const back = `select exists (select from twobuild_harness.roles a join twobuild_harness.roles b using (transaction_id)
		join twobuild_harness.roles c using (transaction_id)
		where a.seq < b.seq and b.seq < c.seq and a.setting = $1 and b.setting = 'none' and c.setting = $1)`
	if !migrateRead[bool](t, p.own.builds.database, back, store.RequestRole) {
		t.Errorf("no transaction of the build works as %s, then as the owner, then as %s again on its own schema, so the requests hold no step as the owner", store.RequestRole, store.RequestRole)
	}
	owner := migrateRead[string](t, p.rolled.builds.database, `select tableowner::text from pg_tables where schemaname = 'public' and tablename = 'comments'`)
	seen := queryRows(t, p.rolled.builds, "read the roles of the earlier build", `select distinct role || ' ' || setting from twobuild_harness.roles where application = $1 order by 1`, earlierRolloutApplication)
	if len(seen) != 1 || seen[0] != owner+" none" {
		t.Errorf("on this release's schema the earlier build works as %q, want %q alone", seen, owner+" none")
	}
}

// rollout is a release on its way: its migrations go into the database one after another while a server of the build
// before serves it.
type rollout struct {
	step           rolloutStep
	side           *rolloutSide
	more           []rolloutRequest
	rounds, logged int
	served         time.Duration
	told           map[string]bool
}

// startRollout starts the build before on its own schema. The requests in more join each round; {round} in them is the
// round's number, and {issue} an issue that each round reads and changes.
func startRollout(t *testing.T, builds *twoBuilds, step rolloutStep, more ...rolloutRequest) *rollout {
	t.Helper()
	side := newRolloutSide(t, builds)
	side.send(t, rolloutRequest{method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated, keep: map[string]string{"issue": "key"},
		body: `{"project":"` + rolloutProject + `","title":"The issue of round 0","spec":"The lighthouse stands.","force":true}`})
	return &rollout{step: step, side: side, more: more, told: map[string]bool{}}
}

// apply applies versions and nothing else, so none where none is named: MigrateVersions reads a nil list as every
// migration.
func (r *rollout) apply(t *testing.T, versions ...int) {
	t.Helper()
	if len(versions) == 0 {
		return
	}
	if _, err := r.side.builds.database.MigrateVersions(testwait.Context(t), nil, versions); err != nil {
		t.Fatalf("apply the migrations %v beside the %s: %v", versions, r.side.builds.previousName(), err)
	}
}

// pending are this tree's migrations that the database has not recorded, in their order.
func (r *rollout) pending(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgmigrate.ReadRecorded(testwait.Context(t), r.side.builds.database.Pool, "schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(set, func(migration pgmigrate.Migration) bool {
		return slices.ContainsFunc(recorded, func(row pgmigrate.Recorded) bool { return row.Version == migration.Version })
	})
}

// unread is the log of the build before since the last look at it.
func (r *rollout) unread() string {
	log := r.side.process.Output.String()
	return log[min(r.logged, len(log)):]
}

// refusals answers one line for each refused statement in the unread log. A test that sends requests of its own between two
// rounds calls it after them, or the next round names their faults as its own.
func (r *rollout) refusals(when string) []string {
	log := r.unread()
	r.logged += len(log)
	var faults []string
	for _, line := range refusedStatements(log) {
		faults = append(faults, fmt.Sprintf("%s, the log of the %s names a refused statement: %s", when, r.side.builds.previousName(), line))
	}
	return faults
}

// round signs a new person in to the build before and has them write, read, change and search. It answers one line for each
// answer that is no success, for a search that leaves no record, and for each refused statement in the build's log.
func (r *rollout) round(t *testing.T, when string) []string {
	t.Helper()
	side, name := r.side, r.side.builds.previousName()
	began := time.Now()
	defer func() { r.served += time.Since(began) }()
	r.rounds++
	side.ids["round"] = strconv.Itoa(r.rounds)
	const issue = "/api/v1/issues/{issue}"
	requests := append([]rolloutRequest{
		{method: http.MethodPost, path: issue + "/comments", body: `{"body":"Said in round {round}."}`, status: http.StatusCreated, key: "round-{round}"},
		{method: http.MethodGet, path: issue, status: http.StatusOK},
		{method: http.MethodPatch, path: issue, body: `{"title":"The issue of round {round}"}`, status: http.StatusOK},
		{method: http.MethodGet, path: "/api/v1/search?" + url.Values{"q": {"lighthouse"}, "project": {rolloutProject}}.Encode(), status: http.StatusOK,
			keep: map[string]string{"search": "search_id"}},
	}, r.more...)
	var faults []string
	for _, request := range requests {
		if request.login == "" {
			request.login = fmt.Sprintf("round-%d@example.com", r.rounds)
		}
		if answer := side.request(t, request); answer.status != request.status {
			faults = append(faults, fmt.Sprintf("%s, the %s answers %s with %s, want %d", when, name, request.route(), answer, request.status))
		}
	}
	if search := side.ids["search"]; search != "" {
		if stored := testwait.Until(t, "the record of a search, or its refusal in the log", func() (bool, bool) {
			stored := migrateRead[bool](t, side.builds.database, `select exists (select from search_records where id = $1::uuid)`, search)
			return stored, stored || len(refusedStatements(r.unread())) > 0
		}); !stored {
			faults = append(faults, fmt.Sprintf("%s, a search through the %s leaves no record", when, name))
		}
	}
	return append(faults, r.refusals(when)...)
}

// requireRounds has the build before serve a round after each of migrations. It reports each kind of fault once, at the
// first migration that shows it, also over several calls.
func (r *rollout) requireRounds(t *testing.T, migrations []pgmigrate.Migration) {
	t.Helper()
	for _, migration := range migrations {
		r.apply(t, migration.Version)
		when := "after " + migration.Name
		for _, fault := range r.round(t, when) {
			kind := orderTime.ReplaceAllString(orderID.ReplaceAllString(strings.ReplaceAll(fault, when, ""), "<id>"), "<time>")
			if !r.told[kind] {
				r.told[kind] = true
				t.Errorf("%s (a later migration with the same fault is not named)", fault)
			}
		}
	}
	t.Logf("the %s has served %d rounds, %v a round", r.side.builds.previousName(), r.rounds, r.served/time.Duration(max(1, r.rounds)))
}

const heldOpen = "Held open while the function is replaced."

// holdOpenFunction holds the transaction of a comment open until the test gives its lock back, then writes to the step's
// table in that transaction, under the role that the transaction began with. A sequence keeps the note of a refusal, whose
// transaction is rolled back.
func (step rolloutStep) holdOpenFunction() string {
	return `
	create schema if not exists twobuild_harness;
	grant usage on schema twobuild_harness to public;
	create table twobuild_harness.held_open (role text not null);
	grant insert on twobuild_harness.held_open to public;
	create sequence twobuild_harness.held_open_refused;
	grant usage on sequence twobuild_harness.held_open_refused to public;
	create function twobuild_harness.hold_open() returns trigger language plpgsql as $$
	begin
		perform pg_advisory_xact_lock(7262, 1);
		insert into twobuild_harness.held_open values (current_user);
		begin
			` + step.write + `;
		exception when insufficient_privilege then
			perform nextval('twobuild_harness.held_open_refused');
			raise;
		end;
		return null;
	end $$;
	create trigger twobuild_hold_open after insert on public.comments
		for each row when (new.body = '` + heldOpen + `') execute function twobuild_harness.hold_open()`
}

// heldOpenFaults replaces the function while a transaction of the build before is open, waits or not, and closes the
// step's table. The transaction ends once it was open for some seconds more, and writes to that table at its end. An index
// that is built concurrently stays out: it waits for the transaction too, and the server that has it open can hold the lock
// of such builds.
func (r *rollout) heldOpenFaults(t *testing.T, waits bool) []string {
	t.Helper()
	const open = 3 * time.Second
	ctx := testwait.Context(t)
	database, previous, name := r.side.builds.database, r.side.process, r.side.builds.previousName()
	migrateSQL(t, database, r.step.holdOpenFunction())
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	const letGo = `select pg_advisory_unlock_all()`
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(7262, 1)`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = holder.Exec(ctx, letGo) }()

	logged := len(previous.Output.String())
	path, body := r.side.fill("/api/v1/issues/{issue}/comments"), jsonBody(t, map[string]string{"body": heldOpen})
	commented := make(chan string, 1)
	go func() {
		answer, err := previous.trySend(http.MethodPost, path, body, asUser(dispatchTestLogin))
		if err != nil || answer.status != http.StatusCreated {
			commented <- fmt.Sprintf("the %s answers the write that was held open with %s (%v), want 201", name, answer, err)
			return
		}
		commented <- ""
	}()
	testwait.Eventually(t, "the earlier build's transaction to be held open", func() bool {
		return migrateRead[bool](t, database, `select exists (select from pg_locks
			where locktype = 'advisory' and classid = 7262 and objid = 1 and not granted)`)
	})
	// A roll that skips a release brings the wait of both, and either one keeps the table open.
	waitFiles := []int{contentRoleStep.waits, rolloutThisRelease.waits}
	var versions []int
	for _, migration := range r.pending(t) {
		if migration.Version <= r.step.closes && !migration.NonTransactional && (waits || !slices.Contains(waitFiles, migration.Version)) {
			versions = append(versions, migration.Version)
		}
	}
	migrated := make(chan error, 1)
	go func() {
		_, err := database.MigrateVersions(ctx, nil, versions)
		migrated <- err
	}()
	recorded := func(version int) bool {
		return migrateRead[bool](t, database, `select exists (select from schema_migrations where version = $1)`, version)
	}
	testwait.Eventually(t, "the function to be replaced", func() bool {
		if replaced := recorded(r.step.replaces); replaced || len(migrated) == 0 {
			return replaced
		}
		t.Fatalf("the release ended before it replaced the function: %v", <-migrated)
		return false
	})
	for replaced := time.Now(); time.Since(replaced) < open && !recorded(r.step.closes); {
		time.Sleep(50 * time.Millisecond)
	}
	var faults []string
	if recorded(r.step.closes) {
		faults = append(faults, fmt.Sprintf("%s is closed while a transaction of the %s is open that began before", r.step.table, name))
	}
	if _, err := holder.Exec(ctx, letGo); err != nil {
		t.Fatal(err)
	}
	if fault := testwait.Receive(t, "the answer to the write that was held open", commented); fault != "" {
		faults = append(faults, fault)
	}
	if migrateRead[bool](t, database, `select is_called from twobuild_harness.held_open_refused`) {
		faults = append(faults, fmt.Sprintf("the transaction that was held open may not write to %s (SQLSTATE 42501)", r.step.table))
	}
	if err := testwait.Receive(t, "the release to go on once the transaction ended", migrated); err != nil {
		t.Fatalf("apply the migrations beside the open transaction: %v", err)
	}
	for _, line := range refusedStatements(previous.Output.String()[logged:]) {
		faults = append(faults, fmt.Sprintf("the log of the %s names a refused statement: %s", name, line))
	}
	return faults
}

// requireHeldOpenServed requires that no fault met the held transaction, and that it worked as the request role: under
// another role it would show nothing of a table that the release closes to that role.
func (r *rollout) requireHeldOpenServed(t *testing.T) {
	t.Helper()
	if faults := r.heldOpenFaults(t, true); len(faults) > 0 {
		t.Error(strings.Join(faults, "\n"))
	} else if roles := queryRows(t, r.side.builds, "read the role of the held transaction", `select role from twobuild_harness.held_open`); !slices.Equal(roles, []string{store.RequestRole}) {
		t.Errorf("the transaction that was held open worked as %q, want %s", roles, store.RequestRole)
	}
}
