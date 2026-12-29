package api

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences, store.OwnerRecordsConfiguredDeploy, store.OwnerAppendsDeployWritten, store.OwnerStoresPullRequestHeads},
		Method:     http.MethodPost, Pattern: "/deploys", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightOpenOnly,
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
			"row with no GitHub read, even where GitHub no longer holds the commit. If this caller cannot read " +
			"the records of the repository, or cannot see every deploy of the program, the route returns one " +
			"neutral 409 DEPLOY_NOT_NEWEST before any stored-deploy comparison or GitHub read, including repeats, " +
			"and a program with no deploy where the repository's records are not readable. Nothing is written. " +
			"To a caller who cannot see every project, the same answer refuses, after the GitHub read and in every " +
			"repository, a commit that Dispatch knows neither on the default branch nor in a pull request. " +
			"The configured recorder for this repository and program is exempt. A deploy is a deployment-wide " +
			"fact, so a credential scoped to one project is refused it.",
		Handler:  s.createDeployV2,
		Resource: "deploys", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: deployInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: displaymodel.Deploy{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: displaymodel.Deploy{}}},
		},
		Scope:                 scopeDeployment,
		DeploysScope:          true,
		AuthorizeStoredAnswer: s.authorizeStoredDeployV2,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput},
			{Condition: apicode.DeployRecorderRowNotGranted, Code: apicode.DeploysOnlyToken},
			{Condition: apicode.DeployCommitAbsent, Code: apicode.DeployCommitUnknown},
			{Condition: apicode.DeployOlderThanCurrent, Code: apicode.DeployNotNewest},
			{Condition: apicode.DeployRepositoryClosed, Code: apicode.DeployNotNewest},
			{Condition: apicode.DeployProgramHoldsHiddenRow, Code: apicode.DeployNotNewest},
			{Condition: apicode.DeployCommitNotKnown, Code: apicode.DeployNotNewest},
		},
	}
})
