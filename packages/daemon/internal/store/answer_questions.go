package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type QuestionState string

const (
	QuestionReceived   QuestionState = "received"
	QuestionGenerating QuestionState = "generating"
	QuestionAppended   QuestionState = "appended"
	QuestionPosted     QuestionState = "posted"
	QuestionPassedOn   QuestionState = "passed_on"
	QuestionForwarded  QuestionState = "forwarded"
	QuestionWoken      QuestionState = "woken"
	QuestionDropped    QuestionState = "dropped"
)

type AnswerQuestion struct {
	ID               string
	Project          string
	Identity         string
	Session          string
	Token            claim.Token
	Issue            string
	Role             claim.Role
	Kind             string
	MayAskNothing    bool
	Handoff          json.RawMessage
	State            QuestionState
	ReplyKind        string
	ReplyText        string
	PassReason       string
	ForwardDelivered bool
	ForwardRefusals  int
	Wake             bool
	HoldsDecision    bool
	DecisionRelayed  bool
	Deliveries       int
	ReceivedAt       time.Time
	LastSeenAt       time.Time
	UpdatedAt        time.Time
}

const questionColumns = `id, project, identity, session, token, issue, role, kind, may_ask_nothing, handoff, state, reply_kind,
	reply_text, pass_reason, forward_delivered, forward_refusals, wake, holds_decision, decision_relayed, deliveries, received_at, last_seen_at, updated_at`

var ErrQuestionMoved = errors.New("the question is no longer in the state the update expects")

func (s *Store) ReceiveQuestion(ctx context.Context, q AnswerQuestion) (AnswerQuestion, bool, error) {
	var found []AnswerQuestion
	var inserted bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `insert into answer_questions (id, project, identity, session, token, issue, role, kind,
				may_ask_nothing, handoff, wake, holds_decision, decision_relayed, state, received_at, last_seen_at, updated_at,
				writer_evidence_enrolled)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 'received', $14, $14, $14, true)
			on conflict (project, identity, token) do update set deliveries = answer_questions.deliveries + 1,
				last_seen_at = excluded.last_seen_at
			returning `+questionColumns+`, xmax = 0`,
			q.ID, q.Project, q.Identity, q.Session, string(q.Token), q.Issue, string(q.Role), q.Kind, q.MayAskNothing, []byte(q.Handoff), q.Wake,
			q.HoldsDecision, q.DecisionRelayed, q.ReceivedAt)
		if err != nil {
			return err
		}
		found, err = scanQuestions(rows, &inserted)
		return err
	})
	if err != nil {
		return AnswerQuestion{}, false, fmt.Errorf("record the question %s: %w", q.Identity, err)
	}
	if len(found) != 1 {
		return AnswerQuestion{}, false, fmt.Errorf("record the question %s: %d rows written, want 1", q.Identity, len(found))
	}
	return found[0], inserted, nil
}

func (s *Store) Question(ctx context.Context, id string) (AnswerQuestion, bool, error) {
	var found []AnswerQuestion
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+questionColumns+` from answer_questions where id = $1`, id)
		if err != nil {
			return err
		}
		found, err = scanQuestions(rows, nil)
		return err
	})
	if err != nil {
		return AnswerQuestion{}, false, fmt.Errorf("read the question %s: %w", id, err)
	}
	if len(found) == 0 {
		return AnswerQuestion{}, false, nil
	}
	return found[0], true, nil
}

func (s *Store) OpenQuestions(ctx context.Context, project string) ([]AnswerQuestion, error) {
	var found []AnswerQuestion
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+questionColumns+` from answer_questions
			where project = $1 and (state in ('received', 'generating', 'appended') or (state = 'forwarded' and not forward_delivered))
			order by received_at, id`, project)
		if err != nil {
			return err
		}
		found, err = scanQuestions(rows, nil)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the open questions of %s: %w", project, err)
	}
	return found, nil
}

func (s *Store) UpdateQuestion(ctx context.Context, q AnswerQuestion, from ...QuestionState) error {
	return s.updateQuestion(ctx, q, nil, from...)
}

// DeliverForward finishes q's forward and puts notice, whom it reached, on the worker lane. epoch is the one in the
// answer that names the session. Where the daemon has seen a higher one for the role, notice is left out, and leftOut
// hears of it once the rest is committed.
func (s *Store) DeliverForward(ctx context.Context, q AnswerQuestion, notice workerevent.Event, epoch uint64, leftOut func(*supervise.SupersededError), from ...QuestionState) error {
	return s.updateQuestion(ctx, q, func(ctx context.Context, tx pgx.Tx) error {
		err := RaiseRoleEpoch(ctx, tx, string(q.Token), epoch)
		if superseded := (*supervise.SupersededError)(nil); errors.As(err, &superseded) {
			pg.OnCommit(ctx, func() { leftOut(superseded) })
			return nil
		}
		if queue := s.workerEvents.Load(); err == nil && queue != nil && claim.IsIssueKey(notice.Issue) {
			return (*queue)(ctx, tx, notice)
		}
		return err
	}, from...)
}

