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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueDecisions struct {
	Entries []decisionEntry `json:"entries"`
	// kept for one release: compat-objects
	Document      *string       `json:"document"`
	OpenQuestions []issueAskRow `json:"open_questions"`
	// kept for one release: compat-objects
	Decisions []displaymodel.Decision `json:"decisions"`
}

func (s *server) getIssueDecisions(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	view := r.URL.Query()["view"]
	if len(view) > 1 || (len(view) == 1 && view[0] != "spec-marks") {
		writeError(w, r, apicode.InvalidQuery, "view must be given once, as spec-marks")
		return
	}
	if len(view) == 1 {
		s.readSpecMarkDecisions(w, r, who, key)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	answer := issueDecisions{OpenQuestions: []issueAskRow{}}
	var err error
	if answer.Entries, answer.Decisions, err = s.decisionEntries(r.Context(), who, key, reader); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	spec, specFound, err := s.issueSpecDocument(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if specFound {
		if answer.OpenQuestions, err = s.specOpenQuestions(r.Context(), who, key, spec.ID, reader); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// kept for one release: compat-objects
	if answer.Document, err = s.standingDecisionsDocument(r.Context(), key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readSpecMarkDecisions(w http.ResponseWriter, r *http.Request, who model.Actor, key string) {
	ctx := r.Context()
	answer := issueDecisions{Entries: []decisionEntry{}, Decisions: []displaymodel.Decision{}, OpenQuestions: []issueAskRow{}}
	var refKey string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select a.ref_key from artifacts a
		where a.issue_key = $1 and a.kind = 'doc' and a.is_primary
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	`, key).Scan(&refKey)
	if errors.Is(err, pgx.ErrNoRows) {
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	entries, _, err := s.decisionEntriesForSpec(ctx, who, key, reader, refKey)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader.resolve()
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
	WriteJSON(w, http.StatusOK, answer)
}

// kept for one release: compat-objects
func (s *server) standingDecisionsDocument(ctx context.Context, key string) (*string, error) {
	var issueKey, session *string
	var project, slug, kind string
	var primary bool
	var deletedAt *time.Time
	_, atCut := asof.CutFrom(ctx)
	err := s.deps.Store.Pool.QueryRow(ctx, `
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
	artifact, err := s.loadArtifactRow(ctx, s.deps.Store.Pool, s.deps.Store.Pool.QueryRow(ctx, `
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
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.code == apicode.ArtifactNotFound || apiErr.code == apicode.ArtifactReferenceAmbiguous
}

var specOpenQuestionsQuery = `
		select ` + inboxsql.AskReadColumns + `, ` + askReaderScopeColumn(3) + ` ` + inboxsql.AskReadFrom + `
		where a.issue_key = $1 and a.block_artifact_id = $2::uuid
		  and exists (
			select 1 from document_blocks d
			where d.artifact_id = a.block_artifact_id and d.block_id = a.block_id and d.type = any($4::text[]))
		order by a.created_at, a.id
	`

func (s *server) specOpenQuestions(
	ctx context.Context, who model.Actor, key, specID string, reader *displayTreeReader,
) ([]issueAskRow, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, specOpenQuestionsQuery, key, specID, refs.VisibilityArg(who), pmdoc.WaitingTypes())
	if err != nil {
		return nil, err
	}
	questions := []issueAskRow{}
	var scope *string
	for rows.Next() {
		ask, reply, err := scanAskRead(rows, &scope)
		if undecodable, ok := errors.AsType[*docs.UndecodableAskError](err); ok {
			s.log().Warn("dispatch: an ask whose stored value does not decode is left out of the issue's open questions",
				"ask", undecodable.AskID, "issue", key, "err", err)
			continue
		}
		if err != nil {
			rows.Close()
			return nil, err
		}
		if ask.State != "open" {
			continue
		}
		ask.Scope = model.ScopeNamed(scope)
		questions = append(questions, issueAskRow{Ask: ask, LastReply: reply})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	listed := make([]*model.Ask, len(questions))
	for index := range questions {
		listed[index] = &questions[index].Ask
	}
	if err := s.attachOpenedEventIDs(ctx, s.deps.Store.Pool, listed); err != nil {
		return nil, err
	}
	if err := attachAskBacklinkCounts(ctx, s.deps.Store.Pool, who, listed); err != nil {
		return nil, err
	}
	for index := range questions {
		questions[index].shape(reader)
	}
	return questions, nil
}

type keepDecisionInput struct {
	TextSHA256 string `json:"text_sha256" required:"true"`
}

func (s *server) keepDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input keepDecisionInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.TextSHA256 == "" {
		writeError(w, r, apicode.InvalidKeep,
			"text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if document.IssueKey != nil {
		successorValue(r, "key", *document.IssueKey)
	}
	blockID := r.PathValue("block_id")
	decision, onNode, err := s.keptDecision(r.Context(), actor, document, blockID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if decision.TextSHA256 != input.TextSHA256 {
		writeError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	keep, err := s.writeDecisionKeep(r.Context(), actor, document, decision, onNode)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, keep)
}

func (s *server) writeDecisionKeep(
	ctx context.Context, actor model.Actor, document model.Artifact, decision displaymodel.Decision, onNode bool,
) (model.DecisionKeep, error) {
	// kept for one release: heading-keep
	if !onNode {
		return s.writeHeadingKeep(ctx, actor, document, decision)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return model.DecisionKeep{}, err
	}
	defer tx.Rollback(ctx)
	keep, event, err := s.keepDecisionNode(ctx, tx, actor, document, decision)
	if err != nil {
		return model.DecisionKeep{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.DecisionKeep{}, err
	}
	s.publish(ctx, event)
	return keep, nil
}

// kept for one release: heading-keep
func (s *server) writeHeadingKeep(ctx context.Context, actor model.Actor, document model.Artifact, decision displaymodel.Decision) (model.DecisionKeep, error) {
	var keep model.DecisionKeep
	err := s.spellingTriesOf(ctx, func(ctx context.Context) error {
		var err error
		keep, err = s.writeHeadingKeepInTry(ctx, actor, document, decision)
		return err
	})
	return keep, err
}

// kept for one release: heading-keep
func (s *server) writeHeadingKeepInTry(ctx context.Context, actor model.Actor, document model.Artifact, decision displaymodel.Decision) (model.DecisionKeep, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.DecisionKeep{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	keep, event, err := s.keepDecisionHeading(ctx, documentCtx, tx, actor, document, decision)
	if err != nil {
		return model.DecisionKeep{}, err
	}
	if err := ledger.Commit(ctx); err != nil {
		return model.DecisionKeep{}, err
	}
	s.publish(ctx, event)
	return keep, nil
}

// kept for one release: heading-keep
func (s *server) keepDecisionHeading(ctx, documentCtx context.Context, tx pgx.Tx, actor model.Actor, document model.Artifact, decision displaymodel.Decision) (model.DecisionKeep, model.Event, error) {
	own := issueOwner(*document.IssueKey)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	document, err := loadLiveArtifactRowByID(ctx, tx, document.ID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	heading, found, err := s.deps.Docs.DecisionHeading(documentCtx, tx, document.ID, decision.BlockID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	if !found {
		return model.DecisionKeep{}, model.Event{}, errorf(apicode.BlockNotFound, "no decision %q in %s", decision.BlockID, document.Name)
	}
	if heading.TextSHA256 != decision.TextSHA256 {
		return model.DecisionKeep{}, model.Event{}, errorf(apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
	}
	keep := model.DecisionKeep{ArtifactID: document.ID}
	if err := tx.QueryRow(ctx, `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1::uuid, $2, $3, $4, $5)
		on conflict (artifact_id, block_id) do update
			set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version,
				kept_by = excluded.kept_by, kept_at = now()
		returning block_id, text_sha256, changed_version, kept_by, kept_at
	`, document.ID, decision.BlockID, decision.TextSHA256, decision.ChangedVersion,
		model.CanonicalLogin(actor.ID)).
		Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	event, err := s.appendEvent(ctx, tx, own.event("decision.kept", actor, map[string]any{
		"artifact_id":     document.ID,
		"block_id":        decision.BlockID,
		"changed_version": keep.ChangedVersion,
	}))
	return keep, event, err
}

func (s *server) keepDecisionNode(ctx context.Context, tx pgx.Tx, actor model.Actor, document model.Artifact, decision displaymodel.Decision) (model.DecisionKeep, model.Event, error) {
	own := issueOwner(*document.IssueKey)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	document, err := loadLiveArtifactRowByID(ctx, tx, document.ID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	current, found, err := s.readDecisionNode(ctx, tx, actor, document, decision.BlockID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	if !found || current.Replaced {
		return model.DecisionKeep{}, model.Event{}, errorf(apicode.BlockNotFound, "no decision %q in %s", decision.BlockID, document.Name)
	}
	if current.TextSHA256 != decision.TextSHA256 {
		return model.DecisionKeep{}, model.Event{}, errorf(apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
	}
	decision = current
	login := model.CanonicalLogin(actor.ID)
	address := refs.BlockAddress(document.RefKey, decision.BlockID)
	at := time.Now().UTC().Truncate(time.Microsecond)
	earlier, err := graphstore.CurrentOut(ctx, tx, refs.BlockNodeKind, address, []string{refs.TupleKeptBy})
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	var tuples []graphstore.Tuple
	for _, kept := range earlier {
		if kept.ToKind != graphstore.KindPerson || kept.ToID != login {
			tuples = append(tuples, graphstore.Tuple{
				FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.TupleKeptBy,
				ToKind: kept.ToKind, ToID: kept.ToID, At: at, Who: actor, Asserted: false,
			})
		}
	}
	tuples = append(tuples,
		graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.TupleKeptBy,
			ToKind: graphstore.KindPerson, ToID: login, At: at, Who: actor, Asserted: true,
		},
		graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.ValueKeptTextSum,
			ToKind: graphstore.KindValue, ToID: decision.TextSHA256, At: at, Who: actor, Asserted: true,
		},
	)
	held := graphstore.PlanUncaused([]graphstore.Node{graphstore.PersonNode(login, actor, at, graphstore.NoEvent)}, tuples)
	keep := model.DecisionKeep{ArtifactID: document.ID}
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, held)
		b.Queue("", `
			insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at)
			values ($1::uuid, $2, $3, $4, $5, $6)
			on conflict (artifact_id, block_id) do update
				set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version,
					kept_by = excluded.kept_by, kept_at = excluded.kept_at
			returning block_id, text_sha256, changed_version, kept_by, kept_at
		`, document.ID, decision.BlockID, decision.TextSHA256, decision.ChangedVersion, login, at).QueryRow(func(row pgx.Row) error {
			return row.Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt)
		})
		if err := s.deps.Events.QueueAppend(b, own.event("decision.kept", actor, map[string]any{
			"artifact_id":     document.ID,
			"block_id":        decision.BlockID,
			"changed_version": decision.ChangedVersion,
		}), func(written model.Event) { event = written }); err != nil {
			return err
		}
		graphstore.QueueCaused(b, held, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	return keep, event, nil
}

func (s *server) keptDecision(ctx context.Context, who model.Actor, document model.Artifact, blockID string) (displaymodel.Decision, bool, error) {
	notFound := errorf(apicode.BlockNotFound, "no decision %q in %s", blockID, document.Name)
	if document.IssueKey == nil {
		return displaymodel.Decision{}, false, notFound
	}
	node, found, err := s.readDecisionNode(ctx, s.deps.Store.Pool, who, document, blockID)
	if err != nil {
		return displaymodel.Decision{}, false, err
	}
	if found {
		if node.Replaced {
			return displaymodel.Decision{}, false, notFound
		}
		return node, true, nil
	}
	// kept for one release: heading-keep
	heading, found, err := s.deps.Docs.DecisionHeading(ctx, s.deps.Store.Pool, document.ID, blockID)
	if err != nil {
		return displaymodel.Decision{}, false, err
	}
	if !found {
		return displaymodel.Decision{}, false, notFound
	}
	return displaymodel.Decision{
		BlockID: blockID, Text: heading.Text, TextSHA256: heading.TextSHA256,
		ChangedVersion: heading.ChangedVersion, Kind: "agent",
	}, false, nil
}

func (s *server) readDecisionNode(ctx context.Context, q queryer, who model.Actor, document model.Artifact, blockID string) (displaymodel.Decision, bool, error) {
	if document.IssueKey == nil || document.Kind != "doc" {
		return displaymodel.Decision{}, false, nil
	}
	decisions, err := decisionread.Decisions(ctx, q, who,
		[]decisionread.Node{{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(document.RefKey, blockID)}})
	if err != nil || len(decisions) == 0 || decisions[0].Kind != "agent" {
		return displaymodel.Decision{}, false, err
	}
	return decisions[0], true, nil
}

func (s *server) issueDecisionOf(ctx context.Context, who model.Actor, key, blockID string) (model.Artifact, displaymodel.Decision, bool, error) {
	documents, err := s.loadDocumentReferences(ctx, s.deps.Store.Pool, artifactTarget{IssueKey: &key})
	if err != nil {
		return model.Artifact{}, displaymodel.Decision{}, false, err
	}
	var deleted *model.Artifact
	for index, document := range documents {
		decision, onNode, err := s.keptDecision(ctx, who, document, blockID)
		if refused, ok := errors.AsType[*apiError](err); ok && refused.code == apicode.BlockNotFound {
			continue
		}
		if err != nil {
			return model.Artifact{}, displaymodel.Decision{}, false, err
		}
		if artifactDeletedError(document) != nil {
			if deleted == nil {
				deleted = &documents[index]
			}
			continue
		}
		if !onNode {
			// kept for one release: heading-keep
			if decision.Kept, err = headingKeep(ctx, s.deps.Store.Pool, document.ID, blockID); err != nil {
				return model.Artifact{}, displaymodel.Decision{}, false, err
			}
		}
		return document, decision, onNode, nil
	}
	if deleted != nil {
		return *deleted, displaymodel.Decision{}, false, nil
	}
	return model.Artifact{}, displaymodel.Decision{}, false, errorf(apicode.BlockNotFound, "issue %s has no document holding a decision %q", key, blockID)
}

// kept for one release: heading-keep
func headingKeep(ctx context.Context, q queryer, artifactID, blockID string) (*model.DecisionKeep, error) {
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
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	document, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read := model.DocumentRead{ArtifactID: document.ID}
	var version *int
	var at *time.Time
	err = s.deps.Store.Pool.QueryRow(r.Context(), `
		select version, read_at from user_document_reads where login = $1 and artifact_id = $2::uuid
	`, model.CanonicalLogin(actor.ID), document.ID).Scan(&version, &at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.writeHandlerError(w, r, err)
		return
	}
	read.Version, read.ReadAt = version, at
	WriteJSON(w, http.StatusOK, read)
}

type documentReadInput struct {
	Version *int `json:"version" required:"true"`
}

func (s *server) putDocumentRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input documentReadInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Version == nil || *input.Version < 0 || !fitsIntegerColumn(*input.Version) {
		writeError(w, r, apicode.InvalidState, fmt.Sprintf("version must be a whole number from 0 to %d", maxIntegerColumn))
		return
	}
	document, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read, err := writeDocumentRead(r.Context(), s.deps.Store.Pool, model.CanonicalLogin(actor.ID), document.ID, *input.Version)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

func writeDocumentRead(ctx context.Context, q queryer, login, artifactID string, version int) (model.DocumentRead, error) {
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
