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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// definitions.go serves Define for a person: what
// words the person selected mean where the text uses them. Each route is served at /api/v1 and
// /api/v2 by one declaration.
//
//   - POST /definitions answers at once with the definition read from Dispatch's record (the
//     component's Define, one model call), of every selection the person made. The selections
//     an ask's own text holds (heldWords, definedText), a decision block's included, also send the
//     session that asked it one side question, what it means by those words, when Envoy reads
//     that session live and its host advertises btw: a listener frame from Dispatch whose message
//     id is the definition's own id, with no stored message and no event. The session's answer
//     comes to POST /api/v1/messages/{id}/reply under that id (answerDefinitionFrame), which keeps
//     it with the definition, writes no message row and no event, and takes it for the side
//     question's wait from the definition's time; a keyed repeat of that reply is answered as its
//     key kept it (replayDefinitionAnswer). A selection the ask's own text does not hold, and
//     words in a document of an issue or a project, get the record's definition alone. A keyed
//     Define commits its definition as its key's recovery point, so a repeat whose answer was
//     lost is answered that definition (replayDefinition).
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

// DefineBound limits the request context used for Define's reads, model call, transaction,
// listener send and answer read. A stalled transaction must not keep a Define and its key for
// the keyed layer's ten-minute bound (contracts.IdempotencyRunLimit). Post-commit side-question
// settlement deliberately uses postContext instead: the request's deadline must not prevent the
// record of a confirmed delivery or a failed send from being written. A test process may shorten
// it (Deps.DefineBound).
const DefineBound = 150 * time.Second

// defineBound is how long one of this server's Defines may run: Deps.DefineBound where a test
// process set one, else DefineBound.
func (s *server) defineBound() time.Duration {
	return cmp.Or(s.deps.DefineBound, DefineBound)
}

