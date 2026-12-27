package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sendSchema struct {
	witness model.AttemptWitness
	keyForm bool
}

func (s *server) enterAttemptWrite(ctx context.Context, tx pgx.Tx, allocate ...string) (active bool, schema sendSchema, err error) {
	if active, err = store.EnterPostAttemptWrite(ctx, tx, allocate); err != nil {
		return false, sendSchema{}, err
	}
	schema, err = s.readSendSchema(ctx, tx)
	return active, schema, err
}

func (s *server) readSendSchema(ctx context.Context, q queryer) (schema sendSchema, err error) {
	witness, err := s.deps.Store.HasColumn(ctx, q, "message_deliveries", "comment_target")
	if err != nil {
		return sendSchema{}, err
	}
	schema.witness = model.AttemptWitness(witness)
	schema.keyForm, err = s.deps.Store.HasColumn(ctx, q, "comments", "send_key_form")
	return schema, err
}

func (schema sendSchema) answeringSession(session, post, target string) string {
	if !schema.keyForm {
		return session
	}
	return `coalesce(nullif(` + session + `, ''), case when starts_with(` + target + `, 'session:') and exists (
		select 1 from comments formed where formed.id = ` + post + ` and formed.send_key_form is not null
	) then substr(` + target + `, 9) end, ` + session + `)`
}

func answeringSessionOf(form, target, session string) string {
	if session != "" || form == "" {
		return session
	}
	named, _ := strings.CutPrefix(target, "session:")
	if named == target {
		return ""
	}
	return named
}

func (schema sendSchema) form(ctx context.Context, q queryer, commentID string) (string, error) {
	if !schema.keyForm {
		return "", nil
	}
	var form string
	err := q.QueryRow(ctx, `select coalesce(send_key_form, '') from comments where id = $1`, commentID).Scan(&form)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return form, err
}

func (schema sendSchema) newerModeStands(row string) string {
	if !schema.keyForm {
		return `false`
	}
	return `(exists (select 1 from comments formed where formed.id = ` + row + `.comment_id and formed.send_key_form is not null)
		and exists (select 1 from comment_deliveries newer
			where newer.comment_id = ` + row + `.comment_id and newer.target = ` + row + `.target
			  and newer.attempt > ` + row + `.attempt and newer.state <> 'failed' and newer.delivery <> ` + row + `.delivery))`
}

type commentAddress struct {
	target  string
	attempt int
}

func messageAttemptComment(ctx context.Context, tx pgx.Tx, schema sendSchema, messageID string, attempt int) (address commentAddress, found bool, err error) {
	if !schema.witness {
		return commentAddress{}, false, nil
	}
	address.target, address.attempt, err = store.CommentAttempt(ctx, tx, messageID, attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return commentAddress{}, false, nil
	}
	return address, err == nil, err
}

func firstTargetEvent(ctx context.Context, q queryer, schema sendSchema, post, target string) (*int64, int64, error) {
	var id, seq int64
	err := q.QueryRow(ctx, `
		select id, seq from events where id = `+model.FirstTargetEventSQL(schema.witness, "$1::uuid", "$2"),
		post, target).Scan(&id, &seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read the event that gave %s its first attempt at %s: %w", post, target, err)
	}
	return &id, seq, nil
}

type commentSend struct {
	facts          model.CommentSendFacts
	messageAttempt int
	body           string
	editedAt       *time.Time
	firstTry       bool
	unnumbers      bool
}

func (c commentSend) marked() (contracts.DispatchCommentDelivery, bool, error) {
	delivery, err := c.facts.Members()
	return delivery, delivery.EventKey != "", err
}

