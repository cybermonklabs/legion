//go:build bazel

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

type rankedItem struct{ Kind, ID, Snippet string }

type rankedAnswer struct {
	status   int
	Results  []rankedItem `json:"results"`
	Items    []rankedItem `json:"items"`
	Degraded string       `json:"degraded"`
	SearchID string       `json:"search_id"`
}

func (a rankedAnswer) hits() []rankedItem { return append(a.Results, a.Items...) }

func (p *dispatchProcess) asAgentAtLoopback(t *testing.T, method, path string, body map[string]any) (int, []byte) {
	t.Helper()
	sent, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.url(path), bytes.NewReader(sent))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "127.0.0.1"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+dispatchTestAgentToken)
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, path, err)
	}
	return response.StatusCode, answer
}

type rankedText struct{ kind, text string }

func (p *dispatchProcess) seedRankedItems(t *testing.T, databaseURL string, title, spec string, posts ...rankedText) []rankedItem {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the database to seed: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `insert into projects (key, name, default_assignee) values ('RANK', 'Ranking', $1)`, dispatchTestLogin); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	post := func(path string, body map[string]any) map[string]any {
		t.Helper()
		body["actor"] = map[string]string{"kind": "session", "id": "ses_search_ranking"}
		status, answer := p.asAgentAtLoopback(t, http.MethodPost, path, body)
		if status != http.StatusCreated {
			t.Fatalf("POST %s: %d %s, want 201", path, status, answer)
		}
		var created map[string]any
		if err := json.Unmarshal(answer, &created); err != nil {
			t.Fatalf("decode the answer of POST %s: %v", path, err)
		}
		return created
	}
	issue := post("/api/v1/issues", map[string]any{"project": "RANK", "title": title, "spec": spec, "force": true})
	key := issue["key"].(string)
	items := []rankedItem{{Kind: "issue", ID: key}, {Kind: "document", ID: issue["primary_artifact_id"].(string)}}
	for _, item := range posts {
		path, body := "/comments", map[string]any{"body": item.text}
		switch item.kind {
		case "ask":
			path, body = "/asks", map[string]any{"question": item.text, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}
		case "message":
			path = "/messages"
		}
		items = append(items, rankedItem{Kind: item.kind, ID: post("/api/v1/issues/"+key+path, body)["id"].(string)})
	}
	return items
}

func (p *dispatchProcess) rankedSearch(t *testing.T, path string, query url.Values) rankedAnswer {
	t.Helper()
	status, body := p.asAgentAtLoopback(t, http.MethodGet, path+"?"+query.Encode(), nil)
	answer := rankedAnswer{status: status}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer of GET %s: %v; body %s", path, err, body)
	}
	return answer
}

func (p *dispatchProcess) awaitRankedItems(t *testing.T, path string, query url.Values, degraded string, items []rankedItem) rankedAnswer {
	t.Helper()
	return testwait.Until(t, "GET "+path+" to answer every seeded item", func() (rankedAnswer, bool) {
		answer := p.rankedSearch(t, path, query)
		if answer.status == http.StatusOK && answer.Degraded != degraded {
			t.Fatalf("GET %s?%s answered %+v; want it marked %q", path, query.Encode(), answer, degraded)
		}
		hits := answer.hits()
		for _, item := range items {
			if !slices.ContainsFunc(hits, func(hit rankedItem) bool { return hit.Kind == item.Kind && hit.ID == item.ID }) {
				return answer, false
			}
		}
		return answer, true
	})
}

func (p *dispatchProcess) stopped(t *testing.T) {
	t.Helper()
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
}

func (p *dispatchProcess) requireBuiltinRanking(t *testing.T, reason string) {
	t.Helper()
	if lines := p.logLines(`msg="` + searchRanksBuiltinLine + `"`); len(lines) != 1 || !strings.Contains(lines[0], ` reason="`+reason+`"`) {
		t.Errorf("the boot logged %q as its built-in ranking; want one line with the reason %q", lines, reason)
	}
	if lines := p.logLines(`msg="` + searchRanksBM25Line + `"`); len(lines) != 0 {
		t.Errorf("the boot logged %q; want no line of BM25", lines)
	}
}

func (p *dispatchProcess) requireRefusedBoot(t *testing.T, want string) {
	t.Helper()
	p.WaitExit(t, "its refused boot")
	if code := p.Cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(p.Output.String(), want) {
		t.Errorf("the boot exited %d, want 1 with the text %q:\n%s", code, want, p.Output)
	}
}

var rankedQuery = url.Values{"q": {"lantern"}}

const (
	serverOffersNoTextsearch = "the server does not offer pg_textsearch"
	serverLoadsNoTextsearch  = "the server offers pg_textsearch and does not load it. To rank with BM25, add pg_textsearch to " +
		"shared_preload_libraries (on Cloud SQL, set the database flag cloudsql.enable_pg_textsearch to on). " +
		"Below version 1.6.0, also set pg_textsearch.compress_segments to off. Restart the server, then " +
		"restart Dispatch"
)

