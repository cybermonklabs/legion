package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// versionKeyIndex is artifact_versions' unique (artifact_id, number) index.
const versionKeyIndex = "artifact_versions_artifact_id_number_key"

// Both reads of an ask a transition makes, readAskForTransition's (an edit, a rewrite, an
// asked-of change) and readTransitionAsk's (an answer, a resolution, a decline), read whether the
// block's document reads math (askForTransitionSelect) by one probe of artifact_versions' unique
// (artifact_id, number) key, keyed by the block's document, read under a Limit that stops it at
// the document's newest version, and run for a block ask alone: an ask on no block reads no
// version. 400 documents hold 10 to 40 versions each, 10,000 in all, every one stamped as main's
// renderer stamps it but two: the newest of one block ask's document, stamped in the math grammar,
// and an older version of the other's, whose newest is stamped in the base grammar; 2,000 other
// block asks stand on those documents. Each read's own statement, as the read sent it, is
// explained with its values and as the generic plan a prepared statement settles on, under the
// planner's own settings. Two copies of the math ask's statement, one keying artifact_versions
// through an expression and one ordering the document's versions by a column the key does not
// hold, are the controls the check must fail.
func TestTheAskTransitionReadProbesOneVersionOfABlockAsksDocumentAlone(t *testing.T) {
	t.Parallel()
	_, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := t.Context()
	fixture := seedAskTransitionPlanFixture(t, database)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection for the generic plans: %v", err)
	}
	defer connection.Release()

	reads := []struct {
		name string
		read func(tx pgx.Tx, id string) (model.Ask, error)
	}{
		{"readAskForTransition", func(tx pgx.Tx, id string) (model.Ask, error) {
			ask, _, _, err := served.readAskForTransition(ctx, tx, id)
			return ask, err
		}},
		{"readTransitionAsk", func(tx pgx.Tx, id string) (model.Ask, error) {
			documentCtx, ledger := deps.Docs.Join(ctx, tx)
			defer ledger.Discard()
			ask, _, _, err := readTransitionAsk(documentCtx, tx, ledger, id)
			return ask, err
		}},
	}
	asks := []struct {
		name      string
		id        string
		readsMath *bool
		probes    float64
	}{
		{"the block ask on a document whose newest version reads math", fixture.mathAsk, new(true), 1},
		{"the block ask on a document whose newest version reads no math", fixture.baseAsk, new(false), 1},
		{"the ask on no block", fixture.plainAsk, nil, 0},
	}
	var mathStatement sentStatement
	for readIndex, read := range reads {
		for askIndex, ask := range asks {
			subject := read.name + " of " + ask.name
			statement := sentAskTransitionRead(t, database, subject, ask.id, ask.readsMath, read.read)
			if askIndex == 0 && readIndex == 0 {
				mathStatement = statement
			}
			custom := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.sql, nil, statement.args...)
			explaintest.LogPlan(t, subject+", with its values", custom)
			requireKeyedStampProbes(t, subject+", with its values", custom, ask.probes)
			generic := explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("ask_transition_read_%d_%d", readIndex, askIndex),
				statement.sql, []string{"uuid"}, []string{store.QuoteLiteral(ask.id)})
			explaintest.LogPlan(t, subject+", generic", generic)
			requireKeyedStampProbes(t, subject+", generic", generic, ask.probes)
		}
	}

	for _, control := range []struct{ name, from, to string }{
		{"artifact_versions keyed through an expression", "v.artifact_id = ba.id", "v.artifact_id::text = ba.id::text"},
		{"the newest version found by a column the key does not hold", "order by v.number desc limit 1", "order by v.created_at desc limit 1"},
	} {
		if count := strings.Count(mathStatement.sql, control.from); count != 1 {
			t.Fatalf("the transition read's statement holds %q %d times, want once, so the control with %s can replace it:\n%s",
				control.from, count, control.name, mathStatement.sql)
		}
		subject := "a copy of the math block ask's read with " + control.name
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, strings.Replace(mathStatement.sql, control.from, control.to, 1), nil, mathStatement.args...)
		explaintest.RequireControlFails(t, subject, "a control", "one probe of the newest version from a read of many versions", plan,
			func(t testing.TB) { requireKeyedStampProbes(t, subject, plan, 1) })
	}
}

