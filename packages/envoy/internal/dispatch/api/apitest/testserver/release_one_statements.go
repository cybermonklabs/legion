//go:build !race && testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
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
	if err := docs.NewDecisionStep(rig.Database, "", nil).Boot(ctx); err != nil {
		t.Errorf("the decisions step's boot phase: %v", err)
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
}
