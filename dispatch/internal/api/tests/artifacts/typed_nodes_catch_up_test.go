//go:build testhooks

package artifacts_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const catchUpSpec = "The spec opens with prose.\n\n" +
	":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
	":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
	":::ask{#a2 urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n- Postgres: Relational\n- Redis: In memory\n:::\n"

func catchUpMarkdown(key, askID string, later bool) string {
	pointer := func(block string) string { return "dispatch://" + key + "/spec#b-" + block }
	fromAsk := "dispatch://" + key + "/ask/" + askID
	storeShaped, secondReading, secondDecision := "", "", ""
	if later {
		storeShaped = ` shaped="` + pointer("r2") + `"`
		secondReading = "\n:::reading{#g2}\nThe agent reads REST as the transport of the store's clients too.\n:::\n"
		secondDecision = "\n:::decision{#d2 shaped=\"" + pointer("r2") + "\" from_ask=\"" + fromAsk +
			"\" uncertainty=\"low\" uncertainty_reason=\"A store that needs streams would change it.\"}\nPostgres for every service.\n:::\n"
	}
	return "The spec opens with prose.\n\n" +
		":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
		"::::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"" + pointer("r1") + "\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n\n" +
		":::reading{#g3}\nThe agent reads the answer as REST.\n:::\n::::\n\n" +
		":::ask{#a2 urgency=\"med\" multiple=\"false\"" + storeShaped + "}\nWhich store?\n\n- Postgres: Relational\n- Redis: In memory\n:::\n\n" +
		"::::decision{#d1 shaped=\"" + pointer("r1") + "\" from_ask=\"" + fromAsk +
		"\" uncertainty=\"low\" uncertainty_reason=\"A client that needs streaming would change it.\"}\nREST for every service.\n\n" +
		":::reading{#g1}\nThe agent reads REST as the transport of every service.\n:::\n" + secondReading + "::::\n" + secondDecision
}

func uploadAsTheAgent(t *testing.T, handler http.Handler, database *store.Store, issueKey, specID, content string) int {
	t.Helper()
	before := apitest.LatestVersion(t, database, specID).Number
	apitest.RequireAgentWrite(t, "the agent's upload of the spec", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issueKey+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md", "content": content, "precondition": apitest.UploadBase(t, handler, specID),
	}), http.StatusCreated)
	written := apitest.LatestVersion(t, database, specID).Number
	if written != before+1 {
		t.Fatalf("the agent's upload left the spec at version %d, want %d, the one version it writes", written, before+1)
	}
	return written
}

func decisionsFormsOwed(t *testing.T, database *store.Store, artifactID string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from refs_decisions_forms_owed where kind = 'artifact' and id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
		t.Fatalf("read the decisions forms queue's row of %s: %v", artifactID, err)
	}
	return owed
}

func drainDecisionsForms(t *testing.T, database *store.Store, documents *docs.Service, artifactID string) int {
	t.Helper()
	indexed := 0
	testwait.Until(t, "the decisions forms drain to index the spec", func() (int, bool) {
		tick, err := documents.ReconcileRefsForms(context.Background(), refs.RefsDecisionsFormsOwed, refs.Owed{}, apitest.ZeroFormsMemo(documents.ReconcileRefsForms))
		if err != nil {
			t.Fatalf("one pass of the decisions forms drain: %v", err)
		}
		indexed += tick.Documents
		owed := decisionsFormsOwed(t, database, artifactID)
		if owed && !tick.Full && tick.Documents+tick.Gone+tick.LiveAhead+tick.Unindexed == 0 {
			t.Fatalf("a pass of the decisions forms drain left %s owed and counted no document indexed, gone, live ahead or unindexed: its index of the document failed, which the document service logs as a document it could not index", artifactID)
		}
		return indexed, !owed
	})
	return indexed
}