// askTransitionPlanFixture is the asks TestTheAskTransitionReadProbesOneVersionOfABlockAsksDocumentAlone
// reads: a block ask on document 1, whose newest version reads math, one on document 2, whose
// newest version reads no math though its version 3 does, and an ask on no block.
type askTransitionPlanFixture struct {
	mathAsk, baseAsk, plainAsk string
}

// seedAskTransitionPlanFixture writes project PLAN's 400 documents, document n holding versions 1
// to 10 + n mod 31, each stamped as main's renderer stamps it (pmdoc.RendererVersion) but the
// newest of document 1 and version 3 of document 2, stamped in the math grammar, issue PLAN-1's
// asks of askTransitionPlanFixture with their opened events and 2,000 other block asks on its
// documents, and the statistics of what it wrote. The documents, their versions and the other
// asks are written with their user triggers off, as refs' loadFixture writes its fixtures: those
// triggers queue each row's block index, search, graph and reference work, which the reads under
// test never read and the server's background work would then run. One of them writes a
// document's ref_key, so each document's is written here.
func seedAskTransitionPlanFixture(t *testing.T, database *store.Store) askTransitionPlanFixture {
	t.Helper()
	ctx := t.Context()
	fixture := askTransitionPlanFixture{mathAsk: uuid.NewString(), baseAsk: uuid.NewString(), plainAsk: uuid.NewString()}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"the project", `insert into projects (key, name, default_assignee) values ('PLAN', 'PLAN project', 'alice')`, nil},
		{"the issue", `insert into issues (key, project_key, number, title, created_by, rank)
			values ('PLAN-1', 'PLAN', 1, 'Ask transition plans', '{"kind":"user","id":"alice"}', 'U')`, nil},
		{"the documents' triggers off", `alter table artifacts disable trigger user`, nil},
		{"the versions' triggers off", `alter table artifact_versions disable trigger user`, nil},
		{"the documents", `
			insert into artifacts (id, project_key, slug, name, kind, created_by, ref_key)
			select md5('ask plan document ' || n)::uuid, 'PLAN', 'document-' || n, 'Document ' || n, 'doc',
			       '{"kind":"user","id":"alice"}', 'PLAN/document-' || n
			from generate_series(1, 400) n`, nil},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version)
			select md5('ask plan document ' || n)::uuid, v, 'Version ' || v || ' of document ' || n || '. ' || repeat('Its words. ', 20),
			       '[]', $1::int
			from generate_series(1, 400) n cross join lateral generate_series(1, 10 + n % 31) v`, []any{pmdoc.RendererVersion}},
		{"the math stamps", `
			update artifact_versions v set renderer_version = $1::int
			from artifacts d
			where d.id = v.artifact_id and ((d.slug = 'document-1' and v.number = 11) or (d.slug = 'document-2' and v.number = 3))`,
			[]any{pmdoc.MathRendererVersion}},
		{"the asks' triggers off", `alter table asks disable trigger user`, nil},
		{"the other block asks", `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			select 'PLAN-1', '{"kind":"user","id":"alice"}', 'Question ' || n || '?', md5('ask plan document ' || (n % 400 + 1))::uuid, 'other-' || n
			from generate_series(1, 2000) n`, nil},
		{"the asks' triggers on", `alter table asks enable trigger user`, nil},
		{"the documents' triggers on", `alter table artifacts enable trigger user`, nil},
		{"the versions' triggers on", `alter table artifact_versions enable trigger user`, nil},
		{"the block asks", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			select a.id, 'PLAN-1', '{"kind":"user","id":"alice"}', a.question, d.id, 'q1'
			from (values ($1::uuid, 'document-1', 'Which formula holds?'), ($2::uuid, 'document-2', 'Which way?')) a(id, slug, question)
			join artifacts d on d.project_key = 'PLAN' and d.slug = a.slug`, []any{fixture.mathAsk, fixture.baseAsk}},
		{"the ask on no block", `
			insert into asks (id, issue_key, author, question) values ($1::uuid, 'PLAN-1', '{"kind":"user","id":"alice"}', 'Which plain way?')`,
			[]any{fixture.plainAsk}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("seed %s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	for _, ask := range []string{fixture.mathAsk, fixture.baseAsk, fixture.plainAsk} {
		seedAskOpenedEvent(t, database, "PLAN-1", ask)
	}
	seedExec(t, database, "the statistics", `analyze artifacts, artifact_versions, asks`)
	return fixture
}