func (s *Store) updateQuestion(ctx context.Context, q AnswerQuestion, told func(context.Context, pgx.Tx) error, from ...QuestionState) error {
	states := make([]string, len(from))
	for i, state := range from {
		states[i] = string(state)
	}
	var updated bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		delivered := false
		if told != nil {
			if err := tx.QueryRow(ctx, `select forward_delivered from answer_questions where id = $1 for update`, q.ID).
				Scan(&delivered); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `update answer_questions set state = $2, reply_kind = $3, reply_text = $4, pass_reason = $5,
				forward_delivered = $6, wake = $7, updated_at = $8
			where id = $1 and state = any($9) and writer_terminal_subject is null`,
			q.ID, string(q.State), q.ReplyKind, q.ReplyText, q.PassReason, q.ForwardDelivered, q.Wake, q.UpdatedAt, states)
		if err != nil {
			return err
		}
		updated = tag.RowsAffected() != 0
		if !updated || told == nil || delivered || !q.ForwardDelivered {
			return nil
		}
		return told(ctx, tx)
	})
	if err != nil {
		return fmt.Errorf("move the question %s to %s: %w", q.ID, q.State, err)
	}
	if !updated {
		return fmt.Errorf("move the question %s to %s from %v: %w", q.ID, q.State, from, ErrQuestionMoved)
	}
	return nil
}

// NoteForwardRefusal counts the refusal of a question's forward and takes the question back to
// QuestionReceived in the same write. It is ErrQuestionMoved for a question that is not
// QuestionForwarded.
func (s *Store) NoteForwardRefusal(ctx context.Context, id string, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update answer_questions set forward_refusals = forward_refusals + 1, state = $2, updated_at = $3
			where id = $1 and state = $4`, id, string(QuestionReceived), at, string(QuestionForwarded))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrQuestionMoved
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("count the refusal of the forward of the question %s: %w", id, err)
	}
	return nil
}

func (s *Store) AnswerToolCalls(ctx context.Context, question string) ([]AnswerToolCall, error) {
	var calls []AnswerToolCall
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+toolCallColumns+` from answer_tool_calls where question = $1 order by seq`, question)
		if err != nil {
			return err
		}
		calls, err = scanToolCalls(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the tool calls of %s: %w", question, err)
	}
	return calls, nil
}

func AnswerToolCallArgsTx(ctx context.Context, tx pgx.Tx, questions []string) (map[string][]AnswerToolCall, error) {
	rows, err := tx.Query(ctx, `select question, seq, tool, args, owner, exit from answer_tool_calls where question = any($1) order by question, seq`, questions)
	if err != nil {
		return nil, fmt.Errorf("read the tool calls of %d questions: %w", len(questions), err)
	}
	defer rows.Close()
	byQuestion := make(map[string][]AnswerToolCall)
	for rows.Next() {
		var call AnswerToolCall
		var args []byte
		if err := rows.Scan(&call.Question, &call.Seq, &call.Tool, &args, &call.Owner, &call.Exit); err != nil {
			return nil, fmt.Errorf("read the tool calls of %d questions: %w", len(questions), err)
		}
		if err := json.Unmarshal(args, &call.Args); err != nil {
			return nil, fmt.Errorf("%s call %s.%d: decode its arguments: %w", call.Tool, call.Question, call.Seq, err)
		}
		byQuestion[call.Question] = append(byQuestion[call.Question], call)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the tool calls of %d questions: %w", len(questions), err)
	}
	return byQuestion, nil
}

const toolCallColumns = `question, seq, tool, args, app, owner, started_at, result, exit, finished_at`

func scanToolCalls(rows pgx.Rows) ([]AnswerToolCall, error) {
	defer rows.Close()
	var calls []AnswerToolCall
	for rows.Next() {
		var call AnswerToolCall
		var args []byte
		if err := rows.Scan(&call.Question, &call.Seq, &call.Tool, &args, &call.App, &call.Owner, &call.StartedAt, &call.Result, &call.Exit, &call.FinishedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(args, &call.Args); err != nil {
			return nil, fmt.Errorf("%s call %s.%d: decode its arguments: %w", call.Tool, call.Question, call.Seq, err)
		}
		calls = append(calls, call)
	}
	return calls, rows.Err()
}

func (s *Store) AnswerSpend(ctx context.Context, project string, at time.Time) (float64, error) {
	var usd float64
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select usd from answer_spend where project = $1 and day = $2`, project, utcDay(at)).Scan(&usd)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the answer spend of %s: %w", project, err)
	}
	return usd, nil
}

