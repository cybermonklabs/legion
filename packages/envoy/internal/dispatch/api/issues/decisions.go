package issues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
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

// DecisionsIndexOwed is read before the lists that it is about. A pass that ends between the two then leaves whole
// lists that say they can lack something, and never lists that lack something and do not say so.
func (s *Server) DecisionsIndexOwed(ctx context.Context, who model.Actor, key string) (*displaymodel.IndexOwed, error) {
	types := append([]string{refs.DecisionSupertag}, pmdoc.WaitingTypes()...)
	var owed *displaymodel.IndexOwed
	if err := s.Deps.Store.Pool.QueryRow(ctx, decisionsIndexOwedSQL, key, refs.VisibilityArg(who), types).Scan(&owed); err != nil {
		return nil, fmt.Errorf("read which documents of %s owe their block index: %w", key, err)
	}
	return owed, nil
}

func (s *Server) getIssueDecisions(w http.ResponseWriter, r *http.Request) {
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
	if answer.IndexOwed, err = s.DecisionsIndexOwed(r.Context(), who, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.Entries, answer.Decisions, err = s.DecisionEntries(r.Context(), who, key, reader); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	spec, specFound, err := s.IssueSpecDocument(r.Context(), key)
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
	if answer.Document, err = s.StandingDecisionsDocument(r.Context(), key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) readSpecMarkDecisions(w http.ResponseWriter, r *http.Request, who model.Actor, key string) {
	owed, err := s.DecisionsIndexOwed(r.Context(), who, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	entries, _, err := s.SpecMarkDecisions(r.Context(), who, key, reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, issueDecisions{Entries: entries, Decisions: []displaymodel.Decision{}, OpenQuestions: []displaymodel.IssueAskRow{}, IndexOwed: owed})
}

func (s *Server) SpecMarkDecisions(ctx context.Context, who model.Actor, key string, reader *texttrees.Reader) ([]decisionEntry, []displaymodel.Decision, error) {
	var refKey string
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select a.ref_key from artifacts a
		where a.issue_key = $1 and a.kind = 'doc' and a.is_primary
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	`, key).Scan(&refKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return []decisionEntry{}, []displaymodel.Decision{}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the address of the spec of %s: %w", key, err)
	}
	return s.decisionEntriesForSpec(ctx, who, key, reader, refKey)
}

// kept for one release: compat-objects
func (s *Server) StandingDecisionsDocument(ctx context.Context, key string) (*string, error) {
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

func (s *Server) IssueSpecDocument(ctx context.Context, key string) (model.Artifact, bool, error) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRow(ctx, s.Deps.Store.Pool, s.Deps.Store.Pool.QueryRow(ctx, `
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

func (s *Server) specOpenQuestions(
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

func (s *Server) issueDecisionOf(ctx context.Context, who model.Actor, key, blockID string) (model.Artifact, displaymodel.Decision, bool, error) {
	documents, err := documentkit.Of(s.Server).LoadDocumentReferences(ctx, s.Deps.Store.Pool, core.ArtifactTarget{IssueKey: &key})
	if err != nil {
		return model.Artifact{}, displaymodel.Decision{}, false, err
	}
	var deleted *model.Artifact
	for index, document := range documents {
		decision, onNode, err := issuekit.Of(s.Server).KeptDecision(ctx, who, document, blockID)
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
