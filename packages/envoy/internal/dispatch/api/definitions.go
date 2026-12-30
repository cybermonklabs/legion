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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	return cmp.Or(s.deps.DefineBound, DefineBound)
}

const (
	definitionAgentNone       = "none"
	definitionAgentWaiting    = "waiting"
	definitionAgentAnswered   = "answered"
	definitionAgentUnanswered = "unanswered"

	definitionDefining = "defining"
	definitionDefined  = "defined"
	definitionFailed   = "failed"
)

var (
	defineModelRefusal       = apicode.Refusal{Condition: apicode.DefineModelUnconfigured, Code: apicode.DefineNoModel}
	definitionInputRefusal   = apicode.Refusal{Condition: apicode.DefinitionInvalid, Code: apicode.DefinitionInput}
	definitionMissingRefusal = apicode.Refusal{Condition: apicode.DefinitionMissing, Code: apicode.DefinitionNotFound}
	definedAskRefusal        = apicode.Refusal{Condition: apicode.DefinedAskMissing, Code: apicode.NotFound}
	definedDocumentRefusal   = apicode.Refusal{Condition: apicode.DefinedDocumentMissing, Code: apicode.ArtifactNotFound}
	errDefinitionRecipient   = errors.New("the receiving registration's access withholds this definition")
)

type defineInput struct {
	AskID    string   `json:"ask_id"`
	Document string   `json:"document"`
	Version  *int     `json:"version"`
	Words    []string `json:"words" required:"true"`
}

