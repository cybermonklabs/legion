//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const censusSigningKey = "store-census-signing-key"

var censusKinds = []string{"comment", "block", "block_ref", "person", "session", "role", "page"}

var addedCensusKinds = []string{
	"interaction", "frame", "interaction_visibility_state", "lens_visibility_state",
	"finding_visibility_state", "risk_visibility_state", "constraint_visibility_state",
	"lens_kind_visibility_state", "block_visibility_project",
}

const (
	censusRole       = "store-census-reader"
	censusWriterRole = "store-census-writer"
	censusSession    = "019a1c0b-3333-7000-8000-000000000001"
)

type inventoryRow struct {
	Kind     string `json:"kind"`
	Identity string `json:"identity"`
	Address  string `json:"address"`
	Author   string `json:"author"`
	Digest   string `json:"digest"`
	Parent   string `json:"parent"`
	Actor    string `json:"actor"`
}

func TestTheStoreCensusReadsZeroDifferences(t *testing.T) {
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	older := baseRelease(t)
	_, natsURL := testnats.Start(t)

	before := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: older, EarlierBuild: true, NATSURL: natsURL, SigningKey: censusSigningKey,
		Env: map[string]string{"ENVOY_URL": censusListener(t)},
	})
	before.waitHealthy(t)
	seedThroughTheOlderBuild(t, before)
	waitForTheCensusOutbox(t, before, databaseURL)
	inventory := readInventory(t, ctx, databaseURL)
	keepInventory(t, inventory)
	requireInventoryCarriesEveryKind(t, inventory)
	sessions := readSessionInventory(t, ctx, databaseURL)
	before.Cmd.Process.Signal(os.Interrupt)
	testwait.Receive(t, "the older build to exit after SIGINT", before.Exited)
	requireTheSizingBeforeTheMigration(t, databaseURL)

	now := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: censusSigningKey,
	})
	now.waitHealthy(t)
	runBackfill(t, databaseURL)
	waitForTheBlockIndex(t, databaseURL)
	addressTheWriterRole(t, now, databaseURL)
	addressALongRole(t, now)
	deleteABlockThroughThisBuild(t, ctx, now, databaseURL)

	store := storeAgainstInventory(t, ctx, databaseURL, inventory)
	projection := projectionsAgainstInventory(t, ctx, databaseURL, inventory)
	t.Logf("comparison 1, the store against the inventory: %d row(s) the inventory holds and the store lacks, of %d row(s) compared, "+
		"%d author(s), %d row(s) held to the authored_by tuple naming the author they record and %d to having none, "+
		"and %d comment, %d block and %d block reference document(s) among them",
		len(store.missing), store.compared, store.authors, store.authored, store.unauthored,
		store.parents["comment"], store.parents["block"], store.parents["block_ref"])
	requireADenominator(t, "comparison 1, the store against the inventory", store.compared)
	requireADenominator(t, "comparison 1, the author of each row against its node's", store.authors)
	requireADenominator(t, "comparison 1, the authored_by tuple of each row that records an author", store.authored)
	requireADenominator(t, "comparison 1, the absent authored_by tuple of each row that records no author", store.unauthored)
	for _, kind := range []string{"comment", "block", "block_ref"} {
		requireADenominator(t, "comparison 1, the document of each "+kind+" row against its node's", store.parents[kind])
	}
	for _, missing := range store.missing {
		t.Errorf("comparison 1: the store lacks %s %s (%s)", missing.Kind, missing.Identity, missing.Address)
	}
	t.Logf("comparison 2, the projections against the inventory: %d row(s) the inventory holds and the projections lack, of %d row(s) compared",
		len(projection.missing), projection.compared)
	requireADenominator(t, "comparison 2, the projections against the inventory", projection.compared)
	for _, missing := range projection.missing {
		t.Errorf("comparison 2: the projection lacks %s %s (%s)", missing.Kind, missing.Identity, missing.Address)
	}

	requireEveryRowNamesItsNode(t, ctx, databaseURL, censusProjectedKinds)
	requireEverySessionOfTheInventoryHoldsItsNode(t, ctx, databaseURL, sessions)

	projectionRowsAgainstTheirTuples(t, ctx, databaseURL)

	requireTheCensusWritesNothing(t, ctx, databaseURL, func(readOnly string) {
		report := runStoreCensus(t, readOnly)
		requireEveryKindCarriesAPopulation(t, report)
		requireTheLongRoleIsCountedPastTheBound(t, report)
		requireTheOlderAndThisBuildsRoles(t, report)
	})
}

