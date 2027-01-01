package documents

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/jackc/pgx/v5"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"mime"
	"strconv"
	"strings"
)

var (
	roleDocumentNameRefusal = apicode.Refusal{Condition: apicode.RoleDocumentName, Code: apicode.ArtifactRoleName}
	NoSettledVersionRefusal = apicode.Refusal{Condition: apicode.NoSettledVersion, Code: apicode.NoVersion}
	reviewInvalidRefusal    = apicode.Refusal{Condition: apicode.ReviewInvalid, Code: apicode.InvalidReview}
)

var deletedKindRefusal = apicode.Refusal{Condition: apicode.DeletedNotDocument, Code: apicode.ArtifactKindMismatch}

const artifactRetiredText = "The answer for a retired document also carries " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + ". A list of its owner's documents leaves it out unless slug= names its exact slug, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

const artifactSlugText = "A retired document is left out unless slug= names its exact slug. " +
	"slug=<slug or file name> keeps the artifacts at that slug and the standing documents of that exact " +
	"file name, as dispatch://<owner>/artifact/<slug> names one: one row, or more where one document's file name is " +
	"another's slug or standing documents share a file name."

const typelessVersionAtACut = ", a newest version at the cut that stores no markdown, no bytes and no hash is refused as " +
	"GET /api/v2/artifacts/{id}/versions/{number} refuses it: 500 FILE_MISSING, or 503 FILE_STORE_UNCONFIGURED where no file store is configured. " +
	"A read that asks for neither text nor blocks reads no version's text, and answers 200."

const documentAtACut = "At a cut the route reads the artifact as it stood at the cut: its name, its versions made by then, which latest_version and version_count count, " +
	"and a document's approval at the cut. It carries " + contracts.DispatchDocumentRetiredHeader + " and retired only where the document was retired by then. " +
	"include=text answers the markdown and the token of the document's newest version at the cut, and include=blocks the blocks of that version. " +
	"With include=text or include=blocks" + typelessVersionAtACut + " " + core.AsOfRemovedDocumentAtACut

const documentListAtACut = "Each artifact has its name, its versions made by then, which latest_version and version_count count, and a document's approval at the cut, " +
	"and include=blocks gives each document the blocks of its newest version at the cut. With include=blocks" + typelessVersionAtACut + " " + AsOfRemovedDocumentNotListed +
	" At a cut include=text is 400 " + contracts.DispatchAsOfNotServed + ": GET /api/v2/artifacts/{id} answers one document's text then."

func documentAtACutRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return core.DocumentRefusals(append(more,
		apicode.Refusal{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
		apicode.Refusal{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured})...)
}

const fileUploadPreconditionText = FileReplacementText + " " + UploadPreconditionRefusalText

const artifactUploadRoleText = "An issue's plan and Verification document are always documents: " +
	"a file or an image under the name or the slug of one of them (plan.md, verification.md; plan-md, " +
	"verification-md) is 400 ARTIFACT_ROLE_NAME, and a Markdown upload under such a name where an " +
	"earlier upload stored a file or an image makes it that document as its next version, its earlier versions still " +
	"served as the files they are. A new artifact whose name gives the slug of the issue's decisions document " +
	"is 409 DECISIONS_ARE_NODES: a decision is a `decision` block in the spec."

const artifactChangesText = "both versions read " +
	"from their stored markdown with every ask block cut out, so the block index's deferred pass is never waited for. " +
	"Exactly one of three holds: decision_only, true when the two stored texts differ and cut to the same text; " +
	"unchanged, true when the two differ in nothing any section or block holds (the stored texts are the same, or the " +
	"cut texts name nothing and are not decision-only); or sections and blocks name at least one item. sections and " +
	"blocks are empty when decision_only or unchanged is true. sections is each top-level unit whose text differs, " +
	"that moved, or that one version alone holds: a `##` section by heading and occurrence (the heading's text as a " +
	"heading anchor reads it, without markdown's syntax and with a line break in it as a line feed; 0 for the first " +
	"section of that heading, so a `##` heading with no words counts from occurrence 1), and a run of the text outside " +
	"every `##` section (the title and what stands above the first `##`, or what follows a `#` heading up to the next " +
	"`##`) under heading \"\" and occurrence 0 with its place: place before_first_section, or place after_section " +
	"with after_heading and after_occurrence naming the `##` section directly before the run, in the later version for " +
	"a changed, added or moved run and in the earlier for a removed one. A `#` or `##` heading that holds a line " +
	"break, which is stored in setext form with no `#`, cuts the document as any heading of its level does. blocks is " +
	"each typed block but an ask whose text or any attribute differs, by id and type. Each unit and block is marked " +
	"changed, added or removed, and a unit whose text is the same is marked moved when its place among the " +
	"document's top-level units is another: it stands outside one longest common subsequence of the two versions' " +
	"orders of the units both hold, and of several that long the one kept holds the later version's earliest units, " +
	"so of two units that swapped places the later version's second is moved. Both versions hold a run when both hold " +
	"its text at the same place, and then, among the runs left in each version, the n-th run of one text in each is " +
	"one run in both, so adding or removing one copy of a repeated run moves no other copy's match; a run the other " +
	"version does not hold pairs with that version's unpaired run at the same place and is marked changed, and a run " +
	"left unpaired is added or removed. A block is never marked moved. Each list holds the later version's items in " +
	"its document order, a moved unit where the later version holds it, then what only the earlier holds, in its " +
	"order."