type definitionAgent struct {
	State      string     `json:"state"`
	Session    string     `json:"session,omitempty"`
	Question   string     `json:"question,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	Until      *time.Time `json:"until,omitempty"`
}

type definitionRead struct {
	ID          string                `json:"id"`
	Person      string                `json:"person"`
	AskID       *string               `json:"ask_id"`
	ArtifactID  *string               `json:"artifact_id"`
	Version     *int                  `json:"version"`
	Words       []string              `json:"words"`
	Inputs      []string              `json:"inputs"`
	State       string                `json:"state,omitempty" enum:"defining,defined,failed"`
	Definitions []reviewer.Definition `json:"definitions"`
	Failure     string                `json:"failure,omitempty"`
	Agent       definitionAgent       `json:"agent"`
	Calls       []reviewerCall        `json:"calls"`
	CreatedAt   time.Time             `json:"created_at"`
}

type myDefinitionsQuery struct {
	pageQuery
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
	started := s.clock().Now()
	deadline := started.Add(s.defineBound())
	bounded, cancel := s.clock().WithDeadline(r.Context(), deadline)
	defer cancel()
	r = r.WithContext(bounded)
	person, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	input := v2Body[defineInput](r)
	ctx := withRequestViewer(r.Context(), caller)
	if err := s.requireDefinitionSource(ctx, input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if s.deps.RewriteDefine == nil {
		writeError(w, r, apicode.DefineNoModel,
			"this deployment sets no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*)")
		return
	}
	rd := s.deps.RewriteDefine
	chosen, err := s.requestModel(r, rd.config.Model)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	words, err := defineWords(input.Words)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	where, err := s.defineSubject(ctx, input, person.ID, words)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	record, err := s.backgroundModelRecord(ctx, where.subject)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var held []string
	if where.askID != nil {
		own, err := s.definedText(ctx, where, record, person, caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		held = heldWords(own, words)
	}
	id := uuid.NewString()
	writer, question := "", ""
	shown, err := s.shownSessions(ctx, []string{where.subject.Writer})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(held) > 0 && shown(where.subject.Writer) && s.sideQuestionSession(ctx, where.subject.Writer) {
		if question, err = reviewer.DefineQuestion(s.askAddress(ctx, *where.askID), where.subject.Text.Kind, oneLineWords(held)); err != nil {
			slog.Warn("dispatch: write a definition's side question", "ask", *where.askID, "error", err)
			question = ""
		} else {
			writer = where.subject.Writer
		}
	}
	var targets []string
	if writer != "" {
		targets = []string{"session:" + writer}
	}
	ctx, err = s.prepareRecipientCheck(ctx, targets)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	keepKeyedFailure(ctx)
	inputs := recordInputs(record)
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := s.boundDefineStatements(ctx, tx, deadline); err != nil {
		s.writeHandlerError(w, r, err)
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
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.refuseStoredRecipients(ctx, tx, "definitions", id, targets, "receive this definition's side question"); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.recordDefineUse(ctx, tx, id, person.ID, where, words, defineDeployment(chosen)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := bindRequestKeyRecovery(ctx, tx, definitionRecovery{DefinitionID: id}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	agent := definitionAgent{State: definitionAgentNone}
	if writer != "" {
		partialWriteRecipients(ctx)
		until := created.Add(sideQuestionWait).UTC()
		agent = definitionAgent{State: definitionAgentWaiting, Session: writer, Question: question, Until: &until}
	}
	read := definitionRead{
		ID: id, Person: person.ID, AskID: where.askID, ArtifactID: where.artifactID, Version: where.version,
		Words: words, Inputs: inputs, State: definitionDefining, Definitions: []reviewer.Definition{},
		Agent: agent, Calls: []reviewerCall{}, CreatedAt: created,
	}
	WriteJSON(w, http.StatusCreated, read)
	s.detached.Go(func() {
		s.runDefinition(definitionRun{id: id, person: person.ID, attempt: 1, started: started, words: words, model: chosen}, &record, caller)
	})
}

func (s *server) requireDefinitionSource(ctx context.Context, input defineInput) error {
	viewer, err := s.requestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return err
	}
	askID, document := strings.TrimSpace(input.AskID), strings.TrimSpace(input.Document)
	if (askID == "") == (document == "") {
		return nil
	}
	var held bool
	if askID != "" {
		if _, err := uuid.Parse(askID); err != nil {
			return nil
		}
		err := s.deps.Store.Pool.QueryRow(ctx, `select true from asks where id = $1::uuid`, askID).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.NotFound, "no ask has the id %s", askID)
		}
		return err
	}
	if _, err := uuid.Parse(document); err != nil {
		return nil
	}
	err = s.deps.Store.Pool.QueryRow(ctx, `select true from artifacts where id = $1::uuid`, document).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	return err
}

func defineFailure(failed *reviewer.ModelError) string {
	if failed.Status == 0 {
		return "the model gave no definition: " + modelFailure(failed)
	}
	answered := strconv.Itoa(failed.Status)
	if words := http.StatusText(failed.Status); words != "" {
		answered += " " + words
	}
	return "the model gave no definition: the model's provider answered " + answered
}

func (s *server) boundDefineStatements(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	left := deadline.Sub(s.clock().Now())
	if left <= 0 {
		return fmt.Errorf("bound a Define's statements: %w", context.DeadlineExceeded)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", store.AtLeastMilliseconds(left)))
	return err
}

type definitionRecovery struct {
	DefinitionID string `json:"definition_id"`
}

func (s *server) replayDefinition(w http.ResponseWriter, r *http.Request, point definitionRecovery, stored []byte) {
	person, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	read, err := s.loadDefinition(r.Context(), point.DefinitionID, person.ID, viewer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if read.State == definitionDefining {
		if err := s.resumeDefinition(r.Context(), point.DefinitionID, person.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		read, err = s.loadDefinition(r.Context(), point.DefinitionID, person.ID, viewer)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.writeRefreshed(w, r, http.StatusCreated, stored, read)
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
	err := s.deps.Store.Pool.QueryRow(ctx, `
		update definitions set question_owed = false, side_question_claimed_at = clock_timestamp()
		where id = $1::uuid and agent_answer is null and created_at + $2::interval > now()
		  and `+sideQuestionClaimable+`
		returning coalesce(writer, ''), coalesce(agent_question, ''), side_question_claimed_at`,
		id, intervalOf(sideQuestionWait), intervalOf(sideQuestionClaimBound)).Scan(&claim.writer, &claim.question, &claim.at)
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
	ctx, cancel := context.WithTimeout(s.postContext(), dispatchenvoy.CallWindow)
	defer cancel()
	if sent {
		_, err := s.deps.Store.Pool.Exec(ctx, settleSentSideQuestionSQL, claim.id, claim.at)
		return err
	}
	_, err := s.deps.Store.Pool.Exec(ctx, `update definitions set `+settleUnsentSideQuestionSet+`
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
		slog.Warn("dispatch: send a definition's side question", "definition", id, "session", claim.writer, "error", err)
		if errors.Is(err, errDefinitionRecipient) {
			retry, cancel := context.WithTimeout(s.postContext(), dispatchenvoy.CallWindow)
			defer cancel()
			_, releaseErr := s.deps.System.Pool.Exec(retry, `
				update definitions set question_owed = true, side_question_claimed_at = null
				where id = $1::uuid and side_question_claimed_at = $2`, claim.id, claim.at)
			return errors.Join(err, releaseErr)
		}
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
	if s.deps.Envoy == nil || frame.writer == "" {
		return errors.New("no listener reaches the writer session")
	}
	target := "session:" + frame.writer
	message := model.Message{ID: frame.id, Author: reviewerActor, Body: frame.body, Target: &target, CreatedAt: time.Now().UTC()}
	encoded, err := json.Marshal(struct {
		DefinitionID string      `json:"definition_id"`
		Event        model.Event `json:"event"`
		Delivery     any         `json:"delivery"`
	}{
		DefinitionID: frame.id,
		Event: model.Event{
			Type: "message.created", Actor: reviewerActor,
			Payload: messageReplyThread{}.payload(message, model.ReferenceChanges{}),
		},
		Delivery: map[string]any{"attempt": 1, "mode": frame.mode},
	})
	if err != nil {
		return fmt.Errorf("encode the frame: %w", err)
	}
	carried, _ := model.EventBody(frame.body)
	reads, err := s.receivingSessionReads(ctx, frame.writer, "definitions", frame.id, "")
	if err != nil {
		return fmt.Errorf("%w: %w", errDefinitionRecipient, err)
	}
	if !reads {
		return errDefinitionRecipient
	}
	_, err = s.deps.Envoy.Send(ctx, dispatchenvoy.SendInput{
		TargetSession: frame.writer, Message: carried, Payload: encoded, IdempotencyKey: frame.key,
		ExpectsReply: frame.expects,
	})
	return err
}