func (s *Store) AddAnswerSpend(ctx context.Context, project string, at time.Time, usd float64) error {
	if usd < 0 {
		return fmt.Errorf("add %f USD to the answer spend of %s: a spend is never negative", usd, project)
	}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into answer_spend (project, day, usd) values ($1, $2, $3)
			on conflict (project, day) do update set usd = answer_spend.usd + excluded.usd`, project, utcDay(at), usd)
		return err
	})
	if err != nil {
		return fmt.Errorf("add to the answer spend of %s: %w", project, err)
	}
	return nil
}

func utcDay(at time.Time) time.Time {
	y, m, d := at.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

const QuestionPassedSource = "agent-question"

type PassedQuestion struct {
	ID         string
	Issue      string
	Role       claim.Role
	Session    string
	Handoff    json.RawMessage
	PassReason string
	PassedAt   time.Time
}

func (s *Store) PassedQuestionsTx(ctx context.Context, tx pgx.Tx, project string, since time.Time, limit int) ([]PassedQuestion, error) {
	rows, err := tx.Query(ctx, `select id, issue, role, session, handoff, pass_reason, processed_at
		from answer_questions join processed_events on source = $1 and event_id = id
		where project = $2 and processed_at >= $3
		order by processed_at desc, id desc limit $4`, QuestionPassedSource, project, since, limit)
	if err != nil {
		return nil, fmt.Errorf("read the questions %s passed to the controller: %w", project, err)
	}
	defer rows.Close()
	var passed []PassedQuestion
	for rows.Next() {
		var p PassedQuestion
		var role string
		var handoff []byte
		if err := rows.Scan(&p.ID, &p.Issue, &role, &p.Session, &handoff, &p.PassReason, &p.PassedAt); err != nil {
			return nil, fmt.Errorf("read the questions %s passed to the controller: %w", project, err)
		}
		p.Role, p.Handoff = claim.Role(role), handoff
		passed = append(passed, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the questions %s passed to the controller: %w", project, err)
	}
	return passed, nil
}

func scanQuestions(rows pgx.Rows, inserted *bool) ([]AnswerQuestion, error) {
	defer rows.Close()
	var found []AnswerQuestion
	for rows.Next() {
		var q AnswerQuestion
		var token, role, state string
		var handoff []byte
		dest := []any{&q.ID, &q.Project, &q.Identity, &q.Session, &token, &q.Issue, &role, &q.Kind, &q.MayAskNothing, &handoff,
			&state, &q.ReplyKind, &q.ReplyText, &q.PassReason, &q.ForwardDelivered, &q.ForwardRefusals, &q.Wake, &q.HoldsDecision, &q.DecisionRelayed,
			&q.Deliveries, &q.ReceivedAt, &q.LastSeenAt, &q.UpdatedAt}
		if inserted != nil {
			dest = append(dest, inserted)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		q.Token, q.Role, q.State, q.Handoff = claim.Token(token), claim.Role(role), QuestionState(state), handoff
		found = append(found, q)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// BeginRunnerWrite records that the sidecar may write a claim's session. It must commit before
// the relay starts. A previous invocation with no exit evidence keeps its reservation.
func (s *Store) BeginRunnerWrite(ctx context.Context, token claim.Token) (bool, error) {
	var inserted bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO answer_runner_writes (claim_token) VALUES ($1) ON CONFLICT DO NOTHING`, token)
		inserted = tag.RowsAffected() == 1
		return err
	})
	return inserted && err == nil, err
}

func (s *Store) RunnerWritePending(ctx context.Context, token claim.Token) (bool, error) {
	return ReadOnly(ctx, s.pool, "read the answer runner's claim", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var pending bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM answer_runner_writes WHERE claim_token = $1)`, token).Scan(&pending)
		return pending, err
	})
}

func (s *Store) FinishRunnerWrite(ctx context.Context, token claim.Token) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM answer_runner_writes WHERE claim_token = $1`, token)
		return err
	})
}

type AnswerRunnerExit struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	Invocation string `json:"invocation"`
	Status     int    `json:"status"`
}

type AnswerWriterEvidence struct {
	Session                  string
	Invocations              int
	ConfirmedExits           int
	CallbackAdmissions       int
	CallbackAcknowledgements int
	ExitedWithoutRequest     bool
}

func (s *Store) BeginAnswerInvocation(ctx context.Context, question string) (int64, error) {
	var id int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `insert into answer_invocation_evidence (question_id)
			select id from answer_questions where id=$1 and state='generating' and writer_terminal_subject is null for update
			returning id`, question).Scan(&id)
	})
	return id, err
}

