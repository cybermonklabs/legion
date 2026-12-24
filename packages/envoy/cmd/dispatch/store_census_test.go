//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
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
	"lens_kind_visibility_state",
}

const (
	censusRole    = "store-census-reader"
	censusSession = "019a1c0b-3333-7000-8000-000000000001"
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

// The store census reads zero differences, and the rows it reads are the rows that were there
// before the store existed.
//
// Two products of one transformation can agree after both lose the same row, so this run starts
// before the migration. The server of the commit this branch forked from is built and booted
// against a database of the run's own, so that build's own migrations run, and its own API
// writes the comments, the document blocks and the block references. An inventory of those rows
// is then read out of the database by this test's own SQL, over that build's own columns, and
// kept as a file: no code of this branch produces it. Over that same database, before anything
// of this branch has migrated it, this build's `census --store --sizing` runs, because that is
// the database R4 takes its readings from: it must say the store is absent and pass on its growth
// pass alone (requireTheSizingRunsBeforeTheMigration).
//
// This build then boots over the same database, runs this child's migrations and its backfill,
// and is held to that inventory twice - once for the store and once for the projections. The two
// comparisons are reported apart, because a row the migration lost shows in the first and never
// in the second.
//
// The run then asserts that every row of the three projected tables names its node, and only
// then holds each projection row to the tuple that answers it, read through the store's own
// current read: a tuple that is missing or that a later one retracted leaves the node row
// standing and takes the link out of what refs.Edges and refs.BacklinkCounts answer, so a
// comparison against graph_nodes alone reads zero differences over a graph that has lost edges.
// The naming comes first because, until a row names its node, those reads answer that row from
// its own table and a missing tuple proves nothing either way.
//
// Only then does `envoy-dispatch census --store` run, which is the store-to-projection
// comparison: it must read a population for every kind this child moves (a kind that checked
// zero rows fails this run, by name) and zero differences in both directions, over a database
// holding a deleted block, whose node is gone and whose row is not there. It runs on a session
// whose every transaction is read-only, so a census that wrote a row would fail rather than
// pass. Every clause of the run that counts differences prints what it counted over and fails
// where that is zero (requireADenominator), because a count over an empty set reads zero and
// proves nothing.
//
// Last, the two builds answer the same reads over the same database, field for field, which is a
// different question from store-to-projection equality: both sides can agree while the answer a
// reader gets has changed. Each read must answer something on the older build, since two empty
// answers agree and prove nothing either.
func TestTheStoreCensusReadsZeroDifferences(t *testing.T) {
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	older := baseBuild(t)

	before := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: older, SigningKey: censusSigningKey,
		Env: map[string]string{"ENVOY_URL": censusListener(t)},
	})
	before.waitHealthy(t)
	seeded := seedThroughTheOlderBuild(t, before)
	waitForTheCensusDelivery(t, before, databaseURL)
	inventory := readInventory(t, ctx, databaseURL)
	keepInventory(t, inventory)
	requireInventoryCarriesEveryKind(t, inventory)
	sessions := readSessionInventory(t, ctx, databaseURL)
	before.Cmd.Process.Signal(os.Interrupt)
	testwait.Receive(t, "the older build to exit after SIGINT", before.Exited)
	requireTheSizingRunsBeforeTheMigration(t, databaseURL)

	_, natsURL := testnats.Start(t)
	now := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		NATSURL: natsURL, SigningKey: censusSigningKey,
	})
	now.waitHealthy(t)
	runBackfill(t, databaseURL)
	waitForTheBlockIndex(t, databaseURL)
	addressTheRole(t, now, seeded.issue)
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
	})

	compareTheOldReadWithTheNew(t, older, databaseURL, now, seeded)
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

type seededRows struct {
	project, issue, artifact string
	mentioned                string
	comments                 []string
}

