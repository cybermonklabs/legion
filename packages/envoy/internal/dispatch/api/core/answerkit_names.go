package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/answerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// These names go when their last user names them in core/answerkit.
type (
	BodyMember            = answerkit.BodyMember
	DashboardAssets       = answerkit.DashboardAssets
	ErrorBody             = answerkit.ErrorBody
	MaxBytesDiscarder     = answerkit.MaxBytesDiscarder
	NewIssueSettings      = answerkit.NewIssueSettings
	OutsideSchemaDocument = answerkit.OutsideSchemaDocument
	PlanRecordInput       = answerkit.PlanRecordInput
	RouteIndexList        = answerkit.RouteIndexList
	RouteIndexV2Entry     = answerkit.RouteIndexV2Entry
	RouteRef              = answerkit.RouteRef
)

const (
	CommentHeldSQL   = answerkit.CommentHeldSQL
	ModuleAPI        = answerkit.ModuleAPI
	ModuleV1Legacy   = answerkit.ModuleV1Legacy
	NearCopyConflict = answerkit.NearCopyConflict
	StandingArtifact = answerkit.StandingArtifact
)

var (
	AskInvalidRefusal            = answerkit.AskInvalidRefusal
	AskMissingRefusal            = answerkit.AskMissingRefusal
	GitHubAppKeyMissingRefusal   = answerkit.GitHubAppKeyMissingRefusal
	NotAuthorRefusal             = answerkit.NotAuthorRefusal
	ProjectInputRefusal          = answerkit.ProjectInputRefusal
	ProjectKeyPattern            = answerkit.ProjectKeyPattern
	ProjectMissingRefusal        = answerkit.ProjectMissingRefusal
	RepositoryPathInvalidRefusal = answerkit.RepositoryPathInvalidRefusal
	SourceInputRefusal           = answerkit.SourceInputRefusal
	apiModuleDefaults            = answerkit.ApiModuleDefaults
	v1LegacyModuleDefaults       = answerkit.V1LegacyModuleDefaults
)

func BlockBoundError(err error) *apicode.Refused {
	return answerkit.BlockBoundError(err)
}

func BodyMembers(data []byte) ([]answerkit.BodyMember, error) {
	return answerkit.BodyMembers(data)
}

func DecodeJSONValue(body io.Reader, value any, tooLarge *apicode.Refused) ([]byte, error) {
	return answerkit.DecodeJSONValue(body, value, tooLarge)
}

func DerefString(value *string) string {
	return answerkit.DerefString(value)
}

func DocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return answerkit.DocumentWriteRefusals(more...)
}

func EncodeJSON(value any) ([]byte, error) {
	return answerkit.EncodeJSON(value)
}

func InputErrorf(input string, code apicode.Code, format string, args ...any) *apicode.Refused {
	return answerkit.InputErrorf(input, code, format, args...)
}

func InvalidJSONBody(err error) error {
	return answerkit.InvalidJSONBody(err)
}

func IssueHeld(ctx context.Context, q wirekit.Queryer, key string) (bool, error) {
	return answerkit.IssueHeld(ctx, q, key)
}

func LiveArtifact(artifact model.Artifact, err error) (model.Artifact, error) {
	return answerkit.LiveArtifact(artifact, err)
}

func MarkedMessageSeen(alias string, viewer string) string {
	return answerkit.MarkedMessageSeen(alias, viewer)
}

func MissingResultV2(id string) error {
	return answerkit.MissingResultV2(id)
}

func OperationRouteRef(facts routing.OperationFacts) answerkit.RouteRef {
	return answerkit.OperationRouteRef(facts)
}

func PlanHeld(sent answerkit.PlanRecordInput, stored workflowstore.Plan) answerkit.PlanRecordInput {
	return answerkit.PlanHeld(sent, stored)
}

func ProjectKeyProblem(field string, value string) string {
	return answerkit.ProjectKeyProblem(field, value)
}

func ReadPastForm(body io.Reader) error {
	return answerkit.ReadPastForm(body)
}

func ReadWholeJSON(body io.Reader) ([]byte, *json.Decoder, error) {
	return answerkit.ReadWholeJSON(body)
}

func StaleContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return answerkit.StaleContentRefusals(more...)
}

func UnreadDocument(artifactID string, err error) error {
	return answerkit.UnreadDocument(artifactID, err)
}

func WithLayerRefusals(refusals []routing.StatusBody, decoded bool, ambiguousID bool, deletedDocument bool) []routing.StatusBody {
	return answerkit.WithLayerRefusals(refusals, decoded, ambiguousID, deletedDocument)
}

func WithoutMembers(data []byte, members []answerkit.BodyMember, names []string) []byte {
	return answerkit.WithoutMembers(data, members, names)
}

func WithoutParameters(raw string, names []string) string {
	return answerkit.WithoutParameters(raw, names)
}

func WriteTreesJSON(w http.ResponseWriter, r *http.Request, body any) {
	answerkit.WriteTreesJSON(w, r, body)
}

func transactionVersionMarkdown(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifactID string, number int) (string, bool, error) {
	return answerkit.TransactionVersionMarkdown(ctx, tx, ledger, artifactID, number)
}
