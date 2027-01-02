package graphkit

import (
	"context"
	"encoding/json"

	"fmt"

	"time"

	"github.com/jackc/pgx/v5"

	"cmp"
	"errors"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

const (
	DefinitionAgentNone       = "none"
	DefinitionAgentWaiting    = "waiting"
	DefinitionAgentAnswered   = "answered"
	definitionAgentUnanswered = "unanswered"

	DefinitionDefining = "defining"
	DefinitionDefined  = "defined"
	DefinitionFailed   = "failed"
)

type DefinitionAgent struct {
	State      string     `json:"state"`
	Session    string     `json:"session,omitempty"`
	Question   string     `json:"question,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	Until      *time.Time `json:"until,omitempty"`
}

type DefinitionRead struct {
	ID          string                         `json:"id"`
	Person      string                         `json:"person"`
	AskID       *string                        `json:"ask_id"`
	ArtifactID  *string                        `json:"artifact_id"`
	Version     *int                           `json:"version"`
	Words       []string                       `json:"words"`
	Inputs      []string                       `json:"inputs"`
	State       string                         `json:"state,omitempty" enum:"defining,defined,failed"`
	Definitions []reviewer.Definition          `json:"definitions"`
	Failure     string                         `json:"failure,omitempty"`
	Agent       DefinitionAgent                `json:"agent"`
	Calls       []conversationkit.ReviewerCall `json:"calls"`
	CreatedAt   time.Time                      `json:"created_at"`
}

var sideQuestionIntentDay = "interval '" + conversationkit.IntervalOf(model.IntentMaxRetryAge) + "'"

var sideQuestionWaitEnd = `case when side_question_sent_at is not null then side_question_sent_at + $2::interval
		when (question_owed or side_question_claimed_at is not null) and (side_question_unavailable_at is not null or
			(side_question_writer is not null and created_at + $2::interval <= now()))
			then created_at + ` + sideQuestionIntentDay + `
		else created_at + $2::interval end`

// DefinitionColumns are the columns ScanDefinition reads, given SideQuestionWait as $2. The side question's wait
// ends SideQuestionWait after its creation, or after its send where that send came after the wait or after a send
// failed for want of the routine route; while a question that no send has settled is still owed past its wait,
// it ends when its intent day does.
var DefinitionColumns = `id::text, person, ask_id::text, artifact_id::text, version, words, inputs, definitions,
	coalesce(failure, ''), calls, coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
	agent_answered_at, created_at, ` + sideQuestionWaitEnd + `, (` + sideQuestionWaitEnd + `) > now(),
	(attempts is not null and finished_at is null)`

func ScanDefinition(row pgx.Row, after ...any) (DefinitionRead, error) {
	var (
		read               DefinitionRead
		definitions, calls []byte
		until              time.Time
		open               bool
		pending            bool
	)
	columns := []any{&read.ID, &read.Person, &read.AskID, &read.ArtifactID, &read.Version, &read.Words, &read.Inputs,
		&definitions, &read.Failure, &calls, &read.Agent.Session, &read.Agent.Question, &read.Agent.Answer,
		&read.Agent.AnsweredAt, &read.CreatedAt, &until, &open, &pending}
	if err := row.Scan(append(columns, after...)...); err != nil {
		return DefinitionRead{}, err
	}
	if err := json.Unmarshal(definitions, &read.Definitions); err != nil {
		return DefinitionRead{}, fmt.Errorf("read definition %s: %w", read.ID, err)
	}
	if err := json.Unmarshal(calls, &read.Calls); err != nil {
		return DefinitionRead{}, fmt.Errorf("read definition %s's calls: %w", read.ID, err)
	}
	switch {
	case pending:
		read.State = DefinitionDefining
	case read.Failure != "":
		read.State = DefinitionFailed
	default:
		read.State = DefinitionDefined
	}
	switch {
	case read.Agent.Question == "":
		read.Agent.State = DefinitionAgentNone
	case read.Agent.Answer != "":
		read.Agent.State = DefinitionAgentAnswered
	case open:
		read.Agent.State = DefinitionAgentWaiting
	default:
		read.Agent.State = definitionAgentUnanswered
	}
	if read.Agent.Question != "" {
		until = until.UTC()
		read.Agent.Until = &until
	}
	return read, nil
}

// ReadingViewer is the visibility argument that ReadingAs computes.
const ReadingViewer = `(select viewer from reading)`

// ReadingAs opens a statement that decides the access in its own snapshot. Bind access.CredentialArgument
// at the parameter credential.
func ReadingAs(credential string) string {
	return `with reading as materialized (select ` + access.ResolveArgumentSQL(credential) + ` as viewer) `
}

// DefinitionsOf reads one page of the definitions that a person keeps and the request's caller may
// see, the newest first, and how many there are. Each statement decides the access in its own snapshot.
func (s *Server) DefinitionsOf(ctx context.Context, person string, page core.PageQuery) (items []DefinitionRead, total int, err error) {
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, 0, err
	}
	kept := ` from definitions where person = $1 and ` + core.DefinitionVisible("definitions", ReadingViewer)
	rows, err := s.Deps.Store.Pool.Query(ctx, ReadingAs("$3")+`select `+DefinitionColumns+`, (select count(*)`+kept+`)`+kept+`
		order by created_at desc, id desc limit $4 offset $5`,
		person, conversationkit.IntervalOf(core.SideQuestionWait), credential, page.Limit, page.Offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items = []DefinitionRead{}
	for rows.Next() {
		read, err := ScanDefinition(rows, &total)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, read)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(items) == 0 && (page.Limit == 0 || page.Offset > 0) {
		err = s.Deps.Store.Pool.QueryRow(ctx, ReadingAs("$2")+`select count(*) from definitions where person = $1 and `+
			core.DefinitionVisible("definitions", ReadingViewer), person, credential).Scan(&total)
	}
	return items, total, err
}

// DefinitionOf reads the definition id that a person keeps and the request's caller may see. The
// statement decides the access in its own snapshot.
func (s *Server) DefinitionOf(ctx context.Context, id, person string) (DefinitionRead, error) {
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return DefinitionRead{}, err
	}
	read, err := ScanDefinition(s.Deps.Store.Pool.QueryRow(ctx, ReadingAs("$4")+`
		select `+DefinitionColumns+` from definitions where id = $1::uuid and person = $3 and `+core.DefinitionVisible("definitions", ReadingViewer),
		id, conversationkit.IntervalOf(core.SideQuestionWait), person, credential))
	if errors.Is(err, pgx.ErrNoRows) {
		return DefinitionRead{}, core.Errorf(apicode.DefinitionNotFound, "you have no definition with the id %s", id)
	}
	return read, err
}

// DefineBound runs from the start of the POST, including input reads and the
// initial transaction. A recovered run has only the remainder of this time.
const DefineBound = 150 * time.Second

func (s *Server) DefineBound() time.Duration {
	return cmp.Or(s.Deps.DefineBound, DefineBound)
}

type DefineInput struct {
	AskID    string   `json:"ask_id"`
	Document string   `json:"document"`
	Version  *int     `json:"version"`
	Words    []string `json:"words" required:"true"`
}

type DefineSubject struct {
	Subject    reviewer.Subject   `json:"-" dispatch:"private"`
	Answers    string             `json:"-" dispatch:"private"`
	Project    string             `json:"-" dispatch:"private"`
	AskID      *string            `json:"-" dispatch:"private"`
	Original   *model.TextWording `json:"-" dispatch:"private"`
	Block      *model.TextWording `json:"-" dispatch:"private"`
	ArtifactID *string            `json:"-" dispatch:"private"`
	Version    *int               `json:"-" dispatch:"private"`
}

func defineFailure(failed *reviewer.ModelError) string {
	if failed.Status == 0 {
		return "the model gave no definition: " + conversationkit.ModelFailure(failed)
	}
	answered := strconv.Itoa(failed.Status)
	if words := http.StatusText(failed.Status); words != "" {
		answered += " " + words
	}
	return "the model gave no definition: the model's provider answered " + answered
}

func sideQuestionFrame(id, writer, question string) systemFrame {
	return systemFrame{
		id: id, body: question, writer: writer, key: "definition:" + id, mode: "btw", expects: contracts.ExpectsReplyRequired,
	}
}

const SideQuestionClaimBound = 2 * dispatchenvoy.CallWindow

const SideQuestionClaimable = `(question_owed or
	(side_question_claimed_at is not null and side_question_claimed_at + $3::interval <= now()))`

// SideQuestionSendable holds while a side question may still be sent: until wait, SideQuestionWait as an SQL
// interval, after the definition's creation, or, while the definition keeps the copy of its writer and question
// that no send has settled, until the intent day (model.IntentMaxRetryAge) after it ends.
func SideQuestionSendable(wait string) string {
	return `created_at + case when side_question_writer is null then ` + wait + ` else ` + sideQuestionIntentDay + ` end > now()`
}

// SideQuestionUnavailableEnded holds for a side question whose definition keeps no copy of its writer and
// question, because a send settled it or an older release wrote it, or whose intent day has ended.
var SideQuestionUnavailableEnded = `(side_question_writer is null or created_at + ` + sideQuestionIntentDay + ` <= now())`

const sideQuestionSettledByAnOlderRelease = `(side_question_writer is not null and side_question_sent_at is null
	and not question_owed and side_question_claimed_at is null and writer is null and agent_question is null)`

// OweSideQuestionsAgainSQL owes again each side question that an older release's sweep settled unsent within its
// intent day before any send of it returned a result that settles it, with the writer and question that release
// cleared, and returns their ids.
var OweSideQuestionsAgainSQL = `update definitions set question_owed = true,
		writer = side_question_writer, agent_question = side_question_text
	where agent_answer is null and ` + sideQuestionSettledByAnOlderRelease + `
	  and created_at + ` + sideQuestionIntentDay + ` > now()
	returning id::text`

type SideQuestionClaim struct {
	id, writer, question string
	at                   time.Time
	protected            access.ProtectedProjects
}

func (s *Server) ClaimSideQuestion(ctx context.Context, id string) (SideQuestionClaim, error) {
	claim := SideQuestionClaim{id: id}
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		with `+access.HiddenProjectsCTE+`, `+access.LimitedPeopleCTE+`
		update definitions set question_owed = false, side_question_claimed_at = clock_timestamp(),
			writer = coalesce(writer, side_question_writer), agent_question = coalesce(agent_question, side_question_text)
		where id = $1::uuid and agent_answer is null and `+SideQuestionSendable("$2::interval")+`
		  and (`+SideQuestionClaimable+` or `+sideQuestionSettledByAnOlderRelease+`)
		returning coalesce(writer, ''), coalesce(agent_question, ''), side_question_claimed_at,
		  `+access.ProtectedProjectsSQL("definitions.subject_project", "definitions.owner", "definitions.target_project_keys", "definitions.copied_project_keys")+`,
		  `+access.LoginProjectsSQL("array[public.user_threads_login(definitions.person)]", "definitions.subject_project"),
		id, conversationkit.IntervalOf(core.SideQuestionWait), conversationkit.IntervalOf(SideQuestionClaimBound)).
		Scan(&claim.writer, &claim.question, &claim.at, &claim.protected.Keys, &claim.protected.Undecided, &claim.protected.Login)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, nil
	}
	if err != nil {
		return SideQuestionClaim{}, fmt.Errorf("claim definition %s's side question: %w", id, err)
	}
	return claim, nil
}