func censusConnect(t *testing.T, ctx context.Context, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the census database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func baseBuild(t *testing.T) string {
	t.Helper()
	return baseBuildOf(t, testbaseline.Commit(t), testbaseline.Variable)
}

func baseBuildOf(t *testing.T, commit, variable string) string {
	t.Helper()
	root := testbaseline.Git(t, ".", "rev-parse", "--show-toplevel")
	source := testtmp.Dir(t, filepath.Join("packages", "envoy"))
	archive := exec.Command("git", "-C", root, "archive", commit)
	extract := exec.Command("tar", "-x", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	var problems strings.Builder
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	if err := archive.Start(); err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	if err := archive.Wait(); err != nil {
		t.Fatalf("read the tree of %s: %v\n%s", commit, err, problems.String())
	}
	if err := extract.Wait(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	command := cmdtest.StampedCommand("envoy-dispatch-base", commit, serverTag)
	command.Dir = filepath.Join(source, "packages", "envoy")
	command.Target = "./cmd/dispatch"
	command.Env = os.Environ()
	binary := cmdtest.BuildCommand(t, command)
	t.Logf("the older build is %s, from %s, the commit %s names, stamped with that commit", binary, commit, variable)
	return binary
}

func seedThroughTheOlderBuild(t *testing.T, server *dispatchProcess) {
	t.Helper()
	const project = "CENSUS"
	server.call(t, http.MethodPost, "/api/v1/projects",
		`{"key":"`+project+`","name":"Store census"}`, http.StatusCreated)
	mentioned, _ := createCensusIssue(t, server, project, "The issue the blocks cite",
		"# Cited\n\nThe document every block of the other issue points at.\n")
	issue, _ := createCensusIssue(t, server, project, "The issue the census reads",
		"# Spec\n\nThe first block of this document.\n\n## A nested heading\n\nA block that cites "+
			mentioned+", so the document holds a block reference.\n\nA block that cites dispatch://"+
			mentioned+"/spec, the other issue's document, so the issue's references reach a document.\n\n"+
			"- a list item\n- another item\n")

	server.mention(t, issue, "A comment a person wrote on "+issue+".")
	server.mention(t, issue, "A second comment, which cites "+mentioned+".")
	censusSessionComment(t, server, issue, "A comment a session wrote, so the store holds that session.")
	server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		`{"question":"Does the census read every row?","options":[{"label":"It does"},{"label":"It does not"}]}`,
		http.StatusCreated)
	seedCensusFollowers(t, server, issue)
	seedCensusDelivery(t, server, issue)
	notes := censusProjectDocument(t, server, project, "census-notes.md",
		"# Notes\n\nA document of the project's own, which no issue holds.\n")
	censusDocumentComment(t, server, notes, "A comment on the project's own document, which its row records as that document's.")
	addressTheRole(t, server, issue, censusRole)
}

func censusProjectDocument(t *testing.T, server *dispatchProcess, project, name, markdown string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"name": name, "content": markdown})
	if err != nil {
		t.Fatalf("encode the project's document: %v", err)
	}
	answer := server.send(t, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", string(body), asUser(dispatchTestLogin))
	if answer.status != http.StatusCreated && answer.status != http.StatusOK {
		t.Fatalf("upload %s to project %s: %s", name, project, answer)
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("read the upload of %s back: %v: %s", name, err, answer.body)
	}
	return uploaded.Artifact.ID
}

func censusDocumentComment(t *testing.T, server *dispatchProcess, document, body string) {
	t.Helper()
	input, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		t.Fatalf("encode the document's comment: %v", err)
	}
	created := server.call(t, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", string(input), http.StatusCreated)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the document's comment back: %v: %s", err, created)
	}
}

func createCensusIssue(t *testing.T, server *dispatchProcess, project, title, spec string) (string, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	})
	if err != nil {
		t.Fatalf("encode the issue: %v", err)
	}
	created := server.call(t, http.MethodPost, "/api/v1/issues", string(body), http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("create the issue %q: %v: %s", title, err, created)
	}
	return issue.Key, issue.PrimaryArtifactID
}

func censusSessionComment(t *testing.T, server *dispatchProcess, issue, body string) {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"body": body, "actor": map[string]string{"kind": "session", "id": censusSession},
	})
	if err != nil {
		t.Fatalf("encode the session's comment: %v", err)
	}
	header := http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	answer := server.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", string(input), header)
	if answer.status != http.StatusCreated {
		t.Fatalf("the session's comment: %s", answer)
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the session's comment back: %v: %s", err, answer.body)
	}
}

const (
	censusAsker    = "019a1c0b-3333-7000-8000-000000000002"
	censusFollower = "019a1c0b-3333-7000-8000-000000000003"
	censusReached  = "019a1c0b-3333-7000-8000-000000000004"
)

func censusAgentCall(t *testing.T, server *dispatchProcess, method, path string, body any, status int) []byte {
	t.Helper()
	input, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %s %s: %v", method, path, err)
	}
	answer := server.send(t, method, path, string(input), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if answer.status != status {
		t.Fatalf("%s %s: %s, want %d", method, path, answer, status)
	}
	return answer.body
}

func seedCensusFollowers(t *testing.T, server *dispatchProcess, issue string) {
	t.Helper()
	asked := censusAgentCall(t, server, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which sessions follow this ask?",
		"actor":    map[string]string{"kind": "session", "id": censusAsker},
	}, http.StatusCreated)
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(asked, &ask); err != nil || ask.ID == "" {
		t.Fatalf("read the session's ask back: %v: %s", err, asked)
	}
	censusAgentCall(t, server, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/"+censusFollower, map[string]any{
		"actor": map[string]string{"kind": "session", "id": censusFollower},
	}, http.StatusNoContent)
}

func seedCensusDelivery(t *testing.T, server *dispatchProcess, issue string) {
	t.Helper()
	server.mention(t, issue, "A comment delivered to a session before the store existed.", "session:"+censusReached)
}

func waitForTheCensusOutbox(t *testing.T, server *dispatchProcess, databaseURL string) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := censusConnect(t, ctx, databaseURL)
	testwait.Until(t, "the older build to send the comment and publish the role's route", func() (withOutput[string], bool) {
		var delivered, published bool
		if err := conn.QueryRow(ctx, `
			select exists (select 1 from comment_deliveries where session_id = $1 and state = 'sent'),
			       exists (select 1 from events where type = 'issue.updated'
			               and payload->>'route' = $2 and published_at is not null)
		`, censusReached, "role:"+censusRole).Scan(&delivered, &published); err != nil {
			t.Fatalf("read the delivery to %s and the route to %s: %v", censusReached, censusRole, err)
		}
		state := fmt.Sprintf("the delivery to %s settled sent=%t, the route to %s published=%t; the older build's output:",
			censusReached, delivered, censusRole, published)
		return readWith(state, server.Output), delivered && published
	})
}

