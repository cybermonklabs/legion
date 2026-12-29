package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences, store.OwnerRecordsConfiguredDeploy, store.OwnerAppendsDeployWritten, store.OwnerStoresPullRequestHeads},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/deploys",
	Caller:     callerRule{Kind: callerSignedIn},
	Sight:      sightOpenOnly,
	Description: "Record a program's deployed build {repo, program, commit, deployed_at?, url?, generation?, image_digest?, config_fingerprint?}; 201 carries the new deploy and its credential-resolved writer, 200 the unchanged current build, or the stored deploy of a generation named again, 400 DEPLOY_INPUT or DEPLOY_COMMIT_UNKNOWN, 409 DEPLOY_NOT_NEWEST. A deploy that names a generation (1 or more) is keyed by its program and its generation: a new generation is a new deploy whatever its commit, and one below the program's newest, or deployed before the program's current deploy, is 409. image_digest is sha256: and 64 lowercase hexadecimal characters, config_fingerprint 1 to 128 characters. A project-scoped credential cannot write a deployment-wide fact." +
		"\n\n" +
		"Use dispatch deploy or send {repo, program, commit, deployed_at?, url?, generation?, image_digest?, " +
		"config_fingerprint?} directly to this route. generation is an integer of 1 or more; each of the three is " +
		"optional, and a value that breaks its rule is 400 DEPLOY_INPUT.\n\n" +
		"Use owner/repo for repo. Dispatch converts it to lowercase.\n\n" +
		fmt.Sprintf("program must match %s. commit must have %s.\n\n",
			deployProgram.String(), commitid.Words) +
		"If deployed_at is absent, Dispatch uses the server clock. A time more than five minutes ahead gives " +
		"400 DEPLOY_INPUT.\n\n" +
		"Dispatch gives 400 DEPLOY_COMMIT_UNKNOWN only when GitHub proves the repository lacks the commit. A " +
		"failed GitHub read does not prove absence. A repeat, the program's current commit again or a stored " +
		"generation at its own commit, is answered from the stored row with no GitHub read, even where GitHub " +
		"no longer holds the commit.\n\n" +
		"If this caller cannot read the records of the repository, or cannot see every deploy of the program, " +
		"the route returns one neutral 409 DEPLOY_NOT_NEWEST before any stored-deploy comparison or GitHub " +
		"read. This includes repeats, and a program with no deploy where the repository's records are not " +
		"readable. Nothing is written. To a caller who cannot see every project, the same answer refuses, after " +
		"the GitHub read and in every repository, a commit that Dispatch knows neither on the default branch " +
		"nor in a pull request. The configured recorder for this repository and program is exempt.\n\n" +
		"recorded_by comes from the credential, not the request body. An unbound personal token records its " +
		"proved account and the token ID, name and scopes in act. A credential that proves a nonempty session " +
		"keeps that session as the writer. This field records audit attribution and does not grant person " +
		"scope.\n\n" +
		"A new deploy gives 201 {deploy}. A deploy with no generation keeps the rule of the senders deployed " +
		"before generations: a repeat of the current commit gives 200 {deploy} with the unchanged row, and a " +
		"different build older than the current deploy gives 409 DEPLOY_NOT_NEWEST. A deploy with a generation " +
		"is keyed by its repository, program and generation: the same generation again gives 200 with the stored " +
		"row, a generation below the program's newest gives 409 DEPLOY_NOT_NEWEST, a new generation whose time " +
		"precedes the program's current deploy gives 409 DEPLOY_NOT_NEWEST too, and any other generation records a " +
		"new deploy whatever its commit, so a roll of the same build with a new config opens a new observation " +
		"window. The record takes the advisory lock of its repository and program and no issue-owner lock.\n\n" +
		"The delivery timeline records program delivery after the configured production job succeeds, from the " +
		"intake and the reconcile, under that same lock. The workflow run's conclusion alone does not establish job " +
		"success.\n\n" +
		"Each new deploy this route records, and each deploy row the delivery timeline writes or a rerun moves, " +
		"appends one deploy.written in the same transaction on each project that names the deploy's repository " +
		"as its default or as one of its issues' own, under those projects' owner locks, whether or not the " +
		"caller sees the project. The answer names no such project. Its payload is the row as written, the deploy " +
		"this route answers, and it notifies nobody. A repeat appends none.\n\n" +
		"Every new deploy this route records owes one deploy.recorded event per affected open issue, a config-only " +
		"roll at a new generation included. A deploy the delivery timeline records owes them when its commit is " +
		"not its program's current deploy's, except in the repository's first such pass, which records every " +
		"earlier deploy run at once (delivery.RecordProductionDeploys). " +
		fmt.Sprintf("The deploy fan-out worker appends them after the record commits, in batches of %d issues, each "+
			"batch under those issues' owner locks. ", delivery.DeployFanOutBatch) +
		"Recipients include the " +
		"recording issue and check owner of each unretracted stored live result in that repository for this " +
		"program or no named program. The payload is {repo, program, commit, deployed_at, source}. It does " +
		"not give a check verdict.",
	Handler:      (*server).createDeploy,
	Successor:    successorIs(http.MethodPost, "/deploys"),
	WriteClass:   scopeDeployment,
	DeploysScope: true,
	Shape: routeShape{
		Status: http.StatusCreated, Response: deployResponse{}, Request: deployInput{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: deployResponse{}}},
	},
})