const SettleUnsentSideQuestionSet = `question_owed = false, side_question_claimed_at = null,
			writer = case when agent_answer is null then null else writer end,
			agent_question = case when agent_answer is null then null else agent_question end,
			side_question_unavailable_at = null, side_question_writer = null, side_question_text = null`

var settleSentSideQuestionSQL = `update definitions set side_question_claimed_at = null,
		side_question_sent_at = case when side_question_unavailable_at is not null or
			(side_question_writer is not null and created_at + interval '` + conversationkit.IntervalOf(core.SideQuestionWait) + `' <= now()) then now() end,
		side_question_writer = null, side_question_text = null
	where id = $1::uuid and side_question_claimed_at = $2`

func (s *Server) SettleSideQuestion(claim SideQuestionClaim, sent bool) error {
	ctx, cancel := context.WithTimeout(conversationkit.Of(s.Server).PostContext(), dispatchenvoy.CallWindow)
	defer cancel()
	if sent {
		_, err := s.Deps.Store.Pool.Exec(ctx, settleSentSideQuestionSQL, claim.id, claim.at)
		return err
	}
	_, err := s.Deps.Store.Pool.Exec(ctx, `update definitions set `+SettleUnsentSideQuestionSet+`
		where id = $1::uuid and side_question_claimed_at = $2`, claim.id, claim.at)
	return err
}