func (s *Store) RecordAnswerRunnerExit(ctx context.Context, invocation int64, receipt AnswerRunnerExit) error {
	if receipt.PID < 1 || receipt.StartTicks == 0 || receipt.Invocation == "" {
		return errors.New("an answer runner receipt lacks the reaped child's identity")
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `update answer_invocation_evidence set exit_receipt=$2
			where id=$1 and (exit_receipt is null or exit_receipt=$2)`, invocation, receipt)
		if err == nil && result.RowsAffected() != 1 {
			return errors.New("an answer runner exit has no matching invocation")
		}
		return err
	})
}

func (s *Store) AdmitAnswerCallback(ctx context.Context, question string, attempt int, keyed bool) (int64, error) {
	var id int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `insert into answer_callback_admissions(question_id,attempt,keyed)
			select id,$2,$3 from answer_questions where id=$1 and state='appended' and writer_terminal_subject is null for update
			returning id`, question, attempt, keyed).Scan(&id)
	})
	return id, err
}

func (s *Store) AcknowledgeAnswerCallback(ctx context.Context, admission int64) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `update answer_callback_admissions set acknowledged=true where id=$1`, admission)
		if err == nil && result.RowsAffected() != 1 {
			return errors.New("an answer callback acknowledgement has no matching admission")
		}
		return err
	})
}

func (s *Store) ReadAnswerWriterEvidence(ctx context.Context, question string) (AnswerWriterEvidence, error) {
	return ReadOnly(ctx, s.pool, "read answer writer evidence", func(ctx context.Context, tx pgx.Tx) (AnswerWriterEvidence, error) {
		var evidence AnswerWriterEvidence
		var sealed bool
		err := tx.QueryRow(ctx, `select q.session, q.writer_terminal_subject is not null,
				(select count(*) from answer_invocation_evidence where question_id=q.id),
				(select count(exit_receipt) from answer_invocation_evidence where question_id=q.id),
				(select count(*) from answer_callback_admissions where question_id=q.id),
				(select count(*) from answer_callback_admissions where question_id=q.id and acknowledged)
			from answer_questions q where q.id=$1`, question).Scan(&evidence.Session, &sealed,
			&evidence.Invocations, &evidence.ConfirmedExits, &evidence.CallbackAdmissions, &evidence.CallbackAcknowledgements)
		if err != nil {
			return AnswerWriterEvidence{}, err
		}
		evidence.ExitedWithoutRequest = sealed && evidence.Invocations > 0 && evidence.Invocations == evidence.ConfirmedExits &&
			evidence.CallbackAdmissions == 0
		return evidence, nil
	})
}

var ErrAnswerTerminalUnavailable = errors.New("the recorded question cannot establish a terminal writer without a callback")

// SealAnswerWithoutCallback commits the fence before returning terminal evidence. Admission
// takes the same question row lock. The receipt check uses a fresh statement after that lock.
func (s *Store) SealAnswerWithoutCallback(ctx context.Context, question, subject string, check func(AnswerQuestion) error) error {
	if question == "" || subject == "" || check == nil || pg.CommitScoped(ctx) {
		return ErrAnswerTerminalUnavailable
	}
	return TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		q := AnswerQuestion{ID: question}
		var enrolled bool
		var previous *string
		err := tx.QueryRow(ctx, `select project,identity,session,token,handoff,state,writer_evidence_enrolled,writer_terminal_subject
			from answer_questions where id=$1 for update`, question).
			Scan(&q.Project, &q.Identity, &q.Session, &q.Token, &q.Handoff, &q.State, &enrolled, &previous)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAnswerTerminalUnavailable
		}
		if err != nil {
			return err
		}
		if !enrolled || q.State != QuestionDropped && q.State != QuestionPassedOn {
			return ErrAnswerTerminalUnavailable
		}
		if err := check(q); err != nil {
			return err
		}
		if previous != nil {
			if *previous != subject {
				return ErrAnswerTerminalUnavailable
			}
			return nil
		}
		var complete bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from answer_invocation_evidence where question_id=$1)
			and not exists(select 1 from answer_invocation_evidence where question_id=$1 and exit_receipt is null)
			and not exists(select 1 from answer_callback_admissions where question_id=$1)`, question).Scan(&complete); err != nil {
			return err
		}
		if !complete {
			return ErrAnswerTerminalUnavailable
		}
		_, err = tx.Exec(ctx, `update answer_questions set writer_terminal_subject=$2 where id=$1`, question, subject)
		return err
	})
}

func (s *Store) CheckAnswerTerminalSeal(ctx context.Context, question, subject string) error {
	sealed, err := ReadOnly(ctx, s.pool, "check the terminal answer seal", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var present bool
		err := tx.QueryRow(ctx, `select exists(select 1 from answer_questions
			where id=$1 and writer_terminal_subject=$2)`, question, subject).Scan(&present)
		return present, err
	})
	if err == nil && !sealed {
		return ErrAnswerTerminalUnavailable
	}
	return err
}
