package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueTexts is what a seeded database holds of its issues' embedding texts (issueTextsOf).
type issueTexts struct {
	// stale is how many seeded issues hold no embeddings row, or one whose text or content_hash is
	// not the issue's text, issue_embedding_text(title, issue_embedding_spec(key)), and its hash.
	stale int
	// staleVectors is how many seeded issues' rows hold a vector at a hash that is not their
	// content_hash.
	staleVectors int
	// owed is how many seeded issues embeddings_issue_owed owes their text.
	owed int
	// withSpec is how many seeded issues' text holds more than their title, and embedded how many
	// of their rows hold a vector: a reading where either is 0 holds nothing to the rule.
	withSpec, embedded int
}

// issueTextsOf reads the seeded issues' embeddings rows against the text each issue embeds, with
// the server's own expressions (issue_embedding_text, issue_embedding_spec, and the sha256 hash
// embeddings_enqueue writes), over the plan's issues alone.
func issueTextsOf(t *testing.T, database *store.Store, run *seedRun) issueTexts {
	t.Helper()
	var read issueTexts
	if err := database.Pool.QueryRow(context.Background(), `
		with item as (
			select i.key, i.title, issue_embedding_text(i.title, issue_embedding_spec(i.key)) as text
			from issues i where i.key = any($1::text[])
		)
		select count(*) filter (where e.id is null or e.text_snapshot is distinct from item.text
		                        or e.content_hash is distinct from encode(sha256(convert_to(item.text, 'UTF8')), 'hex')),
		       count(*) filter (where e.embedding is not null and e.embedded_hash is distinct from e.content_hash),
		       (select count(*) from embeddings_issue_owed where issue_key = any($1::text[])),
		       count(*) filter (where item.text <> item.title),
		       count(*) filter (where e.embedding is not null)
		from item left join embeddings e on e.kind = 'issue' and e.id = item.key`, run.seededIssueKeys()).Scan(
		&read.stale, &read.staleVectors, &read.owed, &read.withSpec, &read.embedded); err != nil {
		t.Fatalf("read the seeded issues' embedding texts: %v", err)
	}
	return read
}

// assertIssueRowsHoldTheirText holds a seeded database to issues whose embeddings rows hold their
// title and spec, as the server's queue would write them: every seeded issue's row holds the
// issue's text and its hash, every issue vector the seed wrote is of that hash, and no seeded issue
// is owed its text (embeddings_issue_owed, migration 20261209213003), so a server started on the
// database embeds no seeded issue again. The documents' COPY of their versions (writeDocument)
// writes an issue's text to its row or owes the issue its text, as the schema's spec trigger
// decides, and the settle step writes each text owed (settleOwedIssueTexts).
// Some issues hold a spec and some rows a vector, so the reading holds something to the rule.
func assertIssueRowsHoldTheirText(t *testing.T, database *store.Store, run *seedRun) {
	t.Helper()
	read := issueTextsOf(t, database, run)
	if read.stale != 0 || read.staleVectors != 0 || read.owed != 0 {
		t.Errorf("%d seeded issues' rows do not hold their title and spec, %d hold a vector of another text and %d issues are owed their text, want none",
			read.stale, read.staleVectors, read.owed)
	}
	if read.withSpec == 0 || read.embedded == 0 {
		t.Errorf("%d seeded issues hold a spec and %d issue rows a vector, so the reading holds nothing to the rule", read.withSpec, read.embedded)
	}
	t.Logf("of the seeded issues, %d hold a spec in their text and %d rows a vector", read.withSpec, read.embedded)
}

// assertSettleWritesAnOwedIssuesText holds the settle step (settleOwedWork) to writing an owed
// issue's text, as a version of its spec leaves an issue on a schema that carries
// embeddings_issue_owed. It puts one embedded seeded issue with a spec back where an issue's
// insert and an owing first version leave it (the documents' COPY before 20261211140312, or a
// version beside a held row) - its row at its title alone, with the issue owed its text - and
// reads that issueTextsOf sees it, then runs the step, which must write the issue's title and spec
// back to the row, clear the owed row and pass its own check (checkNoOwedIssueTexts). The row's
// vector, of the issue's title and spec, is current again once the text is back. The database is
// run's own, which the seed's own run of the step settled, so the step's other writes find nothing
// left to write.
func assertSettleWritesAnOwedIssuesText(t *testing.T, run *seedRun) {
	t.Helper()
	ctx := context.Background()
	pool := run.database.Pool
	var key string
	if err := pool.QueryRow(ctx, `
		update embeddings e
		set text_snapshot = i.title, content_hash = encode(sha256(convert_to(i.title, 'UTF8')), 'hex')
		from issues i
		where e.kind = 'issue' and e.id = i.key and e.id = (
			select e2.id from embeddings e2 join issues i2 on i2.key = e2.id
			where e2.kind = 'issue' and e2.embedding is not null and e2.id = any($1::text[])
			  and issue_embedding_text(i2.title, issue_embedding_spec(i2.key)) <> i2.title
			order by e2.id limit 1)
		returning e.id`, run.seededIssueKeys()).Scan(&key); err != nil {
		t.Fatalf("put one embedded issue's row back at its title alone: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into embeddings_issue_owed (issue_key, owed_at) values ($1, now())`, key); err != nil {
		t.Fatalf("owe %s its text: %v", key, err)
	}
	if read := issueTextsOf(t, run.database, run); read.stale != 1 || read.staleVectors != 1 || read.owed != 1 {
		t.Fatalf("with %s's row at its title alone and the issue owed, the reading finds %d stale rows, %d stale vectors and %d owed issues, want 1 each",
			key, read.stale, read.staleVectors, read.owed)
	}

	if err := run.settleOwedWork(ctx); err != nil {
		t.Fatalf("the settle step over an issue owed its text: %v", err)
	}
	if read := issueTextsOf(t, run.database, run); read.stale != 0 || read.staleVectors != 0 || read.owed != 0 {
		t.Errorf("after the settle step %d seeded issues' rows do not hold their text, %d hold a vector of another text and %d are owed, want none (the issue put back was %s)",
			read.stale, read.staleVectors, read.owed, key)
	}
}