// The states of a definition's side question (definitionAgent.State).
const (
	// definitionAgentNone is a definition that keeps no side question: words in a document,
	// selections none of which the ask's own text holds (heldWords), an ask no session opened,
	// a session Envoy did not read live with a host that takes btw, a side question whose send
	// reported an error before any send of it succeeded and before an answer landed
	// (recordSideQuestionNotSent), or one that a stopped process left owed until its wait ended
	// (settleLapsedSideQuestions).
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

// defineInput is POST /definitions's body: where the words are, an ask or a document, the version
// of the document the page draws, and the words.
type defineInput struct {
	// AskID is the ask the words are in, a decision block's included.
	AskID string `json:"ask_id"`
	// Document is the document the words are in, of an issue or a project, read at Version, else
	// at its latest version; set it or AskID, never both.
	Document string `json:"document"`
	// Version is the version of the document the page draws, a whole number from 1 to
	// maxIntegerColumn (2147483647, the largest version number the store holds), set where the page
	// draws a past one: of Document, or of the document of the decision block AskID names, whose
	// own question and options are then read at that version. A version outside that range, or with
	// an ask that is no decision block's, is 400 DEFINITION_INPUT.
	Version *int `json:"version"`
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
// (readAskRewrites), nil where the ask carries no rewrite. A decision block's block is its own
// question and options at the version of its document the page draws (blockWordingAt), nil where
// the page draws the newest, whose wording the record reads.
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

// createDefinition is POST /definitions: every selection is defined from Dispatch's record, and
// the selections the ask's own text holds (heldWords) go to the asking session as one side
// question, where its session takes one (sideQuestionSession). A Define of an ask whose own text
// holds none of the selections, and a Define of a document, sends none: the definition then names
// no writer and no question.
func (s *server) createDefinition(w http.ResponseWriter, r *http.Request) {
	deadline := s.clock().Now().Add(s.defineBound())
	bounded, cancel := s.clock().WithDeadline(r.Context(), deadline)
	defer cancel()
	r = r.WithContext(bounded)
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
	var held []string
	if where.askID != nil {
		own, err := s.definedText(ctx, where, record, person)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		held = heldWords(own, words)
	}
	// From here the run calls the model, which no commit records and a repeat must not make
	// again, so a 5xx it answers is its key's answer (keepKeyedFailure).
	keepKeyedFailure(ctx)
	defined, err := reviewer.Define(ctx, chosen, rd.config.Rules, record, words, reviewer.Answer{})
	failure := ""
	var failed *reviewer.ModelError
	switch {
	case errors.As(err, &failed):
		failure = defineFailure(failed)
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	definitions := defined.Definitions
	if definitions == nil {
		definitions = []reviewer.Definition{}
	}
	lineFeedDefinitions(definitions)
	id := uuid.NewString()
	writer, question := "", ""
	if len(held) > 0 && s.sideQuestionSession(ctx, where.subject.Writer, true) {
		if question, err = reviewer.DefineQuestion(s.askAddress(ctx, *where.askID), where.subject.Text.Kind, oneLineWords(held)); err != nil {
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
	// pool: the commit step marks the request's Idempotency-Key committed with it. The definition's
	// id is bound in the same transaction as the key's recovery point (definitionRecovery), so a
	// repeat whose answer was lost, its process stopped after the commit or its answer failed,
	// is answered this definition (replayDefinition) rather than defining the words a second time.
	// The Define use the definition records commits in the same transaction, so a process that
	// stops leaves both or neither, and the repeat the key answers never finds a definition
	// without its use. A definition that names a writer is written owed its side question
	// (question_owed) in that transaction too: that is the side question's recovery point. The
	// send comes after the commit, as every listener call comes outside a transaction, so a
	// process that stops between the two leaves the definition owed, and the delivery sweep sends
	// the side question under the same key while its wait is open (resumeSideQuestion) and clears
	// it once the wait has ended (settleLapsedSideQuestions).
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// On the bounded context: a rollback once the bound has passed fails at once, and pgx then
	// closes the connection, which ends the transaction in Postgres.
	defer tx.Rollback(ctx)
	if err := s.boundDefineStatements(ctx, tx, deadline); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `
		insert into definitions (id, person, ask_id, artifact_id, version, project, words, inputs, definitions,
			failure, calls, writer, agent_question, question_owed)
		values ($1, $2, $3, $4, $5, nullif($6, ''), $7, $8, $9, nullif($10, ''), $11, nullif($12, ''), nullif($13, ''), $14)`,
		id, person.ID, where.askID, where.artifactID, where.version, where.project, words, inputs, encodedDefinitions,
		failure, encodedCalls, writer, question, writer != ""); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.recordDefineUse(ctx, tx, id, person.ID, where, words, calls); err != nil {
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
	if writer != "" {
		// The side question reaches the writer session as a frame with no event, which no write's
		// recipients are read from, so the answer cannot name who the write reaches. A send that
		// reports an error leaves it so: the frame can have reached the session before the error,
		// a receipt that timed out (recordSideQuestionNotSent).
		partialWriteRecipients(ctx)
		if _, err := s.sendSideQuestion(ctx, id, writer, question, where.project); err != nil {
			slog.Warn("dispatch: record a definition's side question", "definition", id, "error", err)
		}
	}
	read, err := s.loadDefinition(ctx, id, person.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, read)
}

// defineFailure says why Define's model call gave no definition, as the definition keeps it and
// its reader reads it. A call the provider answered with an error status is named by that status,
// its number and its words in HTTP (429 Too Many Requests), never by the provider's body or the
// endpoint's address, which ModelError.Detail may hold and which are kept for a log alone; any
// other failure is named as a failed rewrite's reason names it (modelFailure).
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

// boundDefineStatements has Postgres end each statement of tx, a Define's transaction, that runs
// longer than what is left of the Define's bound (server.defineBound) as tx begins, up to
// deadline on the server's clock. The bounded context ends the run at the deadline, but pgx
// answers a context's end by closing the connection (pgconn's DeadlineContextWatcherHandler), and
// Postgres runs a statement on until it next reads that connection: an insert a lock or a trigger
// holds would go on holding what it took. The timeout is in whole milliseconds, rounded up, since
// Postgres reads 0 as none.
func (s *server) boundDefineStatements(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	left := deadline.Sub(s.clock().Now())
	if left <= 0 {
		return fmt.Errorf("bound a Define's statements: %w", context.DeadlineExceeded)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", int64((left+time.Millisecond-1)/time.Millisecond)))
	return err
}

// definitionRecovery is the recovery point a keyed Define commits with its definition
// (bindRequestKeyRecovery): the definition, which a repeat whose answer the key did not keep is
// answered (replayDefinition).
type definitionRecovery struct {
	DefinitionID string `json:"definition_id"`
}

// replayDefinition answers a repeat of a keyed Define that committed its definition and whose key
// kept no success to replay: its process stopped or its answer failed after the commit, or it
// answered a 5xx after the commit, which the key keeps (keepKeyedFailure). It answers the caller's
// own definition the point names, read now (loadDefinition), under the Define's 201. It makes no
// model call and writes nothing, so a lost or failed answer makes no second definition and no
// second Define use. A side question the definition still owes is the delivery sweep's
// (resumeSideQuestion), as it is for any definition a stopped process left owed. A kept success
// is replayed as it was kept before this is reached (replayKeptOrRecovered).
func (s *server) replayDefinition(w http.ResponseWriter, r *http.Request, point definitionRecovery, _ []byte) {
	person, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	read, err := s.loadDefinition(r.Context(), point.DefinitionID, person.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, read)
}

// sideQuestionFrame is the frame of the definition id's side question to its writer session: the
// question, sent btw and wanting a reply, under the definition's own idempotency key. Every send
// of it carries that key, createDefinition's and the delivery sweep's resend of one a stopped
// process left owed (resumeSideQuestion) alike, so the listener drops a frame that already landed
// (contracts.DeliveryDuplicateWindow).
func sideQuestionFrame(id, writer, question, project string) systemFrame {
	return systemFrame{
		id: id, body: question, writer: writer, key: "definition:" + id, mode: "btw", expects: contracts.ExpectsReplyRequired,
		project: project,
	}
}

// sendSideQuestion sends the definition id's side question (sideQuestionFrame) to writer and
// records how the send ended: a send that succeeded settles the definition's owed mark and keeps
// the writer and the question it sent (settleSideQuestion), and one that reported an error is
// logged and clears the side question, unless a send of it succeeded or an answer landed first
// (recordSideQuestionNotSent). It returns whether the frame's send succeeded and the error of that
// settle or that record, never the send's: the record is what the definition keeps of the send.
// createDefinition sends through it right after the definition commits, and the delivery sweep
// through it for a side question a stopped process left owed (resumeSideQuestion).
func (s *server) sendSideQuestion(ctx context.Context, id, writer, question, project string) (sent bool, err error) {
	if err := s.sendSystemFrame(ctx, sideQuestionFrame(id, writer, question, project)); err != nil {
		slog.Warn("dispatch: send a definition's side question", "definition", id, "session", writer, "error", err)
		if err := s.recordSideQuestionNotSent(id); err != nil {
			return false, fmt.Errorf("record the side question not sent: %w", err)
		}
		return false, nil
	}
	if err := s.settleSideQuestion(id, writer, question); err != nil {
		return true, fmt.Errorf("settle the side question sent: %w", err)
	}
	return true, nil
}

// settleSideQuestionSQL records the writer and question a successful send carried and settles the
// owed mark: $1 is the definition's id, $2 its writer session and $3 its question.
const settleSideQuestionSQL = `
		update definitions set question_owed = false, writer = $2, agent_question = $3
		where id = $1 and (question_owed or agent_question is null)`

// settleSideQuestion records that the listener took the frame of the definition id's side
// question, question, for the session writer: it settles the owed mark (question_owed) the
// definition's insert wrote, so the delivery sweep sends it no more, and keeps writer and question,
// the strings that frame carried, as the definition's side question. Two sends of one side
// question can be out at once, the Define's own and the delivery sweep's (resumeSideQuestion), and
// either can end first: where the other's failure (recordSideQuestionNotSent), or the sweep's
// clear of a wait that ended (settleLapsedSideQuestions), cleared the side question before this
// success ended, the settle writes it back, so the session that holds the frame keeps a question
// its answer is taken for. A side question no longer owed that still names its question, which
// another success or an answer settled, is left as it is. It runs on the server's lifetime
// (postContext) and commits in a transaction of the shared pool, as recordSideQuestionNotSent
// does. A settle that fails leaves the row as the sends left it: a mark still owed is the sweep's,
// which sends the side question again under the definition's key while its wait is open
// (sideQuestionFrame), a frame the listener drops as a repeat of the one that landed, and clears
// it once the wait has ended with no answer.
func (s *server) settleSideQuestion(id, writer, question string) error {
	ctx := s.postContext()
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, settleSideQuestionSQL, id, writer, question); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// settleUnsentSideQuestionSet settles the owed mark and clears the writer and question unless an
// answer already landed. A failed send and the delivery sweep use the same assignments.
const settleUnsentSideQuestionSet = `question_owed = false,
			writer = case when agent_answer is null then null else writer end,
			agent_question = case when agent_answer is null then null else agent_question end`

// recordSideQuestionNotSent records that a send of the definition id's side question reported an
// error. The error does not show that the frame never reached the session, since a receipt can
// time out after it did, but no receipt confirms it either. While the owed mark (question_owed)
// stands, no send of the side question has succeeded and no answer has settled it, so it settles
// the mark, and the delivery sweep sends it no more, and clears the writer and the question, so
// the definition reads none. Once a send that succeeded (settleSideQuestion) or an answer
// (answerDefinitionFrame) has settled the mark, the error changes nothing: two sends of one side
// question can be out at once, the Define's own and the delivery sweep's, and the success is what
// the definition keeps whichever of the two ends first; a success that ends after this clear
// writes the side question back. A definition still owed that keeps an answer, which the release
// before this one takes without settling the mark, keeps its writer and its question, and only its
// mark is settled. It runs on the server's lifetime (postContext), not the request's, so a client
// that leaves once the definition committed leaves it recorded all the same. It commits in a
// transaction of the shared pool, as the definition's insert did.
func (s *server) recordSideQuestionNotSent(id string) error {
	ctx := s.postContext()
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		update definitions set `+settleUnsentSideQuestionSet+`
		where id = $1 and question_owed`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// resumeSideQuestion is the delivery sweep's send of the definition id's side question, one a
// process that stopped between the definition's commit and its send left owed (question_owed)
// with no answer: it sends it as createDefinition does (sendSideQuestion), under the same key,
// and logs at INFO "dispatch: sent a definition's side question a process left unsent" with the
// definition and session when the send succeeds. The pass read what is owed (owedDeliveries)
// before this send's turn came behind the pass's other deliveries, so the send reads the row
// again and sends only a side question still owed, unanswered and within its wait
// (sideQuestionWait). A definition settled meanwhile, sent, answered or cleared, is left as it is,
// and one whose wait ended meanwhile is left owed for the next pass to clear
// (settleLapsedSideQuestions), since no answer to it would be taken.
func (s *server) resumeSideQuestion(ctx context.Context, id string) error {
	var writer, question, project string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(project, '') from definitions
		where id = $1::uuid and question_owed and agent_answer is null and created_at + $2::interval > now()`,
		id, intervalOf(sideQuestionWait)).Scan(&writer, &question, &project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read definition %s's side question: %w", id, err)
	}
	sent, err := s.sendSideQuestion(ctx, id, writer, question, project)
	if sent {
		slog.Info("dispatch: sent a definition's side question a process left unsent", "definition", id, "session", writer)
	}
	return err
}

// systemFrame is a delivery frame Dispatch sends a session as its system actor with no stored
// message: the id the frame's message carries (a definition's), its body, the session, the send's
// idempotency key, the delivery mode and what it wants back.
type systemFrame struct {
	id, body, writer, key, mode string
	project                     string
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
	if withheld := s.withheldFromProject(ctx, frame.writer, frame.project); withheld != "" {
		return errors.New(withheld)
	}
	private, err := s.privateProjectOf(ctx, frame.project)
	if err != nil {
		return err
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
		ExpectsReply: frame.expects, Project: private,
	})
	return err
}

// defineWords is a Define's selections, each trimmed, blank ones dropped, within the bounds. A
// selection is free text the definition's row and the person's word question keep, so it is read
// with line feeds alone (pmdoc.LineFeeds), as a run's words are (going_routes.go), before it is
// trimmed and counted.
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

// lineFeedDefinitions writes each string of definitions, the words, the meaning and each link a
// model wrote, with line feeds alone (pmdoc.LineFeeds), in place, as a write stores free text. It
// runs before the definitions are marshalled: the encoded JSON holds a carriage return as the
// escape \r, which a replace of its bytes would not find.
func lineFeedDefinitions(definitions []reviewer.Definition) {
	for i := range definitions {
		definition := &definitions[i]
		definition.Words, definition.Meaning = pmdoc.LineFeeds(definition.Words), pmdoc.LineFeeds(definition.Meaning)
		for j, link := range definition.Links {
			definition.Links[j] = pmdoc.LineFeeds(link)
		}
	}
}

// heldWords is the selections of words that own, an ask's own text (definedText), holds, in their
// order and as they were selected, each run of white space in a selection read as one space: the
// words a Define's side question carries to the asking session as words of Dispatch's record. A
// selection own does not hold is no words of the ask's, and is defined from the record alone.
func heldWords(own string, words []string) []string {
	var held []string
	for _, word := range words {
		if strings.Contains(own, collapsedSpace(word)) {
			held = append(held, word)
		}
	}
	return held
}

// definedText is an ask's own text, the text a Define's side question takes selections of, each
// run of white space one space: its question and its options' labels and descriptions, and the
// original question and options a rewrite left (defineSubject.original). A decision block's
// question and options are the block's own at the version of its document the page draws
// (defineSubject.block), else as the record reads them at the newest (reviewer.Record.Text, whose
// question is the block's as its document holds it), and never the rest of its document. The
// issue's title is no part of it. Each part is held as it is kept, as it is shown (shownText), and,
// where it shows a `dispatch://` reference, as the card draws it (referenceNames,
// drawnReferences), for person, who reads the card: an issue's reference as the issue's key, its
// title nowhere.
func (s *server) definedText(ctx context.Context, where defineSubject, record reviewer.Record, person model.Actor) (string, error) {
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
	names, err := s.referenceNames(ctx, person, shown)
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

// wordingParts is parts with wording's question and its options' labels and descriptions after
// them.
func wordingParts(parts []string, wording model.TextWording) []string {
	parts = append(parts, wording.Body)
	for _, option := range wording.Options {
		parts = append(parts, option.Label, option.Description)
	}
	return parts
}

// referenceNames is the words a card draws in place of each `dispatch://` reference that shown
// shows, by the reference as it is written, as the page's RefLink draws a bare reference: a
// reference to an issue as the issue's key, after the issue's status mark, which has no words, and
// with its title drawn nowhere; any other as the name the server reads for its target, which the
// page's batched reference read answers too (referenceTargets, refs.TargetNames,
// useReferenceLabel). The names are read for person, so a target person may not see is no name. A
// reference with no name keeps the words written: a party's, one the grammar reads as no target
// (parseRequestRef), one whose target is gone or has no name, and each past the first
// referenceTargetsMax distinct ones, the most one read names. Texts that show no reference cost
// no query.
func (s *server) referenceNames(ctx context.Context, person model.Actor, shown []string) (map[string]string, error) {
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
	targets, err := s.referenceTargets(ctx, person, written, nil)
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

// drawnReferences is shown with each `dispatch://` reference that names holds a name for drawn as
// that name, as the card draws it, and whether it drew any.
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

// refuseDeletedAskDocument checks the document an ask's record reads: the one it is held in,
// anchored to or owned by. documentID is reviewer.AskSubject's DocumentID, or refs.AskScopeOf
// with no issue-spec fallback for an ask already read under its owner's lock.
// A deleted document answers 410 ARTIFACT_DELETED, naming who deleted it and when.
func refuseDeletedAskDocument(ctx context.Context, q queryer, documentID string) error {
	if documentID == "" {
		return nil
	}
	_, err := loadLiveArtifactRowByID(ctx, q, documentID)
	return err
}

// defineSubject reads where input's words are: an ask, whose record a rewrite reads too
// (reviewer.AskSubject), with the original its rewrite left as the ask's read carries it
// (readAskRewrites) and, for a decision block the page draws at a past version of its document,
// the block's wording at that version (blockWordingAt); or a document of an issue or a project at
// input's version, else its latest, whose record is the document and its issue or project. The
// person reads the definition, so their recorded words are the record's reader's. A version the
// document does not have is 404 VERSION_NOT_FOUND. The record reads a document's text: the
// document's own, or the one the ask is held in, anchored to or owned by (reviewer.Subject's
// DocumentID). A document its delete marked is 410 ARTIFACT_DELETED (artifactDeletedError), naming
// who deleted it and when, before any model call, so nothing of it is defined and no definition is
// stored.
func (s *server) defineSubject(ctx context.Context, input defineInput, person model.Actor, words []string) (defineSubject, error) {
	askID, document := strings.TrimSpace(input.AskID), strings.TrimSpace(input.Document)
	if (askID == "") == (document == "") {
		return defineSubject{}, errorf(apicode.DefinitionInput, "name the words' ask in ask_id or their document in document, one of the two")
	}
	if input.Version != nil && (*input.Version < 1 || !fitsIntegerColumn(*input.Version)) {
		return defineSubject{}, errorf(apicode.DefinitionInput, "version must be a whole number from 1 to %d", maxIntegerColumn)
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
		if err := refuseDeletedAskDocument(ctx, s.deps.Store.Pool, subject.DocumentID); err != nil {
			return defineSubject{}, err
		}
		subject.Reader = person.ID
		project, err := readAskProject(ctx, s.deps.Store.Pool, askID)
		if errors.Is(err, pgx.ErrNoRows) {
			return defineSubject{}, errorf(apicode.NotFound, "no ask has the id %s", askID)
		}
		if err != nil {
			return defineSubject{}, err
		}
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
			subject: subject, answers: "ask:" + askID, project: project, askID: &askID, original: original, block: block,
		}, nil
	}
	if _, err := uuid.Parse(document); err != nil {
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
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select a.kind, a.session_id is not null,
			coalesce((select i.project_key from issues i where i.key = a.issue_key), a.project_key, ''),
			v.number, coalesce(v.markdown, ''), a.slug, a.name, ad.deleted_at, ad.deleted_by
		from artifacts a
		left join lateral (
			select number, markdown from artifact_versions
			where artifact_id = a.id and ($2::int is null or number = $2)
			order by number desc limit 1
		) v on true
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.id = $1::uuid`, document, input.Version).Scan(&kind, &agentOwned, &project, &version, &markdown,
		&held.Slug, &held.Name, &deletedAt, &deletedBy)
	if err == nil {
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
		Reader:     person.ID,
	}
	return defineSubject{
		subject: subject, answers: fmt.Sprintf("version:%s:%d", document, *version), project: project,
		artifactID: &document, version: version,
	}, nil
}

// blockWordingAt is the question and the options of the decision block subject is, the ask askID,
// as version of the block's document holds them (docs.AskBlockWording): what the page draws of
// the block where it draws that version. An ask that is no decision block's has no version, 400
// DEFINITION_INPUT, and a version the document does not have is 404 VERSION_NOT_FOUND. A version
// that holds no such block, none that reads as a decision, or markdown the parser cannot read,
// holds no words of it: the wording answered is empty, so the selection is defined from the record
// with no side question.
func (s *server) blockWordingAt(ctx context.Context, askID string, subject reviewer.Subject, version int) (*model.TextWording, error) {
	if subject.Text.Kind != reviewer.KindDecisionBlock {
		return nil, errorf(apicode.DefinitionInput,
			"version names a version of a decision block's document, and ask %s is no decision block: name no version with it", askID)
	}
	var markdown string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1::uuid and number = $2`,
		subject.DocumentID, version).Scan(&markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errorf(apicode.VersionNotFound, "the decision block's document has no version %d", version)
	}
	if err != nil {
		return nil, err
	}
	question, options, err := docs.AskBlockWording(markdown, subject.BlockID)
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
// it named, dated by the server's clock (server.clock), whose UTC day its record is on. calls are
// the definition's calls as its record keeps them (callsOf). The model named is the one the
// provider says served the define call, else the configured deployment that call names.
// The row's model is a reporting copy stored with line feeds alone (pmdoc.LineFeeds);
// the calls keep the configured deployment as it is.
func (s *server) recordDefineUse(ctx context.Context, tx pgx.Tx, id, person string, where defineSubject, words []string, calls []reviewerCall) error {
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
		DefinitionID: id, Person: person, Project: where.project, Words: words, Answers: where.answers, Model: pmdoc.LineFeeds(served),
		At: s.clock().Now(),
	})
}

// definitionColumns are the columns scanDefinition reads, in its order; $2 is the side
// question's wait.
const definitionColumns = `id::text, person, ask_id::text, artifact_id::text, version, words, inputs, definitions,
	coalesce(failure, ''), calls, case when agent_question is not null then coalesce(writer, '') else '' end, coalesce(agent_question, ''), coalesce(agent_answer, ''),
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
// went to answers it, once, within the side question's wait, and only while the definition still
// keeps the side question: one cleared before the answer's write, its send having failed or its
// wait having ended (recordSideQuestionNotSent, settleLapsedSideQuestions), is refused as no side
// question of that session's. An error report records nothing. Every 202 carries the answer the
// definition keeps, the first one, empty while it waits.
// A caller that does not read the ask, else the document, the definition is of, under its own
// viewer (definitionSourceSeen), is answered as for an id no definition holds: the side question
// carried that source's words, and a session that has lost its project since takes no part in it.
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
	var (
		writer, question, answer string
		open                     bool
		askID, artifactID        *string
	)
	// A writer replies under its own credential, not the definition's requesting person.
	// Read this one keyed row as owner, then enforce its source and its stored writer before
	// answering.
	err := store.AsOwnerIn(ctx, s.deps.Store.Pool, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
				created_at + $2::interval > now(), ask_id::text, artifact_id::text
			from definitions where id = $1::uuid`, id, intervalOf(sideQuestionWait)).Scan(&writer, &question, &answer, &open, &askID, &artifactID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	seen, err := s.definitionSourceSeen(ctx, askID, artifactID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if !seen {
		return false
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
	// The definition keeps the first answer, and takes one only while its side question still
	// names this session. The read above is no lock: a clear of the side question that commits
	// after it, of a send that failed or of a wait that ended, leaves no question to answer, and
	// the update, which waits for that clear's row lock and then reads the row it left, changes no
	// row. Where another request's answer committed first, the update changes no row either. The
	// read after it, a statement of its own, sees what committed: an answer, which is the one the
	// definition keeps, or none, where the side question was cleared, and the reply is then refused
	// as the pre-read refuses a definition with no side question, with nothing written. An answer
	// shows the session got the side question, so it settles the owed mark (question_owed) too, and
	// the delivery sweep sends the side question no more.
	// That read also answers whether the caller still reads the definition's source, and masks
	// the stored text where it does not: a definition whose source became hidden after the
	// preflight is answered as a message nobody holds, and one deleted meanwhile, which the read
	// does not find, as every route answers a row no statement finds (pgx.ErrNoRows,
	// writeHandlerError). The fallback's OFFSET 0 keeps its visibility result from being inlined
	// at each use, so it masks both text fields and reports the source's visibility from one
	// evaluation.
	var kept string
	err = store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			update definitions set agent_answer = $2, agent_answered_at = now(), question_owed = false
			where id = $1::uuid and writer = $3 and agent_question is not null and agent_answer is null
				and case when ask_id is not null then public.dispatch_ask_visible(ask_id)
					else public.dispatch_artifact_visible(artifact_id) end
			returning agent_answer`, id, *input.Body, actor.ID).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			var question, writer string
			var seen bool
			err = tx.QueryRow(ctx, `
				select case when held.seen then coalesce(held.agent_answer, '') else '' end,
					case when held.seen then coalesce(held.agent_question, '') else '' end,
					coalesce(held.writer, ''), held.seen
				from (
					select agent_answer, agent_question, writer,
						coalesce(case when ask_id is not null then public.dispatch_ask_visible(ask_id)
							else public.dispatch_artifact_visible(artifact_id) end, false) as seen
					from definitions where id = $1::uuid
					offset 0
				) held`, id).Scan(&kept, &question, &writer, &seen)
			switch {
			case err != nil:
				return err
			case !seen:
				return errorf(apicode.MessageNotFound, "message not found")
			case question == "" || writer != actor.ID:
				return errorf(apicode.ReplyForbidden, notTheWriter)
			}
		}
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if kept == "" {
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

// replayDefinitionAnswer answers a keyed repeat of a reply to a definition's side question, whose
// kept answer names the definition id where a reply's kept answer names the reply
// (rereadMessageReply): no message row has that id, so the repeat is answered the first answer as
// the key kept it, {id, state, body} under its status, with its write audience read again and
// masked for this caller (refreshWriteRecipients), without re-encoding the other members. It
// reports whether id is a definition's whose ask, else document, the caller still reads
// (definitionSourceSeen), having answered the request: a repeat of a message's reply whose
// message the caller no longer reads is answered as for a message nobody holds, and so is a
// repeat of this one.
// Replay authority is the session the source ask's recorded author names, under the writer rule
// Define chose the side question's session by (reviewer.WriterOf): a failed send can clear
// definitions.writer without changing that author. The author is read with the definition, by its
// ask_id, and decoded only once the caller passed the source check. A document, a missing ask or
// an author naming no session gives no authority to replay.
func (s *server) replayDefinitionAnswer(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) bool {
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	var (
		askID, artifactID *string
		author            []byte
	)
	// Keys belong to a person or service, not necessarily one session (requestKeyLogin). The
	// digest matched the exact request, but this repeat must still pass the original handler's
	// writer rule under its own credential. The owner read takes the source ask's author by its
	// key alone, none of its wording, and nothing below uses it before definitionSourceSeen
	// admits the caller to that ask.
	err := store.AsOwnerIn(r.Context(), s.deps.Store.Pool, func(q store.Queryer) error {
		return q.QueryRow(r.Context(), `
			select d.ask_id::text, d.artifact_id::text, a.author
			from definitions d left join asks a on a.id = d.ask_id
			where d.id = $1::uuid`, id).Scan(&askID, &artifactID, &author)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	seen, err := s.definitionSourceSeen(r.Context(), askID, artifactID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if !seen {
		return false
	}
	var asker model.Actor
	if author != nil {
		if err := json.Unmarshal(author, &asker); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read the author of definition %s's ask: %w", id, err))
			return true
		}
	}
	writer := reviewer.WriterOf(asker)
	// A drained in-flight repeat has no body left (answerFromKeyAlone). Its exact digest
	// already binds the first request; reauthorize its original writer through the same actor
	// rule as the handler instead of decoding the body again. A credential proving another
	// session is refused, while a personal or shared token keeps its authority to name a
	// session, as on the original route and every other same-login keyed reread.
	actor, ok := s.requireActor(w, r, &model.Actor{Kind: "session", ID: writer})
	if !ok {
		return true
	}
	if actor.Kind != "session" || writer == "" || writer != actor.ID {
		writeError(w, r, apicode.ReplyForbidden, "only the session a definition's side question went to answers it")
		return true
	}
	var kept definitionAnswerRead
	if err := json.Unmarshal(stored, &kept); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the kept answer to definition %s's side question: %w", id, err))
		return true
	}
	stored = s.refreshWriteRecipients(r.Context(), stored)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(stored); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
	return true
}

// definitionSourceSeen reports whether the request's caller reads the ask askID, else the document
// artifactID, a definition is of, read on the request store under the caller's own viewer by each
// table's primary key, so asks' and artifacts' own policies judge it: the side question of a
// definition carries words of that source, and its reply and the reply's keyed repeat are taken
// only from a caller that still reads them. With no private project, both policies' fast path
// passes every caller.
func (s *server) definitionSourceSeen(ctx context.Context, askID, artifactID *string) (bool, error) {
	var seen bool
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select case when $1::uuid is not null then exists (select from asks where id = $1::uuid)
			else exists (select from artifacts where id = $2::uuid) end`, askID, artifactID).Scan(&seen)
	return seen, err
}