func censusListener(t *testing.T) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/"); {
		case r.Method == http.MethodGet && lookup:
			_, _ = fmt.Fprintf(w, `{"session_id":%q,"title":"agent","capabilities":["steer"]}`, session)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"census-envelope","recipient":"` + censusReached + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	return listener.URL
}

func readSessionInventory(t *testing.T, ctx context.Context, databaseURL string) []string {
	t.Helper()
	conn := censusConnect(t, ctx, databaseURL)
	rows, err := conn.Query(ctx, `
		select a.author->>'id' from asks a where a.author->>'kind' = 'session'
		union select f.session_id from ask_followers f
		union select d.session_id from comment_deliveries d where d.state = 'sent' and d.session_id is not null
		order by 1
	`)
	if err != nil {
		t.Fatalf("read the sessions of the inventory: %v", err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the sessions of the inventory: %v", err)
	}
	for _, want := range []string{censusAsker, censusFollower, censusReached} {
		if !slices.Contains(sessions, want) {
			t.Fatalf("the older build recorded the sessions %v, which leave out %s, so the inventory proves nothing about it", sessions, want)
		}
	}
	t.Logf("the inventory holds %d session(s) the older build recorded and no comment names: %v", len(sessions), sessions)
	return sessions
}

func requireEverySessionOfTheInventoryHoldsItsNode(t *testing.T, ctx context.Context, databaseURL string, sessions []string) {
	t.Helper()
	conn := censusConnect(t, ctx, databaseURL)
	rows, err := conn.Query(ctx, `select id from graph_nodes where kind = 'session' and state = 'live' and id = any($1)`, sessions)
	if err != nil {
		t.Fatalf("read the nodes of the inventory's sessions: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the nodes of the inventory's sessions: %v", err)
	}
	requireADenominator(t, "the session inventory against the store", len(sessions))
	for _, session := range sessions {
		if !slices.Contains(held, session) {
			t.Errorf("the store holds no live node of the session %s the older build recorded", session)
		}
	}
}

func readInventory(t *testing.T, ctx context.Context, databaseURL string) []inventoryRow {
	t.Helper()
	conn := censusConnect(t, ctx, databaseURL)
	rows, err := conn.Query(ctx, `
		select 'comment' as kind, c.id::text as identity, c.id::text as address,
		       coalesce(c.author->>'kind', '') || ':' ||
		       coalesce(c.author->>'id', c.author->>'owner', '') as author,
		       md5(c.body) as digest, coalesce(c.artifact_id::text, '') as parent,
		       coalesce(c.author::text, '') as actor
		from comments c
		union all
		select 'block', d.artifact_id::text || '#' || d.block_id, d.node_id, '',
		       d.text_sha256, d.artifact_id::text, ''
		from document_blocks d
		union all
		select 'block_ref',
		       r.artifact_id::text || '#' || r.block_id || ' ' || r.kind || ' -> ' || r.to_kind || ':' || r.to_id,
		       r.from_node, '', md5(r.to_kind || ':' || r.to_id), r.artifact_id::text, ''
		from block_refs r
		order by 1, 2
	`)
	if err != nil {
		t.Fatalf("read the inventory: %v", err)
	}
	defer rows.Close()
	var inventory []inventoryRow
	for rows.Next() {
		var row inventoryRow
		if err := rows.Scan(&row.Kind, &row.Identity, &row.Address, &row.Author, &row.Digest, &row.Parent, &row.Actor); err != nil {
			t.Fatalf("scan an inventory row: %v", err)
		}
		inventory = append(inventory, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the inventory: %v", err)
	}
	return inventory
}

func keepInventory(t *testing.T, inventory []inventoryRow) {
	t.Helper()
	encoded, err := json.MarshalIndent(inventory, "", "  ")
	if err != nil {
		t.Fatalf("encode the inventory: %v", err)
	}
	const name = "store-census-inventory.json"
	file := filepath.Join(testtmp.Dir(t, name), name)
	if err := os.WriteFile(file, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("keep the inventory: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the inventory of what the older build wrote:\n%s", encoded)
		}
	})
	t.Logf("the inventory of what the older build wrote is %s: %d row(s)", file, len(inventory))
	for _, kind := range []string{"comment", "block", "block_ref"} {
		t.Logf("the inventory holds %d %s row(s)", countInventory(inventory, kind), kind)
	}
}

func countInventory(inventory []inventoryRow, kind string) int {
	count := 0
	for _, row := range inventory {
		if row.Kind == kind {
			count++
		}
	}
	return count
}

func requireInventoryCarriesEveryKind(t *testing.T, inventory []inventoryRow) {
	t.Helper()
	for _, kind := range []string{"comment", "block", "block_ref"} {
		if countInventory(inventory, kind) == 0 {
			t.Fatalf("the older build wrote no %s row, so the inventory proves nothing about that kind", kind)
		}
	}
}

func runBackfill(t *testing.T, databaseURL string) {
	t.Helper()
	code, out := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), databaseURL, "backfill-graph-store")
	t.Logf("backfill-graph-store:\n%s", out)
	if code != 0 {
		t.Fatalf("backfill-graph-store exited %d", code)
	}
}

