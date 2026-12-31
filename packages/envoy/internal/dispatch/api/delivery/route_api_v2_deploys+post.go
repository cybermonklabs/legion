package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/deploys", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Description: "Record a program's deployed build: repo is the " +
			"owner/repo the program is built from, program 1 to 64 lowercase letters, digits or hyphens, commit the " +
			"build's commit, " + commitid.Words + ", and deployed_at no more than five minutes ahead (the " +
			"time of the request where the body names none). generation, image_digest and config_fingerprint are " +
			"optional: generation an integer of 1 or more, image_digest sha256: and 64 lowercase hexadecimal " +
			"characters, config_fingerprint 1 to 128 characters. A deploy that names a generation is keyed by its " +
			"program and its generation: a new generation is a new deploy whatever its commit, so a roll of one build " +
			"with a new config opens a new observation window, and the same generation again answers 200 the stored " +
			"deploy. Answers 201 the new deploy, its writer the credential's own identity, and 200 the program's " +
			"current deploy where a body with no generation names that build again. 400 " +
			"DEPLOY_INPUT for a value the record does not take, 400 DEPLOY_COMMIT_UNKNOWN where GitHub proves the " +
			"repository holds no such commit, and 409 DEPLOY_NOT_NEWEST for a deploy older than the program's " +
			"current one, a new generation among them, or a generation below the program's newest. A repeat, the " +
			"program's current commit again or a stored generation at its own commit, is answered from the stored " +
			"row with no GitHub read, even where GitHub no longer holds the commit. A deploy is a " +
			"deployment-wide fact, so a credential scoped to one project is refused it.",
		Going:    goingapi.Declared{Row: "Record a deployed build", Words: map[string]string{"commit": "commit", "config_fingerprint": "configuration fingerprint", "generation": "generation", "image_digest": "image digest", "program": "program", "repo": "repository", "url": "address"}, Example: "record that build 812 is deployed to production"},
		Handler:  (&Server{Server: s}).createDeployV2,
		Resource: "deploys", Kind: core.KindCollectionForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: DeployInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: model.Deploy{},
			Also: []core.RouteAnswer{{Status: http.StatusOK, Body: model.Deploy{}}},
		},
		Scope:        core.ScopeDeploymentForAPI,
		DeploysScope: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput},
			{Condition: apicode.DeployRecorderRowNotGranted, Code: apicode.DeploysOnlyToken},
			{Condition: apicode.DeployCommitAbsent, Code: apicode.DeployCommitUnknown},
			{Condition: apicode.DeployOlderThanCurrent, Code: apicode.DeployNotNewest},
		},
		RefusalForm: core.RefusalProblem,
	}
})
