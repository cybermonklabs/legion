package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func askBlockRing(n int) string {
	var markdown strings.Builder
	markdown.WriteString("# A ring of questions\n\nEach question's first option cites the next one.\n")
	for block := 1; block <= n; block++ {
		fmt.Fprintf(&markdown, "\n:::ask{#q%d urgency=\"med\" multiple=\"false\"}\nWhich way does block q%d go?\n\n- Follow #q%d\n- Hold\n:::\n",
			block, block, block%n+1)
	}
	markdown.WriteString("\nThe paragraph after them cites #q1 as well.\n")
	return markdown.String()
}

func askBlockCitations(t *testing.T, database *store.Store, document string, asks []string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select a.id,
		       (select count(*) from refs r where r.from_kind = 'artifact' and r.from_id = $1 and r.to_kind = 'ask' and r.to_id = a.id),
		       (select count(*) from block_refs b where b.artifact_id = $1::uuid and b.to_kind = 'ask' and b.to_id = a.id),
		       (select count(*) from backlink_marks m where m.target_kind = 'ask' and m.target_id = a.id),
		       coalesce((select c.count::text from backlink_counts c where c.target_kind = 'ask' and c.target_id = a.id), 'none')
		from unnest($2::text[]) a (id)`, document, asks)
	if err != nil {
		t.Fatalf("read what cites the document's asks: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var ask, stored string
		var refRows, blockRows, marks int
		if err := rows.Scan(&ask, &refRows, &blockRows, &marks, &stored); err != nil {
			t.Fatalf("scan what cites ask: %v", err)
		}
		lines = append(lines, fmt.Sprintf("ask %s: %d refs rows and %d block_refs rows of the document cite it, %d marks, stored count %s",
			ask, refRows, blockRows, marks, stored))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what cites the document's asks: %v", err)
	}
	return strings.Join(lines, "\n\t")
}

// A document whose question blocks cite one another by `#id`, and whose last paragraph cites the
// first question too, is indexed before its settlement opens their asks, so that index resolves
// none of those `#id`s. The read of the document's asks the issue page makes once the asks are
// listed counts each citation all the same, one for each block that writes it: the count it
// answers is the one it answers after the block index has drained the settlement's scope and the
// kept counts' worker has counted every ask, both before and after that worker first stores the
// asks' counts.
func TestADocumentsAsksReadCountsTheQuestionReferencesBetweenItsBlocksOnceTheyOpen(t *testing.T) {
	t.Parallel()
	handler, database, documentService := blockAskHandlerWithDocuments(t)
	const blocks = 3
	issue := createInteractionIssue(t, handler, "TEST", "A ring of questions", askBlockRing(blocks))
	waitForOpenQuestions(t, handler, issue.Key, blocks)
	asks := make([]string, blocks)
	for index := range asks {
		asks[index] = blockAskID(t, handler, issue.Key, fmt.Sprintf("q%d", index+1))
	}
	target := "/api/v1/issues/" + issue.Key + "/asks?state=all&document=" + issue.PrimaryArtifactID + "&include_issue_open=1"
	read := func() map[string][]int {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return listedCounts(t, response.Body.Bytes(), asks)
	}
	live := func() map[string]int {
		t.Helper()
		counted, err := refs.BacklinkCounts(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, "ask", asks, refs.AskBacklinkExclusions)
		if err != nil {
			t.Fatalf("count the asks' backlinks: %v", err)
		}
		return counted
	}

	opened, openedLive, openedCitations := read(), live(), askBlockCitations(t, database, issue.PrimaryArtifactID, asks)
	askCountFill(t, database)
	stored, storedCitations := read(), askBlockCitations(t, database, issue.PrimaryArtifactID, asks)
	drainBlockIndexes(t, database, documentService)
	askCountFill(t, database)
	settled, settledCitations := read(), askBlockCitations(t, database, issue.PrimaryArtifactID, asks)

	for index, ask := range asks {
		want, citing := 1, fmt.Sprintf("q%d's first option cites it", (index+blocks-1)%blocks+1)
		if index == 0 {
			want, citing = 2, citing+", and so does the last paragraph"
		}
		if counts := settled[ask]; len(counts) != 1 || counts[0] != want {
			t.Fatalf("after the block index drained and the worker counted, the read counts block q%d's ask %s %v, want [%d]: %s\n\t%s",
				index+1, ask, counts, want, citing, settledCitations)
		}
	}
	for index, ask := range asks {
		want := settled[ask]
		if counts := opened[ask]; len(counts) != 1 || counts[0] != want[0] {
			t.Errorf("once the asks opened, the read counts block q%d's ask %s %v where the live statement counts %d, and %v once the block index drained:\n\t%s",
				index+1, ask, counts, openedLive[ask], want, openedCitations)
		}
		if counts := stored[ask]; len(counts) != 1 || counts[0] != want[0] {
			t.Errorf("once the worker first counted the asks, the read counts block q%d's ask %s %v, and %v once the block index drained:\n\t%s",
				index+1, ask, counts, want, storedCitations)
		}
	}
}