func waitForTheBlockIndex(t *testing.T, databaseURL string) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := censusConnect(t, ctx, databaseURL)
	reads := 0
	testwait.Until(t, "the reconciliation to drain the owed mark the backfill left and index every document a null version owes", func() (string, bool) {
		reads++
		var owed int
		if err := conn.QueryRow(ctx,
			`select count(*) from document_block_versions where version is null or store_owed_at is not null`).Scan(&owed); err != nil {
			t.Fatalf("read the documents owed a block index: %v", err)
		}
		return fmt.Sprintf("%d document(s) still owed a block index", owed), owed == 0
	})
	t.Logf("the reconciliation drained the owed mark after %d read(s)", reads)
}

func addressTheRole(t *testing.T, server *dispatchProcess, issue, role string) {
	t.Helper()
	server.call(t, http.MethodPatch, "/api/v1/issues/"+issue,
		`{"route":"role:`+role+`"}`, http.StatusOK)
	server.mention(t, issue, "A comment on the routed issue, so the role is a destination.")
}

func addressTheWriterRole(t *testing.T, server *dispatchProcess, databaseURL string) {
	t.Helper()
	issue, _ := createCensusIssue(t, server, "CENSUS", "The issue routed to a role only this build writes",
		"# Writer role\n\nAn issue this build routes, after the backfill, to a role no older build addressed.\n")
	addressTheRole(t, server, issue, censusWriterRole)
	route := "role:" + censusWriterRole
	requireTheRoute(t, server, issue, route)
	waitForTheRouteToPublish(t, server, databaseURL, issue, route)
}

func requireTheRoute(t *testing.T, server *dispatchProcess, issue, route string) {
	t.Helper()
	answer := server.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)
	var read struct {
		Route *string `json:"route"`
	}
	if err := json.Unmarshal(answer, &read); err != nil {
		t.Fatalf("read %s back from this build: %v: %s", issue, err, answer)
	}
	if read.Route == nil || *read.Route != route {
		held := "no route"
		if read.Route != nil {
			held = strconv.Quote(*read.Route)
		}
		t.Fatalf("this build reads %s back with %s, want %q: the final census would compare no role this build wrote", issue, held, route)
	}
}

func waitForTheRouteToPublish(t *testing.T, server *dispatchProcess, databaseURL, issue, route string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	conn := censusConnect(t, reading, databaseURL)
	reads := 0
	testwait.Until(t, fmt.Sprintf("this build's outbox to publish the issue.updated event that routes %s to %s, and with it the role and its page", issue, route), func() (withOutput[string], bool) {
		reads++
		var published bool
		if err := conn.QueryRow(reading, `
			select exists (select 1 from events where type = 'issue.updated' and issue_key = $1
			               and payload->>'route' = $2 and published_at is not null)
		`, issue, route).Scan(&published); err != nil {
			t.Fatalf("read the publication of the route of %s to %s: %v", issue, route, err)
		}
		return readWith(fmt.Sprintf("the route of %s to %s published=%t; this build's output:", issue, route, published), server.Output), published
	})
	t.Logf("this build's outbox published the route of %s to %s after %d read(s)", issue, route, reads)
}

var censusLongRole = strings.Repeat("r", 1400)

func addressALongRole(t *testing.T, server *dispatchProcess) {
	t.Helper()
	issue, _ := createCensusIssue(t, server, "CENSUS", "The issue routed to a role past the bound",
		"# Long role\n\nAn issue routed to a role whose name is past the store's address bound.\n")
	addressTheRole(t, server, issue, censusLongRole)
}

func deleteABlockThroughThisBuild(t *testing.T, ctx context.Context, server *dispatchProcess, databaseURL string) {
	t.Helper()
	_, artifact := createCensusIssue(t, server, "CENSUS", "The issue whose block is deleted",
		"# Doomed\n\nThe block that stays.\n\n## Deleted\n\nThe block this run deletes.\n")
	waitForTheBlockIndex(t, databaseURL)
	conn := censusConnect(t, ctx, databaseURL)
	var before int
	var block string
	if err := conn.QueryRow(ctx, `
		select (select count(*) from document_blocks where artifact_id = $1::uuid),
		       (select block_id from document_blocks
		        where artifact_id = $1::uuid and excerpt like 'The block this run deletes%')
	`, artifact).Scan(&before, &block); err != nil {
		t.Fatalf("read the blocks of the document the run deletes from: %v", err)
	}
	server.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits",
		`{"ops":[{"op":"delete","block":"`+block+`"}]}`, http.StatusOK)
	waitForTheBlockIndex(t, databaseURL)
	reading := testwait.Context(t)
	var after, gone int
	testwait.Until(t, fmt.Sprintf("the edit to delete a block row of %s and the store to hold its node gone: the run needs a deleted block", artifact), func() (withOutput[string], bool) {
		if err := conn.QueryRow(reading, `
			select (select count(*) from document_blocks where artifact_id = $1::uuid),
			       (select count(*) from graph_nodes where kind = 'block' and state = 'gone')
		`, artifact).Scan(&after, &gone); err != nil {
			t.Fatalf("read the deletion back: %v", err)
		}
		return readWith(fmt.Sprintf("the edit left %d block rows (it found %d) and %d gone block node(s); this build's output:", after, before, gone), server.Output),
			after < before && gone > 0
	})
	t.Logf("the edit deleted %d block row(s) of %s, and the store holds %d block node(s) gone",
		before-after, artifact, gone)
}

type censusComparison struct {
	compared, authors    int
	parents              map[string]int
	authored, unauthored int
	missing              []inventoryRow
}

func requireADenominator(t *testing.T, clause string, denominator int) {
	t.Helper()
	if denominator == 0 {
		t.Fatalf("%s compared zero rows, so the zero differences it read prove nothing", clause)
	}
}

type storedNode struct {
	state, author, authoredBy, parent string
}

