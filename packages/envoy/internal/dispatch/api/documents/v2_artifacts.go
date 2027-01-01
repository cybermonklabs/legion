package documents

import (
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

// ArtifactsV2 is the start of a list of artifacts, and how many the whole list holds.
type ArtifactsV2 struct {
	Items []documentkit.ArtifactV2 `json:"items"`
	Total int                      `json:"total"`
}

// ArtifactDryRunV2 is what an upload would store: Markdown is that of a document, and MIME the type
// of a file or an image. Name is the name that an upload with free_name=true would take.
type ArtifactDryRunV2 struct {
	Kind     string  `json:"kind" enum:"doc,file,image"`
	Name     string  `json:"name,omitempty"`
	MIME     string  `json:"mime,omitempty"`
	Markdown *string `json:"markdown,omitempty"`
}

type issueListedArtifactsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	Slug           string   `query:"slug"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
	Limit          int      `query:"limit"`
}

type projectListedArtifactsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	Issue          QueryFilter[string] `query:"issue" enum:"none"`
	IssueSpecs     bool                `query:"issue_specs" default:"true"`
	Slug           string              `query:"slug"`
	Reference      *string             `query:"reference"`
	IncludeDeleted bool                `query:"include_deleted"`
	Include        []string            `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
	Limit          int                 `query:"limit"`
}

type agentListedArtifactsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	Slug           string `query:"slug"`
	Limit          int    `query:"limit"`
}

