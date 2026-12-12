package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/deploys", Auth: authAny, Versions: onlyV2,
		Description: "Record a program's deployed build: repo is the " +
			"owner/repo the program is built from, program 1 to 64 lowercase letters, digits or hyphens, commit the " +
			"40 lowercase hexadecimal characters of the build, and deployed_at no more than five minutes ahead (the " +
			"time of the request where the body names none). generation, image_digest and config_fingerprint are " +
			"optional: generation an integer of 1 or more, image_digest sha256: and 64 lowercase hexadecimal " +
			"characters, config_fingerprint 1 to 128 characters. A deploy that names a generation is keyed by its " +
			"program and its generation: a new generation is a new deploy whatever its commit, so a roll of one build " +
			"with a new config opens a new observation window, and the same generation again answers 200 the stored " +
			"deploy. Answers 201 the new deploy, its writer the credential's own identity, and 200 the program's " +
			"current deploy where a body with no generation names that build again. 400 " +
			"DEPLOY_INPUT for a value the record does not take, 400 DEPLOY_COMMIT_UNKNOWN where GitHub proves the " +
			"repository holds no such commit, and 409 DEPLOY_NOT_NEWEST for a deploy older than the program's " +
			"current one, a new generation among them, or a generation below the program's newest. A deploy is a " +
			"deployment-wide fact, so a credential scoped to one project is refused it. " +
			"Dispatch lowercases repo and applies known repository renames. A failed GitHub read does not prove the commit absent. " +
			"recorded_by comes from the credential, never the body. An unbound personal token records its proved account and token ID, name and scopes in act. " +
			"A credential proving a nonempty session keeps that session as writer. This audit attribution grants no person scope. " +
			"A generation is keyed within its repository and program. The record takes only that repository/program advisory lock, not an issue-owner lock. " +
			"The Delivery intake and reconcile record production delivery under the same lock, after the configured production job succeeds. " +
			"A workflow run's conclusion alone does not prove that job succeeded. " +
			"Every new deploy recorded here owes one deploy.recorded event per affected open issue, including a config-only roll at a new generation. " +
			"Delivery-recorded deploys owe these events when their commit differs from the current deploy, except its first pass, which records earlier deploy runs together. " +
			fmt.Sprintf("The worker appends these events after commit in batches of %d issues, under each batch's issue-owner locks. ", delivery.DeployFanOutBatch) +
			"Recipients include the recording issue and check owner of each unretracted stored production or graph result in that repository, for this program or no named program. " +
			"The payload is {repo, program, commit, deployed_at, source}. It gives no check verdict. The v2 response is the deploy itself, not a deploy wrapper.",
		Handler:  s.createDeployV2,
		Resource: "deploys", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: deployInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: displaymodel.Deploy{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: displaymodel.Deploy{}}},
		},
		Scope: scopeDeployment,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput},
			{Condition: apicode.DeployCommitAbsent, Code: apicode.DeployCommitUnknown},
			{Condition: apicode.DeployOlderThanCurrent, Code: apicode.DeployNotNewest},
		},
	}
})
