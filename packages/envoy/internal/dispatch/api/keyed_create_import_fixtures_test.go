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
			Route:   route,
			Variant: "first-import-with-new-component",
			Setup:   architectureSetup(nil),
			Status:  http.StatusOK,
			Stores:  map[string]int{"architecture_snapshots": 1, "components": 1},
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
			Route:   "POST /api/v2/projects/{key}/architecture-syncs",
			Variant: variant.name,
			Setup:   architectureSetup(variant.body),
			Status:  http.StatusOK,
			Stores:  map[string]int{"architecture_snapshots": 1, "components": 1},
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
			Arm:     "retracted",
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
			Status: retraction.status,
			Stores: map[string]int{"check_result_retractions": 1},
		})
	}
	return fixtures
}
