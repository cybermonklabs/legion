package core

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/speckit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// These names go when their last user names them in core/speckit.
type (
	BlockTreeSource     = speckit.BlockTreeSource
	DocumentsDeps       = speckit.DocumentsDeps
	NamedBlock          = speckit.NamedBlock
	RelatedTermCounts   = speckit.RelatedTermCounts
	RelatedTermReader   = speckit.RelatedTermReader
	RewriteDefine       = speckit.RewriteDefine
	RewriteDefineConfig = speckit.RewriteDefineConfig
	SpecForm            = speckit.SpecForm
	SpecFormError       = speckit.SpecFormError
	SpecFormFinding     = speckit.SpecFormFinding
	SpecFormList        = speckit.SpecFormList
	SpecFormSummary     = speckit.SpecFormSummary
	TermsHold           = speckit.TermsHold
	WordsChangedBody    = speckit.WordsChangedBody
	specFormRefusal     = speckit.SpecFormRefusal
)

const (
	ActRead               = speckit.ActRead
	ArtifactByIDStatement = speckit.ArtifactByIDStatement
	ParentDepthCap        = speckit.ParentDepthCap
	RelatedCommonShare    = speckit.RelatedCommonShare
	RelatedCountBound     = speckit.RelatedCountBound
	SideQuestionWait      = speckit.SideQuestionWait
	SpecFormFindingsHeld  = speckit.SpecFormFindingsHeld
)

var (
	ErrNoRequestViewer  = speckit.ErrNoRequestViewer
	EveryReader         = speckit.EveryReader
	WordsChangedRefusal = speckit.WordsChangedRefusal
)

func ActorPerson(actor model.Actor) (string, bool) {
	return speckit.ActorPerson(actor)
}

func ArtifactMetadata(ctx context.Context, q wirekit.Queryer, id string) (model.Artifact, error) {
	return speckit.ArtifactMetadata(ctx, q, id)
}

func BlankRun(line string, at int, column int) (int, int) {
	return speckit.BlankRun(line, at, column)
}

func BlockEmbedding(states map[string]string, blockID string) string {
	return speckit.BlockEmbedding(states, blockID)
}

func BlockTextContent(whole string, document bool, prefix string) string {
	return speckit.BlockTextContent(whole, document, prefix)
}

func BoundedBlockTree(mode pmdoc.DisplayMode, markdown string, source speckit.BlockTreeSource, allowance int) (json.RawMessage, bool) {
	return speckit.BoundedBlockTree(mode, markdown, source, allowance)
}

func ContainerMarker(rest string) int {
	return speckit.ContainerMarker(rest)
}

func DefinitionSourceVisible(alias string, viewer string) string {
	return speckit.DefinitionSourceVisible(alias, viewer)
}

func DefinitionVisible(alias string, viewer string) string {
	return speckit.DefinitionVisible(alias, viewer)
}

func DocumentPlays(artifact model.Artifact, role string) bool {
	return speckit.DocumentPlays(artifact, role)
}

func DocumentVersionIn(ctx context.Context, query store.Queryer, artifactID string, version int) (versions.Stored, error) {
	return speckit.DocumentVersionIn(ctx, query, artifactID, version)
}

func FencePrefix(whole string) string {
	return speckit.FencePrefix(whole)
}

func HoldTerms(tx pgx.Tx) speckit.TermsHold {
	return speckit.HoldTerms(tx)
}

func IsSpecDocument(artifact model.Artifact) bool {
	return speckit.IsSpecDocument(artifact)
}

func PlainFindings(findings []speckit.SpecFormFinding) []specform.Finding {
	return speckit.PlainFindings(findings)
}

func ProjectNamedPeople(ctx context.Context, q wirekit.Queryer, viewer model.Viewer, project string, candidates []string) ([]string, error) {
	return speckit.ProjectNamedPeople(ctx, q, viewer, project, candidates)
}

func ReadWithin(ctx context.Context, q speckit.RelatedTermReader, limit time.Duration, read func(pgx.Tx) error) (bool, error) {
	return speckit.ReadWithin(ctx, q, limit, read)
}

func RegisterBlockTree(trees *texttrees.Reader, mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, markdown string, source speckit.BlockTreeSource) {
	speckit.RegisterBlockTree(trees, mode, field, markdown, source)
}

func RequestWithViewer(r *http.Request, caller model.Actor) *http.Request {
	return speckit.RequestWithViewer(r, caller)
}

func RestrictedPersonViewer(ctx context.Context) (model.Viewer, bool) {
	return speckit.RestrictedPersonViewer(ctx)
}

func SnapshotViewerOf(ctx context.Context, q store.Queryer) (context.Context, model.Viewer, error) {
	return speckit.SnapshotViewerOf(ctx, q)
}

func SpecFormAnswerFor(ctx context.Context, q store.Queryer, read string, root *string, findings []speckit.SpecFormFinding, list speckit.SpecFormList) (*string, []speckit.SpecFormFinding, speckit.SpecFormList, error) {
	return speckit.SpecFormAnswerFor(ctx, q, read, root, findings, list)
}

func SpecFormStrings(ctx context.Context, q wirekit.Queryer, query string) ([]string, error) {
	return speckit.SpecFormStrings(ctx, q, query)
}

func StoreViewerOf(viewer model.Viewer) store.Viewer {
	return speckit.StoreViewerOf(viewer)
}

func WithHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return speckit.WithHeldViewer(ctx, viewer)
}

func WithRequestViewer(ctx context.Context, caller model.Actor) context.Context {
	return speckit.WithRequestViewer(ctx, caller)
}

func WithSnapshotViewer(ctx context.Context, read model.Viewer) (context.Context, model.Viewer, error) {
	return speckit.WithSnapshotViewer(ctx, read)
}

func WithoutPrefix(whole string, prefix string) string {
	return speckit.WithoutPrefix(whole, prefix)
}

func WithoutStandInDefinitions(tree json.RawMessage, count int) (json.RawMessage, bool) {
	return speckit.WithoutStandInDefinitions(tree, count)
}

func WriteSpaces(written *strings.Builder, count int) {
	speckit.WriteSpaces(written, count)
}

func projectNamedPeopleQuery(project string, person string, candidates string) string {
	return speckit.ProjectNamedPeopleQuery(project, person, candidates)
}
