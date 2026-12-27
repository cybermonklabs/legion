package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestIssueInheritanceKeepsValuesAndProjectBoundaries(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	createTestPriority(t, rig.handler, map[string]any{"id": "boundary-goal", "title": "Boundary goal", "description": "Inherited work."}, brokerTestPerson)
	setDefaultRepository(t, rig.handler, brokerTestProject, "example/default")
	hidden := rig.issue(t, privateTestProject, "Hidden boundary ancestor", map[string]any{
		"priority": 1, "repo": "example/hidden", "advances": []string{"boundary-goal"},
		"components": map[string]any{"mode": "none", "reason": "Hidden component reason"},
	})
	cross := rig.issue(t, brokerTestProject, "Cross-project inheritance", map[string]any{"parent": hidden, "advances": []string{"boundary-goal"}})
	local := rig.issue(t, brokerTestProject, "Same-project ancestor", map[string]any{
		"priority": 2, "repo": "example/local-before", "components": map[string]any{"mode": "none", "reason": "Local component reason before"},
	})
	child := rig.issue(t, brokerTestProject, "Same-project inheritance", map[string]any{"parent": local})
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	requireTaken(t, "change local inherited values", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+local, map[string]any{
		"priority": 3, "repo": "example/local-after", "components": map[string]any{"mode": "none", "reason": "Local component reason after"},
	}), http.StatusOK)
	requireTaken(t, "change hidden inherited priority", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden,
		map[string]any{"priority": 3}), http.StatusOK)
	rig.makePrivate(t)

	for _, historical := range []bool{false, true} {
		for _, authorized := range []bool{false, true} {
			read := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				if historical {
					path = withAsOf(t, path, cut)
				}
				var response *httptest.ResponseRecorder
				if authorized {
					response = rig.asPerson(t, http.MethodGet, path, nil)
				} else {
					response = rig.send(t, scopedToken, http.MethodGet, path, nil)
				}
				requireTaken(t, "read inherited boundary values", response, http.StatusOK)
				if !authorized {
					for _, value := range []string{hidden, "Hidden boundary ancestor", "example/hidden", "Hidden component reason"} {
						if strings.Contains(response.Body.String(), value) {
							t.Errorf("hidden inheritance exposed %q: %s", value, response.Body)
						}
					}
				}
				return response
			}
			check := func(issue model.Issue) {
				t.Helper()
				key := issue.Key
				wantPriority, wantRepo, wantReason := 3, "example/local-after", "Local component reason after"
				if historical {
					wantPriority, wantRepo, wantReason = 2, "example/local-before", "Local component reason before"
				}
				wantSource := local
				if key == cross {
					wantPriority, wantRepo, wantSource = 3, "example/default", hidden
					if historical {
						wantPriority = 1
					}
					if issue.Components.Mode != "inherit" || issue.Components.InheritedFrom != nil || issue.Components.Reason != nil || len(issue.Components.IDs) != 0 {
						t.Errorf("cross-project components changed: %+v", issue.Components)
					}
					if !slices.Equal(issue.Advances, []model.IssueAdvance{{ID: "boundary-goal", Inherited: false}}) {
						t.Errorf("cross-project advances changed: %+v", issue.Advances)
					}
				} else if issue.Components.Mode != "none" || issue.Components.Reason == nil || *issue.Components.Reason != wantReason ||
					issue.Components.InheritedFrom == nil || *issue.Components.InheritedFrom != local {
					t.Errorf("same-project components changed: %+v", issue.Components)
				}
				if issue.ResolvedPriority == nil || *issue.ResolvedPriority != wantPriority || issue.ResolvedRepo == nil || *issue.ResolvedRepo != wantRepo {
					t.Errorf("history=%t authorized=%t issue=%s priority/repo=%+v", historical, authorized, key, issue)
				}
				if key == cross && !authorized {
					if issue.PriorityFrom != nil || issue.Parent != nil {
						t.Errorf("hidden source remains: %+v", issue)
					}
				} else if issue.PriorityFrom == nil || *issue.PriorityFrom != wantSource || issue.Parent == nil || *issue.Parent != wantSource {
					t.Errorf("visible source missing: %+v", issue)
				}
			}
			for _, version := range []string{"v1", "v2"} {
				if historical && version == "v2" {
					continue
				}
				for _, key := range []string{cross, child} {
					check(decodeBody[model.Issue](t, read("/api/"+version+"/issues/"+key)))
				}
				response := read("/api/" + version + "/issues?project=" + brokerTestProject + "&limit=20")
				var rows []displaymodel.IssueSummary
				var total int
				if version == "v1" {
					answer := decodeBody[displaymodel.IssueSummaryPage](t, response)
					rows, total = answer.Issues, answer.Total
				} else {
					answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
					rows, total = answer.Items, answer.Total
				}
				var checked []string
				for _, row := range rows {
					if row.Key == cross || row.Key == child {
						check(model.Issue{Key: row.Key, Parent: row.Parent, PriorityFrom: row.PriorityFrom, ResolvedPriority: row.ResolvedPriority,
							ResolvedRepo: row.ResolvedRepo, Components: row.Components, Advances: row.Advances})
						checked = append(checked, row.Key)
					}
				}
				if total != 3 || len(rows) != 3 || !slices.Contains(checked, cross) || !slices.Contains(checked, child) {
					t.Errorf("list omitted inherited rows or totals: %s", response.Body)
				}
			}
			for _, path := range []string{
				"/api/v1/issues?project=" + brokerTestProject + "&advances=boundary-goal&own=true&limit=20",
				"/api/v2/issues?project=" + brokerTestProject + "&advances=boundary-goal&own=true&limit=20",
			} {
				if historical && strings.HasPrefix(path, "/api/v2/") {
					continue
				}
				response := read(path)
				var count, total int
				if strings.HasPrefix(path, "/api/v1/") {
					answer := decodeBody[displaymodel.IssueSummaryPage](t, response)
					count, total = len(answer.Issues), answer.Total
				} else {
					answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
					count, total = len(answer.Items), answer.Total
				}
				if count != 0 || total != 0 {
					t.Errorf("restatement below ancestor became an origin: %s", response.Body)
				}
			}
		}
	}
}

func TestIssueInheritanceReadRequiresDeclaredOwnerRule(t *testing.T) {
	t.Parallel()
	ctx := store.WithOwnerRules(t.Context(), "GET /no-inheritance-authority", nil)
	for _, query := range []string{issueRowVisible, issueMapPrioritiesStatement, listIssuesPageQueryAtCutLimited, goingPlanIssueRowVisible} {
		if _, err := bindIssueInheritance(ctx, query); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Fatalf("undeclared inheritance query returned %v", err)
		}
	}
	if query, err := bindIssueInheritance(ctx, issueRowStatement); err != nil || query != issueRowStatement {
		t.Fatalf("ordinary issue row changed or needs inheritance authority: %v", err)
	}
	cut := asof.CutAt(time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC))
	ctx = store.WithOwnerRules(asof.WithCut(t.Context(), cut), "GET /inherited-values", []store.OwnerRule{store.OwnerReadsIssueInheritance})
	query, err := bindIssueInheritance(ctx, issueRowVisibleAtCut)
	if err != nil || strings.Contains(query, issueInheritanceCut) || !strings.Contains(query, cut.Literal()) {
		t.Fatalf("declared inheritance did not bind its historical cut: %v", err)
	}
}
