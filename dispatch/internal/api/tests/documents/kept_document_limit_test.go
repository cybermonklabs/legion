//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func (d agentDocument) isOpen() bool {
	return slices.Contains(d.documents.ResidentRooms(), d.artifactID)
}

func (d agentDocument) requireOpen(t *testing.T, name string, want bool, when string) {
	t.Helper()
	if d.isOpen() != want {
		t.Fatalf("document %s is open %s: %t, want %t", name, when, !want, want)
	}
}

func TestAPageTakesThePlaceOfTheKeptDocumentUsedLongestAgo(t *testing.T) {
	t.Parallel()
	const limit = 2 << 20
	const agent = "session-0123456789abcdef"
	idle := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentClock:     clocktest.New(time.Now()),
		DocumentTestHooks: true, BrowserPeers: true, RoomIdleClock: idle, OpenDocumentsLimit: limit,
	})
	documents := deps.Docs.(*docs.Service)
	charged := func() int64 { return documents.RoomFigures().ChargedBytes }
	first := apitest.CreateInteractionIssue(t, handler, "KEEP", "Documents that agents edit", "One place is open.\n").PrimaryArtifactID
	kept := map[string]agentDocument{"A": {handler: handler, database: database, documents: documents, artifactID: first}}
	for _, name := range []string{"B", "C", "D", "E"} {
		document := kept["A"]
		document.artifactID = testserver.CreateProjectDocument(t, handler, "KEEP", name+".md", "One place is open.\n").ID
		kept[name] = document
	}
	testserver.AwaitSettledDocuments(t, database)
	testwait.Eventually(t, "the documents that their creation opened to close", func() bool {
		return documents.CloseUnusedAfter(time.Minute) == nil && len(documents.ResidentRooms()) == 0
	})

	page := apitest.ConnectBrowserPeer(t, documents, kept["D"].artifactID)
	chargeOfD := charged()
	page.Connection().Close()
	testwait.Eventually(t, "document D to close after its page left", func() bool {
		return documents.CloseUnusedAfter(time.Minute) == nil && charged() == 0
	})

	charges := map[string]int64{}
	for index, name := range []string{"A", "B", "C", "A"} {
		before := charged()
		find, with := "One place is open.", "One place holds an agent's edit."
		if index == 3 {
			find, with = "agent's edit", "agent's second edit"
		}
		kept[name].mustEdit(t, agent, find, with)
		testserver.AwaitSettledDocuments(t, database)
		kept[name].requireOpen(t, name, true, "after its agent's edit and the save")
		charges[name] += charged() - before
		idle.Advance(time.Second)
	}
	full := charged()
	t.Logf("the charges of the kept documents are %v, %d together, that of D is %d, and the limit is %d", charges, full, chargeOfD, limit)
	if full > limit || full+chargeOfD <= limit {
		t.Fatalf("the three kept documents take %d of %d bytes and D %d, want no room for D beside the three, or nothing here is tested", full, limit, chargeOfD)
	}
	if figures := documents.RoomFigures(); figures.KeptRooms != 3 {
		t.Fatalf("kept_rooms is %d, want 3", figures.KeptRooms)
	}

	apitest.ConnectBrowserPeer(t, documents, kept["D"].artifactID)
	for name, want := range map[string]bool{"A": true, "B": false, "C": true, "D": true} {
		kept[name].requireOpen(t, name, want, "once a page opened D")
	}
	if after, want := charged(), full-charges["B"]+chargeOfD; after != want {
		t.Errorf("charged_bytes is %d with A, C and D open, want the sum of their charges, %d", after, want)
	}

	apitest.ConnectBrowserPeer(t, documents, kept["A"].artifactID)
	apitest.ConnectBrowserPeer(t, documents, kept["E"].artifactID)
	for name, want := range map[string]bool{"A": true, "C": false, "D": true, "E": true} {
		kept[name].requireOpen(t, name, want, "once a page opened E beside the pages on A and D")
	}

	for name, holds := range map[string]string{
		"A": "One place holds an agent's second edit.", "B": "One place holds an agent's edit.", "C": "One place holds an agent's edit.",
		"D": "One place is open.", "E": "One place is open.",
	} {
		requireReadsWhatIsStored(t, handler, database, kept[name].artifactID, holds)
	}
}

