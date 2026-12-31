package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type issueDecisions struct {
	Entries []decisionEntry `json:"entries"`
	// kept for one release: compat-objects
	Document      *string                    `json:"document"`
	OpenQuestions []displaymodel.IssueAskRow `json:"open_questions"`
	// kept for one release: compat-objects
	Decisions []displaymodel.Decision `json:"decisions"`
	IndexOwed *displaymodel.IndexOwed `json:"index_owed,omitempty"`
}

// decisionsIndexOwedSQL answers the documents of an issue that can hold a question or a decision and whose newest
// version the block index does not hold yet.
var decisionsIndexOwedSQL = `
	with behind as materialized (
		select a.id, a.issue_key, a.slug, ` + refs.VisibleKind(graphstore.KindArtifact, "a.ref_key", "$2") + ` as named
		from artifacts a
		where a.issue_key = $1 and a.kind = 'doc' and ` + refs.BlockIndexBehind("a.id") + `
	)
	select ` + refs.IndexOwed(`(select * from behind where `+refs.MayHoldBlocks("behind.id", "$3::text[]")+`)`)

// decisionsIndexOwed is read before the lists that it is about. A pass that ends between the two then leaves whole
// lists that say they can lack something, and never lists that lack something and do not say so.
func (s *server) decisionsIndexOwed(ctx context.Context, who model.Actor, key string) (*displaymodel.IndexOwed, error) {
	types := append([]string{refs.DecisionSupertag}, pmdoc.WaitingTypes()...)
	var owed *displaymodel.IndexOwed
	if err := s.Deps.Store.Pool.QueryRow(ctx, decisionsIndexOwedSQL, key, refs.VisibilityArg(who), types).Scan(&owed); err != nil {
		return nil, fmt.Errorf("read which documents of %s owe their block index: %w", key, err)
	}
	return owed, nil
}