func readCommentSend(ctx context.Context, q queryer, schema sendSchema, commentID, target string, attempt int) (commentSend, error) {
	var send commentSend
	err := q.QueryRow(ctx, `
		select `+model.CommentSendFactsSQL(schema.witness, schema.keyForm, "d")+`, c.body, c.edited_at
		from comment_deliveries d join comments c on c.id = d.comment_id
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, commentID, target, attempt).Scan(append(send.facts.Fields(), &send.body, &send.editedAt)...)
	return send, err
}

func (c commentSend) lockRows(ctx context.Context, tx pgx.Tx) error {
	if c.messageAttempt == 0 {
		return nil
	}
	if err := lockMessageAttemptTx(ctx, tx, c.facts.CommentID, c.messageAttempt); err != nil {
		return err
	}
	return lockCommentAttemptTx(ctx, tx, c.facts.CommentID, c.facts.Target, c.facts.Attempt)
}

func (c *commentSend) storeFirstTry(ctx context.Context, tx pgx.Tx) error {
	if c.facts.TextVersionSet {
		return nil
	}
	if _, marked, err := c.marked(); err != nil || !marked {
		return err
	}
	if c.facts.PersonRetry && c.facts.RetryNumber == nil {
		number, err := retryNumberFrom(ctx, tx, c.facts)
		if err != nil {
			return err
		}
		c.facts.RetryNumber, c.unnumbers = number, number != nil
	}
	if _, err := tx.Exec(ctx, `
		update comment_deliveries set text_version_set = true, text_version = $4, retry_number = $5
		where comment_id = $1 and target = $2 and attempt = $3
	`, c.facts.CommentID, c.facts.Target, c.facts.Attempt, c.facts.TextVersion, c.facts.RetryNumber); err != nil {
		return fmt.Errorf("store the text version of comment %s's attempt %d at %s: %w", c.facts.CommentID, c.facts.Attempt, c.facts.Target, err)
	}
	c.facts.TextVersionSet, c.firstTry = true, true
	return nil
}

func (s *server) inAttemptWrite(ctx context.Context, write func(pgx.Tx) error) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
		return err
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *server) inSendWrite(ctx context.Context, send commentSend, write func(pgx.Tx) error) error {
	return s.inAttemptWrite(ctx, func(tx pgx.Tx) error {
		if err := send.lockRows(ctx, tx); err != nil {
			return err
		}
		return write(tx)
	})
}

func (s *server) recordFirstTry(ctx context.Context, schema sendSchema, claimed commentSend) (commentSend, error) {
	send := claimed
	err := s.inSendWrite(ctx, claimed, func(tx pgx.Tx) error {
		var err error
		if send, err = readCommentSend(ctx, tx, schema, claimed.facts.CommentID, claimed.facts.Target, claimed.facts.Attempt); err != nil {
			return err
		}
		send.messageAttempt = claimed.messageAttempt
		return send.storeFirstTry(ctx, tx)
	})
	return send, err
}

func (s *server) undoFirstTry(ctx context.Context, intentID string, send commentSend) error {
	if !send.firstTry {
		return nil
	}
	if err := s.inSendWrite(ctx, send, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			update comment_deliveries
			set text_version_set = null, text_version = null, retry_number = case when $5 then null else retry_number end
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$4"),
			send.facts.CommentID, send.facts.Target, send.facts.Attempt, intentID, send.unnumbers)
		return err
	}); err != nil {
		return fmt.Errorf("take back the text version of a send its turn stopped: %w", err)
	}
	return nil
}

const unknownResultRecordBound = 5 * time.Second

func (s *server) recordUnknownSendResult(ctx context.Context, send commentSend) error {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), unknownResultRecordBound)
	defer cancel()
	if err := s.inSendWrite(ctx, send, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			update comment_deliveries set unknown_result = true where comment_id = $1 and target = $2 and attempt = $3
		`, send.facts.CommentID, send.facts.Target, send.facts.Attempt)
		return err
	}); err != nil {
		return fmt.Errorf("store that a send of comment %s to %s has no known result: %w", send.facts.CommentID, send.facts.Target, err)
	}
	return nil
}

func (s *server) numberedSend(
	ctx context.Context, intentID string, comment model.Comment, sending *commentSend, d resolvedDelivery, outcome sendOutcome,
) (*resolvedDelivery, error) {
	if !sending.holdsOlderText(outcome) {
		return nil, nil
	}
	numbered := *sending
	numbered.facts.RetryNumber = new(sending.facts.Attempt)
	var held bool
	if err := s.inSendWrite(ctx, numbered, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			update comment_deliveries set retry_number = $5
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$4"),
			numbered.facts.CommentID, numbered.facts.Target, numbered.facts.Attempt, intentID, numbered.facts.RetryNumber)
		held = err == nil && tag.RowsAffected() == 1
		return err
	}); err != nil {
		return nil, fmt.Errorf("number the Retry of comment %s at %s: %w", numbered.facts.CommentID, numbered.facts.Target, err)
	}
	if !held {
		return nil, nil
	}
	frame, err := s.commentSendFrame(ctx, s.deps.Store.Pool, comment, numbered)
	if err != nil {
		return nil, err
	}
	*sending, d.frame = numbered, frame
	return &d, nil
}

