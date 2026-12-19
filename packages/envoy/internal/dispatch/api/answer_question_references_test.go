package api

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An answer reads its ask's question again with the whole grammar, so a bare key the question
// named before its issue existed is the question's edge to that issue once the issue exists and
// the ask is answered: the issue's creation writes nothing of the ask, and the answer's
// resolution of the question finds the issue.
func TestAnAnswerLinksTheIssueItsQuestionNamedBeforeTheIssueExisted(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "OPS")
	source := createReferenceAPIIssue(t, handler, "OPS")
	ask := createPartAsk(t, handler, source.Key, "Does CORE-1 ship first?", map[string]string{"label": "Yes"})
	if links := askRefs(t, database, ask.ID); len(links) != 0 {
		t.Fatalf("the links of the ask naming CORE-1 before it exists = %#v, want none", links)
	}
	if target := createReferenceAPIIssue(t, handler, "CORE"); target.Key != "CORE-1" {
		t.Fatalf("the created issue is %s, want CORE-1, the key the question names", target.Key)
	}
	if links := askRefs(t, database, ask.ID); len(links) != 0 {
		t.Fatalf("the links of the ask once CORE-1 exists = %#v, want none before the ask is written again", links)
	}
	answerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	if links := askRefs(t, database, ask.ID); !slices.Equal(links, []string{"issue CORE-1"}) {
		t.Fatalf("the links of the answered ask = %#v, want its question's edge to CORE-1", links)
	}
}

// An answer that leaves its ask's question citing what it cited leaves the question's references
// as they stood, each row whole, and settles every row the ask owes a reference queue: the whole
// grammar's, the forms queue, and the three a delete from that one relays into, the Decisions
// page's two and the store forms'. Each row is written before the answer as a build before this
// one, or a migration's seed, leaves it, and the answer owes the forms queue the ask again itself
// (the asks trigger on its answer).
func TestAnAnswerKeepsAnUnchangedQuestionsReferencesAndSettlesItsQueues(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "OPS")
	source := createReferenceAPIIssue(t, handler, "OPS")
	target := createReferenceAPIIssue(t, handler, "CORE")
	for _, tc := range []struct {
		name, question string
		links          []string
	}{
		{name: "a question naming nothing", question: "Which day do we ship?", links: []string{}},
		{name: "a question naming an issue", question: "Does dispatch://" + target.Key + " ship first?", links: []string{"issue " + target.Key}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := createPartAsk(t, handler, source.Key, tc.question, map[string]string{"label": "Monday"})
			if links := askRefs(t, database, ask.ID); !slices.Equal(links, tc.links) {
				t.Fatalf("the links of the asked question = %#v, want %#v", links, tc.links)
			}
			before := askRefRows(t, database, ask.ID)
			oweAskEveryReferenceQueue(t, database, ask.ID)
			answerPartAsk(t, handler, ask, "alice", []string{"Monday"}, "")
			if after := askRefRows(t, database, ask.ID); !slices.Equal(after, before) {
				t.Fatalf("the answered ask's references = %#v, want them as they stood before the answer, %#v", after, before)
			}
			if owed := askOwedQueues(t, database, ask.ID); len(owed) != 0 {
				t.Fatalf("the answered ask is still owed by %v, want by none", owed)
			}
		})
	}
}

// askReferenceQueues is every queue that owes a source an index of its references: the whole
// grammar's, the forms queue, the four a delete from the forms queue relays into, and the two
// bootstrap queues.
var askReferenceQueues = []string{
	refs.RefsGrammarOwed.Table(), refs.RefsFormsOwed.Table(), refs.RefsStoreFormsOwed.Table(),
	refs.RefsResultFormsOwed.Table(), refs.RefsOneSourceOwed.Table(), refs.RefsOneSourceSeedOwed.Table(),
	refs.RefsDecisionsFormsOwed.Table(), refs.RefsDecisionsFormsSeedOwed.Table(),
}

// askRefRows is every refs row of the ask, each whole as Postgres spells the row.
func askRefRows(t *testing.T, database *store.Store, askID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select r::text from refs r where r.from_kind = 'ask' and r.from_id = $1 order by r.to_kind, r.to_id
	`, askID)
	if err != nil {
		t.Fatalf("read the refs rows of ask %s: %v", askID, err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the refs rows of ask %s: %v", askID, err)
	}
	return written
}

// oweAskEveryReferenceQueue writes the ask's row of each reference queue (askReferenceQueues).
func oweAskEveryReferenceQueue(t *testing.T, database *store.Store, askID string) {
	t.Helper()
	for _, queue := range askReferenceQueues {
		if _, err := database.Pool.Exec(context.Background(),
			`insert into `+queue+` (kind, id) values ('ask', $1::uuid) on conflict do nothing`, askID); err != nil {
			t.Fatalf("owe ask %s in %s: %v", askID, queue, err)
		}
	}
}

// askOwedQueues is each reference queue that holds a row of the ask (askReferenceQueues).
func askOwedQueues(t *testing.T, database *store.Store, askID string) []string {
	t.Helper()
	var owed []string
	for _, queue := range askReferenceQueues {
		var holds bool
		if err := database.Pool.QueryRow(context.Background(),
			`select exists (select 1 from `+queue+` where kind = 'ask' and id = $1::uuid)`, askID).Scan(&holds); err != nil {
			t.Fatalf("read ask %s's row of %s: %v", askID, queue, err)
		}
		if holds {
			owed = append(owed, queue)
		}
	}
	return owed
}
