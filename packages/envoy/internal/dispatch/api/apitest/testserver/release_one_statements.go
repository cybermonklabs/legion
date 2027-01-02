//go:build !race && testhooks

package testserver

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/tablecopytest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/filltest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (rig *ReleaseOneRig) PassEachJob(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := api.ServerSettleOwedDeliveriesForTest(rig.Served, ctx); err != nil {
		t.Errorf("the delivery sweep's pass: %v", err)
	}
	if _, err := graphcensus.WriteOwedObjectNodes(ctx, rig.Database, 1); err != nil {
		t.Errorf("the graph census's object nodes: %v", err)
	}
	recorder, ok := api.ServerDepsForTest(rig.Served).Docs.(ContentWriteRecorder)
	if !ok {
		t.Fatalf("the rig's document service is a %T, want the contentWriteRecorder buildTestServer wraps it in", api.ServerDepsForTest(rig.Served).Docs)
	}
	documents := recorder.Service
	if _, err := documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
		t.Errorf("the block-index tick: %v", err)
	}
	if _, err := documents.ReconcileMovedPosts(ctx); err != nil {
		t.Errorf("the moved posts' tick: %v", err)
	}
	subject, err := reviewer.AskSubject(ctx, rig.Database, rig.writerAsk(t, apitest.RewriteQuestion))
	if err != nil {
		t.Fatalf("the reviewer's subject of an ask: %v", err)
	}
	if _, err := reviewer.BuildRecord(ctx, rig.Database, subject); err != nil {
		t.Errorf("the reviewer's record: %v", err)
	}
	if err := filltest.ToHorizon(ctx, rig.Database, events.NewHorizon(rig.Database.Pool), versions.HeadForm); err != nil {
		t.Errorf("the keyword fill: %v", err)
	}
	apitest.DrainSearchItems(t, ctx, rig.Database)
	quiet := slog.New(slog.DiscardHandler)
	for name, copier := range map[string]store.TableCopier{refs.TextLinksCopy: refs.NewTextLinks(quiet), refs.TextEditionsCopy: &refs.TextEditions{}} {
		steps := tablecopytest.Of(t, rig.Database.Pool, name, func() tablecopytest.Job { return rig.Database.NewTableCopyJob(name, copier, quiet, clock.Real(), 0) })
		if err := steps.Run(ctx); err != nil {
			t.Fatalf("the job of %s: %v", name, err)
		}
		var copied, compared bool
		if err := rig.Database.Pool.QueryRow(ctx, `select copied_at is not null, compared_at is not null from table_copies where copy = $1`, name).Scan(&copied, &compared); err != nil || !copied || !compared {
			t.Errorf("the job of %s filled the table: %t, and found both places equal: %t (%v)", name, copied, compared, err)
		}
	}
}

// SearchByMeaningVectors embeds what the rig's database holds, turns the arms that read meaning_vectors on and runs each search by
// meaning: at the present and for what is related to a text, which have such an arm, and at a past
// time, which reads the embeddings of the texts of that time.
func (rig *ReleaseOneRig) SearchByMeaningVectors(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	deps, embedder := api.ServerDepsForTest(rig.Served), &apitest.FakeEmbedder{}
	deps.Embedder, deps.MeaningVectorArms = embedder, core.MeaningVectorArmsAll
	if err := rig.Database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the partitions of meaning_vectors: %v", err)
	}
	WindowOwedOwners(t, *deps)
	apitest.ProcessAllPending(t, rig.Database, embedder)
	apitest.FillMeaningVectors(t, ctx, rig.Database)
	if _, err := rig.Database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the graphs of meaning_vectors: %v", err)
	}
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	search := "/api/v1/search/results?project=" + apitest.ReleaseOneProject + "&q=meaning+vectors"
	for _, target := range []string{search, WithAsOf(t, search, cut)} {
		rig.Read(t, target)
	}
	rig.Answered(t, "the related search", rig.Alice(t, http.MethodPost,
		"/api/v2/projects/"+apitest.ReleaseOneProject+"/related-searches", map[string]any{"text": "meaning vectors"}))
	AwaitBackgroundWrites(t, rig.Served)
	records := SearchRecordsWhere(t, rig.Database, `words = 'meaning vectors'`)
	if len(records) == 0 {
		t.Fatal("the searches made no search record")
	}
	past := 0
	for _, record := range records {
		if record.Shape == "meaning-as-of-scoped" {
			past++
		} else if !strings.HasSuffix(record.Shape, searchkit.SearchShapeVectorsForTest) {
			t.Errorf("search %s of %s recorded shape %q, want its meaning arms to read meaning_vectors", record.ID, record.Source, record.Shape)
		}
	}
	if past != 1 {
		t.Errorf("%d searches recorded the shape of a search by meaning at a past time, want the one that was sent", past)
	}
}
