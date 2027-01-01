package delivery

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1Deploys = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/deploys",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightOpenOnly,
	Description: "Record a program's deployed build {repo, program, commit, deployed_at?, url?, generation?, image_digest?, config_fingerprint?, apply_receipt?}; 201 carries the new deploy and its credential-resolved writer, 200 the unchanged current build, or the stored deploy of a generation named again, 400 DEPLOY_INPUT, DEPLOY_COMMIT_UNKNOWN or DEPLOY_RECEIPT_INVALID, 403 DEPLOY_RECEIPT_FORBIDDEN, 409 DEPLOY_NOT_NEWEST, DEPLOY_RECEIPT_CONFLICT or DEPLOY_RECEIPTS_NOT_ADMITTED. A deploy that names a generation (1 or more) is keyed by its program and its generation: a new generation is a new deploy whatever its commit, and one below the program's newest, or deployed before the program's current deploy, is 409. image_digest is sha256: and 64 lowercase hexadecimal characters, config_fingerprint 1 to 128 characters. A project-scoped credential cannot write a deployment-wide fact." +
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
		"recorded_by comes from the credential, not the request body. An unbound personal token records its " +
		"proved account and the token ID, name and scopes in act. A credential that proves a nonempty session " +
		"keeps that session as the writer. This field records audit attribution and does not grant person " +
		"scope.\n\n" +
		"A new deploy gives 201 {deploy}. A deploy with no generation and no apply_receipt keeps the rule of the " +
		"senders deployed before generations: a repeat of the current commit gives 200 {deploy} with the unchanged " +
		"row, and a different build older than the current deploy gives 409 DEPLOY_NOT_NEWEST. A deploy with a " +
		"generation is keyed by its repository, program and generation: the same generation again gives 200 with " +
		"the stored row, a generation below the program's newest gives 409 DEPLOY_NOT_NEWEST, a new generation whose " +
		"time precedes the program's current deploy gives 409 DEPLOY_NOT_NEWEST too, and any other generation " +
		"records a new deploy whatever its commit, so a roll of the same build with a new config opens a new " +
		"observation window where that row becomes current. Once the pair holds an Apply receipt, a post with " +
		"no receipt that would store a new row is stored as history instead, answers order_unresolved and " +
		"leaves current where the receipts put it; a repeat and a refusal of an older build answer as above. " +
		"The record takes the advisory lock of its repository and program and no " +
		"issue-owner lock.\n\n" +
		"apply_receipt records the Apply a verifier proved: origin_repository_id, run_id and run_attempt of the " +
		"workflow run, each a positive decimal number as a string, record_key, 1 to 64 lowercase letters, digits " +
		"or hyphens, and archive_digest, sha256: and 64 lowercase hexadecimal characters. With it, this " +
		"repository and program's configured recorder is the only writer (403 DEPLOY_RECEIPT_FORBIDDEN; a deploy " +
		"token that proves another session or service than the configured one is 403 DEPLOYS_ONLY_TOKEN before " +
		"that), origin_repository_id must be the deployment's configured origin repository, deployed_at is " +
		"required and " +
		"is the Apply's completion, and no generation is taken (400 DEPLOY_RECEIPT_INVALID). The durable key, the " +
		"receipt with this repo and program, holds one row for ever: the same key with the same facts answers 200 " +
		"the stored row, and with another commit, completion, url, image digest, configuration fingerprint, " +
		"archive digest or writer 409 DEPLOY_RECEIPT_CONFLICT. Any other receipt stores its own row " +
		"and answers 201, the same commit again and an Apply older than the current build included; neither " +
		"rule of the senders before receipts applies to it. adopts, optional, names one existing row of this " +
		"repository and program, with no receipt, this Apply's commit, deployed_at and url, this caller as its " +
		"writer and no generation, image_digest or config_fingerprint: the receipt claims that row instead of " +
		"writing a second, answers 200 already_stored, and neither promotes nor demotes the current build. Before " +
		"the deployment admits receipts, a post carrying apply_receipt is 409 DEPLOY_RECEIPTS_NOT_ADMITTED.\n\n" +
		"Once the pair holds a receipt, 201 says the row is stored, not that it is current. order_outcome on the " +
		"answered deploy says which: current where the Apply completed strictly after the current build's at the " +
		"microsecond Dispatch stores, superseded where it completed earlier, same_clock where the two completed " +
		"in the same stored microsecond, and order_unresolved where no proved completion orders the two. Only " +
		"current moves the current build.\n\n" +
		"The delivery timeline records program delivery after the configured production job succeeds, from the " +
		"intake and the reconcile, under that same lock. The workflow run's conclusion alone does not establish job " +
		"success.\n\n" +
		"Each new deploy this route records, and each deploy row the delivery timeline writes or a rerun moves, " +
		"appends one deploy.written in the same transaction on each project that names the deploy's repository " +
		"as its default or as one of its issues' own, under those projects' owner locks. Its payload is the " +
		"row's stored members as the write left them, without the receipt or order_outcome this route answers, " +
		"and current, true where the program's current build is that row after the write. It notifies nobody. " +
		"A repeat appends none.\n\n" +
		"Every new deploy this route records that becomes its program's current deploy owes one deploy.recorded " +
		"event per affected open issue, a config-only roll at a new generation included; a stored row that does " +
		"not become current owes none. A deploy the delivery timeline records owes them when its commit is " +
		"not its program's current deploy's, except in the repository's first such pass, which records every " +
		"earlier deploy run at once (delivery.RecordProductionDeploys). " +
		fmt.Sprintf("The deploy fan-out worker appends them after the record commits, in batches of %d issues, each "+
			"batch under those issues' owner locks. ", delivery.DeployFanOutBatch) +
		"Recipients include the " +
		"recording issue and check owner of each unretracted stored live result in that repository for this " +
		"program or no named program. The payload is {repo, program, commit, deployed_at, source}. It does " +
		"not give a check verdict.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).createDeploy(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodPost, "/deploys"),
	WriteClass:   routing.ScopeDeployment,
	DeploysScope: true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: deployResponse{}, Request: DeployInput{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: deployResponse{}}},
	},
})