const builtinRankingVersion = 20261225134546

func rollBackBuiltinRanking(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == builtinRankingVersion })
	if _, err := conn.Exec(testwait.Context(t), migrations[at].Down); err != nil {
		t.Fatalf("run %s: %v", migrations[at].DownName, err)
	}
}

func (p *dispatchProcess) seedOfEveryKind(t *testing.T, databaseURL string) []rankedItem {
	t.Helper()
	return p.seedRankedItems(t, databaseURL, "Lantern on the harbor wall", "The lantern burns whale oil.",
		rankedText{"comment", "The lantern needs a new wick."}, rankedText{"ask", "Does the lantern stay lit at noon?"},
		rankedText{"message", "The lantern was lit at dusk."})
}

func TestDispatchBootsAndSearchesWithoutPgTextsearch(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	server := initOwnedPostgres(t, "DISPATCH_TEST_POSTGRES17")
	server.start(t, "")
	databaseURL := server.dispatchDatabase(t, "dispatch_owner")
	process := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
	process.waitHealthy(t)
	process.requireBuiltinRanking(t, serverOffersNoTextsearch)
	items := process.seedOfEveryKind(t, databaseURL)
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		process.awaitRankedItems(t, path, rankedQuery, "", items)
	}
	process.stopped(t)
	second := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
	second.waitHealthy(t)
	second.requireBuiltinRanking(t, serverOffersNoTextsearch)
}

func TestABootLeavesAnOlderVectorThatAnotherRoleOwns(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	server := initOwnedPostgres(t, "DISPATCH_TEST_POSTGRES17")
	server.start(t, "")
	databaseURL := server.dispatchDatabase(t, "dispatch_owner")
	server.exec(t, "dispatch_of_dispatch_owner", "update pg_extension set extversion = '0.8.6' where extname = 'vector'")
	startDispatchProcessWith(t, databaseURL, devEmbedderOptions).waitHealthy(t)
	var version string
	var recorded bool
	if err := connectEventStoreDatabase(t, databaseURL).QueryRow(testwait.Context(t), `select extversion,
		exists (select from schema_migrations where version = 20261220063613) from pg_extension where extname = 'vector'`).Scan(&version, &recorded); err != nil {
		t.Fatalf("read vector and its migration's record: %v", err)
	}
	if version != "0.8.6" || !recorded {
		t.Errorf("after the boot the database holds vector %s, and records its update's migration: %t; want 0.8.6 and true", version, recorded)
	}
}

func TestABootAfterTheRollbackRanksWithTheBuiltinSearch(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	server := initOwnedPostgres(t, "DISPATCH_TEST_POSTGRES17")
	server.start(t, "")
	databaseURL := server.dispatchDatabase(t, "dispatch_owner")
	process := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
	process.waitHealthy(t)
	process.stopped(t)
	conn := connectEventStoreDatabase(t, databaseURL)
	rollBackBuiltinRanking(t, conn)
	upgraded := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
	upgraded.waitHealthy(t)
	upgraded.requireBuiltinRanking(t, serverOffersNoTextsearch)
	requireBuiltinRecord(t, conn, true, "after the upgrade that follows a rollback")
}

