package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	defineSelectionsMax = 20
	defineSelectionMax  = 500
)

// DefineBound runs from the start of the POST, including input reads and the
// initial transaction. A recovered run has only the remainder of this time.
const DefineBound = 150 * time.Second

func (s *server) defineBound() time.Duration {
	return cmp.Or(s.Deps.DefineBound, DefineBound)
}

var (
	defineModelRefusal       = apicode.Refusal{Condition: apicode.DefineModelUnconfigured, Code: apicode.DefineNoModel}
	definitionInputRefusal   = apicode.Refusal{Condition: apicode.DefinitionInvalid, Code: apicode.DefinitionInput}
	definitionMissingRefusal = apicode.Refusal{Condition: apicode.DefinitionMissing, Code: apicode.DefinitionNotFound}
	definitionLateRefusal    = apicode.Refusal{Condition: apicode.DefinitionAnsweredLate, Code: apicode.DefinitionAnswerLate}
	definedAskRefusal        = apicode.Refusal{Condition: apicode.DefinedAskMissing, Code: apicode.NotFound}
	definedDocumentRefusal   = apicode.Refusal{Condition: apicode.DefinedDocumentMissing, Code: apicode.ArtifactNotFound}
)

type defineInput struct {
	AskID    string   `json:"ask_id"`
	Document string   `json:"document"`
	Version  *int     `json:"version"`
	Words    []string `json:"words" required:"true"`
}

type myDefinitionsQuery struct {
	core.PageQuery `dispatch:"private"`
}

type definitionAnswerRead struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Body  string `json:"body"`
}

type defineSubject struct {
	subject    reviewer.Subject
	answers    string
	project    string
	askID      *string
	original   *model.TextWording
	block      *model.TextWording
	artifactID *string
	version    *int
}