func storeAgainstInventory(t *testing.T, ctx context.Context, databaseURL string, inventory []inventoryRow) censusComparison {
	t.Helper()
	conn := censusConnect(t, ctx, databaseURL)
	rows, err := conn.Query(ctx, `
		select n.kind, n.id, n.state,
		       coalesce(n.made_by->>'kind', '') || ':' ||
		       coalesce(n.made_by->>'id', n.made_by->>'owner', '') as author,
		       coalesce((
		           select string_agg(current.to_kind || ':' || current.to_id, ',' order by current.to_kind, current.to_id)
		           from (
		               select distinct on (written.to_kind, written.to_id) written.to_kind, written.to_id, written.asserted
		               from graph_tuples written
		               where written.from_kind = n.kind and written.from_id = n.id and written.kind = $1
		               order by written.to_kind, written.to_id, written.seq desc
		           ) current
		           where current.asserted
		       ), '') as authored_by,
		       coalesce((
		           select a.id::text from artifacts a where a.ref_key = (
		               select held.to_id from graph_tuples held
		               where held.from_kind = n.kind and held.from_id = n.id
		                 and held.kind in ('in_document', 'owned_by') and held.to_kind = 'artifact'
		               order by held.seq desc limit 1
		           )
		       ), '') as parent
		from graph_nodes n where n.kind in ('comment', 'block')
	`, graphstore.TupleAuthoredBy)
	if err != nil {
		t.Fatalf("read the nodes of the store: %v", err)
	}
	defer rows.Close()
	held := map[string]storedNode{}
	for rows.Next() {
		var kind, id string
		var node storedNode
		if err := rows.Scan(&kind, &id, &node.state, &node.author, &node.authoredBy, &node.parent); err != nil {
			t.Fatalf("scan a node: %v", err)
		}
		held[kind+"\x00"+id] = node
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the nodes of the store: %v", err)
	}
	read := censusComparison{parents: map[string]int{}}
	for _, row := range inventory {
		nodeKind := "comment"
		if row.Kind != "comment" {
			nodeKind = "block"
		}
		node, found := held[nodeKind+"\x00"+row.Address]
		if !found {
			read.compared++
			read.missing = append(read.missing, row)
			continue
		}
		read.compared++
		if row.Author != "" {
			read.authors++
			if node.author != row.Author {
				t.Errorf("comparison 1: the node of %s %s was made by %s, want the author the row recorded, %s",
					row.Kind, row.Identity, node.author, row.Author)
			}
		}
		if author := recordedAuthor(t, row); author != "" {
			read.authored++
			if node.authoredBy != author {
				t.Errorf("comparison 1: the node of %s %s is authored_by %q, want the one author the row records, %s",
					row.Kind, row.Identity, node.authoredBy, author)
			}
		} else {
			read.unauthored++
			if node.authoredBy != "" {
				t.Errorf("comparison 1: the node of %s %s is authored_by %s, but the row records no author: the backfill writes that node's tuples as the system actor and names no author for it",
					row.Kind, row.Identity, node.authoredBy)
			}
		}
		if row.Parent != "" {
			read.parents[row.Kind]++
		}
		if node.parent != row.Parent {
			t.Errorf("comparison 1: the node of %s %s is in document %q, want the row's own %q",
				row.Kind, row.Identity, node.parent, row.Parent)
		}
	}
	return read
}

func recordedAuthor(t *testing.T, row inventoryRow) string {
	t.Helper()
	if row.Actor == "" {
		return ""
	}
	var actor model.Actor
	if err := json.Unmarshal([]byte(row.Actor), &actor); err != nil {
		t.Fatalf("read the actor %s %s records: %v", row.Kind, row.Identity, err)
	}
	kind, id, named := graphstore.AuthorOf(actor)
	if !named {
		return ""
	}
	return kind + ":" + id
}

func projectionsAgainstInventory(t *testing.T, ctx context.Context, databaseURL string, inventory []inventoryRow) censusComparison {
	t.Helper()
	held := map[string]inventoryRow{}
	for _, row := range readInventory(t, ctx, databaseURL) {
		held[row.Kind+"\x00"+row.Identity] = row
	}
	read := censusComparison{}
	for _, row := range inventory {
		reads, found := held[row.Kind+"\x00"+row.Identity]
		read.compared++
		switch {
		case !found:
			read.missing = append(read.missing, row)
		case reads != row:
			t.Errorf("comparison 2: %s %s reads back as %+v, want the inventory's %+v",
				row.Kind, row.Identity, reads, row)
		}
	}
	return read
}

var censusProjectedKinds = []string{"block", "block_ref", "comment"}

const (
	censusTupleAnchoredTo = "anchored_to"
	censusTupleOwnedBy    = "owned_by"
)

func requireEveryRowNamesItsNode(t *testing.T, ctx context.Context, databaseURL string, kinds []string) {
	t.Helper()
	conn := censusConnect(t, ctx, databaseURL)
	var comments, blocks, links, rows int64
	if err := conn.QueryRow(ctx, `
		select (select count(*) from comments where node_kind is null),
		       (select count(*) from document_blocks
		        where node_kind is null and octet_length(node_id) <= $1),
		       (select count(*) from block_refs
		        where node_kind is null and octet_length(from_node) <= $1),
		       (select count(*) from comments)
		         + (select count(*) from document_blocks)
		         + (select count(*) from block_refs)
	`, refs.MaxBlockNodeBytes).Scan(&comments, &blocks, &links, &rows); err != nil {
		t.Fatalf("read the rows that name no node: %v", err)
	}
	nameless := map[string]int64{"comment": comments, "block": blocks, "block_ref": links}
	t.Logf("the three projected tables hold %d rows, %d comments, %d document blocks and %d block references of them naming no node",
		rows, comments, blocks, links)
	requireADenominator(t, "the rows of the kinds this run compares", int(rows))
	for _, kind := range kinds {
		if nameless[kind] != 0 {
			t.Fatalf("%d row(s) of kind %s name no node: the arm of graph_edges over that table still answers them, so holding its rows to the tuples would prove nothing",
				nameless[kind], kind)
		}
	}
	t.Logf("every row of %s names its node, which is the state the graph answers those kinds from the tuples in",
		strings.Join(kinds, ", "))
}

