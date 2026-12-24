package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var asOfProductionCounts = sqltest.AsOfSyntheticCounts{
	Projects: 22, Issues: 13_493,
	Documents: 30_417, Files: 29_870, Images: 5_377,
	Versions: 321_077, VersionedDocuments: 26_714,
	IssueComments: 146_936, DocumentComments: 861,
	Messages: 29_642, MessageAnswers: 2_716,
	Asks: 10_388, AskAnswers: 6_647, AskEdits: 5_268, AskResolutions: 3_613,
	IssueUpdates: 99_681, IssueCloses: 10_585, IssueClaims: 16_941, IssueReleases: 7_222,
	Results: 209_287, ChildStatuses: 70_343, Handoffs: 46_995,
	IssueWindows: 13_490, DocumentWindows: 1_280_668, CommentWindows: 279_605,
	MessageWindows: 56_166, AskWindows: 17_717,
}

func buildAsOfSyntheticCorpus(t *testing.T, database *store.Store, counts sqltest.AsOfSyntheticCounts, memory string, workers int) []string {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	corpus := sqltest.NewAsOfSyntheticCorpus(t, counts)
	corpus.CopyEvents(t, database)
	steps := []string{fmt.Sprintf("generation %v (%d events into corpus.events)", time.Since(started).Round(time.Millisecond), len(corpus.Events))}

	started = time.Now()
	if derived, _ := sqltest.DeriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	tag, err := database.Pool.Exec(ctx, `
		update public.events e
		   set published_destinations = array[$1 || (a.author->>'id')]
		  from public.asks a
		 where e.type = 'ask.answered' and e.payload->>'id' = a.id::text and a.author->>'kind' = 'session'`,
		contracts.LegacyAgentSubject(""))
	if err != nil {
		t.Fatalf("record the destinations of the answers: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.events`); err != nil {
		t.Fatalf("vacuum the events: %v", err)
	}
	t.Logf("recorded the topic of the session that opened each ask as the published destination of its answer (%d events)",
		tag.RowsAffected())
	steps = append(steps, fmt.Sprintf("derivation %v", time.Since(started).Round(time.Millisecond)))

	started = time.Now()
	sqltest.FillTextVersionsPast(t, database, asof.CutAt(time.UnixMicro(corpus.Newest)))
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.search_text_versions`); err != nil {
		t.Fatalf("vacuum the keyword table: %v", err)
	}
	steps = append(steps, fmt.Sprintf("fill %v", time.Since(started).Round(time.Millisecond)))

	started = time.Now()
	sqltest.DropAsOfSyntheticVectorIndexes(t, database)
	var windows int
	withMeaningVectorsFilledAfter(t, ctx, database, func() { windows = corpus.LoadEmbeddings(t, database) })
	steps = append(steps, fmt.Sprintf("load %v (%d windows)", time.Since(started).Round(time.Millisecond), windows))
	return append(steps, sqltest.AsOfSyntheticFinish(t, database, memory, workers)...)
}