func seedThroughTheOlderBuild(t *testing.T, server *dispatchProcess) seededRows {
	t.Helper()
	const project = "CENSUS"
	server.call(t, http.MethodPost, "/api/v1/projects",
		`{"key":"`+project+`","name":"Store census"}`, http.StatusCreated)
	mentioned, _ := createCensusIssue(t, server, project, "The issue the blocks cite",
		"# Cited\n\nThe document every block of the other issue points at.\n")
	issue, artifact := createCensusIssue(t, server, project, "The issue the census reads",
		"# Spec\n\nThe first block of this document.\n\n## A nested heading\n\nA block that cites "+
			mentioned+", so the document holds a block reference.\n\nA block that cites dispatch://"+
			mentioned+"/spec, the other issue's document, so the issue's references reach a document.\n\n"+
			"- a list item\n- another item\n")

	seeded := seededRows{project: project, issue: issue, artifact: artifact, mentioned: mentioned}
	seeded.comments = append(seeded.comments,
		server.mention(t, issue, "A comment a person wrote on "+issue+"."),
		server.mention(t, issue, "A second comment, which cites "+mentioned+"."))
	seeded.comments = append(seeded.comments, censusSessionComment(t, server, issue,
		"A comment a session wrote, so the store holds that session."))
	server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		`{"question":"Does the census read every row?","options":[{"label":"It does"},{"label":"It does not"}]}`,
		http.StatusCreated)
	seedCensusFollowers(t, server, issue)
	seedCensusDelivery(t, server, issue)
	notes := censusProjectDocument(t, server, project, "census-notes.md",
		"# Notes\n\nA document of the project's own, which no issue holds.\n")
	seeded.comments = append(seeded.comments, censusDocumentComment(t, server, notes,
		"A comment on the project's own document, which its row records as that document's."))
	return seeded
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