func (s *Server) leaveSideQuestionOwed(claim SideQuestionClaim) error {
	ctx, cancel := context.WithTimeout(conversationkit.Of(s.Server).PostContext(), dispatchenvoy.CallWindow)
	defer cancel()
	_, err := s.Deps.Store.Pool.Exec(ctx, `
		update definitions set question_owed = true, side_question_claimed_at = null,
			side_question_unavailable_at = coalesce(side_question_unavailable_at, now()),
			side_question_writer = writer, side_question_text = agent_question
		where id = $1::uuid and side_question_claimed_at = $2`, claim.id, claim.at)
	return err
}

func (s *Server) ResumeSideQuestion(ctx, sending context.Context, id string) error {
	send, cancel := context.WithTimeout(sending, dispatchenvoy.CallWindow)
	defer cancel()
	deadline, _ := send.Deadline()
	claiming, stopClaiming := context.WithDeadline(ctx, deadline)
	defer stopClaiming()
	claim, err := s.ClaimSideQuestion(claiming, id)
	if err != nil || claim.at.IsZero() {
		return err
	}
	if core.SweepStopped(ctx) {
		return cmp.Or(ctx.Err(), core.ErrSweepCutoff)
	}
	frame := sideQuestionFrame(id, claim.writer, claim.question)
	frame.protected = claim.protected
	sent, err := s.sendSystemFrame(send, frame)
	if err != nil {
		slog.Warn("dispatch: send a definition's side question", append([]any{"definition", id, "session", claim.writer}, apirefusal.LogFields(err)...)...)
	} else {
		answer := "delivered"
		if sent.Kept {
			answer = "kept"
		}
		slog.Info("dispatch: sent a definition's side question", "definition", id, "session", cmp.Or(sent.Recipient, claim.writer), "answer", answer)
	}
	if errors.Is(err, dispatchenvoy.ErrControllerDeliveryUnavailable) {
		if err := s.leaveSideQuestionOwed(claim); err != nil {
			return core.OwnTime(fmt.Errorf("keep definition %s's side question owed: %w", id, err))
		}
		return nil
	}
	if err := s.SettleSideQuestion(claim, err == nil); err != nil {
		return core.OwnTime(fmt.Errorf("settle definition %s's side question: %w", id, err))
	}
	return nil
}

