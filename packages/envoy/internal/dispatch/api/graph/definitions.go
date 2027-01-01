package graph

import (
	"cmp"
	"context"

	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	defineSelectionsMax = 20
	defineSelectionMax  = 500
)

var (
	defineModelRefusal       = apicode.Refusal{Condition: apicode.DefineModelUnconfigured, Code: apicode.DefineNoModel}
	definitionInputRefusal   = apicode.Refusal{Condition: apicode.DefinitionInvalid, Code: apicode.DefinitionInput}
	definitionMissingRefusal = apicode.Refusal{Condition: apicode.DefinitionMissing, Code: apicode.DefinitionNotFound}
	definedAskRefusal        = apicode.Refusal{Condition: apicode.DefinedAskMissing, Code: apicode.NotFound}
	definedDocumentRefusal   = apicode.Refusal{Condition: apicode.DefinedDocumentMissing, Code: apicode.ArtifactNotFound}
)

func (s *Server) createDefinition(w http.ResponseWriter, r *http.Request) {
	if !core.DecodedWriteSchema(r) {
		s.UnderDecodedWriteSchema(w, r, s.createDefinition)
		return
	}
	started := s.Clock().Now()
	deadline := started.Add(graphkit.Of(s.Server).DefineBound())
	bounded, cancel := s.Clock().WithDeadline(r.Context(), deadline)
	defer cancel()
	r = r.WithContext(bounded)
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	input := core.V2Body[graphkit.DefineInput](r)
	if s.Deps.RewriteDefine == nil {
		core.WriteError(w, r, apicode.DefineNoModel,
			"this deployment sets no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*)")
		return
	}
	rd := s.Deps.RewriteDefine
	chosen, err := graphkit.Of(s.Server).RequestModel(r, rd.Config.Model)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	words, err := defineWords(input.Words)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := core.WithRequestViewer(r.Context(), caller)
	where, err := graphkit.Of(s.Server).DefineSubject(ctx, input, person.ID, words)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	record, err := reviewer.BuildRecord(ctx, s.Deps.Store, where.Subject)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var held []string
	if where.AskID != nil {
		own, err := s.definedText(ctx, where, record, person, caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		held = heldWords(own, words)
	}
	id := uuid.NewString()
	writer, question := "", ""
	if len(held) > 0 && conversationkit.Of(s.Server).SideQuestionSession(ctx, where.Subject.Writer) {
		if question, err = reviewer.DefineQuestion(conversationkit.Of(s.Server).AskAddress(ctx, *where.AskID), where.Subject.Text.Kind, oneLineWords(held)); err != nil {
			slog.Warn("dispatch: write a definition's side question", append([]any{"ask", *where.AskID}, apirefusal.LogFields(err)...)...)
			question = ""
		} else {
			writer = where.Subject.Writer
		}
	}
	run, admitted := s.Detached.Reserve()
	if !admitted {
		s.WriteHandlerError(w, r, core.ErrShuttingDown)
		return
	}
	defer run.Release()
	inputs := recordInputs(record)
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := s.boundDefineStatements(ctx, tx, deadline); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var created time.Time
	if err := tx.QueryRow(ctx, `
		insert into definitions (id, person, ask_id, artifact_id, version, project, words, inputs,
			writer, agent_question, question_owed, started_at, heartbeat_at, attempts)
		values ($1, $2, $3, $4, $5, nullif($6, ''), $7, $8,
			nullif($9, ''), nullif($10, ''), $9 <> '', $11, now(), 1)
		returning created_at`,
		id, person.ID, where.AskID, where.ArtifactID, where.Version, where.Project, words, inputs,
		writer, question, started).Scan(&created); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.recordDefineUse(ctx, tx, id, person.ID, where, words, defineDeployment(chosen)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.BindRequestKeyRecovery(ctx, tx, core.DefinitionRecovery{DefinitionID: id}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	agent := graphkit.DefinitionAgent{State: graphkit.DefinitionAgentNone}
	if writer != "" {
		conversationkit.PartialWriteRecipients(ctx)
		until := created.Add(core.SideQuestionWait).UTC()
		agent = graphkit.DefinitionAgent{State: graphkit.DefinitionAgentWaiting, Session: writer, Question: question, Until: &until}
	}
	read := graphkit.DefinitionRead{
		ID: id, Person: person.ID, AskID: where.AskID, ArtifactID: where.ArtifactID, Version: where.Version,
		Words: words, Inputs: inputs, State: graphkit.DefinitionDefining, Definitions: []reviewer.Definition{},
		Agent: agent, Calls: []conversationkit.ReviewerCall{}, CreatedAt: created,
	}
	core.WriteJSON(w, http.StatusCreated, read)
	run.Go(func() {
		graphkit.Of(s.Server).RunDefinition(graphkit.DefinitionRun{Id: id, Person: person.ID, Attempt: 1, Started: started, Words: words, Model: chosen}, &record, caller)
	})
}

func (s *Server) boundDefineStatements(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	left := deadline.Sub(s.Clock().Now())
	if left <= 0 {
		return fmt.Errorf("bound a Define's statements: %w", context.DeadlineExceeded)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", store.AtLeastMilliseconds(left)))
	return err
}

func (s *Server) replayDefinition(w http.ResponseWriter, r *http.Request, point core.DefinitionRecovery, stored []byte) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	read, err := s.loadDefinition(r.Context(), point.DefinitionID, person.ID, viewer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if read.State == graphkit.DefinitionDefining {
		if err := graphkit.Of(s.Server).ResumeDefinition(r.Context(), point.DefinitionID, person.ID); err != nil && r.Context().Err() == nil {
			s.Log().Warn("dispatch: resume a stopped Define for a repeat of its request", "definition", point.DefinitionID, "error", err)
		}
		read, err = s.loadDefinition(r.Context(), point.DefinitionID, person.ID, viewer)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.WriteRefreshed(w, r, http.StatusCreated, stored, read)
}

func defineWords(selected []string) ([]string, error) {
	words := make([]string, 0, len(selected))
	for _, word := range selected {
		word = strings.TrimSpace(lineending.ToLF(word))
		if word == "" {
			continue
		}
		if utf8.RuneCountInString(word) > defineSelectionMax {
			return nil, core.Errorf(apicode.DefinitionInput, "each selection is at most %d characters", defineSelectionMax)
		}
		words = append(words, word)
	}
	switch {
	case len(words) == 0:
		return nil, core.Errorf(apicode.DefinitionInput, "words names no words to define")
	case len(words) > defineSelectionsMax:
		return nil, core.Errorf(apicode.DefinitionInput, "words names at most %d selections", defineSelectionsMax)
	}
	return words, nil
}

func heldWords(own string, words []string) []string {
	var held []string
	for _, word := range words {
		if strings.Contains(own, collapsedSpace(word)) {
			held = append(held, word)
		}
	}
	return held
}

func (s *Server) definedText(ctx context.Context, where graphkit.DefineSubject, record reviewer.Record, person, caller model.Actor) (string, error) {
	wording := where.Block
	if wording == nil {
		wording = &model.TextWording{Body: record.Text.Body, Options: record.Text.Options}
	}
	kept := wordingParts(nil, *wording)
	if where.Original != nil {
		kept = wordingParts(kept, *where.Original)
	}
	shown := make([]string, len(kept))
	for index, part := range kept {
		shown[index] = shownText(part)
	}
	names, err := s.referenceNames(ctx, person, caller, shown)
	if err != nil {
		return "", err
	}
	parts := slices.Concat(kept, shown)
	for _, part := range shown {
		if drawn, named := drawnReferences(part, names); named {
			parts = append(parts, drawn)
		}
	}
	return collapsedSpace(strings.Join(parts, "\n")), nil
}

func wordingParts(parts []string, wording model.TextWording) []string {
	parts = append(parts, wording.Body)
	for _, option := range wording.Options {
		parts = append(parts, option.Label, option.Description)
	}
	return parts
}

func (s *Server) referenceNames(ctx context.Context, person, caller model.Actor, shown []string) (map[string]string, error) {
	var (
		written []string
		parsed  []text.Ref
		seen    = map[string]bool{}
	)
	for _, part := range shown {
		for _, span := range text.DispatchSpans(part) {
			reference := part[span[0]:span[1]]
			if seen[reference] || len(written) == graphkit.ReferenceTargetsMax {
				continue
			}
			seen[reference] = true
			if ref, err := graphkit.ParseRequestRef(reference, s.Deps.Origins); err == nil {
				written, parsed = append(written, reference), append(parsed, ref)
			}
		}
	}
	if len(written) == 0 {
		return nil, nil
	}
	targets, err := graphkit.Of(s.Server).ReferenceTargets(ctx, caller, person, written, nil)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(targets))
	for index, target := range targets {
		switch {
		case target.Gone || target.Name == "":
		case target.Kind == "issue":
			names[written[index]] = parsed[index].ID
		default:
			names[written[index]] = target.Name
		}
	}
	return names, nil
}

func drawnReferences(shown string, names map[string]string) (string, bool) {
	if len(names) == 0 {
		return "", false
	}
	var drawn strings.Builder
	at := 0
	for _, span := range text.DispatchSpans(shown) {
		name, named := names[shown[span[0]:span[1]]]
		if !named {
			continue
		}
		drawn.WriteString(shown[at:span[0]])
		drawn.WriteString(name)
		at = span[1]
	}
	if at == 0 {
		return "", false
	}
	drawn.WriteString(shown[at:])
	return drawn.String(), true
}

func shownText(markdown string) string {
	var text strings.Builder
	pmdoc.Walk(pmdoc.ReadForDisplay(markdown, pmdoc.DisplayLatest), func(node *pmdoc.Node) bool {
		if node.Type == "text" {
			text.WriteString(node.Text)
		} else {
			text.WriteByte('\n')
		}
		return true
	})
	return text.String()
}

func oneLineWords(words []string) []string {
	lines := make([]string, len(words))
	for i, word := range words {
		lines[i] = collapsedSpace(word)
	}
	return lines
}

func collapsedSpace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func recordInputs(record reviewer.Record) []string {
	inputs := []string{"text"}
	if len(record.Thread) > 0 {
		inputs = append(inputs, "thread")
	}
	if record.Document != nil && !(record.Document.Holds && record.Text.Kind == reviewer.KindDocument) {
		inputs = append(inputs, "document:"+record.Document.Name)
	}
	if record.IssueKey != "" {
		inputs = append(inputs, "issue:"+record.IssueKey)
	}
	if record.Project != "" {
		inputs = append(inputs, "project:"+record.Project)
	}
	if record.Decisions != "" {
		inputs = append(inputs, "decisions")
	}
	if len(record.WriterTexts) > 0 {
		inputs = append(inputs, "writer_texts")
	}
	if len(record.ShownReaderWords()) > 0 {
		inputs = append(inputs, "reader_words")
	}
	return inputs
}

func defineDeployment(chosen reviewer.Model) string {
	return cmp.Or(chosen.Model.Endpoint.Deployment, chosen.Model.ID)
}

func (s *Server) recordDefineUse(ctx context.Context, tx pgx.Tx, id, person string, where graphkit.DefineSubject, words []string, deployment string) error {
	return s.Deps.Store.RecordDefineUse(ctx, tx, store.DefineUse{
		DefinitionID: id, Person: person, Project: where.Project, Words: words, Answers: where.Answers, Model: lineending.ToLF(deployment),
		At: s.Clock().Now(),
	})
}

func (s *Server) loadDefinition(ctx context.Context, id, person string, viewer model.Viewer) (graphkit.DefinitionRead, error) {
	read, err := graphkit.ScanDefinition(s.Deps.Store.Pool.QueryRow(ctx, `
		select `+graphkit.DefinitionColumns+` from definitions where id = $1::uuid and person = $3 and `+core.DefinitionVisible("definitions", "$4"),
		id, conversationkit.IntervalOf(core.SideQuestionWait), person, access.VisibilityArgument(viewer)))
	if errors.Is(err, pgx.ErrNoRows) {
		return graphkit.DefinitionRead{}, core.Errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	return read, err
}

type definitionsQuery struct {
	Limit int `query:"limit"`
}

// DefinitionList is the newest of a person's definitions, and how many the person has.
type DefinitionList struct {
	Items []graphkit.DefinitionRead `json:"items"`
	Total int                       `json:"total"`
}

func (s *Server) listDefinitions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	items, total, err := graphkit.Of(s.Server).DefinitionsOf(r.Context(), person.ID, viewer, core.PageQuery{Limit: core.V2Query[definitionsQuery](r).Limit})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, DefinitionList{Items: items, Total: total})
}

func (s *Server) getDefinition(w http.ResponseWriter, r *http.Request) {
	if draftstream.Asked(w, r) {
		s.streamDefinition(w, r)
		return
	}
	person, ok := s.ActingPerson(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "definition", apicode.DefinitionNotFound) {
		return
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	read, err := s.loadDefinition(r.Context(), r.PathValue("id"), person.ID, viewer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, read)
}