type artifactReadV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"text,blocks"`
}

type artifactListV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	Slug           string   `query:"slug"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type projectArtifactsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	Issue          routing.QueryFilter[string] `query:"issue"`
	Slug           string                      `query:"slug"`
	Reference      *string                     `query:"reference"`
	IncludeDeleted bool                        `query:"include_deleted"`
	Include        []string                    `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type agentArtifactsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Slug           string            `query:"slug"`
	Sort           routing.QuerySort `query:"sort" enum:"created_at" default:"created_at"`
}

var agentArtifactListAuthority = routing.AuthorityRule{
	Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "slug"}, Absent: true, Scopes: routing.Scopes{model.ScopePerson},
}

type artifactFilters struct {
	page           core.PageQuery
	include        []string
	includeDeleted bool
	slug           string
	reference      *string
	issue          QueryFilter[string]
	noIssueSpecs   bool
}

func (filters artifactFilters) note(ctx context.Context) {
	var shape core.ReadShape
	shape.List("include", filters.include)
	shape.Flag("include_deleted", filters.includeDeleted)
	shape.Given("issue", filters.issue.Set)
	shape.Given("reference", filters.reference != nil)
	shape.Given("slug", filters.slug != "")
	shape.Page(filters.page)
	core.NoteReadShape(ctx, shape)
}

func (s *Server) listAgentArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentArtifactsV2Query](r)
	filters := artifactFilters{page: query.PageQuery, slug: query.Slug}
	if list, ok := s.agentArtifacts(w, r, filters, core.RequestSessionID); ok {
		list.Sort(query.Sort)
		s.AnswerArtifactList(w, r, list, filters.page, nil)
	}
}

func (s *Server) agentArtifacts(w http.ResponseWriter, r *http.Request, filters artifactFilters, sessionOf func(*http.Request) (string, error)) (ArtifactList, bool) {
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListWithoutSlugAtCut(r.Context(), filters.slug)) {
		return ArtifactList{}, false
	}
	if filters.slug == "" {
		if _, ok := s.ActingPersonWithCredential(w, r); !ok {
			return ArtifactList{}, false
		}
	}
	session, err := sessionOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ArtifactList{}, false
	}
	list := ArtifactList{owner: routing.ProjectPathSession}
	list.Where("session_id = " + list.Argument(session))
	if filters.slug != "" {
		list.Where("slug = " + list.Argument(filters.slug))
	}
	return list, true
}

func refuseListWithoutSlugAtCut(ctx context.Context, slug string) error {
	if _, atCut := asof.CutFrom(ctx); !atCut || slug != "" {
		return nil
	}
	return apicode.Refuse(apicode.AsOfNotServed,
		"a list with no slug: a conversation's files are read one at a time at a past time; send the request with slug=<slug>")
}

func refuseListTextAtCut(ctx context.Context, include []string) error {
	return apiform.RefuseFormAtCut(ctx, slices.Contains(include, "text"), "include=text",
		"a list at a past time answers no document's text, and GET /api/v2/artifacts/{id} answers one document's")
}

func (s *Server) listIssueArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[artifactListV2Query](r)
	filters := artifactFilters{page: query.PageQuery, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug}
	if list, ok := s.issueArtifacts(w, r, filters); ok {
		s.AnswerArtifactList(w, r, list, filters.page, filters.include)
	}
}

func (s *Server) issueArtifacts(w http.ResponseWriter, r *http.Request, filters artifactFilters) (ArtifactList, bool) {
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListTextAtCut(r.Context(), filters.include)) {
		return ArtifactList{}, false
	}
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return ArtifactList{}, false
	}
	list := ArtifactList{owner: routing.ProjectPathIssue}
	list.Where("issue_key = " + list.Argument(key))
	list.BySlugOrStanding(filters.slug)
	if core.JudgeCalls(r.Context()) {
		list.Where("slug = " + list.Argument(filters.slug))
	}
	if !filters.includeDeleted {
		list.Live()
	}
	return list, true
}

func (s *Server) listProjectArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectArtifactsV2Query](r)
	filters := artifactFilters{
		page: query.PageQuery, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug,
		reference: query.Reference, issue: query.Issue, noIssueSpecs: true,
	}
	if list, ok := s.projectArtifacts(w, r, filters); ok {
		s.AnswerArtifactList(w, r, list, filters.page, filters.include)
	}
}

func (s *Server) projectArtifacts(w http.ResponseWriter, r *http.Request, filters artifactFilters) (ArtifactList, bool) {
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListTextAtCut(r.Context(), filters.include),
		apiform.RefuseFormAtCut(r.Context(), filters.issue.Set && !filters.issue.None, "issue=<key>",
			"a project's list at a past time keeps no one issue's documents, and GET /api/v2/issues/{key}/artifacts lists them"),
		apiform.RefuseFormAtCut(r.Context(), filters.reference != nil, "reference",
			"a project's list at a past time looks no reference up, and slug finds a document by its slug or its file name")) {
		return ArtifactList{}, false
	}
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return ArtifactList{}, false
	}
	list := ArtifactList{owner: routing.ProjectPathProject}
	list.Where("project_key = " + list.Argument(key))
	if filters.noIssueSpecs {
		list.Where("not is_primary")
	}
	switch {
	case filters.issue.None:
		list.Where("issue_key is null")
		list.Where("session_id is null")
	case filters.issue.Set:
		list.Where("issue_key = " + list.Argument(filters.issue.Value))
	}
	if filters.reference == nil {
		list.BySlugOrStanding(filters.slug)
	} else {
		list.Standing()
		placeholder := list.Argument(*filters.reference)
		list.Where("(id::text = " + placeholder + " or slug = " + placeholder + " or name = " + placeholder + ")")
		if filters.slug != "" {
			list.BySlugOrStanding(filters.slug)
		}
	}
	if !filters.includeDeleted {
		list.Live()
	}
	return list, true
}

func (s *Server) getArtifactV2(w http.ResponseWriter, r *http.Request) {
	core.DeclareReadBoundAtCut(w, r, artifactTextAtCutReadBound)
	include := core.V2Query[artifactReadV2Query](r).Include
	var shape core.ReadShape
	shape.List("include", include)
	core.NoteReadShape(r.Context(), shape)
	ctx, pool := r.Context(), s.Deps.Store.Pool
	artifact, err := documentkit.LoadLiveArtifactRowByID(ctx, pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	heads, err := LoadArtifactHeads(ctx, pool, []*model.Artifact{&artifact})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	row, err := s.ArtifactRowV2(ctx, r, artifact, heads, ArtifactIncludeOf(include))
	if err != nil {
		s.WriteArtifactRowsError(w, r, err)
		return
	}
	if artifact.Retired {
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
	}
	routing.WriteJSON(w, http.StatusOK, row)
}

func (s *Server) renameArtifactV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[renameArtifactInput](r)
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	renamed, ok := s.renameArtifactTo(w, r, actor, input)
	if !ok {
		return
	}
	heads, err := documentkit.ReadArtifactHeads(r.Context(), s.Deps.Store.Pool, []string{renamed.ID})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	row, err := s.ArtifactRowV2(r.Context(), r, renamed, heads, documentkit.ArtifactV2Include{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, row)
}

type ApprovalRequestV2 struct {
	Ask            *displaymodel.AskWriteV2              `json:"ask"`
	ArtifactID     string                                `json:"artifact_id"`
	Version        int                                   `json:"version"`
	Approval       displaymodel.ArtifactApprovalWithTree `json:"approval"`
	Coverage       []string                              `json:"coverage"`
	CoverageUnread bool                                  `json:"coverage_unread,omitempty"`
	IndexOwed      *displaymodel.IndexOwed               `json:"index_owed,omitempty"`
	SpecForm       *core.SpecFormSummary                 `json:"spec_form,omitempty"`
}

func (s *Server) getArtifactBlockPathV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	blockID := r.PathValue("block_id")
	path, err := s.Deps.Docs.BlockPath(r.Context(), artifact.ID, blockID)
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.BlockNotFound, "the document holds no block %q", blockID))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, path)
}

type artifactCommentsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

const artifactCommentsV2Route = http.MethodGet + " /api/v2/artifacts/{id}/comments"

func (s *Server) artifactCommentsV2ETag(who model.Actor, artifactID string, basis conversationkit.CommentListBasis, query core.PageQuery, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nartifact=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nlimit=%d\noffset=%d\n",
		artifactID, basis.Watermark, basis.RaisedBy, basis.Epoch, basis.Storage, basis.LastSeq, query.Limit, query.Offset)
	core.WriteReader(hash, who)
	return s.ListETag(hash, trees)
}

func (s *Server) listArtifactCommentsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	artifact, owner, err := s.DocumentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, core.ReadsDeleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactCommentsV2Query](r).PageQuery
	basis, err := conversationkit.Of(s.Server).ReadCommentListBasis(r.Context(), owner)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	etag := s.artifactCommentsV2ETag(who, artifact.ID, basis, query, trees)
	conversationkit.Of(s.Server).AnswerCommentListV2(w, r, artifactCommentsV2Route, artifact.ID, etag, basis, func() (any, error) {
		listed, err := conversationkit.Of(s.Server).CommentPageV2(r.Context(), core.EveryReader, who, owner, "", query)
		if err != nil {
			return nil, err
		}
		reader := s.ReadDisplayTrees(r.Context(), trees)
		reads := texttrees.ShapedComments(listed.Items, reader)
		reader.Resolve()
		return core.NewPage(reads, listed.Total, query), nil
	})
}

func (s *Server) createArtifactCommentV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	owner, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.RefusesDeleted)
	if !ok {
		return
	}
	conversationkit.Of(s.Server).ValidateAndWriteComment(w, r, owner, core.V2Body[core.CommentInput](r), recovery)
}

func (s *Server) editArtifactV2(w http.ResponseWriter, r *http.Request) {
	s.ApplyEdits(w, r, core.V2Body[documentkit.EditArtifactInput](r), core.V2BodyBytes(r), model.RemovalNeedsToken)
}

func (s *Server) createArtifactPlanReviewV2(w http.ResponseWriter, r *http.Request) {
	s.recordPlanReview(w, r, core.V2Body[CreatePlanReviewInput](r))
}

func (s *Server) rebuildArtifactV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.rebuildDocument(w, r, actor, core.V2Body[rebuildArtifactInput](r))
}

type artifactReferencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Direction      string `query:"direction" enum:"in,out" default:"in"`
}

type artifactReferenceV2 struct {
	Kind        string                   `json:"kind"`
	ID          string                   `json:"id,omitempty"`
	IssueKey    *string                  `json:"issue_key,omitempty"`
	Project     string                   `json:"project,omitempty"`
	Excerpt     string                   `json:"excerpt,omitempty"`
	ExcerptTree displaymodel.DisplayTree `json:"excerpt_tree,omitempty"`
	RefKey      string                   `json:"ref_key,omitempty"`
	ToID        string                   `json:"to_id,omitempty"`
	Artifact    *documentkit.ArtifactV2  `json:"artifact,omitempty"`
}

func (s *Server) listArtifactReferencesV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactReferencesV2Query](r)
	var items []artifactReferenceV2
	if query.Direction == "out" {
		outgoing, err := refs.OutgoingRows(r.Context(), s.Deps.Store.Pool, s.RequestReader(r), artifact.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		cited := make([]string, 0, len(outgoing))
		for _, edge := range outgoing {
			if edge.Artifact != nil {
				cited = append(cited, edge.Artifact.ID)
			}
		}
		heads, err := documentkit.ReadArtifactHeads(r.Context(), s.Deps.Store.Pool, cited)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		outgoing = seenOutgoing(r.Context(), outgoing)
		items = make([]artifactReferenceV2, len(outgoing))
		for index, edge := range outgoing {
			items[index] = artifactReferenceV2{Kind: edge.Kind, ToID: edge.ToID}
			if edge.Artifact != nil {
				row := documentkit.NewArtifactV2(r.Context(), *edge.Artifact, heads[edge.Artifact.ID])
				items[index].Artifact = &row
			}
		}
	} else {
		reader, err := s.GraphReader(r.Context(), s.RequestReader(r))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		referencedBy, err := refs.ReferencedBy(r.Context(), s.Deps.Store.Pool, reader, artifact.RefKey, s.Deps.Origins)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		referencedBy = seenReferencedBy(r.Context(), referencedBy)
		items = make([]artifactReferenceV2, len(referencedBy))
		for index, edge := range referencedBy {
			items[index] = artifactReferenceV2{
				Kind: edge.Kind, ID: edge.ID, IssueKey: edge.IssueKey, Project: edge.Project, Excerpt: edge.Excerpt, RefKey: edge.RefKey,
			}
		}
	}
	listed := core.PageOf(items, query.PageQuery)
	texttrees.ShapeBuilt(texttrees.Wanted(r), func(reader *texttrees.Reader) {
		for index := range listed.Items {
			row := &listed.Items[index]
			reader.TextIn(texttrees.ModeOfKind(row.Kind), &row.ExcerptTree, row.Excerpt)
		}
	})
	routing.WriteJSON(w, http.StatusOK, listed)
}

type artifactReviewsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listArtifactReviewsV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reviews, err := s.loadReviews(r.Context(), s.Deps.Store.Pool, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactReviewsV2Query](r).PageQuery
	listed := core.PageOf(reviews, query)
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	reads := artifactReviewReads(listed.Items, reader)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, core.NewPage(reads, listed.Total, query))
}

type artifactReviewV2Input struct {
	createArtifactReviewInput
	Version *int `json:"version"`
}

func (s *Server) createArtifactReviewV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[artifactReviewV2Input](r)
	actor, ok := s.ActingPerson(w, r)
	if !ok || !documentkit.Of(s.Server).RequireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok = s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return
	}
	if input.Version != nil && *input.Version < 1 {
		core.WriteError(w, r, apicode.InvalidReview, "version must name a version of the document, 1 or more")
		return
	}
	s.recordReview(w, r, actor, input.createArtifactReviewInput, input.Version)
}

type artifactSubscribersV2Query struct {
	core.SessionListQuery `dispatch:"private"`
}

func (s *Server) listArtifactSubscribersV2(w http.ResponseWriter, r *http.Request) {
	position, err := core.V2Query[artifactSubscribersV2Query](r).Position(apicode.InvalidQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifact, ok := s.PathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	subscribers, ok := conversationkit.Of(s.Server).OwnerSubscribersForAPI(w, r, core.DocumentOwner(artifact.ID), documentSubject(artifact.Project, artifact.Slug))
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.SessionPage(subscribers, position, func(row conversationkit.Subscriber) string { return row.SessionID }))
}

func (s *Server) unsubscribeArtifactSessionV2(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.PathDocument(w, r)
	if !ok {
		return
	}
	actor, ok := conversationkit.Of(s.Server).SubscriptionRemover(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	conversationkit.Of(s.Server).UnsubscribeSession(w, r, actor, core.DocumentOwner(artifact.ID), documentSubject(artifact.Project, artifact.Slug))
}

type artifactVersionsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Sort           routing.QuerySort `query:"sort" enum:"number" default:"number"`
}

func (s *Server) listArtifactVersionsV2(w http.ResponseWriter, r *http.Request) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	var total int
	artifact, err := core.LiveArtifact(core.LoadArtifactRowByIDWith(ctx, pool, r.PathValue("id"), model.KeptVersionCount, &total))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactVersionsV2Query](r)
	rows, err := pool.Query(ctx, `
		select `+core.VersionColumns+`
		from artifact_versions v where v.artifact_id = $1
		order by v.number `+core.SqlDirection(query.Sort)+` limit $2 offset $3`,
		artifact.ID, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the artifact's versions: %w", err))
		return
	}
	defer rows.Close()
	versions := []model.Version{}
	authors := core.VersionAuthors{}
	for rows.Next() {
		version, err := core.ScanVersion(rows, authors)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the artifact's versions: %w", err))
		return
	}
	for i := range versions {
		versions[i].Authors = core.VisibleVersionAuthors(ctx, artifact.Project, versions[i].Authors)
	}
	model.StateFileTokens(artifact.Kind, versions)
	routing.WriteJSON(w, http.StatusOK, core.NewPage(versions, total, query.PageQuery))
}

func (s *Server) createNamedVersionV2(w http.ResponseWriter, r *http.Request) {
	if !documentkit.Of(s.Server).RequireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	s.NameVersion(w, r, core.V2Body[CreateVersionInput](r))
}

type artifactVersionV2Query struct {
	Download       bool     `query:"download"`
	Include        []string `query:"include,comma" enum:"blocks"`
	TaskIdentities bool     `query:"task-identities"`
}

func (s *Server) getArtifactVersionV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[artifactVersionV2Query](r)
	var shape core.ReadShape
	shape.Flag("download", query.Download)
	shape.List("include", query.Include)
	shape.Flag("task-identities", query.TaskIdentities)
	core.NoteReadShape(r.Context(), shape)
	artifact, err := documentkit.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	missing := core.Errorf(apicode.VersionNotFound, "%s has no version %s", artifact.Name, r.PathValue("number"))
	number, valid := ParseVersionNumber(r.PathValue("number"))
	if !valid {
		s.WriteHandlerError(w, r, missing)
		return
	}
	s.ServeArtifactVersion(w, r, artifact, number, ArtifactVersionOptions{
		Download:       query.Download,
		Blocks:         slices.Contains(query.Include, "blocks"),
		TaskIdentities: query.TaskIdentities,
	}, missing)
}

type artifactChangesV2Query struct {
	VersionFrom *int `query:"version_from" min:"1" max:"2147483647"`
	VersionTo   *int `query:"version_to" min:"1" max:"2147483647"`
}

func (s *Server) getArtifactChangesV2(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.changedDocument(w, r)
	if !ok {
		return
	}
	query := core.V2Query[artifactChangesV2Query](r)
	switch {
	case query.VersionFrom == nil || query.VersionTo == nil:
		core.WriteError(w, r, apicode.InvalidQuery, "version_from and version_to name the two versions compared; both are required")
		return
	case *query.VersionFrom >= *query.VersionTo:
		core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("version_from (%d) must be below version_to (%d)", *query.VersionFrom, *query.VersionTo))
		return
	}
	s.writeArtifactChanges(w, r, artifact.ID, *query.VersionFrom, *query.VersionTo)
}

type artifactUploadQuery struct {
	FreeName bool `query:"free_name"`
}

type uploadWrite = func(http.ResponseWriter, *http.Request, core.RecoveryHandle[core.UploadRecovery])

func (s *Server) uploadIssueArtifactV2(needsToken bool) uploadWrite {
	return func(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.UploadRecovery]) {
		key := r.PathValue("key")
		s.UploadArtifactV2(w, r, core.ArtifactTarget{IssueKey: &key}, needsToken, recovery)
	}
}

func (s *Server) uploadProjectArtifactV2(needsToken bool) uploadWrite {
	return func(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.UploadRecovery]) {
		key := r.PathValue("key")
		if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.UploadArtifactV2(w, r, core.ArtifactTarget{Project: key}, needsToken, recovery)
	}
}

func (s *Server) uploadAgentArtifactV2(needsToken bool) uploadWrite {
	return func(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.UploadRecovery]) {
		session, err := core.RequestSessionID(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.UploadArtifactV2(w, r, core.ArtifactTarget{Session: session}, needsToken, recovery)
	}
}

var (
	FileStoreDownRefusal = apicode.Refusal{Condition: apicode.FileStoreDown, Code: apicode.FileStoreUnavailable}
	freeNameRefusal      = apicode.Refusal{Condition: apicode.FreeNameRefused, Code: apicode.InvalidQuery}
)

const ArtifactRowText = "Each artifact is one row: its own fields " +
	"(kind doc, image or file), latest_version, the number of its newest " +
	"version, latest_version_at, when that version was written, and latest_version_size, the bytes it stores (each " +
	"null for an artifact with no version, and the size null for a version that records none), version_count, how " +
	"many versions it holds, and a document's approval; " +
	"its versions are GET /api/v2/artifacts/{id}/versions. " +
	"A retired document's row carries retired: true, and any other row has no such member."

const ArtifactIncludeText = "include=text adds to each document its canonical markdown, its whole-document token, " +
	"its version, the newest version whose stored markdown is that markdown, and unsettled, false there; " +
	UnsettledText + " (unsettled is null on a row read without include=text); and asks, one entry per ask block in " +
	"document order, its state and answer read from its ask; and delete_count, how many times the document was " +
	"deleted, which a write of its content sends back. A reader that sends Dispatch-Asks: 1 is served markdown " +
	"with none of an ask block's eight server-owned attributes, which it can upload back unchanged; a request without " +
	"that header is served the form kept for one release, with selected, answer and invalid taken off every ask block " +
	"and state, answered_by, answered_at, copied_from and copied_from_document as the document holds them; both forms " +
	"answer the same token. include=blocks adds its blocks; " +
	"include=text,blocks " +
	"reads all of them from one tree, so another session's write cannot split the blocks' ranges from the markdown " +
	"they index. A file or an image carries neither. A document outside the document schema has no text and no " +
	"blocks: a read that asks for them is 409 DOC_SCHEMA with the delete_count of the first such document."

var ArtifactIncludeRead = core.ReadNoHistoryNoted("include=text or blocks reads live document text or blocks. " + core.DocsCompactionNote)

const ArtifactUploadText = "JSON stores a markdown document, or " +
	"multipart with a file part stores the file: a text/markdown " +
	"file is a document, any other an image only when its bytes are a PNG, JPEG, GIF or WebP, stored under the type its " +
	"bytes are, and otherwise a file under its declared type. An upload under a name or slug the owner already holds is " +
	"that artifact's next version."

const FileReplacementText = "To replace a file or a picture, precondition {document} names the latest version's " +
	"token, which GET /api/v2/artifacts/{id}/versions?sort=-number&limit=1 answers on that version; a replacement " +
	"naming none is taken unchecked."

const UploadPreconditionRefusalText = "A stale token is 409 PRECONDITION_FAILED with the token and version that " +
	"stand; a first upload or a version with no token also refuses a named token. A precondition naming blocks is " +
	"400 INVALID_PRECONDITION."

const ArtifactUploadPreconditionText = "To replace a document, precondition {document} names the token " +
	"GET /api/v2/artifacts/{id}?include=text answers (multipart takes the same JSON in the precondition field), " +
	"which Dispatch checks under the write lock; a replacement naming none is 428 PRECONDITION_REQUIRED and " +
	"writes nothing. A repair of a document outside the Proof schema has no token to name and is counted " +
	"(envoy_dispatch_document_repairs_total on /metrics). " +
	FileReplacementText + " " + UploadPreconditionRefusalText

const freeNameText = "free_name=true stores the upload as a new artifact that replaces nothing: where the owner already holds the " +
	"name, a deleted artifact included, the upload takes the first free one, image-2.png and then image-3.png for image.png, " +
	"and the answer names it. Beside a precondition it is 400 INVALID_QUERY. A name that Dispatch keeps for a document of the " +
	"issue is refused as it is without free_name."

const ArtifactUploadAnswerText = "Answers 201, artifact the artifact's row as it stands once the " +
	"upload is stored and version the version the upload wrote, for a new artifact and for a new version alike. version.token is " +
	"the token of exactly what the upload stored, a document's too, for the next upload to name. Dispatch can change a document " +
	"after the upload, and an upload that names the older token is then refused with the one that stands. The answer to a request " +
	"sent again under its Idempotency-Key can leave out a document's token."

const DocumentLiveRefusalText = "A rebuild whose owner cannot confirm that no room is live is 409 DOCUMENT_LIVE."

func ArtifactUploadRefusals(moreInput string) string {
	return "A body that is neither JSON nor multipart is 415 JSON_CONTENT_TYPE, and an empty JSON body 400 " +
		"INVALID_JSON; 400 ARTIFACT_INPUT (primary given, content beside a file, blank content under an existing " +
		"document's name" + moreInput + "), ARTIFACT_KIND_MISMATCH, INVALID_ARTIFACT (no name, no " +
		"file, a new name over " + strconv.Itoa(core.MaxNewArtifactNameBytes) + " bytes or a new key over " +
		strconv.Itoa(documentkit.MaxNewArtifactKeyBytes) + " bytes), 413 REQUEST_TOO_LARGE past 25 MB or a markdown document past 1 MiB."
}

func UploadBodyRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal,
		{Condition: apicode.UploadInvalid, Code: apicode.InvalidArtifact},
		{Condition: apicode.UploadInputRefused, Code: apicode.ArtifactInput},
		{Condition: apicode.UploadKindMismatch, Code: apicode.ArtifactKindMismatch},
		{Condition: apicode.PreconditionMalformed, Code: apicode.InvalidPrecondition},
		FileStoreDownRefusal,
		{Condition: apicode.UploadTextNotUTF8, Code: apicode.InvalidUTF8},
	}, more...)
}

func DocumentUploadRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return core.DocumentContentRefusals(UploadBodyRefusals(append(more, DocumentLiveRefusal,
		apicode.Refusal{Condition: apicode.UploadTextHoldsNUL, Code: apicode.NULCharacter})...)...)
}

var V2ArtifactList = routing.ListBounds{}

func ArtifactIncludeOf(include []string) documentkit.ArtifactV2Include {
	return documentkit.ArtifactV2Include{Text: slices.Contains(include, "text"), Blocks: slices.Contains(include, "blocks")}
}

// ArtifactRowV2 is ArtifactRowsV2 for the one artifact that is the whole answer.
func (s *Server) ArtifactRowV2(ctx context.Context, r *http.Request, artifact model.Artifact, heads map[string]documentkit.ArtifactHead, include documentkit.ArtifactV2Include) (documentkit.ArtifactV2, error) {
	rows, err := documentkit.Of(s.Server).ArtifactRowsV2(ctx, r, []model.Artifact{artifact}, heads, include, func(int) string { return "" })
	if err != nil {
		return documentkit.ArtifactV2{}, err
	}
	return rows[0], nil
}

// WriteArtifactRowsError answers err, a failure of ArtifactRowsV2. A document outside the Proof
// schema is answered with its count of deletes, which the upload that repairs it names.
func (s *Server) WriteArtifactRowsError(w http.ResponseWriter, r *http.Request, err error) {
	if unread, ok := errors.AsType[*core.OutsideSchemaDocument](err); ok {
		s.writeOutsideSchemaText(w, r, unread.ArtifactID, unread.Cause, func(err error) error { return err })
		return
	}
	s.WriteHandlerError(w, r, err)
}

type ArtifactList struct {
	owner      routing.ProjectPath
	conditions []string
	arguments  []any
	sort       routing.QuerySort
}

func (list *ArtifactList) Argument(value any) string {
	list.arguments = append(list.arguments, value)
	return "$" + strconv.Itoa(len(list.arguments))
}

func (list *ArtifactList) Where(condition string) {
	list.conditions = append(list.conditions, condition)
}

func (list *ArtifactList) Sort(sort routing.QuerySort) {
	list.sort = sort
}

func (list *ArtifactList) Standing() {
	list.Where(core.StandingArtifact)
}

func (list *ArtifactList) BySlugOrStanding(slug string) {
	if slug == "" {
		list.Standing()
		return
	}
	placeholder := list.Argument(slug)
	list.Where("(slug = " + placeholder + " or (kind = 'doc' and name = " + placeholder + " and " + core.StandingArtifact + "))")
}

func (list *ArtifactList) Live() {
	list.Where("not exists (select 1 from artifact_deletions d where d.artifact_id = artifacts.id and d.deleted_at is not null)")
}

func (list *ArtifactList) keepSeen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	if list.owner == routing.ProjectPathNone {
		list.Where(access.DocumentClause("artifacts", list.Argument(access.VisibilityArgument(viewer))))
		return nil
	}
	found, sees, err := core.ReadSightRow(asof.WithoutCut(ctx), q, list.owner, path, viewer)
	if err != nil || found && sees {
		return err
	}
	if list.owner == routing.ProjectPathSession {
		list.Where("false")
		return nil
	}
	missing := core.SightRows[list.owner]
	return core.Errorf(missing.Code, "%s not found", missing.Noun)
}

func (s *Server) AnswerArtifactList(w http.ResponseWriter, r *http.Request, list ArtifactList, query core.PageQuery, include []string) {
	if items, total, ok := s.listedArtifacts(w, r, list, query, include); ok {
		routing.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query))
	}
}

func (s *Server) listedArtifacts(w http.ResponseWriter, r *http.Request, list ArtifactList, query core.PageQuery, include []string) (items []documentkit.ArtifactV2, total int, ok bool) {
	ctx := r.Context()
	var read artifactListRead
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		var viewer model.Viewer
		if ctx, viewer, err = core.SnapshotViewerOf(ctx, tx); err != nil {
			return err
		}
		if err = list.keepSeen(ctx, tx, r, viewer); err != nil {
			return err
		}
		read, err = list.read(ctx, tx, query)
		return err
	})
	if err == nil {
		items, err = documentkit.Of(s.Server).ArtifactRowsV2(ctx, r, read.artifacts, read.heads, ArtifactIncludeOf(include), asof.ElementsOf("/items"))
	}
	if err == nil {
		items, err = s.withSeenContents(ctx, items)
	}
	if err != nil {
		s.WriteArtifactRowsError(w, r, err)
		return nil, 0, false
	}
	return items, read.total - len(read.artifacts) + len(items), true
}

type artifactListRead struct {
	artifacts []model.Artifact
	heads     map[string]documentkit.ArtifactHead
	total     int
}

func (list ArtifactList) read(ctx context.Context, q core.Queryer, query core.PageQuery) (artifactListRead, error) {
	clause := strings.Join(list.conditions, " and ")
	var read artifactListRead
	if err := q.QueryRow(ctx, `select count(*) from artifacts where `+clause, list.arguments...).Scan(&read.total); err != nil {
		return artifactListRead{}, fmt.Errorf("count the artifacts: %w", err)
	}
	if query.Limit == 0 {
		return read, nil
	}
	direction := core.SqlDirection(list.sort)
	limit, offset := list.Argument(query.Limit), list.Argument(query.Offset)
	rows, err := q.Query(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where `+clause+`
		order by created_at `+direction+`, id `+direction+` limit `+limit+` offset `+offset, list.arguments...)
	if err != nil {
		return artifactListRead{}, fmt.Errorf("read the artifacts: %w", err)
	}
	if read.artifacts, err = documentkit.CollectArtifacts(rows); err != nil {
		return artifactListRead{}, err
	}
	read.heads, err = LoadArtifactHeads(ctx, q, documentkit.ArtifactPointers(read.artifacts))
	return read, err
}