func markPersonRetry(
	ctx context.Context, tx pgx.Tx, commentID string, address commentAddress, takenOver bool, session *string,
) error {
	if _, err := tx.Exec(ctx, `
		update comment_deliveries
		set person_retry = true, text_version_set = null, retry_number = case when $4 then null else retry_number end,
		    session_id = coalesce(session_id, $5)
		where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, address.target, address.attempt, takenOver, session); err != nil {
		return fmt.Errorf("store that a Retry took attempt %d of comment %s at %s: %w", address.attempt, commentID, address.target, err)
	}
	return nil
}

func recordErrorSession(ctx context.Context, tx pgx.Tx, commentID string, address commentAddress, session *string) error {
	if _, err := tx.Exec(ctx, `
		update comment_deliveries set error_session_id = $4
		where comment_id = $1 and target = $2 and attempt = $3 and error_session_id is distinct from $4
	`, commentID, address.target, address.attempt, session); err != nil {
		return fmt.Errorf("store who answered attempt %d of comment %s at %s with an error: %w", address.attempt, commentID, address.target, err)
	}
	return nil
}

const failNamedIntentsSQL = `
	update delivery_intents i
	set state = 'failed', last_error = $1, settled_at = now(), next_attempt_at = null
	from `

func retargetIntents(ctx context.Context, tx pgx.Tx, schema sendSchema, commentID string, address commentAddress, mode, key string) error {
	if _, err := tx.Exec(ctx, `
		update delivery_intents i set delivery = $4, dedupe_id = $5
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3 and i.state = 'pending'
		  and `+model.IntentNamesCommentAttemptSQL(schema.witness, "i", "d"),
		commentID, address.target, address.attempt, mode, key); err != nil {
		return fmt.Errorf("give the intents of comment %s's attempt %d at %s the Retry's mode: %w", commentID, address.attempt, address.target, err)
	}
	return nil
}

func retryNumberFrom(ctx context.Context, tx pgx.Tx, facts model.CommentSendFacts) (*int, error) {
	var errored, versioned bool
	var number *int
	var version *time.Time
	err := tx.QueryRow(ctx, `
		select error_session_id is not null, retry_number, coalesce(text_version_set, false), text_version
		from comment_deliveries
		where comment_id = $1 and target = $2 and delivery = $3 and attempt < $4
		order by attempt desc
		limit 1
	`, facts.CommentID, facts.Target, facts.Mode, facts.Attempt).Scan(&errored, &number, &versioned, &version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the send before attempt %d of comment %s at %s: %w", facts.Attempt, facts.CommentID, facts.Target, err)
	case errored, number != nil && versioned && textIsOlder(version, facts.TextVersion):
		return &facts.Attempt, nil
	}
	return number, nil
}

func textIsOlder(held, stored *time.Time) bool {
	return stored != nil && (held == nil || held.Before(*stored))
}

func (c commentSend) holdsOlderText(outcome sendOutcome) bool {
	if !c.facts.PersonRetry || c.facts.RetryNumber != nil || outcome.heldEventID == "" {
		return false
	}
	held, err := model.CommentDeliveryEventVersion(outcome.heldEventID)
	return err == nil && textIsOlder(held, c.facts.TextVersion)
}

func (s *server) commentSendFrame(ctx context.Context, q queryer, comment model.Comment, send commentSend) ([]byte, error) {
	event, err := s.commentFrameEvent(ctx, q, comment)
	if err != nil {
		return nil, err
	}
	delivery, err := send.facts.Members()
	if err != nil {
		return nil, err
	}
	comment.Body, comment.EditedAt = send.body, timestampPtr(send.editedAt)
	return model.CommentDeliveryFrame(mentionFrameEvent(event, comment), delivery)
}

const answeredSideQuestion = `
	select exists (
		select 1 from comment_deliveries answered
		join comments reply on reply.id = answered.reply_id
		join comments asked on asked.id = answered.comment_id
		where answered.comment_id = $1 and answered.target = $2 and answered.attempt < $3 and answered.delivery = 'btw'
		  and answered.session_id = $4 and reply.created_at > now() - interval '72 hours'
		  and (asked.edited_at is null
		       or (answered.text_version_set and asked.edited_at <= coalesce(answered.text_version, '-infinity')))
	)`

func (c commentSend) answeredBy(ctx context.Context, q queryer, session string) (bool, error) {
	if !c.facts.PersonRetry || c.facts.Mode != "btw" || session == "" {
		return false, nil
	}
	if _, marked, err := c.marked(); err != nil || !marked {
		return false, err
	}
	var answered bool
	if err := q.QueryRow(ctx, answeredSideQuestion, c.facts.CommentID, c.facts.Target, c.facts.Attempt, session).Scan(&answered); err != nil {
		return false, fmt.Errorf("read whether %s answered comment %s: %w", session, c.facts.CommentID, err)
	}
	return answered, nil
}