func TestAServerWith200KeptDocumentsStopsInTime(t *testing.T) {
	t.Parallel()
	const documents, rowsEach = 200, 9
	const agent = "session-0123456789abcdef"
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentClock:     clocktest.New(time.Now()),
		DocumentTestHooks: true, RoomIdleClock: clocktest.New(time.Now()), OpenDocumentsLimit: 1 << 40,
	})
	service := deps.Docs.(*docs.Service)
	var text strings.Builder
	for paragraph := 1; text.Len() < 30<<10; paragraph++ {
		fmt.Fprintf(&text, "Paragraph %d holds%s.\n\n", paragraph, strings.Repeat(" words that nobody edits", 80))
	}
	text.WriteString("One place is open.\n")
	template := agentDocument{handler: handler, database: database, documents: service,
		artifactID: apitest.CreateInteractionIssue(t, handler, "KEEP", "Documents that agents edit", text.String()).PrimaryArtifactID}
	for paragraph := 1; paragraph < rowsEach; paragraph++ {
		template.mustEdit(t, agent, fmt.Sprintf("Paragraph %d holds", paragraph), fmt.Sprintf("Paragraph %d was edited and holds", paragraph))
	}
	testserver.AwaitSettledDocuments(t, database)
	if rows := updateRowCounts(t, database, []string{template.artifactID})[template.artifactID]; rows < rowsEach {
		t.Fatalf("the document has %d stored rows, want at least %d, or nothing here is tested", rows, rowsEach)
	}
	written := apitest.StoredDocumentText(t, database, template.artifactID)
	const atOnce = 8
	issues := apitest.CreateListedIssues(t, handler, "COPIES", atOnce)
	ids := append(copiesOf(t, database, template.artifactID, issues, documents-1), template.artifactID)

	started := time.Now()
	edited := func(index int) string { return fmt.Sprintf("Document %d is kept.", index) }
	for from := 0; from < len(ids); from += atOnce {
		var answers []<-chan *httptest.ResponseRecorder
		for index := from; index < min(from+atOnce, len(ids)); index++ {
			document := template
			document.artifactID = ids[index]
			answers = append(answers, document.startEdit(t, agent, "One place is open.", edited(index), nil))
		}
		for index, answer := range answers {
			requireAnswered(t, fmt.Sprintf("the edit of document %d", from+index), answer)
		}
	}
	t.Logf("%d edits took %v", len(ids), time.Since(started))
	started = time.Now()
	testserver.AwaitSettledDocuments(t, database)
	t.Logf("their saves took %v", time.Since(started))
	if figures := service.RoomFigures(); figures.KeptRooms != documents {
		t.Fatalf("kept_rooms is %d, want %d, or nothing here is tested", figures.KeptRooms, documents)
	}
	if _, err := database.Pool.Exec(ctx, `update doc_updates set created_at = created_at - interval '1 hour'`); err != nil {
		t.Fatalf("make the stored rows old: %v", err)
	}
	before := updateRowCounts(t, database, ids)

	limit, cancel := context.WithTimeout(ctx, docs.ShutdownDrainBudget+docs.ShutdownReserve)
	defer cancel()
	started = time.Now()
	err := service.Shutdown(limit)
	took := time.Since(started)
	after := updateRowCounts(t, database, ids)
	folded := 0
	for _, id := range ids {
		if after[id] != before[id] {
			folded++
		}
	}
	t.Logf("the stop took %v and folded the rows of %d of %d documents", took, folded, len(ids))
	if err != nil {
		t.Errorf("stop the server: %v", err)
	}
	if folded != 0 {
		t.Errorf("the stop folded the rows of %d kept documents, want 0", folded)
	}
	for index, id := range ids {
		if stored, want := apitest.StoredDocumentText(t, database, id), strings.Replace(written, "One place is open.", edited(index), 1); stored != want {
			t.Fatalf("document %d is stored as %q, want %q", index, stored, want)
		}
	}
}

func updateRowCounts(t *testing.T, database *store.Store, artifactIDs []string) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select artifact_id::text, count(*) from doc_updates where artifact_id::text = any($1) group by 1`, artifactIDs)
	if err != nil {
		t.Fatalf("count the stored rows: %v", err)
	}
	defer rows.Close()
	counts := make(map[string]int, len(artifactIDs))
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			t.Fatalf("scan a count of stored rows: %v", err)
		}
		counts[id] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the counts of stored rows: %v", err)
	}
	return counts
}

func copiesOf(t *testing.T, database *store.Store, artifactID string, issues []string, copies int) []string {
	t.Helper()
	ids := make([]string, copies)
	for index := range ids {
		if err := database.Pool.QueryRow(context.Background(), `
			with copied as (
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select $3::text, split_part($3::text, '-', 1), $2, $2 || '.md', kind, false, created_by from artifacts where id = $1::uuid
				returning id
			), updates as (
				insert into doc_updates (artifact_id, version, update, content_changed)
				select copied.id, u.version, u.update, u.content_changed from copied, doc_updates u where u.artifact_id = $1::uuid
			), versions as (
				insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
				select copied.id, v.number, v.markdown, v.authors, v.doc_update_version
				from copied, artifact_versions v where v.artifact_id = $1::uuid
				order by v.number desc limit 1
			)
			select id::text from copied
		`, artifactID, fmt.Sprintf("kept-%d", index), issues[index%len(issues)]).Scan(&ids[index]); err != nil {
			t.Fatalf("make copy %d of the document: %v", index, err)
		}
	}
	return ids
}
