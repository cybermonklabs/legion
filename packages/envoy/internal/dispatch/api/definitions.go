package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// definitions.go serves Define for a person: what
// words the person selected mean where the text uses them. Each route is served at /api/v1 and
// /api/v2 by one declaration.
//
//   - POST /definitions answers at once with the definition read from Dispatch's record (the
//     component's Define, one model call), of selections the ask's or the document's text holds
//     (heldWords). Words in an ask, a decision block's included, also send the session that asked
//     it one side question, what it means by those words, when Envoy reads that session live and
//     its host advertises btw: a listener frame from Dispatch whose message id is the definition's
//     own id, with no stored message and no event. The session's answer comes to POST
//     /api/v1/messages/{id}/reply under that id (answerDefinitionFrame), which keeps it with the
//     definition, writes no message row and no event, and takes it for the side question's wait
//     from the definition's time; a keyed repeat of that reply is answered as its key kept it
//     (replayDefinitionAnswer). Words in a document of an issue or a project get the record's
//     definition alone.
//   - GET /definitions/{id} reads one of the caller's own definitions, the agent's answer with it
//     once it came; GET /me/definitions lists the caller's own, one page of them. No person reads
//     another's: a definition is kept for the person who asked for it.
//
// A definition changes nothing in the record: it appends no event on the issue or the document,
// whose events any signed-in caller reads. Each Define use is that person's question about those
// words (store.RecordDefineUse), which the reader's words read (reader_words.go).

// The bounds of a Define request: how many selections it names, and how long each may be.
const (
	defineSelectionsMax = 20
	defineSelectionMax  = 500
)

// The states of a definition's side question (definitionAgent.State).
const (
	// definitionAgentNone is a definition that sent no side question: words in a document, an ask
	// no session opened, or a session Envoy did not read live with a host that takes btw.
	definitionAgentNone = "none"
	// definitionAgentWaiting is a side question whose answer may still come, until Until.
	definitionAgentWaiting = "waiting"
	// definitionAgentAnswered is a side question the session answered in time.
	definitionAgentAnswered = "answered"
	// definitionAgentUnanswered is a side question no answer came to in time.
	definitionAgentUnanswered = "unanswered"
)

// The refusals of the definitions routes beside their callers' and their queries'.
var (
	defineModelRefusal       = apicode.Refusal{Condition: apicode.DefineModelUnconfigured, Code: apicode.DefineNoModel}
	definitionInputRefusal   = apicode.Refusal{Condition: apicode.DefinitionInvalid, Code: apicode.DefinitionInput}
	definitionMissingRefusal = apicode.Refusal{Condition: apicode.DefinitionMissing, Code: apicode.DefinitionNotFound}
	definedAskRefusal        = apicode.Refusal{Condition: apicode.DefinedAskMissing, Code: apicode.NotFound}
	definedDocumentRefusal   = apicode.Refusal{Condition: apicode.DefinedDocumentMissing, Code: apicode.ArtifactNotFound}
)

// defineInput is POST /definitions's body: where the words are, an ask or a document, and the
// words.
type defineInput struct {
	// AskID is the ask the words are in, a decision block's included.
	AskID string `json:"ask_id"`
	// Document is the document the words are in, of an issue or a project, read at its latest
	// version; set it or AskID, never both.
	Document string `json:"document"`
	// Words are the person's selections, each the words as the text holds them.
	Words []string `json:"words" required:"true"`
}