func (s *Server) UploadArtifactV2(w http.ResponseWriter, r *http.Request, target core.ArtifactTarget, needsToken bool, recovery core.RecoveryHandle[core.UploadRecovery]) {
	body := core.V2Body[documentkit.JsonArtifactUpload](r)
	apiform.WarnLoneCR(r.Context(), "name", body.Name)
	var input documentkit.ArtifactUploadInput
	var err error
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType == "multipart/form-data" {
		input, err = FormUploadInput(body, v2Upload(r))
	} else {
		input, err = documentkit.JsonUploadInput(body)
	}
	input.NeedsToken, input.FreeName = needsToken, core.V2Query[artifactUploadQuery](r).FreeName
	if err == nil {
		err = documentkit.FreeNameRefusal(input)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.storeUpload(w, r, input, target, s.answerUploadV2(r), recovery)
}

func (s *Server) answerUploadV2(r *http.Request) uploadAnswer {
	return uploadAnswer{statesToken: true, body: func(ctx context.Context, tx core.Queryer, stored model.Artifact, version model.Version) (any, error) {
		artifact, err := core.LoadArtifactRowByID(ctx, tx, stored.ID)
		if err != nil {
			return nil, err
		}
		return s.uploadRowV2(ctx, tx, r, artifact, version)
	}}
}

func (s *Server) ReplayedUploadV2(ctx context.Context, r *http.Request, point core.UploadRecovery) (any, error) {
	pool := s.Deps.Store.Pool
	artifact, err := core.LoadArtifactRowByID(ctx, pool, point.ArtifactID)
	if err != nil {
		return nil, err
	}
	version, err := loadVersionRow(ctx, pool, artifact, point.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, core.Errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, point.Version)
	}
	if err != nil {
		return nil, err
	}
	return s.uploadRowV2(ctx, pool, r, artifact, version)
}