type projectedTuple struct {
	kind             string
	row              string
	nodeKind, nodeID string
	tupleKind        string
	toKind, toID     string
}

func projectionRowsAgainstTheirTuples(t *testing.T, ctx context.Context, databaseURL string) {
	t.Helper()
	conn := censusConnect(t, ctx, databaseURL)
	wanted := censusCommentTuples(t, ctx, conn)
	wanted = append(wanted, censusBlockTuples(t, ctx, conn)...)
	wanted = append(wanted, censusBlockRefTuples(t, ctx, conn)...)
	held := map[[2]string][]graphstore.Tuple{}
	compared := map[string]int{}
	absent := map[string]int{}
	for _, want := range wanted {
		node := [2]string{want.nodeKind, want.nodeID}
		current, found := held[node]
		if !found {
			answered, err := graphstore.CurrentOut(ctx, conn, want.nodeKind, want.nodeID, nil)
			if err != nil {
				t.Fatalf("read the tuples out of %s %s: %v", want.nodeKind, want.nodeID, err)
			}
			held[node] = answered
			current = answered
		}
		compared[want.kind]++
		if slices.ContainsFunc(current, func(tuple graphstore.Tuple) bool {
			return tuple.Kind == want.tupleKind && tuple.ToKind == want.toKind && tuple.ToID == want.toID
		}) {
			continue
		}
		absent[want.kind]++
		t.Errorf("the store states no %s tuple from %s %s to %s %s, which is the tuple that answers %s: its node row stands, and the link is gone from what refs.Edges and refs.BacklinkCounts answer",
			want.tupleKind, want.nodeKind, want.nodeID, want.toKind, want.toID, want.row)
	}
	for _, kind := range censusProjectedKinds {
		t.Logf("the %s rows against the tuples that answer them: %d link(s) compared, %d of them stated by no tuple",
			kind, compared[kind], absent[kind])
		requireADenominator(t, "the "+kind+" rows against the tuples that answer them", compared[kind])
	}
}

