//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

func importCreateProofFixtures() []createProofFixture {
	architectureSetup := func(body any) func(*testing.T, *routeTour) (*routeTour, tourRequest) {
		return func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
			t.Helper()
			fake := twoSourceFake()
			fake.repos["legion/arch"].commit = shaOne
			fake.repos["legion/arch"].files = map[string]string{
				"keyed-import.md": "---\ntitle: Keyed import\n---\nA component created by the first keyed import.\n",
			}
			handler, database := newArchitectureSourceServer(t, fake)
			const project = "KEYIMPORT"
			createTestProject(t, handler, project)
			putSource(t, handler, project, "legion/arch", "main")
			return &routeTour{handler: handler, database: database}, tourRequest{
				Path: map[string]string{"key": project, "owner": "legion", "repo": "arch"},
				Body: body,
				As:   tourPerson("alice"),
			}
		}
	}
	var fixtures []createProofFixture
	for _, route := range []string{
		"POST /api/v1/projects/{key}/architecture-source/sync",
		"POST /api/v1/projects/{key}/architecture-sources/sync",
		"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
	} {
		fixtures = append(fixtures, createProofFixture{
			Route:           route,
			Variant:         "first-import-with-new-component",
			Setup:           architectureSetup(nil),
			Status:          http.StatusOK,
			Primary:         []string{"architecture_snapshots", "components"},
			AckRowFields:    []string{"commit"},
			Source:          "architecture_source_test.go: newArchitectureSourceServer, twoSourceFake, createTestProject, putSource, TestArchitectureSourceSyncRoute; architecture_source.go: syncArchitectureSource, syncArchitectureSources, syncSingularArchitectureSource; architecture/importer.go: Importer.project",
			NaturalIdentity: "the first import creates a snapshot under (project_key, commit) and a component under (project_key, id); ACK last_commit names architecture_snapshots.commit, and components.snapshot_id links the new component to that snapshot",
		})
	}
	for _, variant := range []struct {
		name string
		body any
	}{
		{"named-source-first-import", map[string]any{"repos": []string{"legion/arch"}}},
		{"every-source-first-import", map[string]any{}},
	} {
		fixtures = append(fixtures, createProofFixture{
			Route:           "POST /api/v2/projects/{key}/architecture-syncs",
			Variant:         variant.name,
			Setup:           architectureSetup(variant.body),
			Status:          http.StatusOK,
			Primary:         []string{"architecture_snapshots", "components"},
			AckRowFields:    []string{"commit"},
			Source:          "architecture_source_test.go: newArchitectureSourceServer, twoSourceFake, createTestProject, putSource; routes_v2_tour_projects_test.go: architecture-syncs named-source/every-source request bodies; v2_projects.go: syncArchitectureV2; architecture/importer.go: Importer.project",
			NaturalIdentity: "the first import creates a snapshot under (project_key, commit) and a component under (project_key, id); each ACK page item carries last_commit, not snapshot or component IDs, so the component correlates through components.snapshot_id to the snapshot named by that commit",
		})
	}
	for _, retraction := range []struct {
		route  string
		status int
		state  bool
	}{
		{"POST /api/v1/results/{id}/retract", http.StatusCreated, false},
		{"PUT /api/v2/results/{id}/state", http.StatusOK, true},
	} {
		fixtures = append(fixtures, createProofFixture{
			Route:   retraction.route,
			Variant: "new-retraction-retains-result",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				t.Helper()
				result := tour.result(t, tour.issue(t))
				body := map[string]any{"reason": "The keyed result was recorded against the wrong commit."}
				if retraction.state {
					body["state"] = "retracted"
				}
				return tour, tourRequest{
					Path: map[string]string{"id": result},
					Body: body,
					As:   tourPerson("alice"),
				}
			},
			Status:          retraction.status,
			Primary:         []string{"check_result_retractions"},
			AckRowFields:    []string{"result_id"},
			Source:          "routes_v2_tour_issues_test.go: routeTour.result, issuesTourSteps result-state setup; results_retract_test.go: TestResultIsRetractedByItsRecorderByTheClaimantAndByAPerson; results_retract.go: retractCheckResultAs, insertCheckResultRetraction; v2_issues.go: putResultStateV2",
			NaturalIdentity: "check_result_retractions.result_id is the new primary identity; the original check_results row stays unchanged; v1 ACK carries result_id and v2 ACK carries the same identity as result.id with its retracted record",
		})
	}
	return fixtures
}
