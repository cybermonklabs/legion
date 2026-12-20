//go:build e2e

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The rows of a branch main opened after the warning build W are held to the plan's rule for
// them: here the person writers of the step write and the commits write, which main fd27d708
// (#11138) gave the issue's assignee (requireStepWriter). W mounts both routes with
// requireIssueDaemon alone, so it serves no such writer, and its refusals are the rows' W
// evidence. This family holds that evidence apart from the W-to-B comparison: on a W stack of its
// own, W refuses the ordinary form and each lone-CR form of every credential branch, and the
// refusal writes no row, event or other effect. A form W accepts, or one it gives no answer to,
// leaves the row's control missing, and the row fails.

// afterWStepsSince is the main commit that opened the step and commit-set person branches.
const afterWStepsSince = "fd27d7085512a8158a7f7143f320a098896e565f"

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "after-w-controls",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierAfterWControls,
	})
}

// afterWStepRow is whether entry is a person branch of the step or commits write main opened at
// afterWStepsSince.
func afterWStepRow(entry identifierInventoryEntry) bool {
	return entry.Row == 2 && entry.WarningSince == afterWStepsSince && strings.Contains(entry.Pattern, "/steps/{id}")
}

// afterWForms are the forms whose W answer is the row's evidence: the ordinary form and each
// lone-CR form its builder sends.
func afterWForms(reg registeredEntryBuilder) []string {
	forms := []string{"ordinary"}
	for _, form := range reg.Forms {
		for _, loneCR := range identifierLoneCRForms {
			if form == loneCR {
				forms = append(forms, form)
			}
		}
	}
	return forms
}

// afterWOutcome is one form's W answer, as the evidence record keeps it.
type afterWOutcome struct {
	status  int
	code    string
	effects []string
}

func runIdentifierAfterWControls(t *testing.T, h *identifierRefusalsHarness) {
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	idRefRegistryMu.Unlock()
	w := startIdentifierRoleStackWith(t, "W-after", h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { w.stop(t) })
	rows := 0
	for _, entry := range h.Inventory.Entries {
		if !afterWStepRow(entry) {
			continue
		}
		rows++
		reg, ok := builders[entry.ID]
		if !ok {
			t.Errorf("after-w-controls/%s: no builder sends the row, so its W evidence is missing", entry.ID)
			continue
		}
		t.Run(entry.ID, func(t *testing.T) {
			afterWEvidence(t, h, w, entry, reg)
		})
	}
	if rows == 0 {
		t.Errorf("after-w-controls: the inventory holds no step or commit-set row main opened at %s", afterWStepsSince)
	}
}

// afterWEvidence sends each of entry's evidence forms to W, as the builder makes it for every build,
// and records W's answer with W's running commit, the row's credential branch and the form. Each
// must be refused, with no row, event or other effect; the one row a keyed refusal may leave is
// the key layer's record of that refusal, under the request's own key.
func afterWEvidence(t *testing.T, h *identifierRefusalsHarness, w *identifierRoleStack, entry identifierInventoryEntry, reg registeredEntryBuilder) {
	outcomes := map[string]afterWOutcome{}
	for _, form := range afterWForms(reg) {
		t.Run(form, func(t *testing.T) {
			identifierMemCase(t)
			identifierInventoryNoWToB(t, "after-w-controls sends W alone: W's refusal of a branch main opened after W is the row's evidence, which no comparison decides")
			env := &identifierCaseEnv{Stack: w, Project: idRefProjectKey, Form: form, Seq: h.caseCounter.Add(1)}
			req := reg.Builder(t, env, entry, form)
			req.UserAgent = h.nextUserAgent("w-after-" + entry.ID + "-" + form)
			w.openWindow(t, "W before after-w "+entry.ID+"/"+form)
			before := captureEffectSnapshot(t, context.Background(), w.Pool, w.Probes, req.ExtraTables)
			eventsBefore := actorReplyEventCount(t, w)
			ans, _, _ := w.sendBuilt(t, req)
			w.quiesce(t, "W after after-w "+entry.ID+"/"+form)
			after := captureEffectSnapshot(t, context.Background(), w.Pool, w.Probes, req.ExtraTables)
			eventsAfter := actorReplyEventCount(t, w)
			var keyRecord map[string]bool
			if req.IdempotencyKey != "" {
				keyRecord = map[string]bool{"request_keys": true, "request_key_steps": true}
				if n, status, code := actorRowKeyRow(t, w, req.IdempotencyKey); n > 1 || n == 1 && (status != ans.status || code != ans.code()) {
					t.Errorf("W %s/%s: the key holds %d row(s), the last %d %q, want at most W's own %d %q refusal", entry.ID, form, n, status, code, ans.status, ans.code())
				}
			}
			effects := identifierSnapshotTableDiffs(before, after, keyRecord)
			effects = append(effects, identifierSnapshotProbeDiffs(before, after, nil)...)
			effects = append(effects, identifierEventHorizonRefusal(before, after)...)
			if eventsBefore != eventsAfter {
				effects = append(effects, fmt.Sprintf("events: %d before, %d after", eventsBefore, eventsAfter))
			}
			outcomes[form] = afterWOutcome{status: ans.status, code: ans.code(), effects: effects}
			t.Logf("after-w evidence %s: W %s (commit %s, built %s), credential branch %s, form %s, keyed %t: status=%d code=%q effects=%d",
				entry.ID, w.Role, w.Health.Commit, w.Input.DispatchCommit, entry.Branch, form, req.IdempotencyKey != "", ans.status, ans.code(), len(effects))
		})
	}
	t.Run("evidence", func(t *testing.T) {
		for _, form := range afterWForms(reg) {
			got, observed := outcomes[form]
			switch {
			case !observed:
				t.Errorf("%s/%s: W gave no answer, so the row's W evidence is missing and its control does not count", entry.ID, form)
			case got.status < http.StatusBadRequest:
				t.Errorf("%s/%s: W answered %d, an accepted form, so the row's control is missing", entry.ID, form, got.status)
			case len(got.effects) > 0:
				t.Errorf("%s/%s: W's %d %s refusal had effects, so the row's control is missing:\n  %s", entry.ID, form, got.status, got.code, strings.Join(got.effects, "\n  "))
			}
		}
	})
}
