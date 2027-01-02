//go:build testhooks

package testserver

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func HoldGone(t *testing.T, rig ReasoningRig, name string, target nodes.StateTargetForTest, post func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gone of %s: %v", nodes.StateTargetAddressForTest(&target), err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	held, found, err := graphstore.ReadAnyNode(ctx, tx, graphkit.StoredEndKindForTest(nodes.StateTargetEndForTest(&target)), graphkit.StoredEndIdForTest(nodes.StateTargetEndForTest(&target)))
	if err != nil || !found {
		t.Fatalf("read the %s %s: found %t, %v", nodes.StateTargetKindForTest(&target), nodes.StateTargetAddressForTest(&target), found, err)
	}
	at, err := issuekit.TransactionNowForTest(ctx, tx)
	if err != nil {
		t.Fatalf("read the gone's time: %v", err)
	}
	if _, _, err := nodes.WriteNodeStateForTest(ctx, tx, *nodes.NewNodeStateWriteForTest(nodes.NodeStateWriteFieldsForTest{
		Issue: rig.Issue, Target: target,
		State: graphstore.StateGone, Who: held.MadeBy, At: at,
		Allowed: func(graphstore.Node) error { return nil },
	})); err != nil {
		t.Fatalf("take %s to gone: %v", nodes.StateTargetAddressForTest(&target), err)
	}
	var gone int64
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&gone); err != nil {
		t.Fatalf("read the gone's backend: %v", err)
	}
	waitingOnGone := func() int {
		t.Helper()
		var waiting int
		if err := rig.Database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)) and query = $2
		`, gone, store.OwnerLockStatement).Scan(&waiting); err != nil {
			t.Fatalf("read what waits on the gone: %v", err)
		}
		return waiting + rig.Database.Pool.WritersInMemoryForTest()
	}
	before := waitingOnGone()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- post() }()
	var answer *httptest.ResponseRecorder
	apitest.WaitUntil(t, name+" waiting on the gone of "+nodes.StateTargetAddressForTest(&target)+", or answering", func() bool {
		select {
		case answer = <-answered:
			return true
		default:
		}
		return waitingOnGone() > before
	})
	if answer != nil {
		t.Errorf("%s answered %d %s while the gone of %s was still open, want it held at the issue's owner lock",
			name, answer.Code, answer.Body.String(), nodes.StateTargetAddressForTest(&target))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the gone of %s: %v", nodes.StateTargetAddressForTest(&target), err)
	}
	if answer == nil {
		answer = testwait.Receive(t, name+" to answer after the gone's commit", answered)
	}
	return answer
}

func LensTarget(lens issues.LensInvokedForTest) nodes.StateTargetForTest {
	return *nodes.NewStateTargetForTest(graphkit.StateTargetFieldsForTest{Kind: graphstore.KindLens, Address: lens.Address, End: *graphkit.NewStoredEndForTest(core.StoredEndFieldsForTest{Kind: graphstore.KindLens, Id: lens.ID})})
}