type systemFrame struct {
	id, body, writer, key, mode string
	expects                     contracts.ExpectsReply
	protected                   access.ProtectedProjects
}

func (s *Server) sendSystemFrame(ctx context.Context, frame systemFrame) (dispatchenvoy.SendResult, error) {
	if s.Deps.Envoy == nil || frame.writer == "" {
		return dispatchenvoy.SendResult{}, errors.New("no listener reaches the writer session")
	}
	target := "session:" + frame.writer
	message := model.Message{
		ID: frame.id, Author: conversationkit.ReviewerActor, Body: frame.body, Target: &target, CreatedAt: time.Now().UTC(),
		Deliveries: []model.MessageDelivery{},
	}
	encoded, err := json.Marshal(model.DeliveryFrame{
		Event: conversationkit.MessageEvent(message, model.MessageCreated, conversationkit.ReviewerActor,
			conversationkit.MessageReplyThread{}.Payload(message, model.ReferenceChanges{})),
		Delivery: model.FrameDelivery{Attempt: 1, Mode: frame.mode},
	})
	if err != nil {
		return dispatchenvoy.SendResult{}, fmt.Errorf("encode the frame: %w", err)
	}
	if encoded, err = core.WithProtectedProjects(encoded, frame.protected); err != nil {
		return dispatchenvoy.SendResult{}, err
	}
	carried, _ := model.EventBody(frame.body)
	return s.Deps.Envoy.Send(ctx, dispatchenvoy.SendInput{
		TargetSession: frame.writer, Message: carried, Payload: encoded, IdempotencyKey: frame.key,
		ExpectsReply: frame.expects, ControllerDelivery: contracts.ControllerDeliveryRoutine,
		GuardAutomaticDelivery: s.Deps.ControllerDeliveryGate,
	})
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

var (
	definedDocumentQuery = `
		select a.kind, a.session_id is not null,
			coalesce((select i.project_key from issues i where i.key = a.issue_key), a.project_key, ''),
			v.number, coalesce(v.text, ''), a.slug, a.name, ad.deleted_at, ad.deleted_by
		from artifacts a
		left join lateral (
			select av.number, ` + versions.TextOf("av") + ` as text from artifact_versions av
			where av.artifact_id = a.id and ($2::int is null or av.number = $2)
			order by av.number desc limit 1
		) v on true
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.id = $1::uuid`
	seenDefinedDocumentQuery = definedDocumentQuery + ` and ` + access.DocumentClause("a", "$3")
)

func (s *Server) DefineSubject(ctx context.Context, input DefineInput, person string, words []string) (DefineSubject, error) {
	askID, document := strings.TrimSpace(input.AskID), strings.TrimSpace(input.Document)
	if (askID == "") == (document == "") {
		return DefineSubject{}, core.Errorf(apicode.DefinitionInput, "name the words' ask in ask_id or their document in document, one of the two")
	}
	if input.Version != nil && (*input.Version < 1 || !core.FitsIntegerColumn(*input.Version)) {
		return DefineSubject{}, core.Errorf(apicode.DefinitionInput, "version must be a whole number from 1 to %d", core.MaxIntegerColumn)
	}
	if askID != "" {
		askID, valid := asks.IDOf(askID)
		if !valid {
			return DefineSubject{}, core.Errorf(apicode.DefinitionInput, "ask_id is not an ask's id")
		}
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return DefineSubject{}, err
		}
		if !access.SeesEveryRow(viewer) {
			found, sees, err := core.ReadAskSeen(asof.WithoutCut(ctx), s.Deps.Store.Pool, askID, viewer)
			if err != nil {
				return DefineSubject{}, err
			}
			if !found || !sees {
				return DefineSubject{}, core.Errorf(apicode.NotFound, "no ask has the id %s", askID)
			}
		}
		facts, err := asks.FactsUnchecked(ctx, s.Deps.Store.Pool, askID)
		var subject reviewer.Subject
		if err == nil {
			subject, err = reviewer.AskSubject(ctx, s.Deps.Store, askID)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return DefineSubject{}, core.Errorf(apicode.NotFound, "no ask has the id %s", askID)
		}
		if err != nil {
			return DefineSubject{}, err
		}
		if err := conversationkit.RefuseDeletedAskDocument(ctx, s.Deps.Store.Pool, subject.DocumentID); err != nil {
			return DefineSubject{}, err
		}
		subject.Reader, subject.Viewer = person, viewer
		rewrites, err := s.AskReads().RewordingsUnchecked(ctx, []string{askID})
		if err != nil {
			return DefineSubject{}, err
		}
		var original *model.TextWording
		if rewrite, held := rewrites[askID]; held {
			original = &rewrite.Original
		}
		var block *model.TextWording
		if input.Version != nil {
			if block, err = s.blockWordingAt(ctx, askID, subject, *input.Version); err != nil {
				return DefineSubject{}, err
			}
		}
		return DefineSubject{
			Subject: subject, Answers: "ask:" + askID, Project: core.Deref(facts.Project), AskID: &askID, Original: original, Block: block, Version: input.Version,
		}, nil
	}
	if _, err := uuid.Parse(document); err != nil {
		return DefineSubject{}, core.Errorf(apicode.DefinitionInput, "document is not a document's id")
	}
	var (
		kind, project, markdown string
		agentOwned              bool
		version                 *int
		held                    model.Artifact
		deletedAt               *time.Time
		deletedBy               []byte
	)
	if _, err := s.RequestViewer(ctx); err != nil {
		return DefineSubject{}, err
	}
	statement, args := core.HeldStatement(ctx, definedDocumentQuery, seenDefinedDocumentQuery, document, input.Version)
	err := s.Deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&kind, &agentOwned, &project, &version, &markdown,
		&held.Slug, &held.Name, &deletedAt, &deletedBy)
	if err == nil {
		if held.DeletedAt, held.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return DefineSubject{}, fmt.Errorf("decode the actor that deleted document %s: %w", document, err)
		}
		err = core.ArtifactDeletedError(held)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return DefineSubject{}, core.Errorf(apicode.ArtifactNotFound, "artifact not found")
	case err != nil:
		return DefineSubject{}, err
	case kind != "doc" || agentOwned || (version == nil && input.Version == nil):
		return DefineSubject{}, core.Errorf(apicode.DefinitionInput,
			"document is not a document of an issue or a project: a file, an image or an agent conversation's upload has no words to define")
	case version == nil:
		return DefineSubject{}, core.Errorf(apicode.VersionNotFound, "the document has no version %d", *input.Version)
	}
	subject := reviewer.Subject{
		Text:       reviewer.Text{Kind: reviewer.KindDocument, Body: markdown},
		ID:         document,
		DocumentID: document,
		Quote:      words[0],
		Reader:     person,
	}
	return DefineSubject{
		Subject: subject, Answers: fmt.Sprintf("version:%s:%d", document, *version), Project: project,
		ArtifactID: &document, Version: version,
	}, nil
}

func (s *Server) blockWordingAt(ctx context.Context, askID string, subject reviewer.Subject, version int) (*model.TextWording, error) {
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
