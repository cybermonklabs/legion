package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/poolguard"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestACheckStateRoundAnInstallOvertakesRecomputesBeforePublishing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	before := lastEventID(t, rig.database)
	computed := 0
	rig.settler.hooks.afterCompute = func(string) {
		computed++
		if computed == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install during check-state computation: %v", err)
			}
		}
	}
	ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(context.Background()), rig.issue)
	if !ran || failed || owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t", ran, failed, owed)
	}
	if computed != 2 {
		t.Fatalf("computed %d rounds, want the whole round repeated under the install", computed)
	}
	wantEvents(t, "the recomputed round", checkStateEventsAfter(t, rig.database, before),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	wantPublishedIsComputed(t, "after install", rig, "k1", eachHeadH1)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestTwoInstallsLeaveCheckStateDebtAndPublishNothing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	before := lastEventID(t, rig.database)
	computed := 0
	rig.settler.hooks.afterCompute = func(string) {
		computed++
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, computed)); err != nil {
			t.Errorf("install during check-state computation: %v", err)
		}
	}
	ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(context.Background()), rig.issue)
	if !ran || failed || !owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t, want pending work without a failure", ran, failed, owed)
	}
	if events := checkStateEventsAfter(t, rig.database, before); len(events) != 0 {
		t.Fatalf("the overtaken round published %v, want none", eventLines(events))
	}
	if marks := marksOf(t, rig.database, rig.issue); marks == 0 {
		t.Fatal("the overtaken round cleared its debt")
	}
	if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); held {
		t.Fatal("the overtaken round stored a check-state row")
	}
}