func censusCommentTuples(t *testing.T, ctx context.Context, conn *pgx.Conn) []projectedTuple {
	t.Helper()
	rows, err := conn.Query(ctx, `
		select c.id::text, c.author, coalesce(owner.ref_key, ''), coalesce(anchor.ref_key, '')
		from comments c
		left join artifacts owner on owner.id = c.artifact_id
		left join artifacts anchor on anchor.id = (c.anchor->>'artifact_id')::uuid
		order by c.id
	`)
	if err != nil {
		t.Fatalf("read what the comment rows state: %v", err)
	}
	defer rows.Close()
	var wanted []projectedTuple
	for rows.Next() {
		var id, owner, anchor string
		var author []byte
		if err := rows.Scan(&id, &author, &owner, &anchor); err != nil {
			t.Fatalf("scan a comment row: %v", err)
		}
		states := func(kind, toKind, toID string) {
			wanted = append(wanted, projectedTuple{
				kind: "comment", row: "comment " + id, nodeKind: "comment", nodeID: id,
				tupleKind: kind, toKind: toKind, toID: toID,
			})
		}
		if owner != "" {
			states(censusTupleOwnedBy, "artifact", owner)
		}
		if anchor != "" {
			states(censusTupleAnchoredTo, "artifact", anchor)
		}
		var actor model.Actor
		if err := json.Unmarshal(author, &actor); err != nil {
			t.Fatalf("read the author of comment %s: %v", id, err)
		}
		if authorKind, authorID, named := graphstore.AuthorOf(actor); named {
			states(graphstore.TupleAuthoredBy, authorKind, authorID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what the comment rows state: %v", err)
	}
	return wanted
}

func censusBlockTuples(t *testing.T, ctx context.Context, conn *pgx.Conn) []projectedTuple {
	t.Helper()
	rows, err := conn.Query(ctx, `
		select d.node_kind, d.node_address, a.ref_key,
		       case when d.parent_block_id is null then '' else a.ref_key || '#' || d.parent_block_id end,
		       exists (
		           select 1 from (`+storetest.PlacementRowsSQL+`) given
		           where given.from_id = d.node_address and given.kind = '`+refs.TupleInDocument+`')
		from document_blocks d join artifacts a on a.id = d.artifact_id
		where d.node_kind is not null and d.node_address is not null
		order by d.node_address
	`)
	if err != nil {
		t.Fatalf("read what the block rows state: %v", err)
	}
	defer rows.Close()
	var wanted []projectedTuple
	for rows.Next() {
		var nodeKind, address, document, parent string
		var joinedByPlacement bool
		if err := rows.Scan(&nodeKind, &address, &document, &parent, &joinedByPlacement); err != nil {
			t.Fatalf("scan a block row: %v", err)
		}
		states := func(kind, toKind, toID string) {
			wanted = append(wanted, projectedTuple{
				kind: "block", row: "block " + address, nodeKind: nodeKind, nodeID: address,
				tupleKind: kind, toKind: toKind, toID: toID,
			})
		}
		if !joinedByPlacement {
			states(refs.TupleInDocument, "artifact", document)
		}
		if parent == "" {
			states(graphstore.TuplePartOf, "artifact", document)
			continue
		}
		states(graphstore.TuplePartOf, refs.BlockNodeKind, parent)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what the block rows state: %v", err)
	}
	return wanted
}

func censusBlockRefTuples(t *testing.T, ctx context.Context, conn *pgx.Conn) []projectedTuple {
	t.Helper()
	rows, err := conn.Query(ctx, `
		select r.node_kind, r.node_address, r.kind, r.to_kind, r.to_id
		from block_refs r
		where r.node_kind is not null and r.node_address is not null
		order by r.node_address, r.kind, r.to_kind, r.to_id
	`)
	if err != nil {
		t.Fatalf("read what the block reference rows state: %v", err)
	}
	defer rows.Close()
	var wanted []projectedTuple
	for rows.Next() {
		var nodeKind, address, kind, toKind, toID string
		if err := rows.Scan(&nodeKind, &address, &kind, &toKind, &toID); err != nil {
			t.Fatalf("scan a block reference row: %v", err)
		}
		wanted = append(wanted, projectedTuple{
			kind: "block_ref", row: "block_ref " + address + " " + kind + " -> " + toKind + ":" + toID,
			nodeKind: nodeKind, nodeID: address, tupleKind: kind, toKind: toKind, toID: toID,
		})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what the block reference rows state: %v", err)
	}
	return wanted
}

type kindCensus struct {
	kind               string
	nodes, rows        int64
	rowsWithoutANode   int64
	nodesWithoutARow   int64
	addressesPastBound int64
}

func runStoreCensus(t *testing.T, databaseURL string) []kindCensus {
	t.Helper()
	code, out := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), databaseURL, "census", "--store")
	t.Logf("census --store:\n%s", out)
	if code != 0 {
		t.Fatalf("census --store exited %d, want 0: the store and its projections disagree", code)
	}
	var read []kindCensus
	for _, line := range strings.Split(out, "\n") {
		fields := censusFields(line)
		if fields == nil || fields["kind"] == "" {
			continue
		}
		side, rowsMissing, sideMissing := "nodes", "rows_without_a_node", "nodes_without_a_row"
		if fields["tuples"] != "" {
			side, rowsMissing, sideMissing = "tuples", "rows_without_a_tuple", "tuples_without_a_row"
		}
		if fields[side] == "" {
			continue
		}
		read = append(read, kindCensus{
			kind:               fields["kind"],
			nodes:              censusCount(t, fields[side]),
			rows:               censusCount(t, fields["rows"]),
			rowsWithoutANode:   censusCount(t, fields[rowsMissing]),
			nodesWithoutARow:   censusCount(t, fields[sideMissing]),
			addressesPastBound: censusCount(t, fields["addresses_past_bound"]),
		})
	}
	if len(read) == 0 {
		t.Fatalf("the census printed no kind line")
	}
	return read
}

func censusFields(line string) map[string]string {
	const prefix = "census: store "
	if !strings.HasPrefix(line, prefix) {
		return nil
	}
	fields := map[string]string{}
	for _, field := range strings.Fields(strings.TrimPrefix(line, prefix)) {
		name, value, found := strings.Cut(field, "=")
		if !found {
			continue
		}
		fields[name] = value
	}
	return fields
}

func censusCount(t *testing.T, text string) int64 {
	t.Helper()
	count, err := strconv.ParseInt(strings.ReplaceAll(text, ",", ""), 10, 64)
	if err != nil {
		t.Fatalf("read the count %q out of the census: %v", text, err)
	}
	return count
}

func requireEveryKindCarriesAPopulation(t *testing.T, report []kindCensus) {
	t.Helper()
	checked := map[string]kindCensus{}
	for _, kind := range report {
		checked[kind.kind] = kind
		t.Logf("census kind=%s nodes=%d rows=%d rows_without_a_node=%d nodes_without_a_row=%d",
			kind.kind, kind.nodes, kind.rows, kind.rowsWithoutANode, kind.nodesWithoutARow)
	}
	for _, want := range censusKinds {
		kind, found := checked[want]
		switch {
		case !found:
			t.Errorf("the census checked no kind %s at all", want)
		case kind.rows == 0:
			t.Errorf("the census checked zero rows of kind %s, so this run proves nothing about it", want)
		case kind.nodes == 0:
			t.Errorf("the census read zero nodes of kind %s", want)
		}
		if kind.rowsWithoutANode != 0 || kind.nodesWithoutARow != 0 {
			t.Errorf("kind %s reads %d row(s) without a node and %d node(s) without a row",
				want, kind.rowsWithoutANode, kind.nodesWithoutARow)
		}
	}
	for _, kind := range report {
		switch {
		case slices.Contains(censusKinds, kind.kind):
		case slices.Contains(decisionCensusKinds, kind.kind), slices.Contains(decisionEdgeCensusKinds, kind.kind),
			slices.Contains(addedCensusKinds, kind.kind):
			if kind.rowsWithoutANode != 0 || kind.nodesWithoutARow != 0 {
				t.Errorf("kind %s reads %d row(s) without a node and %d node(s) without a row",
					kind.kind, kind.rowsWithoutANode, kind.nodesWithoutARow)
			}
		default:
			t.Errorf("the census checked kind %s, which this test's list does not hold", kind.kind)
		}
	}
}