func withoutTheTypedNodePass(t *testing.T, database *store.Store, spec apitest.DecisionDocument, storeAsk, transportAsk string, event int64) {
	t.Helper()
	ctx := context.Background()
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer seed.Rollback(context.Background())
	block, decision, reading := refs.BlockNodeKind, spec.Address("d2"), spec.Address("g2")
	decisionFacts := []string{graphstore.TupleDecidedBy, graphstore.TupleFromAsk, refs.ValueUncertainty, refs.ValueUncertaintyReason}
	ties := []string{graphstore.TupleDecidedBy, graphstore.TupleFromAsk}
	for _, statement := range []struct {
		what, sql string
		args      []any
		rows      int64
	}{
		{"the supertags of d2 and g2", `update graph_nodes set supertag = $1 where kind = $2 and id = any($3::text[])`,
			[]any{refs.BlockSupertag, block, []string{decision, reading}}, 2},
		{"d2's values, decided_by and from_ask", `delete from graph_tuples where from_kind = $1 and from_id = $2 and kind = any($3::text[])`,
			[]any{block, decision, decisionFacts}, 4},
		{"d2's rows of its decided_by and from_ask", `delete from block_refs where artifact_id = $1::uuid and block_id = 'd2' and kind = any($2::text[])`,
			[]any{spec.Id, ties}, 2},
		{"g2's authored_by", `delete from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3`,
			[]any{block, reading, graphstore.TupleAuthoredBy}, 1},
		{"the block_refs row of a2's shaped", `
			update block_refs set node_kind = $1, node_address = $2
			where artifact_id = $3::uuid and block_id = 'a2' and kind = $4 and to_kind = $1 and to_id = $5`,
			[]any{block, spec.Address("a2"), spec.Id, graphstore.TupleShaped, spec.Address("r2")}, 1},
		{"the shaped tuple of a2", `
			update graph_tuples set from_kind = $1, from_id = $2
			where from_kind = $3 and from_id = $4 and kind = $5 and to_kind = $1 and to_id = $6`,
			[]any{block, spec.Address("a2"), graphstore.KindAsk, storeAsk, graphstore.TupleShaped, spec.Address("r2")}, 1},
		{"d1's rows of its decided_by and from_ask", `delete from block_refs where artifact_id = $1::uuid and block_id = 'd1' and kind = any($2::text[])`,
			[]any{spec.Id, ties}, 2},
		{"the retractions of d1's decided_by and from_ask", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, now(), ` + store.TupleWriterSQL("graph_tuples") + `, $4, false from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = any($3::text[]) and asserted`,
			[]any{block, spec.Address("d1"), ties, event}, 2},
		{"g3's part_of under the block a1", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, now(), ` + store.TupleWriterSQL("graph_tuples") + `, $5::bigint, false from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $6 and asserted
			union all
			select from_kind, from_id, kind, $1::text, $7::text, now(), ` + store.TupleWriterSQL("graph_tuples") + `, $5::bigint, true from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $6 and asserted`,
			[]any{block, spec.Address("g3"), graphstore.TuplePartOf, graphstore.KindAsk, event, transportAsk, spec.Address("a1")}, 2},
	} {
		if tag, err := seed.Exec(ctx, statement.sql, statement.args...); err != nil || tag.RowsAffected() != statement.rows {
			t.Fatalf("seed %s as a build without the typed-node pass leaves it: %d rows (%v), want %d", statement.what, tag.RowsAffected(), err, statement.rows)
		}
	}
	if _, err := seed.Exec(ctx, `delete from doc_ask_block_authors where artifact_id = $1::uuid and block_id = any($2::text[])`,
		spec.Id, []string{"d2", "g2"}); err != nil {
		t.Fatalf("drop the recorded authors of d2 and g2: %v", err)
	}
	if _, err := seed.Exec(ctx, `insert into refs_forms_owed (kind, id) values ('artifact', $1::uuid) on conflict do nothing`, spec.Id); err != nil {
		t.Fatalf("owe the spec's forms as that build's version does: %v", err)
	}
	if _, err := seed.Exec(ctx, `delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`, spec.Id); err != nil {
		t.Fatalf("settle the spec's forms as that build's index does: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
}

type catchUpSeed struct {
	handler                http.Handler
	database               *store.Store
	documents              *docs.Service
	issueKey               string
	spec                   apitest.DecisionDocument
	transportAsk, storeAsk string
	written                int
}

func seedTheCatchUp(t *testing.T, firstAuthors string) catchUpSeed {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	seeded := catchUpSeed{handler: handler, database: database, documents: deps.Docs.(*docs.Service)}

	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", catchUpSpec)
	apitest.SettleIssue(t, seeded.documents, issue.Key)
	seeded.issueKey = issue.Key
	seeded.spec = apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	seeded.transportAsk, seeded.storeAsk = apitest.BlockAskID(t, handler, issue.Key, "a1"), apitest.BlockAskID(t, handler, issue.Key, "a2")
	apitest.AnswerDecisionBlock(t, handler, seeded.transportAsk, "bob", []string{"REST"}, "", nil)

	uploadAsTheAgent(t, handler, database, issue.Key, seeded.spec.Id, catchUpMarkdown(issue.Key, seeded.transportAsk, false))
	seeded.written = uploadAsTheAgent(t, handler, database, issue.Key, seeded.spec.Id, catchUpMarkdown(issue.Key, seeded.transportAsk, true))
	event := apitest.VersionEvent(t, database, seeded.spec.Id, seeded.written)
	withoutTheTypedNodePass(t, database, seeded.spec, seeded.storeAsk, seeded.transportAsk, event)
	var stands bool
	if err := database.Pool.QueryRow(context.Background(), `
		select store_version = $2 and version = $2 and store_owed_at is null from document_block_versions where artifact_id = $1
	`, seeded.spec.Id, seeded.written).Scan(&stands); err != nil || !stands || !decisionsFormsOwed(t, database, seeded.spec.Id) {
		t.Fatalf("the spec's block index (%v) does not stand at version %d with no mark and its row of the live queue, as a build without the typed-node pass leaves it: this test proves nothing", err, seeded.written)
	}
	if firstAuthors == "" {
		return seeded
	}
	var first int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from (
			select block_id, min(version) as version from document_block_texts
			where artifact_id = $1::uuid and block_id = any($2::text[])
			group by block_id
		) first
		where first.version = $3
	`, seeded.spec.Id, []string{"d2", "g2"}, seeded.written).Scan(&first); err != nil || first != 2 {
		t.Fatalf("the block index first stated %d of the texts of d2 and g2 at version %d (%v), want both: that version's authors are not the ones the drain reads, and this test proves nothing", first, seeded.written, err)
	}
	if tag, err := database.Pool.Exec(context.Background(), `update artifact_versions set authors = $3::jsonb where artifact_id = $1::uuid and number = $2`,
		seeded.spec.Id, seeded.written, firstAuthors); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the authors of version %d to %s: %d rows (%v), want 1", seeded.written, firstAuthors, tag.RowsAffected(), err)
	}
	return seeded
}

func TestATypedFactABuildWithoutTheTypedNodePassLeftOutIsStatedByTheDrain(t *testing.T) {
	t.Parallel()
	seeded := seedTheCatchUp(t, "")
	database, spec, transportAsk, storeAsk := seeded.database, seeded.spec, seeded.transportAsk, seeded.storeAsk

	indexed := drainDecisionsForms(t, database, seeded.documents, spec.Id)
	decision, reading := spec.Address("d2"), spec.Address("g2")
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, refs.BlockNodeKind, decision); err != nil || !held || node.Type.Supertag() != refs.DecisionSupertag {
		t.Fatalf("the decision block %s that a build without the typed-node pass added is not a decision node after this build's drain: its supertag is %s (held %t, %v); the drain indexed %d document(s)",
			decision, node.Type.Supertag(), held, err, indexed)
	}
	apitest.RequireDecidedByNode(t, database, "d2 after this build's drain", decision, graphstore.KindSession, apitest.DecidingSession)
	apitest.RequireValue(t, database, decision, refs.ValueUncertainty, "low")
	apitest.RequireValue(t, database, decision, refs.ValueUncertaintyReason, "A store that needs streams would change it.")
	if held := apitest.CurrentTies(t, database, decision, graphstore.TupleFromAsk); len(held) != 1 || held[0].ToKind != graphstore.KindAsk || held[0].ToID != transportAsk {
		t.Errorf("after this build's drain d2 states the from_ask %s, want one, to the ask %s", apitest.TuplesText(held), transportAsk)
	}
	apitest.RequireSupertag(t, database, reading, refs.ReadingSupertag)
	if held := apitest.CurrentTies(t, database, reading, graphstore.TupleAuthoredBy); len(held) != 1 || held[0].ToKind != graphstore.KindSession || held[0].ToID != apitest.DecidingSession {
		t.Errorf("after this build's drain g2 states the authored_by %s, want one, to the session %s", apitest.TuplesText(held), apitest.DecidingSession)
	}
	apitest.RequireShapedFrom(t, database, "r2 after this build's drain", spec.Address("r2"),
		refs.BlockNodeKind+":"+decision, graphstore.KindAsk+":"+storeAsk)
	if held := apitest.CurrentTies(t, database, spec.Address("a2"), graphstore.TupleShaped); len(held) != 0 {
		t.Errorf("after this build's drain a2's block node states the shaped %s, want none: the tie is the ask's", apitest.TuplesText(held))
	}
	var nodeKind, nodeAddress string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(node_kind, ''), coalesce(node_address, '') from block_refs
		where artifact_id = $1::uuid and block_id = 'a2' and kind = $2 and to_kind = $3 and to_id = $4
	`, spec.Id, graphstore.TupleShaped, refs.BlockNodeKind, spec.Address("r2")).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the block_refs row of a2's shaped: %v", err)
	}
	if nodeKind != graphstore.KindAsk || nodeAddress != storeAsk {
		t.Errorf("after this build's drain the block_refs row of a2's shaped names the node (%s, %s), want the ask's node (%s, %s)", nodeKind, nodeAddress, graphstore.KindAsk, storeAsk)
	}
	apitest.RequireDecidedByNode(t, database, "d1 after this build's drain", spec.Address("d1"), graphstore.KindSession, apitest.DecidingSession)
	if held := apitest.CurrentTies(t, database, spec.Address("d1"), graphstore.TupleFromAsk); len(held) != 1 || held[0].ToID != transportAsk {
		t.Errorf("after this build's drain d1 states the from_ask %s, want one, to the ask %s", apitest.TuplesText(held), transportAsk)
	}
	if held := apitest.CurrentTies(t, database, spec.Address("g3"), graphstore.TuplePartOf); len(held) != 1 || held[0].ToKind != graphstore.KindAsk || held[0].ToID != transportAsk {
		t.Errorf("after this build's drain g3 states the part_of %s, want one, to the ask %s whose answer it reads", apitest.TuplesText(held), transportAsk)
	}
}