func (s *server) createDefinition(w http.ResponseWriter, r *http.Request) {
	started := s.Clock().Now()
	deadline := started.Add(s.defineBound())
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
	input := core.V2Body[defineInput](r)
	if s.Deps.RewriteDefine == nil {
		core.WriteError(w, r, apicode.DefineNoModel,
			"this deployment sets no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*)")
		return
	}
	rd := s.Deps.RewriteDefine
	chosen, err := s.RequestModel(r, rd.Config.Model)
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
	where, err := s.defineSubject(ctx, input, person.ID, words)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	record, err := reviewer.BuildRecord(ctx, s.Deps.Store, where.subject)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var held []string
	if where.askID != nil {
		own, err := s.definedText(ctx, where, record, person, caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		held = heldWords(own, words)
	}
	id := uuid.NewString()
	writer, question := "", ""
	if len(held) > 0 && s.SideQuestionSession(ctx, where.subject.Writer) {
		if question, err = reviewer.DefineQuestion(s.AskAddress(ctx, *where.askID), where.subject.Text.Kind, oneLineWords(held)); err != nil {
			slog.Warn("dispatch: write a definition's side question", append([]any{"ask", *where.askID}, apirefusal.LogFields(err)...)...)
			question = ""
		} else {
			writer = where.subject.Writer
		}
	}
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
		id, person.ID, where.askID, where.artifactID, where.version, where.project, words, inputs,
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
	agent := core.DefinitionAgent{State: core.DefinitionAgentNone}
	if writer != "" {
		core.PartialWriteRecipients(ctx)
		until := created.Add(core.SideQuestionWait).UTC()
		agent = core.DefinitionAgent{State: core.DefinitionAgentWaiting, Session: writer, Question: question, Until: &until}
	}
	read := core.DefinitionRead{
		ID: id, Person: person.ID, AskID: where.askID, ArtifactID: where.artifactID, Version: where.version,
		Words: words, Inputs: inputs, State: core.DefinitionDefining, Definitions: []reviewer.Definition{},
		Agent: agent, Calls: []core.ReviewerCall{}, CreatedAt: created,
	}
	core.WriteJSON(w, http.StatusCreated, read)
	s.Detached.Go(func() {
		s.runDefinition(definitionRun{id: id, person: person.ID, attempt: 1, started: started, words: words, model: chosen}, &record, caller)
	})
}

func defineFailure(failed *reviewer.ModelError) string {
	if failed.Status == 0 {
		return "the model gave no definition: " + core.ModelFailure(failed)
	}
	answered := strconv.Itoa(failed.Status)
	if words := http.StatusText(failed.Status); words != "" {
		answered += " " + words
	}
	return "the model gave no definition: the model's provider answered " + answered
}

func (s *server) boundDefineStatements(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	left := deadline.Sub(s.Clock().Now())
	if left <= 0 {
		return fmt.Errorf("bound a Define's statements: %w", context.DeadlineExceeded)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", store.AtLeastMilliseconds(left)))
	return err
}

func (s *server) replayDefinition(w http.ResponseWriter, r *http.Request, point core.DefinitionRecovery, stored []byte) {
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
	if read.State == core.DefinitionDefining {
		if err := s.resumeDefinition(r.Context(), point.DefinitionID, person.ID); err != nil && r.Context().Err() == nil {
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

func sideQuestionFrame(id, writer, question string) systemFrame {
	return systemFrame{
		id: id, body: question, writer: writer, key: "definition:" + id, mode: "btw", expects: contracts.ExpectsReplyRequired,
	}
}

const sideQuestionClaimBound = 2 * dispatchenvoy.CallWindow

const sideQuestionClaimable = `(question_owed or
	(side_question_claimed_at is not null and side_question_claimed_at + $3::interval <= now()))`

type sideQuestionClaim struct {
	id, writer, question string
	at                   time.Time
}

func (s *server) claimSideQuestion(ctx context.Context, id string) (sideQuestionClaim, error) {
	claim := sideQuestionClaim{id: id}
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		update definitions set question_owed = false, side_question_claimed_at = clock_timestamp()
		where id = $1::uuid and agent_answer is null and created_at + $2::interval > now()
		  and `+sideQuestionClaimable+`
		returning coalesce(writer, ''), coalesce(agent_question, ''), side_question_claimed_at`,
		id, core.IntervalOf(core.SideQuestionWait), core.IntervalOf(sideQuestionClaimBound)).Scan(&claim.writer, &claim.question, &claim.at)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, nil
	}
	if err != nil {
		return sideQuestionClaim{}, fmt.Errorf("claim definition %s's side question: %w", id, err)
	}
	return claim, nil
}

const settleUnsentSideQuestionSet = `question_owed = false, side_question_claimed_at = null,
			writer = case when agent_answer is null then null else writer end,
			agent_question = case when agent_answer is null then null else agent_question end`

const settleSentSideQuestionSQL = `update definitions set side_question_claimed_at = null
	where id = $1::uuid and side_question_claimed_at = $2`

func (s *server) settleSideQuestion(claim sideQuestionClaim, sent bool) error {
	ctx, cancel := context.WithTimeout(s.PostContext(), dispatchenvoy.CallWindow)
	defer cancel()
	if sent {
		_, err := s.Deps.Store.Pool.Exec(ctx, settleSentSideQuestionSQL, claim.id, claim.at)
		return err
	}
	_, err := s.Deps.Store.Pool.Exec(ctx, `update definitions set `+settleUnsentSideQuestionSet+`
		where id = $1::uuid and side_question_claimed_at = $2`, claim.id, claim.at)
	return err
}

func (s *server) resumeSideQuestion(ctx context.Context, id string) error {
	send, cancel := context.WithTimeout(ctx, dispatchenvoy.CallWindow)
	defer cancel()
	claim, err := s.claimSideQuestion(send, id)
	if err != nil || claim.at.IsZero() {
		return err
	}
	err = s.sendSystemFrame(send, sideQuestionFrame(id, claim.writer, claim.question))
	if err != nil {
		slog.Warn("dispatch: send a definition's side question", append([]any{"definition", id, "session", claim.writer}, apirefusal.LogFields(err)...)...)
	}
	if err := s.settleSideQuestion(claim, err == nil); err != nil {
		return fmt.Errorf("settle definition %s's side question: %w", id, err)
	}
	return nil
}

type systemFrame struct {
	id, body, writer, key, mode string
	expects                     contracts.ExpectsReply
}

func (s *server) sendSystemFrame(ctx context.Context, frame systemFrame) error {
	if s.Deps.Envoy == nil || frame.writer == "" {
		return errors.New("no listener reaches the writer session")
	}
	target := "session:" + frame.writer
	message := model.Message{
		ID: frame.id, Author: core.ReviewerActor, Body: frame.body, Target: &target, CreatedAt: time.Now().UTC(),
		Deliveries: []model.MessageDelivery{},
	}
	encoded, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: core.MessageEvent(message, model.MessageCreated, core.ReviewerActor,
			core.MessageReplyThread{}.Payload(message, model.ReferenceChanges{})),
		Delivery: map[string]any{"attempt": 1, "mode": frame.mode},
	})
	if err != nil {
		return fmt.Errorf("encode the frame: %w", err)
	}
	carried, _ := model.EventBody(frame.body)
	_, err = s.Deps.Envoy.Send(ctx, dispatchenvoy.SendInput{
		TargetSession: frame.writer, Message: carried, Payload: encoded, IdempotencyKey: frame.key,
		ExpectsReply: frame.expects,
	})
	return err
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

func lineFeedDefinitions(definitions []reviewer.Definition) {
	for i := range definitions {
		definition := &definitions[i]
		definition.Words, definition.Meaning = lineending.ToLF(definition.Words), lineending.ToLF(definition.Meaning)
		for j, link := range definition.Links {
			definition.Links[j] = lineending.ToLF(link)
		}
	}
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

func (s *server) definedText(ctx context.Context, where defineSubject, record reviewer.Record, person, caller model.Actor) (string, error) {
	wording := where.block
	if wording == nil {
		wording = &model.TextWording{Body: record.Text.Body, Options: record.Text.Options}
	}
	kept := wordingParts(nil, *wording)
	if where.original != nil {
		kept = wordingParts(kept, *where.original)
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

func (s *server) referenceNames(ctx context.Context, person, caller model.Actor, shown []string) (map[string]string, error) {
	var (
		written []string
		parsed  []text.Ref
		seen    = map[string]bool{}
	)
	for _, part := range shown {
		for _, span := range text.DispatchSpans(part) {
			reference := part[span[0]:span[1]]
			if seen[reference] || len(written) == core.ReferenceTargetsMax {
				continue
			}
			seen[reference] = true
			if ref, err := core.ParseRequestRef(reference, s.Deps.Origins); err == nil {
				written, parsed = append(written, reference), append(parsed, ref)
			}
		}
	}
	if len(written) == 0 {
		return nil, nil
	}
	targets, err := s.ReferenceTargets(ctx, caller, person, written, nil)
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

// withinSeenDocument states, and an ask the caller does not see by the access package's rule of an
// the answer of an ask_id no ask has, by the rule withinSeenTarget states, before its record is
func (s *server) defineSubject(ctx context.Context, input defineInput, person string, words []string) (defineSubject, error) {
	askID, document := strings.TrimSpace(input.AskID), strings.TrimSpace(input.Document)
	if (askID == "") == (document == "") {
		return defineSubject{}, core.Errorf(apicode.DefinitionInput, "name the words' ask in ask_id or their document in document, one of the two")
	}
	if input.Version != nil && (*input.Version < 1 || !core.FitsIntegerColumn(*input.Version)) {
		return defineSubject{}, core.Errorf(apicode.DefinitionInput, "version must be a whole number from 1 to %d", core.MaxIntegerColumn)
	}
	if askID != "" {
		askID, valid := asks.IDOf(askID)
		if !valid {
			return defineSubject{}, core.Errorf(apicode.DefinitionInput, "ask_id is not an ask's id")
		}
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return defineSubject{}, err
		}
		if !access.SeesEveryRow(viewer) {
			found, sees, err := core.ReadAskSeen(asof.WithoutCut(ctx), s.Deps.Store.Pool, askID, viewer)
			if err != nil {
				return defineSubject{}, err
			}
			if !found || !sees {
				return defineSubject{}, core.Errorf(apicode.NotFound, "no ask has the id %s", askID)
			}
		}
		facts, err := asks.FactsUnchecked(ctx, s.Deps.Store.Pool, askID)
		var subject reviewer.Subject
		if err == nil {
			subject, err = reviewer.AskSubject(ctx, s.Deps.Store, askID)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return defineSubject{}, core.Errorf(apicode.NotFound, "no ask has the id %s", askID)
		}
		if err != nil {
			return defineSubject{}, err
		}
		if err := core.RefuseDeletedAskDocument(ctx, s.Deps.Store.Pool, subject.DocumentID); err != nil {
			return defineSubject{}, err
		}
		subject.Reader, subject.Viewer = person, viewer
		rewrites, err := s.AskReads().RewordingsUnchecked(ctx, []string{askID})
		if err != nil {
			return defineSubject{}, err
		}
		var original *model.TextWording
		if rewrite, held := rewrites[askID]; held {
			original = &rewrite.Original
		}
		var block *model.TextWording
		if input.Version != nil {
			if block, err = s.blockWordingAt(ctx, askID, subject, *input.Version); err != nil {
				return defineSubject{}, err
			}
		}
		return defineSubject{
			subject: subject, answers: "ask:" + askID, project: core.Deref(facts.Project), askID: &askID, original: original, block: block, version: input.Version,
		}, nil
	}
	if _, err := uuid.Parse(document); err != nil {
		return defineSubject{}, core.Errorf(apicode.DefinitionInput, "document is not a document's id")
	}
	var (
		kind, project, markdown string
		agentOwned              bool
		version                 *int
		held                    model.Artifact
		deletedAt               *time.Time
		deletedBy               []byte
	)
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select a.kind, a.session_id is not null,
			coalesce((select i.project_key from issues i where i.key = a.issue_key), a.project_key, ''),
			v.number, coalesce(v.text, ''), a.slug, a.name, ad.deleted_at, ad.deleted_by
		from artifacts a
		left join lateral (
			select av.number, `+versions.TextOf("av")+` as text from artifact_versions av
			where av.artifact_id = a.id and ($2::int is null or av.number = $2)
			order by av.number desc limit 1
		) v on true
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.id = $1::uuid`, document, input.Version).Scan(&kind, &agentOwned, &project, &version, &markdown,
		&held.Slug, &held.Name, &deletedAt, &deletedBy)
	if err == nil && project != "" {
		var viewer model.Viewer
		viewer, err = s.RequestViewer(ctx)
		if err == nil && !viewer.Reads(project) {
			err = pgx.ErrNoRows
		}
	}
	if err == nil {
		if held.DeletedAt, held.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return defineSubject{}, fmt.Errorf("decode the actor that deleted document %s: %w", document, err)
		}
		err = core.ArtifactDeletedError(held)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return defineSubject{}, core.Errorf(apicode.ArtifactNotFound, "artifact not found")
	case err != nil:
		return defineSubject{}, err
	case kind != "doc" || agentOwned || (version == nil && input.Version == nil):
		return defineSubject{}, core.Errorf(apicode.DefinitionInput,
			"document is not a document of an issue or a project: a file, an image or an agent conversation's upload has no words to define")
	case version == nil:
		return defineSubject{}, core.Errorf(apicode.VersionNotFound, "the document has no version %d", *input.Version)
	}
	subject := reviewer.Subject{
		Text:       reviewer.Text{Kind: reviewer.KindDocument, Body: markdown},
		ID:         document,
		DocumentID: document,
		Quote:      words[0],
		Reader:     person,
	}
	return defineSubject{
		subject: subject, answers: fmt.Sprintf("version:%s:%d", document, *version), project: project,
		artifactID: &document, version: version,
	}, nil
}

func (s *server) blockWordingAt(ctx context.Context, askID string, subject reviewer.Subject, version int) (*model.TextWording, error) {
	if subject.Text.Kind != reviewer.KindDecisionBlock {
		return nil, core.Errorf(apicode.DefinitionInput,
			"version names a version of a decision block's document, and ask %s is no decision block: name no version with it", askID)
	}
	stored, err := versions.Text(ctx, s.Deps.Store.Pool, subject.DocumentID, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, core.Errorf(apicode.VersionNotFound, "the decision block's document has no version %d", version)
	}
	if err != nil {
		return nil, err
	}
	var (
		question string
		options  []model.AskOption
	)
	if err = stored.Admit(); err == nil {
		question, options, err = docs.AskBlockWording(stored.Text, subject.BlockID)
	}
	if err != nil {
		var unreadable *docs.ErrAskBlockUnrepresentable
		if !errors.Is(err, pmdoc.ErrTargetNotFound) && !errors.As(err, &unreadable) {
			slog.Warn("dispatch: read a decision block's wording at a past version",
				"block", subject.BlockID, "version", version, "error", docs.LoggedError(err))
		}
		return &model.TextWording{}, nil
	}
	return &model.TextWording{Body: question, Options: options}, nil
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

func (s *server) recordDefineUse(ctx context.Context, tx pgx.Tx, id, person string, where defineSubject, words []string, deployment string) error {
	return s.Deps.Store.RecordDefineUse(ctx, tx, store.DefineUse{
		DefinitionID: id, Person: person, Project: where.project, Words: words, Answers: where.answers, Model: lineending.ToLF(deployment),
		At: s.Clock().Now(),
	})
}

func (s *server) loadDefinition(ctx context.Context, id, person string, viewer model.Viewer) (core.DefinitionRead, error) {
	read, err := core.ScanDefinition(s.Deps.Store.Pool.QueryRow(ctx, `
		select `+core.DefinitionColumns+` from definitions where id = $1::uuid and person = $3 and `+core.DefinitionVisible("definitions", "$4"),
		id, core.IntervalOf(core.SideQuestionWait), person, access.VisibilityArgument(viewer)))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.DefinitionRead{}, core.Errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	return read, err
}

func (s *server) getDefinition(w http.ResponseWriter, r *http.Request) {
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

func (s *server) listMyDefinitions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[myDefinitionsQuery](r).PageQuery
	ctx := r.Context()
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	visibility := access.VisibilityArgument(viewer)
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select `+core.DefinitionColumns+`, count(*) over () from definitions where person = $1 and `+core.DefinitionVisible("definitions", "$5")+`
		order by created_at desc, id desc limit $3 offset $4`,
		person.ID, core.IntervalOf(core.SideQuestionWait), query.Limit, query.Offset, visibility)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	items, total := []core.DefinitionRead{}, 0
	for rows.Next() {
		read, err := core.ScanDefinition(rows, &total)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		items = append(items, read)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(items) == 0 && query.Offset > 0 {
		if err := s.Deps.Store.Pool.QueryRow(ctx, `select count(*) from definitions where person = $1 and `+
			core.DefinitionVisible("definitions", "$2"), person.ID, visibility).Scan(&total); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query))
}

type definitionQuestion struct {
	writer, question, answer string
	open                     bool
}

func (asked *definitionQuestion) asks(session string) bool {
	return asked.question != "" && asked.writer == session
}

func (s *server) definitionQuestionOf(ctx context.Context, id string) (*definitionQuestion, error) {
	if s.Deps.Store == nil {
		return nil, nil
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, nil
	}
	var asked definitionQuestion
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
			created_at + $2::interval > now()
		from definitions where id = $1::uuid`, id, core.IntervalOf(core.SideQuestionWait)).Scan(&asked.writer, &asked.question, &asked.answer, &asked.open)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &asked, nil
}

func (s *server) definitionAsksCaller(r *http.Request, id string, supplied *model.Actor) (bool, error) {
	asked, err := s.definitionQuestionOf(r.Context(), id)
	if err != nil || asked == nil {
		return false, err
	}
	caller, human, ok := core.AdmittedCallerOf(r)
	if !ok || human {
		return false, nil
	}
	actor, err := core.SessionActorOf(r.Context(), s.Database(), caller, supplied)
	var refused *apicode.Refused
	if errors.As(err, &refused) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return asked.asks(actor.ID), nil
}

const notTheDefinitionsWriter = "only the session a definition's side question went to answers it"

func (s *server) answerDefinitionFrame(w http.ResponseWriter, r *http.Request, actor model.Actor, input messageReplyInput) bool {
	id, ctx := r.PathValue("id"), r.Context()
	asked, err := s.definitionQuestionOf(ctx, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if asked == nil {
		return false
	}
	switch {
	case !asked.asks(actor.ID):
		core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		return true
	case asked.answer != "":
		core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentAnswered, Body: asked.answer})
		return true
	case !asked.open:
		core.WriteError(w, r, apicode.DefinitionAnswerLate,
			"the side question's wait has ended: a definition takes the agent's answer for "+core.SideQuestionWait.String())
		return true
	case input.Body == nil:
		core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentWaiting})
		return true
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	defer tx.Rollback(ctx)
	var kept string
	err = tx.QueryRow(ctx, `
		update definitions set agent_answer = $2, agent_answered_at = now(), question_owed = false, side_question_claimed_at = null
		where id = $1::uuid and agent_answer is null and writer = $3 and agent_question is not null
		returning agent_answer`, id, *input.Body, actor.ID).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select coalesce(agent_answer, '') from definitions where id = $1::uuid`, id).Scan(&kept)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if kept == "" {
		core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		return true
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentAnswered, Body: kept})
	return true
}

func (s *server) repeatsAsTheDefinitionsWriter(w http.ResponseWriter, r *http.Request, id string) bool {
	var input messageReplyInput
	var err error
	if r.Body != http.NoBody {
		err = core.DecodeJSON(r, &input)
	} else if caller, _, _ := core.AdmittedCallerOf(r); !core.CredentialProvesSession(caller) {
		unread := core.Errorf(apicode.KeyInFlight,
			"the first request under this key ended while this one's body, which names its session, arrived and was not kept: ask again under the same key")
		unread.RetryAfter = 1
		err = unread
	}
	asks := false
	if err == nil {
		asks, err = s.definitionAsksCaller(r, id, input.Actor)
	}
	if asks {
		return true
	}
	w.Header().Del(contracts.IdempotencyReplayedHeader)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case core.RequestAPIVersion(r) == core.ApiV2:
		s.requireAnsweredMessageV2(w, r, id, input.Actor)
	default:
		if _, named := s.RequireActor(w, r, input.Actor); named {
			core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		}
	}
	return false
}

func (s *server) replayDefinitionAnswer(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) bool {
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	var defined bool
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `select exists (select from definitions where id = $1::uuid)`, id).Scan(&defined); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if !defined {
		return false
	}
	if !s.repeatsAsTheDefinitionsWriter(w, r, id) {
		return true
	}
	var kept definitionAnswerRead
	if err := json.Unmarshal(stored, &kept); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the kept answer to definition %s's side question: %w", id, err))
		return true
	}
	core.WriteJSON(w, status, kept)
	return true
}