func requireTheLongRoleIsCountedPastTheBound(t *testing.T, report []kindCensus) {
	t.Helper()
	for _, want := range []string{"role", "page"} {
		for _, kind := range report {
			if kind.kind != want {
				continue
			}
			if kind.addressesPastBound < 1 {
				t.Errorf("the census counted %d %s address(es) past the bound, want at least the one addressALongRole addressed",
					kind.addressesPastBound, want)
			}
		}
	}
}

func requireTheOlderAndThisBuildsRoles(t *testing.T, report []kindCensus) {
	t.Helper()
	for _, want := range []struct{ kind, older, current string }{
		{"role", censusRole, censusWriterRole},
		{"page", graphstore.RolePageID(censusRole), graphstore.RolePageID(censusWriterRole)},
	} {
		var rows, nodes int64
		for _, kind := range report {
			if kind.kind == want.kind {
				rows, nodes = rows+kind.rows, nodes+kind.nodes
			}
		}
		if rows != 2 || nodes != 2 {
			t.Errorf("the final census compared %d %s row(s) and %d node(s), want 2 of each: %s from the older build and %s from this build",
				rows, want.kind, nodes, want.older, want.current)
		}
	}
}

func requireTheSizingBeforeTheMigration(t *testing.T, databaseURL string) {
	t.Helper()
	ctx := context.Background()
	var history bool
	conn := censusConnect(t, ctx, databaseURL)
	if err := conn.QueryRow(ctx, `select to_regclass('document_block_history') is not null`).Scan(&history); err != nil {
		t.Fatalf("read whether the older build holds document_block_history: %v", err)
	}
	storePresent := false
	if history {
		requireTheOlderBuildsRoleNodes(t, ctx, conn)
		versions, err := store.CheckVersions(ctx, databaseURL)
		if err != nil {
			t.Fatalf("read the older build's applied migrations: %v", err)
		}
		storePresent = len(versions.Pending) == 0
	}
	code, out := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), databaseURL, "census", "--store", "--sizing")
	t.Logf("census --store --sizing before the handoff (document_block_history held=%t, every migration of this build applied before the census=%t):\n%s", history, storePresent, out)
	if !history {
		if want := "census: the database holds no view document_block_history"; code != 2 || !strings.HasPrefix(out, want) {
			t.Fatalf("census --store --sizing exited %d over a database with no document_block_history and printed %q, want 2 and %q", code, out, want)
		}
		return
	}
	if code != 0 {
		t.Fatalf("census --store --sizing exited %d over an older build's database that holds document_block_history, want 0", code)
	}
	lines := []string{
		"census: sizing tuples-a-write kind=block_parent_moved ",
		"census: sizing table name=graph_nodes altered=",
	}
	printed := out + "\n"
	if storePresent {
		lines = append(lines, "census: sizing ok\ncensus: store ok\n")
		requireCensusLine(t, printed, "role", true)
		requireCensusLine(t, printed, "page", true)
	} else {
		lines = append(lines, "census: store absent (", "census: store absent, sizing ok\n")
	}
	for _, line := range lines {
		if !strings.Contains(printed, line) {
			t.Errorf("census --store --sizing before the handoff printed no line %q", line)
		}
	}
}

func requireTheOlderBuildsRoleNodes(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	var nodes int
	if err := conn.QueryRow(ctx, `
		select count(*) from graph_nodes where state = $1 and
			((kind = $2 and id = $3) or (kind = $4 and id = $5))
	`, graphstore.StateLive, graphstore.KindRole, censusRole, graphstore.KindPage, graphstore.RolePageID(censusRole)).Scan(&nodes); err != nil {
		t.Fatalf("read the older build's role and page nodes: %v", err)
	}
	if nodes != 2 {
		t.Errorf("the older build wrote %d live nodes for role %s and its page, want 2", nodes, censusRole)
	}
}

func requireTheCensusWritesNothing(t *testing.T, ctx context.Context, databaseURL string, census func(readOnly string)) {
	t.Helper()
	conn := censusConnect(t, ctx, databaseURL)
	read := func() [3]int64 {
		var counted [3]int64
		if err := conn.QueryRow(ctx, `
			select coalesce(max(seq), 0), (select count(*) from graph_tuples), (select count(*) from graph_nodes)
			from graph_tuples
		`).Scan(&counted[0], &counted[1], &counted[2]); err != nil {
			t.Fatalf("read the store's marks: %v", err)
		}
		return counted
	}
	readOnly := readOnlySession(t, ctx, databaseURL)
	before := read()
	census(readOnly)
	if after := read(); after != before {
		t.Errorf("the census moved the store: highest sequence, tuples and nodes were %v and are %v", before, after)
	}
}

func readOnlySession(t *testing.T, ctx context.Context, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the census database URL does not parse")
	}
	query := parsed.Query()
	query.Set("options", "-c default_transaction_read_only=on")
	parsed.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	readOnly := parsed.String()
	conn := censusConnect(t, ctx, readOnly)
	var setting string
	if err := conn.QueryRow(ctx, `show default_transaction_read_only`).Scan(&setting); err != nil || setting != "on" {
		t.Fatalf("a session opened with the census's URL reads default_transaction_read_only %q (%v), want on", setting, err)
	}
	_, err = conn.Exec(ctx, `update graph_nodes set state = state`)
	state := store.ReadSQLState(err)
	if !state.Is(pgerrcode.ReadOnlySQLTransaction) {
		t.Fatalf("a session opened with the census's URL took an update (%v), want it refused as read_only_sql_transaction (%s)", err, pgerrcode.ReadOnlySQLTransaction)
	}
	t.Logf("the census runs on a session whose every transaction is read-only: an update there is refused (%s)", state.PgError().Message)
	return readOnly
}