func TestTheDrainNamesNoAuthorOfABlockByAFirstVersionNoSessionWroteAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, authors string }{
		{"authors that are the JSON null", `null`},
		{"a version alice wrote alone", `[{"kind":"user","id":"alice"}]`},
		{"a version two sessions wrote", `[{"kind":"session","id":"ses_first_a"},{"kind":"session","id":"ses_first_b"}]`},
		{"a version that names no author", `[]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seeded := seedTheCatchUp(t, row.authors)
			database, spec := seeded.database, seeded.spec

			if indexed := drainDecisionsForms(t, database, seeded.documents, spec.Id); indexed != 1 {
				t.Errorf("the drain's passes indexed %d document(s), want the spec once", indexed)
			}
			decision, reading := spec.Address("d2"), spec.Address("g2")
			apitest.RequireSupertag(t, database, decision, refs.DecisionSupertag)
			apitest.RequireSupertag(t, database, reading, refs.ReadingSupertag)
			if held := apitest.CurrentTies(t, database, decision, graphstore.TupleDecidedBy); len(held) != 0 {
				t.Errorf("after this build's drain d2 states the decided_by %s, want none: version %d, which first holds it, records the authors %s, which name no session as its one writer", apitest.TuplesText(held), seeded.written, row.authors)
			}
			if held := apitest.CurrentTies(t, database, reading, graphstore.TupleAuthoredBy); len(held) != 0 {
				t.Errorf("after this build's drain g2 states the authored_by %s, want none: version %d, which first holds it, records the authors %s, which name no session as its one writer", apitest.TuplesText(held), seeded.written, row.authors)
			}
			var entry *issues.DecisionEntryForTest
			view := testserver.ReadIssueDecisions(t, seeded.handler, seeded.issueKey)
			for index := range view.Entries {
				if held := &view.Entries[index]; held.Document != nil && held.Document.BlockID == "d2" {
					entry = held
				}
			}
			if entry == nil {
				t.Fatalf("the Decisions read of %s holds no entry of d2: %#v", seeded.issueKey, view.Entries)
			}
			if !entry.WaitingReview || entry.DecidedBy != nil {
				t.Errorf("the Decisions read answers d2 waiting for review %t, decided by %+v; want it waiting for a person's review, decided by nobody", entry.WaitingReview, entry.DecidedBy)
			}
		})
	}
}

func TestTheDrainNamesTheSessionThatWroteTheFirstVersionHoldingTheBlock(t *testing.T) {
	t.Parallel()
	const firstWriter = "ses_first_writer"
	seeded := seedTheCatchUp(t, "")
	database, spec := seeded.database, seeded.spec
	ctx := context.Background()
	first := seeded.written - 1
	if tag, err := database.Pool.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text)
		select artifact_id, block_id, $3, text from document_block_texts
		where artifact_id = $1::uuid and block_id = any($2::text[]) and version = $4
	`, spec.Id, []string{"d2", "g2"}, first, seeded.written); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("copy the texts of d2 and g2 at version %d to version %d: %d rows (%v), want 2", seeded.written, first, tag.RowsAffected(), err)
	}
	if tag, err := database.Pool.Exec(ctx, `update artifact_versions set authors = $3::jsonb where artifact_id = $1::uuid and number = $2`,
		spec.Id, first, `[{"kind":"session","id":"`+firstWriter+`"}]`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the authors of version %d to the session %s: %d rows (%v), want 1", first, firstWriter, tag.RowsAffected(), err)
	}
	var earliest, latest int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where held.first = $3), count(*) filter (where held.latest = $4)
		from (
			select block_id, min(version) as first, max(version) as latest from document_block_texts
			where artifact_id = $1::uuid and block_id = any($2::text[])
			group by block_id
		) held
	`, spec.Id, []string{"d2", "g2"}, first, seeded.written).Scan(&earliest, &latest); err != nil || earliest != 2 || latest != 2 {
		t.Fatalf("the block index first states %d of the texts of d2 and g2 at version %d and last states %d of them at version %d (%v), want both at each: the first version that holds them is not told from the latest, and this test proves nothing",
			earliest, first, latest, seeded.written, err)
	}

	if indexed := drainDecisionsForms(t, database, seeded.documents, spec.Id); indexed != 1 {
		t.Errorf("the drain's passes indexed %d document(s), want the spec once", indexed)
	}
	for _, block := range []struct{ id, kind string }{{"d2", graphstore.TupleDecidedBy}, {"g2", graphstore.TupleAuthoredBy}} {
		if held := apitest.CurrentTies(t, database, spec.Address(block.id), block.kind); len(held) != 1 || held[0].ToKind != graphstore.KindSession || held[0].ToID != firstWriter {
			t.Errorf("after this build's drain %s states the %s %s, want one, to the session %s, the one writer of version %d, the first that holds it, not the session %s, which wrote version %d, the latest",
				block.id, block.kind, apitest.TuplesText(held), firstWriter, first, apitest.DecidingSession, seeded.written)
		}
	}
}