func (s *server) getIssueDecisions(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	view := r.URL.Query()["view"]
	if len(view) > 1 || (len(view) == 1 && view[0] != "spec-marks") {
		core.WriteError(w, r, apicode.InvalidQuery, "view must be given once, as spec-marks")
		return
	}
	if len(view) == 1 {
		s.readSpecMarkDecisions(w, r, who, key)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	answer := issueDecisions{OpenQuestions: []displaymodel.IssueAskRow{}}
	var err error
	if answer.IndexOwed, err = s.decisionsIndexOwed(r.Context(), who, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.Entries, answer.Decisions, err = s.decisionEntries(r.Context(), who, key, reader); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	spec, specFound, err := s.issueSpecDocument(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if specFound {
		if answer.OpenQuestions, err = s.specOpenQuestions(r.Context(), who, key, spec.ID, reader); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	// kept for one release: compat-objects
	if answer.Document, err = s.standingDecisionsDocument(r.Context(), key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readSpecMarkDecisions(w http.ResponseWriter, r *http.Request, who model.Actor, key string) {
	ctx := r.Context()
	answer := issueDecisions{Entries: []decisionEntry{}, Decisions: []displaymodel.Decision{}, OpenQuestions: []displaymodel.IssueAskRow{}}
	var refKey string
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select a.ref_key from artifacts a
		where a.issue_key = $1 and a.kind = 'doc' and a.is_primary
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	`, key).Scan(&refKey)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteJSON(w, http.StatusOK, answer)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.IndexOwed, err = s.decisionsIndexOwed(ctx, who, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	entries, _, err := s.decisionEntriesForSpec(ctx, who, key, reader, refKey)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	prefix := refKey + "#"
	for _, entry := range entries {
		if entry.Kind != "agent" && (entry.AnswerState == nil || *entry.AnswerState != "answered") {
			continue
		}
		if slices.ContainsFunc(entry.Shaped, func(link model.DecisionLink) bool {
			return strings.HasPrefix(link.To.ID, prefix)
		}) {
			answer.Entries = append(answer.Entries, entry)
		}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

// kept for one release: compat-objects
func (s *server) standingDecisionsDocument(ctx context.Context, key string) (*string, error) {
	var issueKey, session *string
	var project, slug, kind string
	var primary bool
	var deletedAt *time.Time
	_, atCut := asof.CutFrom(ctx)
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary,
		       (select d.deleted_at from artifact_deletions d where d.artifact_id = a.id)
		`+refs.DecisionsDocumentOf("$1", atCut), key).Scan(&issueKey, &project, &session, &slug, &kind, &primary, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the decisions document of %s: %w", key, err)
	}
	if deletedAt != nil {
		return nil, nil
	}
	reference := refs.ArtifactRef(issueKey, project, session, slug, kind, primary)
	return &reference, nil
}

func (s *server) issueSpecDocument(ctx context.Context, key string) (model.Artifact, bool, error) {
	artifact, err := s.LoadArtifactRow(ctx, s.Deps.Store.Pool, s.Deps.Store.Pool.QueryRow(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where issue_key = $1 and is_primary and kind = 'doc'
	`, key))
	if err != nil {
		if artifactMissing(err) {
			return model.Artifact{}, false, nil
		}
		return model.Artifact{}, false, err
	}
	return artifact, true, nil
}

func artifactMissing(err error) bool {
	var apiErr *apicode.Refused
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == apicode.ArtifactNotFound || apiErr.Code == apicode.ArtifactReferenceAmbiguous
}

func (s *server) specOpenQuestions(
	ctx context.Context, who model.Actor, key, specID string, reader *texttrees.Reader,
) ([]displaymodel.IssueAskRow, error) {
	answer, err := s.AskReads().Read(ctx, asks.Reader{Who: who}, asks.OpenQuestions(key, specID))
	if err != nil {
		return nil, err
	}
	for _, undecodable := range answer.Undecoded {
		s.Log().Warn("dispatch: an ask whose stored value does not decode is left out of the issue's open questions",
			"ask", undecodable.AskID, "issue", key, "err", undecodable)
	}
	questions := make([]displaymodel.IssueAskRow, len(answer.Asks))
	for index, read := range answer.Asks {
		questions[index].Ask, questions[index].LastReply = read.Wire(), read.LastReply
		reader.ShapeAsk(&questions[index].ShapedAsk)
	}
	return questions, nil
}

type keepDecisionInput struct {
	TextSHA256 string `json:"text_sha256" required:"true"`
}

func (s *server) keepDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input keepDecisionInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.TextSHA256 == "" {
		core.WriteError(w, r, apicode.InvalidKeep,
			"text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if document.IssueKey != nil {
		core.SuccessorValue(r, "key", *document.IssueKey)
	}
	blockID := r.PathValue("block_id")
	decision, onNode, err := s.KeptDecision(r.Context(), actor, document, blockID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decision.TextSHA256 != input.TextSHA256 {
		core.WriteError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	keep, err := s.WriteDecisionKeep(r.Context(), actor, document, decision, onNode)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, keep)
}

func (s *server) issueDecisionOf(ctx context.Context, who model.Actor, key, blockID string) (model.Artifact, displaymodel.Decision, bool, error) {
	documents, err := s.LoadDocumentReferences(ctx, s.Deps.Store.Pool, core.ArtifactTarget{IssueKey: &key})
	if err != nil {
		return model.Artifact{}, displaymodel.Decision{}, false, err
	}
	var deleted *model.Artifact
	for index, document := range documents {
		decision, onNode, err := s.KeptDecision(ctx, who, document, blockID)
		if refused, ok := errors.AsType[*apicode.Refused](err); ok && refused.Code == apicode.BlockNotFound {
			continue
		}
		if err != nil {
			return model.Artifact{}, displaymodel.Decision{}, false, err
		}
		if core.ArtifactDeletedError(document) != nil {
			if deleted == nil {
				deleted = &documents[index]
			}
			continue
		}
		if !onNode {
			// kept for one release: heading-keep
			if decision.Kept, err = headingKeep(ctx, s.Deps.Store.Pool, document.ID, blockID); err != nil {
				return model.Artifact{}, displaymodel.Decision{}, false, err
			}
		}
		return document, decision, onNode, nil
	}
	if deleted != nil {
		return *deleted, displaymodel.Decision{}, false, nil
	}
	return model.Artifact{}, displaymodel.Decision{}, false, core.Errorf(apicode.BlockNotFound, "issue %s has no document holding a decision %q", key, blockID)
}

// kept for one release: heading-keep
func headingKeep(ctx context.Context, q core.Queryer, artifactID, blockID string) (*model.DecisionKeep, error) {
	keep := model.DecisionKeep{ArtifactID: artifactID}
	err := q.QueryRow(ctx, `
		select block_id, text_sha256, changed_version, kept_by, kept_at
		from decision_keeps where artifact_id = $1::uuid and block_id = $2
	`, artifactID, blockID).Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the keep of decision %s: %w", blockID, err)
	}
	return &keep, nil
}

func (s *server) getDocumentRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	document, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read := model.DocumentRead{ArtifactID: document.ID}
	var version *int
	var at *time.Time
	err = s.Deps.Store.Pool.QueryRow(r.Context(), `
		select version, read_at from user_document_reads where login = $1 and artifact_id = $2::uuid
	`, model.CanonicalLogin(actor.ID), document.ID).Scan(&version, &at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, err)
		return
	}
	read.Version, read.ReadAt = version, at
	core.WriteJSON(w, http.StatusOK, read)
}

type documentReadInput struct {
	Version *int `json:"version" required:"true"`
}

func (s *server) putDocumentRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input documentReadInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Version == nil || *input.Version < 0 || !core.FitsIntegerColumn(*input.Version) {
		core.WriteError(w, r, apicode.InvalidState, fmt.Sprintf("version must be a whole number from 0 to %d", core.MaxIntegerColumn))
		return
	}
	document, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read, err := writeDocumentRead(r.Context(), s.Deps.Store.Pool, model.CanonicalLogin(actor.ID), document.ID, *input.Version)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, read)
}

func writeDocumentRead(ctx context.Context, q core.Queryer, login, artifactID string, version int) (model.DocumentRead, error) {
	read := model.DocumentRead{ArtifactID: artifactID}
	var stored int
	var at time.Time
	if err := q.QueryRow(ctx, `
		insert into user_document_reads (login, artifact_id, version) values ($1, $2::uuid, $3)
		on conflict (login, artifact_id) do update set version = excluded.version, read_at = now()
		returning version, read_at
	`, login, artifactID, version).Scan(&stored, &at); err != nil {
		return model.DocumentRead{}, err
	}
	read.Version, read.ReadAt = &stored, &at
	return read, nil
}
