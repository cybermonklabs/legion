package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreatesDuplicateGateAndSeedRepeatTogetherAfterOneInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, row := range []struct {
		name     string
		install  int
		gateRuns int
	}{
		{"no install", 0, 1},
		{"unchanged install", pmdoc.BuiltSchemaVersion() + 1, 1},
		{"one move", 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			handler, database, deps, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
			createDuplicateTestProject(t, handler, "SCHEMA")
			gateRuns := 0
			served.nearCopyGateRun = func() {
				gateRuns++
				if gateRuns == 2 {
					tx, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Errorf("begin the competing project lock: %v", err)
						return
					}
					defer tx.Rollback(t.Context())
					var acquired bool
					if err := tx.QueryRow(t.Context(), `select pg_try_advisory_xact_lock($1, hashtext($2::text))`,
						store.OwnerLockNamespace, store.ProjectOwner("SCHEMA").LockKey()).Scan(&acquired); err != nil || acquired {
						t.Errorf("the duplicate gate's second run held no project lock: competing lock acquired %t (%v)", acquired, err)
					}
				}
			}
			service := deps.Docs.(*docs.Service)
			service.OnWriteStepForTest(func(*docs.Ledger) {
				if gateRuns == 1 && row.install != 0 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, row.install)); err != nil {
						t.Errorf("install between the duplicate gate and the seed: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
			input := map[string]any{
				"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat",
				"spec": duplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
			}
			issue := requireAnsweredCreate(t, createIssueRequest(t, handler, input))
			if gateRuns != row.gateRuns {
				t.Errorf("the create ran its duplicate gate %d times, want %d", gateRuns, row.gateRuns)
			}
			if got := documentMarkdown(t, handler, issue.PrimaryArtifactID); strings.Contains(got, `kind="note"`) != (row.install == 1) {
				t.Errorf("the seed stored %q, want the winning schema's callout spelling", got)
			}
			if versions := documentVersions(t, handler, issue.PrimaryArtifactID); len(versions) != 1 {
				t.Errorf("the create stored %d versions, want one", len(versions))
			}
			service.OnWriteStepForTest(nil)
			before := issueCreateRowCounts(t, database)
			gateRuns = 0
			requireDuplicateRefusal(t, createIssueRequest(t, handler, input))
			after := issueCreateRowCounts(t, database)
			before["near_copy_checks"]++
			if gateRuns != 1 || !reflect.DeepEqual(after, before) {
				t.Errorf("the first-run duplicate refusal ran %d gates and changed rows to %v, want one gate and %v", gateRuns, after, before)
			}
		})
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreateTwoInstallsOvertakeAnswers503AndStoresNothing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "SCHEMA")
	before := issueCreateRowCounts(t, database)
	gateRuns, checks := 0, 0
	served.nearCopyGateRun = func() { gateRuns++ }
	service := deps.Docs.(*docs.Service)
	service.OnWriteSchemaCheckForTest(func() {
		checks++
		since := 1
		if checks == 2 {
			since = pmdoc.BuiltSchemaVersion() + 1
		}
		if checks <= 2 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
				t.Errorf("install during seed check %d: %v", checks, err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	input := map[string]any{
		"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
	}
	response := createIssueRequest(t, handler, input)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), docs.ErrSchemaChangedDuringWrite.Error()) {
		t.Fatalf("the create two installs overtook answered %d %s, want the retryable write 503", response.Code, response.Body.String())
	}
	if gateRuns != 2 || checks != 2 {
		t.Errorf("the refused create ran %d gates and %d seed checks, want two of each", gateRuns, checks)
	}
	if after := issueCreateRowCounts(t, database); !reflect.DeepEqual(after, before) {
		t.Errorf("the refused create changed issues, events or related rows from %v to %v", before, after)
	}
	service.OnWriteSchemaCheckForTest(nil)
	requireAnsweredCreate(t, createIssueRequest(t, handler, input))
}
