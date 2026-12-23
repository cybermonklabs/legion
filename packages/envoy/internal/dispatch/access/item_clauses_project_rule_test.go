package access

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// projectRowAuthors names, for each project of the seed, the person who writes its rows: one who
// does not see that project (seededCallers), so a clause that let a row's author or a party of its
// node read the row passes a viewer the project rule refuses.
var projectRowAuthors = map[string]string{"PUB": bob, "PRIV": alice, "OTHER": carol}

// TestEachItemClausePassesAProjectRowByItsProjectAlone holds IssueProjectClause, ItemOwnerClause,
// OwnedRowClause, DocumentClause and MessageClause to the project rule (ProjectClause) over every
// row of a project, for every seeded viewer and the server. Each meaning graph holds every copy of
// its kind in its project, and a reader walks the graphs of each project it may read, so a row of a
// project that only some of its readers could read would be one the others reach through the walk.
//
// Every row is written by a person who does not see its project (projectRowAuthors), and the
// issue's, the document's and the message's nodes are reserved for that author and name that
// author as their one party: a clause that tests a row by its author, its node's visibility or its
// parties beside its project answers some viewer otherwise than the project rule, and the test
// names that clause. OwnedRowClause takes the owner's project and file as expressions, so it is
// read over each project with no file and with the file of a session.
func TestEachItemClausePassesAProjectRowByItsProjectAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"bob@other.example"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'One', '{"kind":"user","id":"alice@example.com"}', 'U'),
			('OTHER-1', 'OTHER', 1, 'One', '{"kind":"user","id":"carol@example.com"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select key, project_key, 'spec', 'spec.md', 'doc', created_by from issues;
		insert into artifacts (project_key, slug, name, kind, created_by)
			select project_key, 'notes', 'notes.md', 'doc', created_by from issues;
		insert into comments (issue_key, author, body) select key, created_by, 'On the issue' from issues;
		insert into comments (artifact_id, author, body) select id, created_by, 'On the document' from artifacts;
		insert into asks (issue_key, author, question) select key, created_by, 'On the issue?' from issues;
		insert into asks (artifact_id, author, question) select id, created_by, 'On the document?' from artifacts;
		insert into messages (issue_key, author, body) select key, created_by, 'On the issue' from issues;
	`); err != nil {
		t.Fatalf("seed the rows of each project: %v", err)
	}
	reserveProjectRowNodes(ctx, t, database)

	// Each read answers, for every row a clause is bound over, a label, the clause, and the project
	// the row is in.
	reads := []struct {
		clause, sql string
		rows        int
	}{
		{"IssueProjectClause", `select 'issue ' || i.key, ` + IssueProjectClause("i.key", "$1") + `, i.project_key from issues i`, 3},
		{"ItemOwnerClause", `
			select item.what || ' on ' || coalesce(item.issue_key, owner_document.ref_key),
				` + ItemOwnerClause("item.issue_key", "item.artifact_id", "$1") + `,
				coalesce(owner_issue.project_key, owner_document.project_key)
			from (select 'comment' as what, issue_key, artifact_id from comments
				union all select 'ask', issue_key, artifact_id from asks) item
			left join issues owner_issue on owner_issue.key = item.issue_key
			left join artifacts owner_document on owner_document.id = item.artifact_id`, 18},
		{"OwnedRowClause", `
			select 'a row of ' || owned.project_key || coalesce(' on the file of ' || owned.session_id, ''),
				` + OwnedRowClause("owned.project_key", "owned.session_id", "$1") + `, owned.project_key
			from (values ('PUB', null), ('PUB', 'ses_bob'), ('PRIV', null), ('PRIV', 'ses_alice'),
				('OTHER', null), ('OTHER', 'ses_carol')) owned (project_key, session_id)`, 6},
		{"DocumentClause", `select 'document ' || a.ref_key, ` + DocumentClause("a", "$1") + `, a.project_key from artifacts a`, 6},
		{"MessageClause", `
			select 'message on ' || m.issue_key, ` + MessageClause("m", "$1") + `, owner.project_key
			from messages m join issues owner on owner.key = m.issue_key`, 3},
	}

	viewers := map[string]model.Viewer{"the server": *model.ServerViewer}
	for _, caller := range seededCallers() {
		viewers[caller.name] = caller.want
	}
	// ruled records, for each row a clause is read over, which answers the project rule gave across
	// the viewers: a row every viewer reads, or none does, cannot tell the project rule from another.
	ruled := map[string]map[bool]bool{}
	for viewerName, viewer := range viewers {
		for _, read := range reads {
			readClause := func() {
				rows, err := database.Pool.Query(ctx, `select read.label, read.passes, `+ProjectClause("read.project", "$1")+`
					from (`+read.sql+`) read (label, passes, project)`, viewerArg(t, viewer))
				if err != nil {
					t.Fatalf("%s for %s: %v", read.clause, viewerName, err)
				}
				defer rows.Close()
				count := 0
				for rows.Next() {
					var label string
					var passes, rule bool
					if err := rows.Scan(&label, &passes, &rule); err != nil {
						t.Fatalf("%s for %s: scan: %v", read.clause, viewerName, err)
					}
					count++
					if passes != rule {
						t.Errorf("%s answers %s %t over the %s, where the project rule answers %t: it tests a row of a project by more than its project",
							read.clause, viewerName, passes, label, rule)
					}
					row := read.clause + " over the " + label
					if ruled[row] == nil {
						ruled[row] = map[bool]bool{}
					}
					ruled[row][rule] = true
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("%s for %s: %v", read.clause, viewerName, err)
				}
				if count != read.rows {
					t.Fatalf("%s for %s read %d rows, want %d: the seed's rows were not all read", read.clause, viewerName, count, read.rows)
				}
			}
			readClause()
		}
	}
	for row, answers := range ruled {
		if !answers[true] || !answers[false] {
			t.Errorf("%s: the project rule answers every viewer %t, so the comparison tells it from no other rule", row, answers[true])
		}
	}
}

// reserveProjectRowNodes writes the node of each seeded issue, document and message reserved for
// the row's author, with that author as its one party, straight into the store
// (graphseedtest.SeedAuthorOnly): no writer of the store takes a node of these kinds reserved for
// its author, and the test means to see whether a clause reads the node at all.
func reserveProjectRowNodes(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select 'issue', key, project_key from issues
		union all select 'artifact', ref_key, project_key from artifacts
		union all select 'message', m.id::text, i.project_key from messages m join issues i on i.key = m.issue_key`)
	if err != nil {
		t.Fatalf("read the seeded rows' addresses: %v", err)
	}
	defer rows.Close()
	at := time.Now()
	var nodes []graphstore.Node
	for rows.Next() {
		var kind, id, project string
		if err := rows.Scan(&kind, &id, &project); err != nil {
			t.Fatalf("scan a seeded row's address: %v", err)
		}
		author := projectRowAuthors[project]
		who := model.Actor{Kind: "user", ID: author}
		var node graphstore.Node
		switch kind {
		case graphstore.KindIssue:
			node = graphstore.IssueNode(id, project, who, at)
		case graphstore.KindArtifact:
			node = graphstore.ArtifactNode(id, project, "", who, at)
		case graphstore.KindMessage:
			node = graphstore.MessageNode(id, project, nil, who, at)
		}
		node.Parties = []string{graphstore.PartyPerson(author)}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded rows' addresses: %v", err)
	}
	committed(t, database, func(tx pgx.Tx) error { return graphseedtest.SeedAuthorOnly(ctx, tx, nodes...) })
}