// definitionAgent is what the asking session answered to a definition's side question.
type definitionAgent struct {
	// State is none, waiting, answered or unanswered.
	State string `json:"state"`
	// Session is the session the side question went to, "" for none.
	Session string `json:"session,omitempty"`
	// Question is the side question Dispatch sent, and Answer the session's answer in its own
	// words, at AnsweredAt.
	Question   string     `json:"question,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	// Until is when the side question's wait ends, for a side question sent.
	Until *time.Time `json:"until,omitempty"`
}

// definitionRead is one definition as its person reads it: where the words were (an ask, or a
// document at a version), the words, the parts of Dispatch's record it read, what the record
// says they mean (each {words, meaning, links}), why the model gave none where it gave none, the
// asking session's answer, and each model call.
type definitionRead struct {
	ID          string                `json:"id"`
	Person      string                `json:"person"`
	AskID       *string               `json:"ask_id"`
	ArtifactID  *string               `json:"artifact_id"`
	Version     *int                  `json:"version"`
	Words       []string              `json:"words"`
	Inputs      []string              `json:"inputs"`
	Definitions []reviewer.Definition `json:"definitions"`
	Failure     string                `json:"failure,omitempty"`
	Agent       definitionAgent       `json:"agent"`
	Calls       []reviewerCall        `json:"calls"`
	CreatedAt   time.Time             `json:"created_at"`
}

// myDefinitionsQuery is GET /me/definitions's query: the page.
type myDefinitionsQuery struct {
	pageQuery
}

// definitionAnswerRead is what POST /api/v1/messages/{id}/reply answers a session's answer to a
// definition's side question: the definition's id, the side question's state, and the answer the
// definition keeps. Its id and body make it the row a deployed client's messageReply reads of a
// reply's answer (WRITE_ROWS.messageReply, packages/envoy-client/src/dispatch-write-rows.ts). The
// definition itself is its person's alone.
type definitionAnswerRead struct {
	ID    string `json:"id"`
	State string `json:"state"`
	// Body is the answer the definition keeps: the first answer the session gave, whichever
	// request it came with, and empty while the side question waits.
	Body string `json:"body"`
}

// defineSubject is where a Define's words are: the record's subject, the agent text its record
// names ("ask:<id>", "version:<document id>:<number>"), its project, and the ask or the document.
// An ask's original is the wording before its rewrite, as the ask's read carries it
// (attachAskRewrites), nil where the ask carries no rewrite.
type defineSubject struct {
	subject    reviewer.Subject
	answers    string
	project    string
	askID      *string
	original   *model.TextWording
	artifactID *string
	version    *int
}

// createDefinition is POST /definitions.
func (s *server) createDefinition(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	input := v2Body[defineInput](r)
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
	ctx := r.Context()
	where, err := s.defineSubject(ctx, input, person, words)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	record, err := reviewer.BuildRecord(ctx, s.deps.Store, where.subject)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := heldWords(where, record, words); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defined, err := reviewer.Define(ctx, chosen, rd.config.Rules, record, words, reviewer.Answer{})
	failure := ""
	var failed *reviewer.ModelError
	switch {
	case errors.As(err, &failed):
		failure = "the model gave no definition: " + modelFailure(failed)
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	definitions := defined.Definitions
	if definitions == nil {
		definitions = []reviewer.Definition{}
	}
	id := uuid.NewString()
	writer, question := "", ""
	if where.askID != nil && s.sideQuestionSession(ctx, where.subject.Writer, true) {
		if question, err = reviewer.DefineQuestion(s.askAddress(ctx, *where.askID), where.subject.Text.Kind, oneLineWords(words)); err != nil {
			slog.Warn("dispatch: write a definition's side question", "ask", *where.askID, "error", err)
			question = ""
		} else {
			writer = where.subject.Writer
		}
	}
	calls := callsOf(defined.Calls)
	encodedDefinitions, err := encodeJSON(definitions)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	encodedCalls, err := encodeJSON(calls)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	inputs := recordInputs(record)
	// The definition is the request's own write, so it commits in a transaction of the shared
	// pool: the commit step marks the request's Idempotency-Key committed with it, and a repeat
	// after a crash is answered KEY_COMMITTED rather than defining the words a second time
	// (keyed_write_guard_test.go). The Define use the definition records commits in the same
	// transaction, so a process that stops leaves both or neither, and the repeat the key answers
	// never finds a definition without its use.
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into definitions (id, person, ask_id, artifact_id, version, project, words, inputs, definitions,
			failure, calls, writer, agent_question)
		values ($1, $2, $3, $4, $5, nullif($6, ''), $7, $8, $9, nullif($10, ''), $11, nullif($12, ''), nullif($13, ''))`,
		id, person.ID, where.askID, where.artifactID, where.version, where.project, words, inputs, encodedDefinitions,
		failure, encodedCalls, writer, question); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.recordDefineUse(ctx, tx, id, person.ID, where, words, defined.Calls); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if writer != "" {
		frame := systemFrame{
			id: id, body: question, writer: writer, key: "definition:" + id, mode: "btw", expects: contracts.ExpectsReplyRequired,
		}
		if err := s.sendSystemFrame(ctx, frame); err != nil {
			slog.Warn("dispatch: send a definition's side question", "definition", id, "session", writer, "error", err)
			if err := s.recordSideQuestionNotSent(id); err != nil {
				slog.Warn("dispatch: record a side question not sent", "definition", id, "error", err)
			}
		}
	}
	read, err := s.loadDefinition(ctx, id, person.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, read)
}

