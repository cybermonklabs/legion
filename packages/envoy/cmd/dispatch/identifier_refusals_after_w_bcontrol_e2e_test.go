//go:build e2e

package main

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// W refuses every form of the step and commit-set person branches main opened after it
// (after-w-controls), so the plan's rule for such rows takes B as their control: on a B stack of
// its own, the lone-CR request H refuses must be accepted with the warning alone and stored, and
// H's refusal assertion and its no-effect assertion must each fail against B's answer and storage.
// A control those assertions pass against would prove nothing about H.

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "after-w-b-control",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierAfterWBControl,
	})
}

func runIdentifierAfterWBControl(t *testing.T, h *identifierRefusalsHarness) {
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	idRefRegistryMu.Unlock()
	b := startIdentifierRoleStackWith(t, "B-after", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { b.stop(t) })
	rows := 0
	for _, entry := range h.Inventory.Entries {
		if !afterWStepRow(entry) || entry.Control == nil {
			continue
		}
		rows++
		reg, ok := builders[entry.ID]
		if !ok {
			t.Errorf("after-w-b-control/%s: no builder sends the row, so its B control is missing", entry.ID)
			continue
		}
		for _, form := range entry.Control.Forms {
			t.Run(entry.ID+"/"+form, func(t *testing.T) {
				afterWBControl(t, h, b, entry, reg, form)
			})
		}
	}
	if rows == 0 {
		t.Errorf("after-w-b-control: the inventory holds no refusing step or commit-set row main opened at %s", afterWStepsSince)
	}
}

func afterWBControl(t *testing.T, h *identifierRefusalsHarness, b *identifierRoleStack, entry identifierInventoryEntry, reg registeredEntryBuilder, form string) {
	identifierMemCase(t)
	identifierInventoryNoWToB(t, "after-w-b-control sends B alone: B's acceptance is the control H's refusal is held against, which no comparison decides")
	env := &identifierCaseEnv{Stack: b, Project: idRefProjectKey, Form: form, Seq: h.caseCounter.Add(1)}
	req := reg.Builder(t, env, entry, form)
	req.UserAgent = h.nextUserAgent("b-after-" + entry.ID + "-" + form)
	b.openWindow(t, "B before after-w "+entry.ID+"/"+form)
	before := captureEffectSnapshot(t, context.Background(), b.Pool, b.Probes, req.ExtraTables)
	eventsBefore := actorReplyEventCount(t, b)
	ans, window, logLines := b.sendBuilt(t, req)
	b.quiesce(t, "B after after-w "+entry.ID+"/"+form)
	after := captureEffectSnapshot(t, context.Background(), b.Pool, b.Probes, req.ExtraTables)
	eventsAfter := actorReplyEventCount(t, b)

	if ans.status != entry.Control.WarningStatus {
		t.Errorf("B %s/%s: status=%d body=%s, want the warning build's acceptance %d", entry.ID, form, ans.status, string(ans.body), entry.Control.WarningStatus)
	}
	logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
	if err != nil {
		t.Errorf("B %s/%s: parse logs: %v", entry.ID, form, err)
	} else {
		assertWarningLogCount(t, "B", entry.ID, form, logs, req)
	}

	headWant := identifierExpectedHeadRefusalOn(t, b, req, entry.Method, entry.Pattern, entry.Branch, req.Path, entry.Status, entry.Code, entry.Field)
	refusal := identifierHeadRefusalDiffs(headWant, req.Method, ans, window)
	effects := identifierSnapshotTableDiffs(before, after, nil)
	effects = append(effects, identifierSnapshotProbeDiffs(before, after, nil)...)
	effects = append(effects, identifierEventHorizonRefusal(before, after)...)
	if eventsBefore != eventsAfter {
		effects = append(effects, fmt.Sprintf("events: %d before, %d after", eventsBefore, eventsAfter))
	}
	if len(refusal) == 0 {
		t.Errorf("B %s/%s: H's refusal assertion holds against B's answer, so it cannot tell H's refusal from B's acceptance", entry.ID, form)
	}
	if len(effects) == 0 {
		t.Errorf("B %s/%s: H's no-effect assertion holds against B's storage, so B stored nothing and is no control", entry.ID, form)
	}
	// Each write of the run states its values as tuples, so B's acceptance adds some whatever else
	// the window holds.
	tuplesBefore, tuplesAfter := before.Counts["workflow_tuples"], after.Counts["workflow_tuples"]
	if tuplesAfter <= tuplesBefore {
		t.Errorf("B %s/%s: workflow_tuples held %d rows before and %d after, so B did not store the run it accepted", entry.ID, form, tuplesBefore, tuplesAfter)
	}
	t.Logf("after-w B control %s/%s: B %s (commit %s), status=%d, workflow_tuples %d->%d, H's refusal assertion fails %d way(s), its no-effect assertion %d",
		entry.ID, form, b.Role, b.Health.Commit, ans.status, tuplesBefore, tuplesAfter, len(refusal), len(effects))
}
