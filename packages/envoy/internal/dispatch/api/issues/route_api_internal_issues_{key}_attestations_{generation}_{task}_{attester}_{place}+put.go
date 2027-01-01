package issues

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type attestationQuery struct {
	Repository  string `query:"repository" description:"The repository of the task's own pull request, as owner/name. It comes with pull_request or not at all."`
	PullRequest int    `query:"pull_request" description:"The number of the task's own pull request. It comes with repository or not at all."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Description: "Record the verdict that step {place} of task {attester} gave on task {task} in the plan's generation {generation}. " +
			"Without a query, the record names no pull request. With repository and pull_request, it is the record of that pull request. " +
			"One of the two alone is 400 STEP_INPUT. The ids of the two plan blocks in the body are part of the record's key. " +
			"A write with an earlier attempt and entry does not replace a later verdict.",
		Resource: "attestations", Kind: core.KindItemForAPI, Key: "{generation}/{task}/{attester}/{place}",
		Query: attestationQuery{},
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: attestationInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		By: core.CaseChoice{
			Fields: []string{"repository", "pull_request"}, Names: []string{"task", "pull_request"}, Finds: []string{"owner", "repo"},
			Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
				named, numbered := sent.Has("repository"), sent.Has("pull_request")
				if !named && !numbered {
					return "task", nil
				}
				if !named || !numbered {
					return "", core.Errorf(apicode.StepInput, "repository and pull_request name the pull request together, and this request names one of them")
				}
				owner, repo, _ := strings.Cut(sent.Text("repository"), "/")
				if owner == "" || repo == "" || strings.Contains(repo, "/") {
					return "", core.Errorf(apicode.StepInput, "repository must be a repository as owner/name")
				}
				sent.Find("owner", owner)
				sent.Find("repo", repo)
				return "pull_request", nil
			},
		},
		Cases: core.Cases{
			"task":         {Entry: attestationRow(s)},
			"pull_request": {Path: map[string]string{"owner": "owner", "repo": "repo", "number": "pull_request"}, Entry: pullRequestAttestationRow(s), Takes: []string{"repository"}},
		},
		RefusalForm: core.RefusalProblem,
	}
})
