package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/deploys", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Record a program's deployed build: repo is the " +
			"owner/repo the program is built from, program 1 to 64 lowercase letters, digits or hyphens, commit the " +
			"build's commit, " + commitid.Words + ", and deployed_at no more than five minutes ahead (the " +
			"time of the request where the body names none). generation, image_digest and config_fingerprint are " +
			"optional: generation an integer of 1 or more, image_digest sha256: and 64 lowercase hexadecimal " +
			"characters, config_fingerprint 1 to 128 characters. The rules of this paragraph are those of a body " +
			"with no apply_receipt; a body with one follows the receipt paragraph below. A deploy that names a " +
			"generation is keyed by its " +
			"program and its generation: a new generation is a new deploy whatever its commit, so a roll of one " +
			"build with a new config opens a new observation window where that row becomes current, and the same " +
			"generation again answers 200 the stored " +
			"deploy. Answers 201 the new deploy, its writer the credential's own identity, and 200 the program's " +
			"current deploy where a body with no generation names that build again. Once the pair holds a receipt, " +
			"a body with no receipt that would store a new row is stored as history, and 201 says the row is " +
			"stored, not that it is current: order_outcome below says which. 400 " +
			"DEPLOY_INPUT for a value the record does not take, 400 DEPLOY_COMMIT_UNKNOWN where GitHub proves the " +
			"repository holds no such commit, and 409 DEPLOY_NOT_NEWEST for a deploy older than the program's " +
			"current one, a new generation among them, or a generation below the program's newest. A repeat, the " +
			"program's current commit again or a stored generation at its own commit, is answered from the stored " +
			"row with no GitHub read, even where GitHub no longer holds the commit. A new deploy (201) appends one " +
			"deploy.written in the same transaction on each project that names the repository as its default or as " +
			"one of its issues' own. Its payload is the row's stored members as the write left them, without the " +
			"receipt or order_outcome that this route answers, and current, true where the program's current build is " +
			"that row after the write; it notifies nobody. After the commit, a new deploy that became its program's " +
			"current one appends one deploy.recorded, {repo, program, commit, deployed_at, source}, on each open issue " +
			"of the repository that recorded, or whose check has, an unretracted result of a production or graph check " +
			"that names this program or none, and publishes it on the issue's topic. An open issue of the repository " +
			"with no such result waits for its first one where the newest version of its Verification document holds a " +
			"production or graph check, of when after_merge or default_branch, that names this program. It gets one " +
			"deploy.recorded of the program for each newest merge of its own in the repository, from the next deploy " +
			"whose commit is the merge commit of a stored pull request that merged into the same branch, and no " +
			"earlier than that merge. The issues that wait hear a deploy after the issues with a result, a few at a " +
			"time over the next minutes. A 200 appends neither. A deploy is a " +
			"deployment-wide fact, so a credential scoped to one project is refused it." +
			"\n\n" +
			"apply_receipt records the Apply a verifier proved: origin_repository_id, run_id and run_attempt of the " +
			"workflow run, each a positive decimal number as a string, record_key, 1 to 64 lowercase letters, digits " +
			"or hyphens, naming the Apply within that attempt, and archive_digest, sha256: and 64 lowercase " +
			"hexadecimal characters. With it, this repository and program's configured recorder is the only writer " +
			"(403 DEPLOY_RECEIPT_FORBIDDEN; a deploy token that proves another session or service than the " +
			"configured one is 403 DEPLOYS_ONLY_TOKEN before that), origin_repository_id must be the deployment's " +
			"configured origin " +
			"repository, deployed_at is required and is the Apply's completion, and no generation is taken (400 " +
			"DEPLOY_RECEIPT_INVALID). The durable key, the receipt with this repo and program, holds one row for " +
			"ever: the same key with the same facts answers 200 the stored row, and with another commit, " +
			"completion, url, image digest, configuration fingerprint, archive digest or writer 409 " +
			"DEPLOY_RECEIPT_CONFLICT. An Apply completed strictly after the program's current one, at the " +
			"microsecond Dispatch stores, becomes current; an earlier one, and one in the same stored microsecond, " +
			"is stored as history alone. order_outcome says which: current, superseded, " +
			"same_clock, or order_unresolved where no proved completion orders the two. adopts names one existing " +
			"row of this repository and program, with no receipt, this Apply's commit, deployed_at and url, this " +
			"caller as its writer and no generation, image_digest or config_fingerprint: the receipt claims that row " +
			"instead of writing a second, answers 200 already_stored, and neither promotes nor demotes the current " +
			"build. Before the deployment admits receipts, a post carrying apply_receipt is 409 " +
			"DEPLOY_RECEIPTS_NOT_ADMITTED.",
		Handler:  (&Server{Server: s}).createDeployV2,
		Resource: "deploys", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: DeployInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: model.Deploy{},
			Also: []routing.StatusBody{{Status: http.StatusOK, Body: model.Deploy{}}},
		},
		Scope:        routing.ScopeDeployment,
		DeploysScope: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal,
			{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput},
			{Condition: apicode.DeployRecorderRowNotGranted, Code: apicode.DeploysOnlyToken},
			{Condition: apicode.DeployCommitAbsent, Code: apicode.DeployCommitUnknown},
			{Condition: apicode.DeployOlderThanCurrent, Code: apicode.DeployNotNewest},
			{Condition: apicode.DeployReceiptWriterNotGranted, Code: apicode.DeployReceiptForbidden},
			{Condition: apicode.DeployReceiptUnprovable, Code: apicode.DeployReceiptInvalid},
			{Condition: apicode.DeployReceiptKeyTaken, Code: apicode.DeployReceiptConflict},
			{Condition: apicode.DeployReceiptsHeld, Code: apicode.DeployReceiptsNotAdmitted},
		},
	}
})