func defineWords(selected []string) ([]string, error) {
	words := make([]string, 0, len(selected))
	for _, word := range selected {
		word = strings.TrimSpace(pmdoc.LineFeeds(word))
		if word == "" {
			continue
		}
		if utf8.RuneCountInString(word) > defineSelectionMax {
			return nil, errorf(apicode.DefinitionInput, "each selection is at most %d characters", defineSelectionMax)
		}
		words = append(words, word)
	}
	switch {
	case len(words) == 0:
		return nil, errorf(apicode.DefinitionInput, "words names no words to define")
	case len(words) > defineSelectionsMax:
		return nil, errorf(apicode.DefinitionInput, "words names at most %d selections", defineSelectionsMax)
	}
	return words, nil
}

func lineFeedDefinitions(definitions []reviewer.Definition) {
	for i := range definitions {
		definition := &definitions[i]
		definition.Words, definition.Meaning = pmdoc.LineFeeds(definition.Words), pmdoc.LineFeeds(definition.Meaning)
		for j, link := range definition.Links {
			definition.Links[j] = pmdoc.LineFeeds(link)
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
			if seen[reference] || len(written) == referenceTargetsMax {
				continue
			}
			seen[reference] = true
			if ref, err := parseRequestRef(reference, s.deps.Origins); err == nil {
				written, parsed = append(written, reference), append(parsed, ref)
			}
		}
	}
	if len(written) == 0 {
		return nil, nil
	}
	targets, err := s.referenceTargets(ctx, caller, person, written, nil)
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

func refuseDeletedAskDocument(ctx context.Context, q queryer, documentID string) error {
	if documentID == "" {
		return nil
	}
	_, err := loadLiveArtifactRowByID(ctx, q, documentID)
	return err
}

func (s *server) defineSubject(ctx context.Context, input defineInput, person string, words []string) (defineSubject, error) {
	askID, document := strings.TrimSpace(input.AskID), strings.TrimSpace(input.Document)
	if (askID == "") == (document == "") {
		return defineSubject{}, errorf(apicode.DefinitionInput, "name the words' ask in ask_id or their document in document, one of the two")
	}
	if input.Version != nil && (*input.Version < 1 || !fitsIntegerColumn(*input.Version)) {
		return defineSubject{}, errorf(apicode.DefinitionInput, "version must be a whole number from 1 to %d", maxIntegerColumn)
	}
	if askID != "" {
		id, err := uuid.Parse(askID)
		if err != nil {
			return defineSubject{}, errorf(apicode.DefinitionInput, "ask_id is not an ask's id")
		}
		viewer, err := s.requestViewer(ctx)
		if err != nil {
			return defineSubject{}, err
		}
		if !access.SeesEveryRow(viewer) {
			found, sees, err := readAskSeen(asof.WithoutCut(ctx), s.deps.Store.Pool, askID, viewer)
			if err != nil {
				return defineSubject{}, err
			}
			if !found || !sees {
				return defineSubject{}, errorf(apicode.NotFound, "no ask has the id %s", askID)
			}
		}
		project, err := readAskProject(ctx, s.deps.Store.Pool, askID)
		var subject reviewer.Subject
		if err == nil {
			subject, err = reviewer.AskSubject(ctx, s.deps.Store, askID)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return defineSubject{}, errorf(apicode.NotFound, "no ask has the id %s", askID)
		}
		if err != nil {
			return defineSubject{}, err
		}
		noteRefusalItem(ctx, refusalItem{Table: "asks", ID: id.String()})
		if err := refuseDeletedAskDocument(ctx, s.deps.Store.Pool, subject.DocumentID); err != nil {
			return defineSubject{}, err
		}
		subject.Reader = person
		rewrites, err := readAskRewrites(ctx, s.deps.Store.Pool, []string{askID})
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
			subject: subject, answers: "ask:" + askID, project: project, askID: &askID, original: original, block: block, version: input.Version,
		}, nil
	}
	id, err := uuid.Parse(document)
	if err != nil {
		return defineSubject{}, errorf(apicode.DefinitionInput, "document is not a document's id")
	}
	var (
		kind, project, markdown string
		agentOwned              bool
		version                 *int
		held                    model.Artifact
		deletedAt               *time.Time
		deletedBy               []byte
	)
	err = s.deps.Store.Pool.QueryRow(ctx, `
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
		viewer, err = s.requestViewer(ctx)
		if err == nil && !viewerReads(viewer, project) {
			err = pgx.ErrNoRows
		}
	}
	if err == nil {
		noteRefusalItem(ctx, refusalItem{Table: "artifacts", ID: id.String()})
		if held.DeletedAt, held.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return defineSubject{}, fmt.Errorf("decode the actor that deleted document %s: %w", document, err)
		}
		err = artifactDeletedError(held)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return defineSubject{}, errorf(apicode.ArtifactNotFound, "artifact not found")
	case err != nil:
		return defineSubject{}, err
	case kind != "doc" || agentOwned || (version == nil && input.Version == nil):
		return defineSubject{}, errorf(apicode.DefinitionInput,
			"document is not a document of an issue or a project: a file, an image or an agent conversation's upload has no words to define")
	case version == nil:
		return defineSubject{}, errorf(apicode.VersionNotFound, "the document has no version %d", *input.Version)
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
		return nil, errorf(apicode.DefinitionInput,
			"version names a version of a decision block's document, and ask %s is no decision block: name no version with it", askID)
	}
	stored, err := versions.Text(ctx, s.deps.Store.Pool, subject.DocumentID, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errorf(apicode.VersionNotFound, "the decision block's document has no version %d", version)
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
	return s.deps.Store.RecordDefineUse(ctx, tx, store.DefineUse{
		DefinitionID: id, Person: person, Project: where.project, Words: words, Answers: where.answers, Model: pmdoc.LineFeeds(deployment),
		At: s.clock().Now(),
	})
}

const definitionColumns = `id::text, person, ask_id::text, artifact_id::text, version, words, inputs, definitions,
	coalesce(failure, ''), calls, coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
	agent_answered_at, created_at, created_at + $2::interval, created_at + $2::interval > now(),
	(attempts is not null and finished_at is null)`

func scanDefinition(row pgx.Row, after ...any) (definitionRead, error) {
	var (
		read               definitionRead
		definitions, calls []byte
		until              time.Time
		open               bool
		pending            bool
	)
	columns := []any{&read.ID, &read.Person, &read.AskID, &read.ArtifactID, &read.Version, &read.Words, &read.Inputs,
		&definitions, &read.Failure, &calls, &read.Agent.Session, &read.Agent.Question, &read.Agent.Answer,
		&read.Agent.AnsweredAt, &read.CreatedAt, &until, &open, &pending}
	if err := row.Scan(append(columns, after...)...); err != nil {
		return definitionRead{}, err
	}
	if err := json.Unmarshal(definitions, &read.Definitions); err != nil {
		return definitionRead{}, fmt.Errorf("read definition %s: %w", read.ID, err)
	}
	if err := json.Unmarshal(calls, &read.Calls); err != nil {
		return definitionRead{}, fmt.Errorf("read definition %s's calls: %w", read.ID, err)
	}
	switch {
	case pending:
		read.State = definitionDefining
	case read.Failure != "":
		read.State = definitionFailed
	default:
		read.State = definitionDefined
	}
	switch {
	case read.Agent.Question == "":
		read.Agent.State = definitionAgentNone
	case read.Agent.Answer != "":
		read.Agent.State = definitionAgentAnswered
	case open:
		read.Agent.State = definitionAgentWaiting
	default:
		read.Agent.State = definitionAgentUnanswered
	}
	if read.Agent.Question != "" {
		until = until.UTC()
		read.Agent.Until = &until
	}
	return read, nil
}

func (s *server) loadDefinition(ctx context.Context, id, person string, viewer model.Viewer) (definitionRead, error) {
	read, err := scanDefinition(s.deps.Store.Pool.QueryRow(ctx, `
		select `+definitionColumns+` from definitions where id = $1::uuid and person = $3 and `+definitionVisible("definitions", "$4"),
		id, intervalOf(sideQuestionWait), person, access.VisibilityArgument(viewer)))
	if errors.Is(err, pgx.ErrNoRows) {
		return definitionRead{}, errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	if err != nil {
		return definitionRead{}, err
	}
	return read, s.hideDefinitionAgents(ctx, &read)
}

func (s *server) hideDefinitionAgents(ctx context.Context, reads ...*definitionRead) error {
	var ids []string
	for _, read := range reads {
		if read.Agent.Session != "" {
			ids = append(ids, read.Agent.Session)
		}
	}
	shown, err := s.shownSessions(ctx, ids)
	if err != nil {
		return err
	}
	for _, read := range reads {
		if !shown(read.Agent.Session) {
			read.Agent.Session = ""
		}
	}
	return nil
}

func (s *server) getDefinition(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "definition", apicode.DefinitionNotFound) {
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	read, err := s.loadDefinition(r.Context(), r.PathValue("id"), person.ID, viewer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) listMyDefinitions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[myDefinitionsQuery](r).pageQuery
	ctx := r.Context()
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	visibility := access.VisibilityArgument(viewer)
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select `+definitionColumns+`, count(*) over () from definitions where person = $1 and `+definitionVisible("definitions", "$5")+`
		order by created_at desc, id desc limit $3 offset $4`,
		person.ID, intervalOf(sideQuestionWait), query.Limit, query.Offset, visibility)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	items, total := []definitionRead{}, 0
	for rows.Next() {
		read, err := scanDefinition(rows, &total)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		items = append(items, read)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(items) == 0 && query.Offset > 0 {
		if err := s.deps.Store.Pool.QueryRow(ctx, `select count(*) from definitions where person = $1 and `+
			definitionVisible("definitions", "$2"), person.ID, visibility).Scan(&total); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	listed := make([]*definitionRead, len(items))
	for index := range items {
		listed[index] = &items[index]
	}
	if err := s.hideDefinitionAgents(ctx, listed...); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query))
}