func (s *Server) uploadRowV2(ctx context.Context, q core.Queryer, r *http.Request, artifact model.Artifact, version model.Version) (any, error) {
	heads, err := LoadArtifactHeads(ctx, q, []*model.Artifact{&artifact})
	if err != nil {
		return nil, err
	}
	row, err := s.ArtifactRowV2(ctx, r, artifact, heads, documentkit.ArtifactV2Include{})
	if err != nil {
		return nil, err
	}
	return ArtifactUploadV2{Artifact: row, Version: version}, nil
}

type ArtifactUploadV2 struct {
	Artifact documentkit.ArtifactV2 `json:"artifact"`
	Version  model.Version          `json:"version"`
}

func FormUploadInput(body documentkit.JsonArtifactUpload, file *routing.UploadFile) (documentkit.ArtifactUploadInput, error) {
	switch {
	case body.Primary != nil:
		return documentkit.ArtifactUploadInput{}, core.Errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	case body.Content != nil:
		return documentkit.ArtifactUploadInput{}, core.Errorf(apicode.ArtifactInput, "provide either a file or inline JSON content")
	case file == nil:
		return documentkit.ArtifactUploadInput{}, core.Errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	name := strings.TrimSpace(body.Name)
	return documentkit.ArtifactUploadInput{
		Name:         name,
		Content:      file.Content,
		Precondition: body.Precondition,
		DeleteCount:  body.DeleteCount,
		ContentType:  documentkit.UploadContentType(file.ContentType, name),
		Summary:      strings.TrimSpace(body.Summary),
		Supplied:     body.Actor,
		File:         true,
		FilePicker:   file.FilePicker,
	}, nil
}

func (s *Server) requestArtifactApprovalV2(w http.ResponseWriter, r *http.Request) {
	document, err := documentkit.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	written := apiasks.Of(s.Server).AskRoutes().NewWritten(r)
	status, answer, answered := (&Server{Server: s.Server}).RequestApproval(w, r, core.V2Body[ApprovalRequestInput](r), &document, written.ReadBack)
	if !answered {
		return
	}
	reply := ApprovalRequestV2{
		ArtifactID: answer.ArtifactID, Version: answer.Version, Approval: answer.Approval,
		Coverage: answer.Coverage, CoverageUnread: answer.CoverageUnread, IndexOwed: answer.IndexOwed, SpecForm: answer.SpecForm,
	}
	if answer.Ask != nil {
		ask, err := written.Row(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		reply.Ask = &ask
	}
	routing.WriteJSON(w, status, reply)
}
