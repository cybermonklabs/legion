//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// The people of a HiddenResultsRig. The outsider sees every public project, and the limited person sees only the project
// that owns the checks. The writer records a result without a role on an issue of the other project.
const (
	HiddenResultsMember   = apitest.BrokerTestPerson
	HiddenResultsOutsider = "bob"
	HiddenResultsLimited  = "carol@example.com"
	HiddenResultsWriter   = "dave@example.com"
)

const hiddenRetractionReason = "the-hidden-retraction-reason"

// HiddenResultsRig records results of a visible issue's checks on an issue of another project, which MakePrivate hides.
type HiddenResultsRig struct {
	*PrivateProjectRig
}

func NewHiddenResultsRig(t *testing.T) HiddenResultsRig {
	t.Helper()
	rig := HiddenResultsRig{NewPrivateProjectRig(t, ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(base, commit string) (int, string) {
			switch {
			case base == apitest.StrayCommit && commit == apitest.MergeCommit:
				return http.StatusBadGateway, "Bad Gateway"
			case base == "main" && commit != apitest.HeadCommit && commit != apitest.NewHeadCommit,
				base == apitest.IntegrationCommit && commit == apitest.MergeCommit:
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}))}
	SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	SeedMember(t, rig.Database, rig.Deps, HiddenResultsOutsider, "full", "")
	SeedMember(t, rig.Database, rig.Deps, HiddenResultsLimited, "restricted", apitest.BrokerTestProject)
	SeedMember(t, rig.Database, rig.Deps, HiddenResultsWriter, "full", apitest.PrivateTestProject)
	return rig
}

// Verified files an issue whose Verification document holds verification, and a child of it in the other project.
func (rig HiddenResultsRig) Verified(t *testing.T, title, verification string) (owner, hidden string) {
	t.Helper()
	owner = rig.Issue(t, apitest.BrokerTestProject, title, nil)
	return owner, rig.Recorder(t, owner, verification)
}

// Recorder gives owner the Verification document verification, and files a child of owner in the other project.
func (rig HiddenResultsRig) Recorder(t *testing.T, owner, verification string) string {
	t.Helper()
	apitest.CloseCheckDocument(t, rig.Handler, owner, verification)
	AwaitSettledDocuments(t, rig.Database)
	return rig.Issue(t, apitest.PrivateTestProject, "Records results of "+owner, map[string]any{"parent": owner})
}

// Merged stores a merged pull request of owner and returns its head.
func (rig HiddenResultsRig) Merged(t *testing.T, owner string, number int) string {
	t.Helper()
	apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{
		Repo: apitest.CloseCheckRepo, Number: number, State: "merged", Issue: owner, MergedAt: &apitest.MergedHeadsAt,
	})
	return fmt.Sprintf("%040d", number)
}

// Record records on issue a result of owner's check, and returns its ID.
func (rig HiddenResultsRig) Record(t *testing.T, owner, issue, check, role, verdict, commit string) string {
	t.Helper()
	body := apitest.ResultBody("dispatch://"+owner+"/artifact/verification-md#b-"+check, verdict, commit, map[string]any{
		"role": role, "observed": "observed on " + issue,
	})
	if verdict == "fail" {
		body["failed"] = 1
	}
	var response *httptest.ResponseRecorder
	if role == "" && issue != owner {
		response = apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, HiddenResultsWriter)
	} else {
		response = RecordResult(t, rig.Handler, issue, body)
	}
	apitest.RequireTaken(t, "record "+verdict+" of "+check+" on "+issue, response, http.StatusCreated)
	return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
}

func (rig HiddenResultsRig) Retract(t *testing.T, result string) {
	t.Helper()
	apitest.RequireTaken(t, "retract "+result, rig.AsPerson(t, http.MethodPost, "/api/v1/results/"+result+"/retract",
		map[string]any{"reason": hiddenRetractionReason}), http.StatusCreated)
}

func (rig HiddenResultsRig) Finish(t *testing.T, issue string) {
	t.Helper()
	apitest.RequireTaken(t, "finish "+issue, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "done"}), http.StatusOK)
}

// RequireHidesResults fails where body names hiddenIssue, one of its results, or who recorded or retracted one.
func RequireHidesResults(t *testing.T, what, body, hiddenIssue string, results ...string) {
	t.Helper()
	for _, word := range append([]string{hiddenIssue, "tester", HiddenResultsWriter, hiddenRetractionReason}, results...) {
		if strings.Contains(body, word) {
			t.Errorf("%s names %q, which comes from a hidden result: %s", what, word, body)
		}
	}
}