// recordSideQuestionNotSent records that the definition id sent no side question after all: the
// send of its frame reported an error. It runs on the server's lifetime (postContext), not the
// request's, so a client that leaves once the definition committed leaves it recorded all the
// same. It writes nothing once the definition keeps an answer: a send that reports an error after
// its frame reached the session, a receipt that timed out, can find the answer landed first, and
// that answer keeps its question. It commits in a transaction of the shared pool, as the
// definition's insert did.
func (s *server) recordSideQuestionNotSent(id string) error {
	ctx := s.postContext()
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		update definitions set writer = null, agent_question = null where id = $1 and agent_answer is null`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// systemFrame is a delivery frame Dispatch sends a session as its system actor with no stored
// message: the id the frame's message carries (a definition's), its body, the session, the send's
// idempotency key, the delivery mode and what it wants back.
type systemFrame struct {
	id, body, writer, key, mode string
	expects                     contracts.ExpectsReply
}

// sendSystemFrame sends frame through the listener: a message.created frame from Dispatch whose
// message id is frame.id, with no message row and no event, so no person's read or feed can show
// it. The session's reply comes to POST /api/v1/messages/{id}/reply under that id, which the
// route takes as the frame's answer (answerDefinitionFrame).
func (s *server) sendSystemFrame(ctx context.Context, frame systemFrame) error {
	if s.deps.Envoy == nil || frame.writer == "" {
		return errors.New("no listener reaches the writer session")
	}
	target := "session:" + frame.writer
	message := model.Message{ID: frame.id, Author: reviewerActor, Body: frame.body, Target: &target, CreatedAt: time.Now().UTC()}
	encoded, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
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
	_, err = s.deps.Envoy.Send(ctx, dispatchenvoy.SendInput{
		TargetSession: frame.writer, Message: carried, Payload: encoded, IdempotencyKey: frame.key,
		ExpectsReply: frame.expects,
	})
	return err
}

// defineWords is a Define's selections, each trimmed, blank ones dropped, within the bounds.
func defineWords(selected []string) ([]string, error) {
	words := make([]string, 0, len(selected))
	for _, word := range selected {
		word = strings.TrimSpace(word)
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

// heldWords refuses 400 DEFINITION_INPUT a selection that none of the texts where names holds
// (definedText): an ask's question and options, a rewrite's original question and options, the
// ask's issue's title and a decision block's document, or a document's version. Each run of white
// space in the selection reads as one space. A Define defines words of Dispatch's record, and its
// side question carries them to the asking session as Dispatch's own.
func heldWords(where defineSubject, record reviewer.Record, words []string) error {
	text, place := definedText(where, record), "document"
	if where.askID != nil {
		place = "ask"
	}
	for _, word := range words {
		if !strings.Contains(text, collapsedSpace(word)) {
			return errorf(apicode.DefinitionInput, "words names %q, which the %s does not hold: each selection is words of its text", word, place)
		}
	}
	return nil
}

// definedText is the text a Define's selections are words of, each run of white space one space.
// An ask's is what its card shows: its question and its options' labels and descriptions, and
// the original's question and options where a rewrite left one (defineSubject.original),
// each as it is kept and as it is shown (shownText); its issue's title, which the record shows;
// and for a decision block, its document's text as it is shown. A document's is its version as
// it is shown, and never its markdown.
func definedText(where defineSubject, record reviewer.Record) string {
	text := where.subject.Text
	if where.askID == nil {
		return collapsedSpace(shownText(text.Body))
	}
	parts := keptAndShown([]string{record.IssueTitle}, text.Body, text.Options)
	if original := where.original; original != nil {
		parts = keptAndShown(parts, original.Body, original.Options)
	}
	if text.Kind == reviewer.KindDecisionBlock && record.Document != nil {
		parts = append(parts, shownText(record.Document.Markdown))
	}
	return collapsedSpace(strings.Join(parts, "\n"))
}

// keptAndShown is parts with a question and its options' labels and descriptions after them,
// each as it is kept and as it is shown (shownText).
func keptAndShown(parts []string, question string, options []model.AskOption) []string {
	parts = append(parts, question, shownText(question))
	for _, option := range options {
		parts = append(parts, option.Label, shownText(option.Label), option.Description, shownText(option.Description))
	}
	return parts
}

// shownText is the plain text markdown is shown as (pmdoc.ReadForDisplay): its text runs in their
// order, with a line break where a block or an inline node that is no text stands.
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

// oneLineWords is words as a definition's side question lists them, each with its runs of white
// space, line breaks included, one space, so each selection is one line of the question's list
// whatever lines the text held it on. Define's own model call reads each as it was selected.
func oneLineWords(words []string) []string {
	lines := make([]string, len(words))
	for i, word := range words {
		lines[i] = collapsedSpace(word)
	}
	return lines
}

// collapsedSpace is text with each run of white space, line breaks included, one space, and none
// at either end.
func collapsedSpace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// defineSubject reads where input's words are: an ask, whose record a rewrite reads too
// (reviewer.AskSubject), with the original its rewrite left as the ask's read carries it
// (attachAskRewrites), or a document of an issue or a project at its latest version, whose record
// is the document and its issue or project. The person reads the definition, so their recorded
// words are the record's reader's.
func (s *server) defineSubject(ctx context.Context, input defineInput, person model.Actor, words []string) (defineSubject, error) {
	askID, document := strings.TrimSpace(input.AskID), strings.TrimSpace(input.Document)
	if (askID == "") == (document == "") {
		return defineSubject{}, errorf(apicode.DefinitionInput, "name the words' ask in ask_id or their document in document, one of the two")
	}
	if askID != "" {
		if _, err := uuid.Parse(askID); err != nil {
			return defineSubject{}, errorf(apicode.DefinitionInput, "ask_id is not an ask's id")
		}
		subject, err := reviewer.AskSubject(ctx, s.deps.Store, askID)
		if errors.Is(err, pgx.ErrNoRows) {
			return defineSubject{}, errorf(apicode.NotFound, "no ask has the id %s", askID)
		}
		if err != nil {
			return defineSubject{}, err
		}
		subject.Reader = person.ID
		var project *string
		if err := s.deps.Store.Pool.QueryRow(ctx, askProjectRead, askID).Scan(&project); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return defineSubject{}, errorf(apicode.NotFound, "no ask has the id %s", askID)
			}
			return defineSubject{}, err
		}
		projectKey := ""
		if project != nil {
			projectKey = *project
		}
		read := model.Ask{ID: askID}
		if err := attachAskRewrites(ctx, s.deps.Store.Pool, []*model.Ask{&read}); err != nil {
			return defineSubject{}, err
		}
		var original *model.TextWording
		if read.Rewrite != nil {
			original = &read.Rewrite.Original
		}
		return defineSubject{
			subject: subject, answers: "ask:" + askID, project: projectKey, askID: &askID, original: original,
		}, nil
	}
	if _, err := uuid.Parse(document); err != nil {
		return defineSubject{}, errorf(apicode.DefinitionInput, "document is not a document's id")
	}
	var (
		kind, project, markdown string
		agentOwned              bool
		version                 *int
	)
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select a.kind, a.session_id is not null,
			coalesce((select i.project_key from issues i where i.key = a.issue_key), a.project_key, ''),
			v.number, coalesce(v.markdown, '')
		from artifacts a
		left join lateral (
			select number, markdown from artifact_versions where artifact_id = a.id order by number desc limit 1
		) v on true
		where a.id = $1::uuid`, document).Scan(&kind, &agentOwned, &project, &version, &markdown)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return defineSubject{}, errorf(apicode.ArtifactNotFound, "artifact not found")
	case err != nil:
		return defineSubject{}, err
	case kind != "doc" || agentOwned || version == nil:
		return defineSubject{}, errorf(apicode.DefinitionInput,
			"document is not a document of an issue or a project: a file, an image or an agent conversation's upload has no words to define")
	}
	subject := reviewer.Subject{
		Text:       reviewer.Text{Kind: reviewer.KindDocument, Body: markdown},
		ID:         document,
		DocumentID: document,
		Quote:      words[0],
		Reader:     person.ID,
	}
	return defineSubject{
		subject: subject, answers: fmt.Sprintf("version:%s:%d", document, *version), project: project,
		artifactID: &document, version: version,
	}, nil
}

