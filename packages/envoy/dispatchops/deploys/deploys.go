// Package deploys declares Dispatch's deploys: which build of each program of a repository runs, and who
// recorded it.
package deploys

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("deploys", routing.Policy{
	Resource: "deploys",
	Kind:     routing.KindCollection,
	Versions: routing.OnlyV2,
})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/deploys",
		Description: "The programs' current deploys in the repository repo= names (owner/repo; any other value, " +
			"none among them, is 400 DEPLOY_INPUT), ordered by program, each with its source, its writer, its " +
			"workflow run attempt, known or unknown, and the generation, image_digest and config_fingerprint its " +
			"sender gave, each absent where it gave none. program, origin_repository_id, run_id, run_attempt and " +
			"record_key together read instead the one row that durable Apply key names, with its receipt and its " +
			"order_outcome, and answer no row where the key holds none; any of the five without the others is 400 " +
			"DEPLOY_INPUT. limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightOpenOnly,
		Read:   routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: []apicode.Refusal{
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			inputInvalid,
		},
	},
})

var Create = routing.Declare(Operations, routing.Operation[CreateInput, Answer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/deploys",
		DefaultStatus: http.StatusCreated,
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
			"that names this program or none, and publishes it on the issue's topic. A 200 appends neither. A deploy is a " +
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
	},
	Policy: routing.Policy{
		Caller:       routing.Caller{Kind: routing.CallerSignedIn},
		Sight:        routing.SightOpenOnly,
		Scope:        routing.ScopeDeployment,
		DeploysScope: true,
		KeptAnswer:   routing.KeptNoProject,
		Refusals: []apicode.Refusal{
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			inputInvalid,
			{Condition: apicode.DeployRecorderRowNotGranted, Code: apicode.DeploysOnlyToken},
			{Condition: apicode.DeployCommitAbsent, Code: apicode.DeployCommitUnknown},
			{Condition: apicode.DeployOlderThanCurrent, Code: apicode.DeployNotNewest},
			{Condition: apicode.DeployReceiptWriterNotGranted, Code: apicode.DeployReceiptForbidden},
			{Condition: apicode.DeployReceiptUnprovable, Code: apicode.DeployReceiptInvalid},
			{Condition: apicode.DeployReceiptKeyTaken, Code: apicode.DeployReceiptConflict},
			{Condition: apicode.DeployReceiptsHeld, Code: apicode.DeployReceiptsNotAdmitted},
		},
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusOK, Body: model.Deploy{}}}},
})

var inputInvalid = apicode.Refusal{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput}

type ListInput struct {
	routing.Chain
	Limit              int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset             int    `query:"offset" minimum:"0" default:"0"`
	Repo               string `query:"repo" allowEmptyValue:"true"`
	Program            string `query:"program" allowEmptyValue:"true"`
	OriginRepositoryID string `query:"origin_repository_id" allowEmptyValue:"true"`
	RunID              string `query:"run_id" allowEmptyValue:"true"`
	RunAttempt         string `query:"run_attempt" allowEmptyValue:"true"`
	RecordKey          string `query:"record_key" allowEmptyValue:"true"`
}

type CreateInput struct {
	routing.Chain
	Body DeployInput
}

type ListAnswer struct {
	Body dispatchwire.Page[model.Deploy]
}

// Answer is 201 with a deploy that the write stored, and 200 with one that was stored before it.
type Answer struct {
	Status int
	Body   model.Deploy
}

type DeployInput struct {
	Repo              string             `json:"repo" required:"true"`
	Program           string             `json:"program" required:"true"`
	Commit            string             `json:"commit" required:"true"`
	DeployedAt        *time.Time         `json:"deployed_at"`
	URL               string             `json:"url"`
	Generation        *int64             `json:"generation"`
	ImageDigest       *string            `json:"image_digest"`
	ConfigFingerprint *string            `json:"config_fingerprint"`
	ApplyReceipt      *ApplyReceiptInput `json:"apply_receipt"`
}

// ApplyReceiptInput is the run of a workflow that made a deploy, as the deploy's recorder proved it.
type ApplyReceiptInput struct {
	OriginRepositoryID string `json:"origin_repository_id" required:"true"`
	RunID              string `json:"run_id" required:"true"`
	RunAttempt         string `json:"run_attempt" required:"true"`
	RecordKey          string `json:"record_key" required:"true"`
	ArchiveDigest      string `json:"archive_digest" required:"true"`
	Adopts             string `json:"adopts"`
}