// sentAskTransitionRead runs read of the ask id in a transaction it rolls back, holds the ask it
// reads to whether its block's document reads math (readsMath, nil for an ask on no block), and
// answers the statement of askForTransitionSelect that read sent, as it sent it.
func sentAskTransitionRead(t *testing.T, database *store.Store, subject, id string, readsMath *bool,
	read func(tx pgx.Tx, id string) (model.Ask, error)) sentStatement {
	t.Helper()
	ctx := t.Context()
	begun, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", subject, err)
	}
	defer func() { _ = begun.Rollback(context.WithoutCancel(ctx)) }()
	tx := &argumentRecordingTx{Tx: begun}
	ask, err := read(tx, id)
	if err != nil {
		t.Fatalf("%s: %v", subject, err)
	}
	switch {
	case (ask.BlockReadsMath == nil) != (readsMath == nil):
		t.Errorf("%s answers a block document's stamp %v, want %v", subject, ask.BlockReadsMath, readsMath)
	case readsMath != nil && *ask.BlockReadsMath != *readsMath:
		t.Errorf("%s answers that the block's document reads math %t, want %t", subject, *ask.BlockReadsMath, *readsMath)
	}
	var sent []sentStatement
	for _, statement := range tx.sent {
		if strings.HasPrefix(statement.sql, askForTransitionSelect) && strings.HasSuffix(statement.sql, askForTransitionFrom) {
			sent = append(sent, statement)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("%s sent %d statements of askForTransitionSelect, want one", subject, len(sent))
	}
	return sent[0]
}

// argumentRecordingTx is a transaction that keeps each statement sent through it, alone or in a
// batch, with its arguments.
type argumentRecordingTx struct {
	pgx.Tx
	sent []sentStatement
}

func (r *argumentRecordingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.sent = append(r.sent, sentStatement{sql: sql, args: args})
	return r.Tx.Query(ctx, sql, args...)
}

func (r *argumentRecordingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.sent = append(r.sent, sentStatement{sql: sql, args: args})
	return r.Tx.QueryRow(ctx, sql, args...)
}

func (r *argumentRecordingTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, queued := range b.QueuedQueries {
		r.sent = append(r.sent, sentStatement{sql: queued.SQL, args: queued.Arguments})
	}
	return r.Tx.SendBatch(ctx, b)
}

// requireKeyedStampProbes fails t unless plan, an analyzed plan of a transition read, reads
// artifact_versions only by an index scan of versionKeyIndex keyed by the ask's block document
// (ba.id), directly under a Limit, reading one row a probe at most, and probes it probes times in
// all.
func requireKeyedStampProbes(t testing.TB, subject string, plan json.RawMessage, probes float64) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	ran := 0.0
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation != "artifact_versions" {
			continue
		}
		node := read.Node
		ran += node.Loops
		switch {
		case (node.Type != "Index Scan" && node.Type != "Index Only Scan") || node.Index != versionKeyIndex:
			t.Errorf("%s reads artifact_versions by %s, not by an index scan of %s:\n%s", subject, node, versionKeyIndex, explaintest.Outline(t, plan))
		case !strings.Contains(node.IndexCond, "artifact_id = ba.id"):
			t.Errorf("%s reads artifact_versions by %s with index condition %q, not keyed by the ask's block document:\n%s",
				subject, node, node.IndexCond, explaintest.Outline(t, plan))
		case node.Parent < 0 || nodes[node.Parent].Type != "Limit":
			t.Errorf("%s reads artifact_versions by %s with no Limit directly above it to stop it at the newest version:\n%s",
				subject, node, explaintest.Outline(t, plan))
		case read.RowsRead > node.Loops:
			t.Errorf("%s reads %.0f rows of artifact_versions in %.0f probes; want one a probe at most:\n%s",
				subject, read.RowsRead, node.Loops, explaintest.Outline(t, plan))
		}
	}
	if ran != probes {
		t.Errorf("%s probes artifact_versions %.0f times; want %.0f:\n%s", subject, ran, probes, explaintest.Outline(t, plan))
	}
}
