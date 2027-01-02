//go:build testhooks

package search_test

import (
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

const coverageRoute = "/api/v2/search-coverage"

func coverageCounts(t *testing.T, handler http.Handler, login string) model.SearchCoverage {
	t.Helper()
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, coverageRoute, nil, login)
	apitest.RequireTaken(t, "read the search coverage as "+login, answer, http.StatusOK)
	report := apitest.DecodeBody[model.SearchCoverage](t, answer)
	for _, counts := range []*model.SearchCoverageCounts{&report.Total, &report.Kinds.Issue, &report.Kinds.DocumentBlock,
		&report.Kinds.CommentBlock, &report.Kinds.MessageBlock, &report.Kinds.AskPart} {
		if counts.OldestLackingSeconds != nil {
			counts.OldestLackingSeconds = new(int64)
		}
	}
	return report
}

func requireTheOwnersCoverage(t *testing.T, when string, owners, requests http.Handler, login string) {
	t.Helper()
	for range 5 {
		before := coverageCounts(t, owners, login)
		got := coverageCounts(t, requests, login)
		if after := coverageCounts(t, owners, login); !reflect.DeepEqual(before, after) {
			continue
		}
		if !reflect.DeepEqual(got, before) {
			t.Errorf("%s, %s reads the coverage %+v through the request role, want the owner's %+v", when, login, got, before)
		}
		return
	}
	t.Fatalf("%s, the owner's coverage changed between its two reads in each of 5 tries", when)
}

func requireNoCoverage(t *testing.T, when string, handler http.Handler, login string) {
	t.Helper()
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, coverageRoute, nil, login)
	if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), `"code":"NOT_FOUND"`) {
		t.Errorf("%s, %s reads the coverage: status=%d body=%s, want 404 NOT_FOUND", when, login, refused.Code, refused.Body.String())
	}
}

// TestTheSearchCoverageAnswersARequestAsTheTablesOwner: on the request role, GET /api/v2/search-coverage answers an open
// member who sees every project the counts that the owner's pool answers, from the older counts and from the search
// upkeep's, which no request may read. A limited member who sees every project, and an open member who does not, is
// refused 404 on both pools.
func TestTheSearchCoverageAnswersARequestAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	for _, email := range []string{apitest.AccessOwner, apitest.AccessFull} {
		testserver.SeedMember(t, database, deps, email, "full", "")
	}
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	for _, project := range []string{"SHOWN", "HIDDEN"} {
		f.Project(t, project)
		testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", project)
	}
	roles := &atomic.Pointer[storetest.RequestRoles]{}
	roles.Store(&storetest.RequestRoles{})
	requests := testserver.WatchedRoutesOnRequests(t, database, served, roles, http.MethodGet+" "+coverageRoute)

	stage := "every project public"
	for _, login := range []string{apitest.AccessOwner, apitest.AccessFull} {
		requireTheOwnersCoverage(t, stage, handler, requests, login)
	}
	for _, pool := range []http.Handler{handler, requests} {
		requireNoCoverage(t, stage+", a limited member who sees every project", pool, apitest.AccessRestricted)
	}
	requireRequestRole(t, roles, stage)

	f.MakePrivate(t, "HIDDEN")
	stage = "HIDDEN private"
	requireTheOwnersCoverage(t, stage, handler, requests, apitest.AccessOwner)
	for _, pool := range []http.Handler{handler, requests} {
		requireNoCoverage(t, stage+", an open member who does not see HIDDEN", pool, apitest.AccessFull)
		requireNoCoverage(t, stage+", a limited member who sees every project", pool, apitest.AccessRestricted)
	}
	requireRequestRole(t, roles, stage)

	apitest.SeedExec(t, database, "drop the kept count triggers", kepttriggers.DropSQL)
	apitest.ApplySearchUpkeep(t, database)
	stage = "the search upkeep, HIDDEN private"
	requireTheOwnersCoverage(t, stage, handler, requests, apitest.AccessOwner)
	requireNoCoverage(t, stage+", a limited member who sees every project", requests, apitest.AccessRestricted)
	requireRequestRole(t, roles, stage)
}
