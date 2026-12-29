package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreatesRepeatedDuplicateGateRefusesOrRecordsItsExistingFallback(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, unrecorded := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "unrecorded refusal"}[unrecorded], func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			handler, database, deps, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
			createDuplicateTestProject(t, handler, "TEST")
			const title = "Astrolabe calibration drifts after a reseat"
			input := map[string]any{"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe}
			original := requireAnsweredCreate(t, createIssueRequest(t, handler, input))
			if _, err := database.Pool.Exec(t.Context(), `update issues set status = 'done' where key = $1`, original.Key); err != nil {
				t.Fatal(err)
			}
			const rowID = "6f1e2d3c-4b5a-4978-8a1b-2c3d4e5f6a7b"
			if unrecorded {
				putUnseenRefusal(t, database, rowID, title)
				served.nearCopyRowID = func() string { return rowID }
			}
			before := issueCreateRowCounts(t, database)
			gateRuns, installed := 0, false
			served.nearCopyGateRun = func() { gateRuns++ }
			service := deps.Docs.(*docs.Service)
			service.OnWriteStepForTest(func(*docs.Ledger) {
				if installed {
					return
				}
				installed = true
				if _, err := database.Pool.Exec(t.Context(), `update issues set status = 'triage' where key = $1`, original.Key); err != nil {
					t.Errorf("reopen the duplicate before the repeated gate: %v", err)
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					t.Errorf("install before the seed: %v", err)
				}
			})
			testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
			response := createIssueRequest(t, handler, input)
			if !installed || gateRuns != 2 {
				t.Fatalf("the repeated duplicate judgment installed %t and ran %d gates, want an install and two gates", installed, gateRuns)
			}
			if unrecorded {
				created := requireCreatedIssue(t, response)
				if check := createdSuggestions(t, response).NearCopyCheck; check != nearCopyCheckUnrecorded(model.DuplicateCandidate{Key: original.Key, Title: title}) {
					t.Errorf("the repeated gate's unrecorded refusal answered %q, want the existing unrecorded-refusal advice", check)
				}
				if count := countRows(t, database, `select count(*) from issues where project_key = 'TEST'`); count != 2 {
					t.Errorf("the unrecorded refusal left %d issues, want the original and %s", count, created.Key)
				}
				var outcome string
				var reason, issue, spec *string
				if err := database.Pool.QueryRow(t.Context(), `
					select outcome, reason, issue_key, spec from near_copy_checks where id = $1::uuid
				`, rowID).Scan(&outcome, &reason, &issue, &spec); err != nil {
					t.Fatalf("read the repeated gate's replacement record: %v", err)
				}
				if outcome != nearCopyNotMade || deref(reason) != nearCopyNotMadeUnrecorded || deref(issue) != created.Key || spec != nil {
					t.Errorf("the repeated gate's replacement record = %s, %q, %q, spec %v; want not_made/unrecorded for %s and no spec",
						outcome, deref(reason), deref(issue), spec, created.Key)
				}
				if versions := documentVersions(t, handler, created.PrimaryArtifactID); len(versions) != 1 {
					t.Errorf("the fallback create stored %d versions, want one", len(versions))
				}
				return
			}
			refused := requireDuplicateRefusal(t, response)
			if len(refused.Candidates) != 1 || refused.Candidates[0].Key != original.Key {
				t.Errorf("the repeated gate refused %+v, want %s", refused.Candidates, original.Key)
			}
			before["near_copy_checks"]++
			if after := issueCreateRowCounts(t, database); !reflect.DeepEqual(after, before) {
				t.Errorf("the repeated duplicate refusal changed creation rows to %v, want %v", after, before)
			}
		})
	}
}