// recordInputs names the parts of Dispatch's record a definition read: the text, and each other
// part the record held.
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

// recordDefineUse records the Define use as person's question about words, in tx, the
// definition's own transaction: one word_questions row with source define, the model that served
// it named, dated by the server's clock (server.clock), whose UTC day its record is on.
func (s *server) recordDefineUse(ctx context.Context, tx pgx.Tx, id, person string, where defineSubject, words []string, calls []reviewer.Call) error {
	served := ""
	for _, call := range calls {
		if call.Purpose == reviewer.PurposeDefine {
			served = call.Served
			if served == "" {
				served = call.Deployment
			}
		}
	}
	return s.deps.Store.RecordDefineUse(ctx, tx, store.DefineUse{
		DefinitionID: id, Person: person, Project: where.project, Words: words, Answers: where.answers, Model: served,
		At: s.clock().Now(),
	})
}

// definitionColumns are the columns scanDefinition reads, in its order; $2 is the side
// question's wait.
const definitionColumns = `id::text, person, ask_id::text, artifact_id::text, version, words, inputs, definitions,
	coalesce(failure, ''), calls, coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
	agent_answered_at, created_at, created_at + $2::interval, created_at + $2::interval > now()`

// scanDefinition reads one row of definitionColumns, and into after each column the select names
// past them.
func scanDefinition(row pgx.Row, after ...any) (definitionRead, error) {
	var (
		read               definitionRead
		definitions, calls []byte
		until              time.Time
		open               bool
	)
	columns := []any{&read.ID, &read.Person, &read.AskID, &read.ArtifactID, &read.Version, &read.Words, &read.Inputs,
		&definitions, &read.Failure, &calls, &read.Agent.Session, &read.Agent.Question, &read.Agent.Answer,
		&read.Agent.AnsweredAt, &read.CreatedAt, &until, &open}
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

// loadDefinition reads person's definition id; another person's, or none, is 404
// DEFINITION_NOT_FOUND.
func (s *server) loadDefinition(ctx context.Context, id, person string) (definitionRead, error) {
	read, err := scanDefinition(s.deps.Store.Pool.QueryRow(ctx, `
		select `+definitionColumns+` from definitions where id = $1::uuid and person = $3`,
		id, intervalOf(sideQuestionWait), person))
	if errors.Is(err, pgx.ErrNoRows) {
		return definitionRead{}, errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	return read, err
}

// getDefinition is GET /definitions/{id}: one of the caller's own definitions.
func (s *server) getDefinition(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "definition", apicode.DefinitionNotFound) {
		return
	}
	read, err := s.loadDefinition(r.Context(), r.PathValue("id"), person.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

// listMyDefinitions is GET /me/definitions: one page of the caller's own definitions, the newest
// first, and how many they have.
func (s *server) listMyDefinitions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[myDefinitionsQuery](r).pageQuery
	ctx := r.Context()
	// The count over every definition rides on each row of the page, so the page and its total
	// are one reading. A page past the last definition holds no row to carry it, and is counted
	// on its own.
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select `+definitionColumns+`, count(*) over () from definitions where person = $1
		order by created_at desc, id desc limit $3 offset $4`,
		person.ID, intervalOf(sideQuestionWait), query.Limit, query.Offset)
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
		if err := s.deps.Store.Pool.QueryRow(ctx, `select count(*) from definitions where person = $1`,
			person.ID).Scan(&total); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query))
}

// answerDefinitionFrame takes a reply to a definition's side question (createDefinition), which
// names the definition's id where a delivered message's id stands: the reply is the asking
// session's answer, kept with the definition, and writes no message row and no event. It reports
// whether id is a definition's, having answered the request. Only the session the side question
// went to answers it, once, within the side question's wait; an error report records nothing.
// Every 202 carries the answer the definition keeps, the first one, empty while it waits.
func (s *server) answerDefinitionFrame(w http.ResponseWriter, r *http.Request, actor model.Actor, input messageReplyInput) bool {
	if s.deps.Store == nil {
		return false
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	ctx := r.Context()
	var (
		writer, question, answer string
		open                     bool
	)
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
			created_at + $2::interval > now()
		from definitions where id = $1::uuid`, id, intervalOf(sideQuestionWait)).Scan(&writer, &question, &answer, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	switch {
	case question == "" || writer != actor.ID:
		writeError(w, r, apicode.ReplyForbidden, "only the session a definition's side question went to answers it")
		return true
	case answer != "":
		WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: definitionAgentAnswered, Body: answer})
		return true
	case !open:
		writeError(w, r, apicode.DefinitionAnswerLate,
			"the side question's wait has ended: a definition takes the agent's answer for "+sideQuestionWait.String())
		return true
	case input.Body == nil:
		// An error report is no answer: the definition stays with the record's alone.
		WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: definitionAgentWaiting})
		return true
	}
	// The answer is the request's own write: it commits in a transaction of the shared pool, whose
	// commit step marks the request's key with it (keyed_write_guard_test.go).
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	defer tx.Rollback(ctx)
	// The definition keeps the first answer. Where another request's answer committed first, the
	// update changes no row, and the read after it, a statement of its own, sees that answer.
	var kept string
	err = tx.QueryRow(ctx, `
		update definitions set agent_answer = $2, agent_answered_at = now()
		where id = $1::uuid and agent_answer is null
		returning agent_answer`, id, *input.Body).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select coalesce(agent_answer, '') from definitions where id = $1::uuid`, id).Scan(&kept)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: definitionAgentAnswered, Body: kept})
	return true
}

// replayDefinitionAnswer answers a keyed repeat of a reply to a definition's side question, whose
// kept answer names the definition id where a reply's kept answer names the reply
// (rereadMessageReply): no message row has that id, so the repeat is answered the first answer as
// the key kept it, {id, state, body} under its status, as a repeat is. It reports whether id is a
// definition's, having answered the request.
func (s *server) replayDefinitionAnswer(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) bool {
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	var defined bool
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select exists (select from definitions where id = $1::uuid)`, id).Scan(&defined); err != nil {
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