func TestABootRefusesADatabaseWhoseServerNoLongerLoadsPgTextsearch(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	ctx := testwait.Context(t)
	server := initOwnedPostgres(t, "DISPATCH_TEST_POSTGRES")
	server.start(t, "pg_textsearch")
	databaseURL := server.dispatchDatabase(t, ownedSuperuser)
	process := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
	process.waitHealthy(t)
	items := process.seedOfEveryKind(t, databaseURL)
	process.stopped(t)
	const pending int64 = builtinRankingVersion
	conn := connectEventStoreDatabase(t, databaseURL)
	requirePending := func(after string) {
		t.Helper()
		var tablePresent, recorded bool
		if err := conn.QueryRow(ctx, `select to_regclass('public.search_builtin_ranking') is not null,
			exists (select from public.schema_migrations where version = $1)`, pending).Scan(&tablePresent, &recorded); err != nil {
			t.Fatalf("read the schema and migration record after %s: %v", after, err)
		}
		if tablePresent || recorded {
			t.Errorf("after %s, public.search_builtin_ranking exists: %t; schema_migrations records %d: %t; want both absent",
				after, tablePresent, pending, recorded)
		}
	}
	leavePending := func(when string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `drop table public.search_builtin_ranking`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `delete from public.schema_migrations where version = $1`, pending)
			return err
		}); err != nil {
			t.Fatalf("leave migration %d pending %s: %v", pending, when, err)
		}
		requirePending(when)
	}

	env := migrateEnv(t, databaseURL)
	leavePending("before the loaded migrate control")
	releaseResult(t, env, 0, "", "migrate")
	var recorded bool
	if err := conn.QueryRow(ctx, `select exists (select from public.schema_migrations where version = $1 and name = $2)`,
		pending, "20261225134546_search_builtin_ranking.up.sql").Scan(&recorded); err != nil || !recorded {
		t.Fatalf("the loaded migrate control recorded migration %d: %t, %v; want it applied", pending, recorded, err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close the loaded server's connection: %v", err)
	}
	server.stop(t)
	server.start(t, "")

	conn = connectEventStoreDatabase(t, databaseURL)
	var version string
	if err := conn.QueryRow(ctx, `select extversion from pg_extension where extname = 'pg_textsearch'`).Scan(&version); err != nil {
		t.Fatalf("read the extension the database holds: %v", err)
	}
	refusal := "dispatch: refusing to start: this database holds the extension pg_textsearch " + version + ", and its server does " +
		"not load the extension's library, so every read and write of the search table would fail. Add pg_textsearch " +
		"to shared_preload_libraries (on Cloud SQL, set the database flag cloudsql.enable_pg_textsearch to on). Below " +
		"version 1.6.0, also set pg_textsearch.compress_segments to off. Then restart the server. To stop using BM25 " +
		"instead: stop Dispatch, load the library, run DROP EXTENSION pg_textsearch CASCADE, unload the library, " +
		"restart the server, then start Dispatch."

	stepOn := migrateEnv(t, databaseURL)
	stepOn["DISPATCH_MIGRATE_STEP"] = "on"
	startDispatchProcessWith(t, databaseURL, dispatchOptions{WebDist: stepOn["DISPATCH_WEB_DIST"], Env: stepOn}).requireRefusedBoot(t, refusal)

	leavePending("before the refused boot")
	refused := startDispatchProcessWith(t, databaseURL, dispatchOptions{})
	refused.WaitExit(t, "its refused boot")
	bootCode, bootOutput := refused.Cmd.ProcessState.ExitCode(), refused.Output.String()
	requirePending("the refused boot")
	if bootCode != 1 {
		t.Errorf("the boot exited %d, want 1:\n%s", bootCode, bootOutput)
	}
	if !strings.Contains(bootOutput, refusal) {
		t.Errorf("the boot did not print the refusal %q:\n%s", refusal, bootOutput)
	}

	migrateCode, out, errOut := runReleaseCommand(t, env, "migrate")
	requirePending("the refused migrate run")
	if migrateCode != 1 {
		t.Errorf("migrate exited %d, want 1:\n%s%s", migrateCode, out, errOut)
	}
	if !strings.Contains(out+errOut, refusal) {
		t.Errorf("migrate did not print the refusal %q:\n%s%s", refusal, out, errOut)
	}

	server.stop(t)
	server.start(t, "pg_textsearch")
	server.exec(t, "dispatch_of_"+ownedSuperuser, "DROP EXTENSION pg_textsearch CASCADE")
	server.stop(t)
	server.start(t, "")
	repaired := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
	repaired.waitHealthy(t)
	repaired.requireBuiltinRanking(t, serverLoadsNoTextsearch)
	repaired.awaitRankedItems(t, "/api/v1/search", rankedQuery, "", items)
}

func TestAFreshDatabaseOnAnUnloadedServerTakesTheBuiltinPathAndSaysSo(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	server := initOwnedPostgres(t, "DISPATCH_TEST_POSTGRES")
	server.start(t, "")
	databaseURL := server.dispatchDatabase(t, "dispatch_owner")
	process := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
	process.waitHealthy(t)
	process.requireBuiltinRanking(t, serverLoadsNoTextsearch)
	process.awaitRankedItems(t, "/api/v1/search", rankedQuery, "", process.seedOfEveryKind(t, databaseURL))
}

func TestARefusedCreationOfPgTextsearchTakesTheBuiltinPathAndSaysWhy(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	server := initOwnedPostgres(t, "DISPATCH_TEST_POSTGRES")
	server.start(t, "pg_textsearch")
	for _, row := range []struct{ name, login, before, reason string }{
		{"a login that may not create it", "dispatch_owner", "",
			"the server loads pg_textsearch and Dispatch's login may not create it. To rank with BM25, run " +
				"CREATE EXTENSION pg_textsearch in this database as an administrator, then restart Dispatch"},
		{"a type of the extension's name in the way", ownedSuperuser, "create type public.bm25vector as (x int)",
			`the server loads pg_textsearch and refused to create it: ERROR: type \"bm25vector\" already exists (SQLSTATE 42710)`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			databaseURL := server.dispatchDatabase(t, row.login)
			if row.before != "" {
				server.exec(t, "dispatch_of_"+row.login, row.before)
			}
			process := startDispatchProcessWith(t, databaseURL, devEmbedderOptions)
			process.waitHealthy(t)
			process.requireBuiltinRanking(t, row.reason)
			process.awaitRankedItems(t, "/api/v1/search", rankedQuery, "", process.seedOfEveryKind(t, databaseURL))
		})
	}
}