func censusDocumentComment(t *testing.T, server *dispatchProcess, document, body string) string {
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
	return comment.ID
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

func censusSessionComment(t *testing.T, server *dispatchProcess, issue, body string) string {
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
	return comment.ID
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

func waitForTheCensusDelivery(t *testing.T, server *dispatchProcess, databaseURL string) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := censusConnect(t, ctx, databaseURL)
	testwait.Until(t, fmt.Sprintf("the older build to deliver the comment to %s, its attempt settled sent", censusReached), func() (withOutput[string], bool) {
		var sent bool
		if err := conn.QueryRow(ctx, `
			select exists (select 1 from comment_deliveries where session_id = $1 and state = 'sent')
		`, censusReached).Scan(&sent); err != nil {
			t.Fatalf("read the delivery to %s: %v", censusReached, err)
		}
		return readWith("no attempt to "+censusReached+" settled sent; the older build's output:", server.Output), sent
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

func addressTheRole(t *testing.T, server *dispatchProcess, issue string) {
	t.Helper()
	server.call(t, http.MethodPatch, "/api/v1/issues/"+issue,
		`{"route":"role:`+censusRole+`"}`, http.StatusOK)
	server.mention(t, issue, "A comment on the routed issue, so the role is a destination.")
}

var censusLongRole = strings.Repeat("r", 1400)

func addressALongRole(t *testing.T, server *dispatchProcess) {
	t.Helper()
	issue, _ := createCensusIssue(t, server, "CENSUS", "The issue routed to a role past the bound",
		"# Long role\n\nAn issue routed to a role whose name is past the store's address bound.\n")
	server.call(t, http.MethodPatch, "/api/v1/issues/"+issue,
		`{"route":"role:`+censusLongRole+`"}`, http.StatusOK)
	server.mention(t, issue, "A comment on the long-role issue, so the role is a destination.")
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
		       case when d.parent_block_id is null then '' else a.ref_key || '#' || d.parent_block_id end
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
		if err := rows.Scan(&nodeKind, &address, &document, &parent); err != nil {
			t.Fatalf("scan a block row: %v", err)
		}
		states := func(kind, toKind, toID string) {
			wanted = append(wanted, projectedTuple{
				kind: "block", row: "block " + address, nodeKind: nodeKind, nodeID: address,
				tupleKind: kind, toKind: toKind, toID: toID,
			})
		}
		states(refs.TupleInDocument, "artifact", document)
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

func requireTheSizingRunsBeforeTheMigration(t *testing.T, databaseURL string) {
	t.Helper()
	ctx := context.Background()
	var held bool
	if err := censusConnect(t, ctx, databaseURL).QueryRow(ctx, `select to_regclass('graph_nodes') is not null`).Scan(&held); err != nil {
		t.Fatalf("read whether the older build holds graph_nodes: %v", err)
	}
	code, out := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), databaseURL, "census", "--store", "--sizing")
	t.Logf("census --store --sizing before this build's migrations (graph_nodes held=%t):\n%s", held, out)
	if code != 0 {
		t.Fatalf("census --store --sizing exited %d over the database before this build's migrations, want 0: the growth pass reads only what exists before them", code)
	}
	printed := out + "\n"
	graphNodes := "census: sizing table name=graph_nodes held=false\n"
	if held {
		graphNodes = "census: sizing table name=graph_nodes altered="
	}
	for _, line := range []string{
		"census: store absent (",
		graphNodes,
		"census: sizing tuples-a-write kind=block_parent_moved ",
		"census: store absent, sizing ok\n",
	} {
		if !strings.Contains(printed, line) {
			t.Errorf("census --store --sizing before this build's migrations printed no line %q", line)
		}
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

func compareTheOldReadWithTheNew(t *testing.T, older, databaseURL string, now *dispatchProcess, seeded seededRows) {
	t.Helper()
	before := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: older, SigningKey: censusSigningKey,
	})
	before.waitHealthy(t)
	reads := []struct {
		path            string
		lists           []string
		issueReferences bool
	}{
		{path: "/api/v1/issues/" + seeded.issue},
		{path: "/api/v1/issues/" + seeded.issue + "/comments"},
		{path: "/api/v1/issues/" + seeded.issue + "/references", lists: []string{"members"}, issueReferences: true},
		{path: "/api/v1/issues/" + seeded.issue + "/asks"},
		{path: "/api/v1/issues?project=" + seeded.project},
		{path: "/api/v1/artifacts/" + seeded.artifact},
		{path: "/api/v1/artifacts/" + seeded.artifact + "/text", lists: []string{"markdown"}},
		{path: "/api/v1/artifacts/" + seeded.artifact + "/blocks"},
		{path: "/api/v1/artifacts/" + seeded.artifact + "/references", lists: []string{"outgoing", "referenced_by"}},
		{path: "/api/v1/projects/" + seeded.project + "/artifacts"},
		{path: "/api/v1/asks/open?project=" + seeded.project, lists: []string{"asks"}},
		{path: "/api/v1/inbox"},
	}
	compared, differing := 0, 0
	for _, read := range reads {
		was := decodeRead(t, before.call(t, http.MethodGet, read.path, "", http.StatusOK))
		is := decodeRead(t, now.call(t, http.MethodGet, read.path, "", http.StatusOK))
		elements := answerElements(was, read.lists)
		if elements == 0 {
			t.Errorf("GET %s answers nothing on the older build, so comparing it with this build's answer compares nothing: the seed must write what it lists",
				read.path)
		} else {
			compared++
		}
		if read.issueReferences {
			withoutTheAddedFields(t, read.path, was, is)
		}
		if !reflect.DeepEqual(was, is) {
			differing++
			t.Errorf("GET %s answers differently on the two builds:\nthe older build %s\nthis build     %s",
				read.path, mustEncode(t, was), mustEncode(t, is))
			continue
		}
		t.Logf("GET %s answers field for field on both builds, over %d element(s)", read.path, elements)
	}
	t.Logf("the old read beside the new: %d of %d read(s) compared an answer that holds something, %d of the %d answering differently",
		compared, len(reads), differing, len(reads))
	requireADenominator(t, "the old read beside the new read", compared)
}

func answerElements(answer any, lists []string) int {
	if len(lists) == 0 {
		return elementsOf(answer)
	}
	object, _ := answer.(map[string]any)
	elements := 0
	for _, name := range lists {
		elements += elementsOf(object[name])
	}
	return elements
}

func elementsOf(value any) int {
	switch held := value.(type) {
	case []any:
		return len(held)
	case map[string]any:
		if len(held) > 0 {
			return 1
		}
	case string:
		if held != "" {
			return 1
		}
	}
	return 0
}

func decodeRead(t *testing.T, body []byte) any {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode a read's answer: %v: %s", err, body)
	}
	return withoutTheMomentOfTheRead(answer)
}

func withoutTheMomentOfTheRead(answer any) any {
	switch held := answer.(type) {
	case map[string]any:
		delete(held, "as_of")
		for name, value := range held {
			held[name] = withoutTheMomentOfTheRead(value)
		}
		return held
	case []any:
		for index, value := range held {
			held[index] = withoutTheMomentOfTheRead(value)
		}
		return held
	default:
		return answer
	}
}

func mustEncode(t *testing.T, answer any) string {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode a read's answer: %v", err)
	}
	return string(encoded)
}

func withoutTheAddedFields(t *testing.T, path string, was, answer any) {
	t.Helper()
	read := "GET " + path + ": this build's answer"
	references, isObject := answer.(map[string]any)
	if !isObject {
		t.Errorf("%s is %s, not an object", read, mustEncode(t, answer))
		return
	}
	object := func(place string, value any) (map[string]any, bool) {
		held, isObject := value.(map[string]any)
		if !isObject {
			t.Errorf("%s: %s holds %s, not an object", read, place, mustEncode(t, value))
		}
		return held, isObject
	}
	list := func(name string) []any {
		value, found := references[name]
		items, isList := value.([]any)
		switch {
		case !found:
			t.Errorf("%s holds no %q", read, name)
		case !isList:
			t.Errorf("%s: %s holds %s, not a list", read, name, mustEncode(t, value))
		}
		return items
	}
	identity := func(node map[string]any) [2]string {
		kind, _ := node["kind"].(string)
		id, _ := node["id"].(string)
		return [2]string{kind, id}
	}
	olderNodes, olderMembers := map[[2]string]map[string]any{}, map[string]map[string]any{}
	olderReferences, _ := was.(map[string]any)
	for _, name := range []string{"links", "linked_from"} {
		items, _ := olderReferences[name].([]any)
		for _, item := range items {
			link, _ := item.(map[string]any)
			node, _ := link["node"].(map[string]any)
			olderNodes[identity(node)] = node
		}
	}
	olderMemberItems, _ := olderReferences["members"].([]any)
	for _, item := range olderMemberItems {
		member, _ := item.(map[string]any)
		artifact, _ := member["artifact"].(map[string]any)
		id, _ := artifact["id"].(string)
		olderMembers[id] = member
	}
	removed, left := map[string]int{}, map[string]int{}
	take := func(place string, from, older map[string]any, field string) (any, bool) {
		if _, served := older[field]; served {
			left[field]++
			return nil, false
		}
		value, held := from[field]
		if !held {
			t.Errorf("%s: %s holds no %q", read, place, field)
			return nil, false
		}
		delete(from, field)
		removed[field]++
		return value, true
	}
	hold := func(place string, from, older map[string]any, field, want string) {
		if value, taken := take(place, from, older, field); taken && value != want {
			t.Errorf("%s: %s.%s holds %s, where this build's rule gives %q", read, place, field, mustEncode(t, value), want)
		}
	}
	type artifactNode struct {
		place string
		ref   any
	}
	documents := map[string]artifactNode{}
	for _, name := range []string{"links", "linked_from"} {
		for i, item := range list(name) {
			at := fmt.Sprintf("%s[%d]", name, i)
			link, isObject := object(at, item)
			if !isObject {
				continue
			}
			place := at + ".node"
			node, isObject := object(place, link["node"])
			if !isObject {
				continue
			}
			older := olderNodes[identity(node)]
			hold(place, node, older, "state", graphstore.StateLive)
			hold(place, node, older, "visibility", graphstore.VisibilityProject)
			if id, named := node["id"].(string); named && node["kind"] == graphstore.KindArtifact {
				documents[id] = artifactNode{place, node["ref"]}
			}
		}
	}
	for i, item := range list("members") {
		place := fmt.Sprintf("members[%d]", i)
		member, isObject := object(place, item)
		if !isObject {
			continue
		}
		artifact, _ := member["artifact"].(map[string]any)
		id, _ := artifact["id"].(string)
		older := olderMembers[id]
		document, found := documents[id]
		if !found {
			t.Errorf("%s: %s stands for the document %s, and the answer holds no artifact node of that id, so its address and its kind have no node to be held to",
				read, place, mustEncode(t, artifact["id"]))
			take(place, member, older, "address")
			take(place, member, older, "kind")
			continue
		}
		address, _ := document.ref.(string)
		if !strings.HasPrefix(address, "dispatch://") {
			t.Errorf("%s: %s, the node %s stands for, holds the ref %s, which is no dispatch:// address",
				read, document.place, place, mustEncode(t, document.ref))
		}
		hold(place, member, older, "address", address)
		hold(place, member, older, "kind", graphstore.KindArtifact)
	}
	t.Logf("GET %s: removed from this build's answer %d \"state\" and %d \"visibility\" field(s) of the nodes of links and linked_from, and %d \"address\" and %d \"kind\" field(s) of members, each where the older build's answer does not hold it; and left %d \"state\", %d \"visibility\", %d \"address\" and %d \"kind\" field(s), each where it does, for the comparison field for field",
		path, removed["state"], removed["visibility"], removed["address"], removed["kind"],
		left["state"], left["visibility"], left["address"], left["kind"])
}

func runDispatchCommand(t *testing.T, binary, databaseURL string, args ...string) (int, string) {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(binary, args...)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_NATS_DISABLED=1",
	}
	sort.Strings(cmd.Env)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run %s %s: %v\n%s", filepath.Base(binary), strings.Join(args, " "), err, out)
	}
	return code, strings.TrimRight(string(out), "\n")
}