type namedArtifactsQuery struct {
	core.AsOfQuery `dispatch:"private"`
	IDs            []string `query:"ids,comma"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
	Limit          int      `query:"limit"`
}

func (s *Server) listArtifactsOfIssue(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueListedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug}
	if list, ok := s.issueArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

func (s *Server) listArtifactsOfProject(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectListedArtifactsQuery](r)
	filters := artifactFilters{
		page: core.PageQuery{Limit: query.Limit}, include: query.Include, includeDeleted: query.IncludeDeleted, slug: query.Slug,
		reference: query.Reference, issue: query.Issue, noIssueSpecs: !query.IssueSpecs,
	}
	if list, ok := s.projectArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

func (s *Server) listArtifactsOfAgent(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentListedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, slug: query.Slug}
	if list, ok := s.agentArtifacts(w, r, filters); ok {
		s.answerArtifacts(w, r, list, filters)
	}
}

const namedArtifactsMax = 256

func (s *Server) listArtifactsNamed(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[namedArtifactsQuery](r)
	filters := artifactFilters{page: core.PageQuery{Limit: query.Limit}, include: query.Include, includeDeleted: query.IncludeDeleted}
	filters.note(r.Context())
	if core.RefuseAtCut(w, r, refuseListTextAtCut(r.Context(), filters.include)) {
		return
	}
	ids, err := namedArtifactIDs(query.IDs, query.Limit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var list ArtifactList
	list.Where("id = any(" + list.Argument(ids) + "::uuid[])")
	if !access.SeesEveryRow(viewer) {
		list.Where(access.DocumentClause("artifacts", list.Argument(access.VisibilityArgument(viewer))))
	}
	if !filters.includeDeleted {
		list.Live()
	}
	s.answerArtifacts(w, r, list, filters)
}

func namedArtifactIDs(named []string, limit int) ([]string, error) {
	if slices.Contains(named, "") {
		return nil, core.InputErrorf("ids", apicode.InvalidQuery, "ids holds an empty id: it takes the ids of artifacts, with a comma between two")
	}
	if len(named) > namedArtifactsMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ids", len(named), namedArtifactsMax)
	}
	ids := make([]string, 0, len(named))
	for _, name := range named {
		if id, err := core.ParseArtifactID(name); err == nil && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if limit > 0 && len(ids) > limit {
		return nil, core.InputErrorf("ids", apicode.InvalidQuery, "ids names %d artifacts and limit holds %d: name fewer, or send a larger limit where there is one", len(ids), limit)
	}
	return ids, nil
}

func (s *Server) answerArtifacts(w http.ResponseWriter, r *http.Request, list ArtifactList, filters artifactFilters) {
	var read listedArtifacts
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) (err error) {
		read, err = list.read(r.Context(), tx, filters.page)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items, err := s.listedArtifactRows(r, read, filters.include)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, ArtifactsV2{Items: items, Total: read.total})
}

func (s *Server) dryRunIssueUpload(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	s.answerDryRun(w, r, &core.ArtifactTarget{IssueKey: &key})
}

func (s *Server) dryRunProjectUpload(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerDryRun(w, r, &core.ArtifactTarget{Project: key})
}

func (s *Server) dryRunAgentUpload(w http.ResponseWriter, r *http.Request) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerDryRun(w, r, &core.ArtifactTarget{Session: session})
}

func (s *Server) dryRunOwnerlessUpload(w http.ResponseWriter, r *http.Request) {
	s.answerDryRun(w, r, nil)
}

type heldDocumentRefusal struct {
	error
	name, document string
}

func (s *Server) answerDryRun(w http.ResponseWriter, r *http.Request, owner *core.ArtifactTarget) {
	stored, ofText, err := s.uploadDryRun(r, owner)
	var held heldDocumentRefusal
	if errors.As(err, &held) {
		s.WriteUploadDocumentError(w, r, s.Deps.Store.Pool, held.error, held.name, held.document)
		return
	}
	if err != nil {
		if ofText {
			w.Header().Set(contracts.TextRefusalHeader, documentkit.TextRefusalMark)
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, stored)
}

func (s *Server) uploadDryRun(r *http.Request, owner *core.ArtifactTarget) (stored ArtifactDryRunV2, ofText bool, err error) {
	input, err := uploadInputV2(r)
	if err != nil {
		return stored, false, err
	}
	if !input.File {
		if refusal := core.UnstorableText("content", string(input.Content)); refusal != nil {
			return stored, true, refusal
		}
		if refusal := core.UnstorableJSON("", core.V2BodyBytes(r)); refusal != nil {
			return stored, false, refusal
		}
	}
	var kind, storedType, freeName string
	var newDocument bool
	if owner == nil {
		newDocument = core.V2Query[ownerlessDryRunQuery](r).NewDocument
		kind, storedType, err = kindStored(input, core.ArtifactTarget{})
	} else {
		kind, storedType, freeName, newDocument, err = s.ownedDryRun(r, *owner, input)
	}
	if err != nil {
		return stored, false, err
	}
	if kind != "doc" {
		if refusal := core.UnstorableText("file Content-Type", input.ContentType); refusal != nil {
			return stored, false, refusal
		}
		return ArtifactDryRunV2{Kind: kind, Name: freeName, MIME: storedType}, false, nil
	}
	markdown, err := documentkit.MarkdownRoundTrip(input.Content, input.File, newDocument)
	if err != nil {
		return stored, true, err
	}
	return ArtifactDryRunV2{Kind: kind, Name: freeName, Markdown: &markdown}, false, nil
}

func (s *Server) ownedDryRun(r *http.Request, owner core.ArtifactTarget, input documentkit.ArtifactUploadInput) (kind, storedType, freeName string, newDocument bool, err error) {
	if err := unnamedUploadRefusal(input); err != nil {
		return "", "", "", false, err
	}
	if kind, storedType, err = kindStored(input, owner); err != nil {
		return "", "", "", false, err
	}
	input.NeedsToken = true
	if input.FreeName, err = freeNameAsked(r); err != nil {
		return "", "", "", false, err
	}
	if err := documentkit.FreeNameRefusal(input); err != nil {
		return "", "", "", false, err
	}
	if input.Precondition != nil {
		if err := docs.ValidateUploadPrecondition(*input.Precondition); err != nil {
			return "", "", "", false, err
		}
	}
	if caller, human, admitted := core.AdmittedCallerOf(r); admitted && core.CredentialProvesSession(caller) {
		if input.Sender, _, err = s.ResolveRecordedActor(r, caller, human, input.Supplied); err != nil {
			return "", "", "", false, err
		}
	}
	if input.FreeName {
		if freeName, err = documentkit.FreeUploadName(r.Context(), s.Deps.Store.Pool, owner, input.Name, kind); err != nil {
			return "", "", "", false, err
		}
		input.Name = freeName
	}
	destination, err := documentkit.Of(s.Server).UploadDestinationOf(r.Context(), s.Deps.Store.Pool, owner, input.Name, kind)
	if err != nil {
		return "", "", "", false, err
	}
	if input.Blank {
		if err := documentkit.BlankUploadRefusal(destination, input.Name, kind); err != nil {
			return "", "", "", false, err
		}
	}
	if err := documentkit.FirstUploadTokenRefusal(destination, input); err != nil {
		return "", "", "", false, err
	}
	if kind == "doc" {
		err = s.documentUploadRefusal(r, destination, input, destination.Uploaded(owner, kind))
	} else {
		err = FileTokenRefusal(r.Context(), input, destination.Artifact, destination.Standing())
	}
	return kind, storedType, freeName, destination.Created || destination.Converted, err
}

func (s *Server) documentUploadRefusal(r *http.Request, destination documentkit.UploadDestination, input documentkit.ArtifactUploadInput, uploaded model.Artifact) error {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	managed, err := documentkit.ManagedPlanDocument(ctx, pool, uploaded)
	if err != nil {
		return err
	}
	if managed {
		writer, err := s.RequestWriter(r, input.Supplied)
		if err != nil {
			return err
		}
		if _, err := documentkit.PlanDocumentWriteRefusal(ctx, pool, writer, uploaded); err != nil {
			return err
		}
	}
	switch {
	case destination.Created:
		return nil
	case destination.Converted:
		return FileTokenRefusal(ctx, input, destination.Artifact, destination.Standing())
	}
	document := destination.Artifact
	err = s.Deps.Docs.UploadRefusal(docs.RequiringToken(ctx), document.ID, input.Sender, DocumentPrecondition(input.Precondition, input.DeleteCount))
	if errors.Is(err, docs.ErrTokenRequired) {
		return documentkit.UploadTokenMissingRefusal(ctx, input.Name, document, destination.Standing())
	}
	if err != nil {
		return heldDocumentRefusal{err, input.Name, document.ID}
	}
	return nil
}