func (s *server) answerDefinitionFrame(w http.ResponseWriter, r *http.Request, actor model.Actor, input messageReplyInput) bool {
	if s.deps.Store == nil {
		return false
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	const notTheWriter = "only the session a definition's side question went to answers it"
	ctx := r.Context()
	received := receivedSession(ctx)
	var (
		writer, question, answer string
		open                     bool
	)
	err := readReceived(ctx, s.deps.Store.Pool, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
				created_at + $2::interval > now()
			from definitions where id = $1::uuid and ($3::text is null or writer = $3)`,
			id, intervalOf(sideQuestionWait), received).Scan(&writer, &question, &answer, &open)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	switch {
	case question == "" || writer != actor.ID:
		writeError(w, r, apicode.ReplyForbidden, notTheWriter)
		return true
	case answer != "":
		WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: definitionAgentAnswered, Body: answer})
		return true
	case !open:
		writeError(w, r, apicode.DefinitionAnswerLate,
			"the side question's wait has ended: a definition takes the agent's answer for "+sideQuestionWait.String())
		return true
	case input.Body == nil:
		WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: definitionAgentWaiting})
		return true
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	defer tx.Rollback(ctx)
	var kept string
	err = writeReceived(ctx, tx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			update definitions set agent_answer = $2, agent_answered_at = now(), question_owed = false, side_question_claimed_at = null
			where id = $1::uuid and agent_answer is null and writer = $3 and agent_question is not null
			returning agent_answer`, id, *input.Body, actor.ID).Scan(&kept)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		err = tx.QueryRow(ctx, `select coalesce(agent_answer, '') from definitions
			where id = $1::uuid and ($2::text is null or writer = $2)`, id, received).Scan(&kept)
		if received != nil && errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if kept == "" {
		if received != nil {
			writeError(w, r, apicode.MessageNotFound, "message not found")
			return true
		}
		writeError(w, r, apicode.ReplyForbidden, notTheWriter)
		return true
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: definitionAgentAnswered, Body: kept})
	return true
}

func (s *server) replayDefinitionAnswer(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) bool {
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	ctx := r.Context()
	var defined bool
	if err := readReceived(ctx, s.deps.Store.Pool, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select from definitions where id = $1::uuid and ($2::text is null or writer = $2))`,
			id, receivedSession(ctx)).Scan(&defined)
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if !defined {
		return false
	}
	var kept definitionAnswerRead
	if err := json.Unmarshal(stored, &kept); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the kept answer to definition %s's side question: %w", id, err))
		return true
	}
	WriteJSON(w, status, kept)
	return true
}
