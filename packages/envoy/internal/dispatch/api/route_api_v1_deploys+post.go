package api

import (
	"fmt"
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/deploys",
	Auth:    authAny,
	Description: "Record a program's deployed build {repo, program, commit, deployed_at?, url?, generation?, image_digest?, config_fingerprint?}; 201 carries the new deploy and its credential-resolved writer, 200 the unchanged current build, or the stored deploy of a generation named again, 400 DEPLOY_INPUT or DEPLOY_COMMIT_UNKNOWN, 409 DEPLOY_NOT_NEWEST. A deploy that names a generation (1 or more) is keyed by its program and its generation: a new generation is a new deploy whatever its commit, and one below the program's newest, or deployed before the program's current deploy, is 409. image_digest is sha256: and 64 lowercase hexadecimal characters, config_fingerprint 1 to 128 characters. A project-scoped credential cannot write a deployment-wide fact." +
		"\n\n" +
		"Use dispatch deploy or send {repo, program, commit, deployed_at?, url?} directly to this route.\n\n" +
		"Use owner/repo for repo. Dispatch converts it to lowercase and applies known repository renames.\n\n" +
		fmt.Sprintf("program must match %s. commit must have %d lowercase hexadecimal characters.\n\n",
			deployProgram.String(), resultCommitHexLength) +
		"If deployed_at is absent, Dispatch uses the server clock. A time more than five minutes ahead gives " +
		"400 DEPLOY_INPUT.\n\n" +
		"Dispatch gives 400 DEPLOY_COMMIT_UNKNOWN only when GitHub proves the repository lacks the commit. A " +
		"failed GitHub read does not prove absence.\n\n" +
		"recorded_by comes from the credential, not the request body. An unbound personal token records its " +
		"proved account and the token ID, name and scopes in act. A credential that proves a nonempty session " +
		"keeps that session as the writer. This field records audit attribution and does not grant person " +
		"scope.\n\n" +
		"A new deploy gives 201 {deploy}. A repeat of the current commit gives 200 {deploy} with the " +
		"unchanged row. A different build older than the current deploy gives 409 DEPLOY_NOT_NEWEST.\n\n" +
		"The delivery timeline records program delivery after the configured production job succeeds. The " +
		"workflow run's conclusion alone does not establish job success.\n\n" +
		"A new API record publishes one deploy.recorded event per affected open issue. A delivery timeline " +
		"record also publishes these events when it changes the commit, except during the repository's " +
		"initial delivery import. Recipients include the " +
		"recording issue and check owner of each unretracted stored live result in that repository for this " +
		"program or no named program. The payload is {repo, program, commit, deployed_at, source}. It does " +
		"not give a check verdict.",
	Handler:    (*server).createDeploy,
	Successor:  successorIs(http.MethodPost, "/deploys"),
	WriteClass: scopeDeployment,
	Shape: routeShape{
		Status: http.StatusCreated, Response: deployResponse{}, Request: deployInput{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: deployResponse{}}},
	},
})
