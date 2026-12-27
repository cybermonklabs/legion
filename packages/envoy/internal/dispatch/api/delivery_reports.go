package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// ListenerAccounts assigns each verified issuer and subject pair to the machine whose Envoy listener
// it is. The report route admits a listed pair alone, also while the list is empty. Unlike an entry
// of the other service-account lists, one here restricts no other token on any route.
type ListenerAccounts map[ServiceSubject]string

var deliveryReportRoutes = []string{http.MethodPost + " " + listenerwire.DeliveryReportRoute}

var (
	deliveryReporterRefusal = apicode.Refusal{Condition: apicode.CallerIsNoListener, Code: apicode.ServiceCallerRequired}
	reportedSessionRefusal  = apicode.Refusal{Condition: apicode.ReportedSessionElsewhere, Code: apicode.NotAuthor}
	deliveryReportRefusal   = apicode.Refusal{Condition: apicode.DeliveryReportInvalid, Code: apicode.InvalidBody}
)

func (s *server) createDeliveryReport(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	subject, proven := provenServiceSubject(caller)
	machine := s.deps.ListenerAccounts[subject]
	if !proven || machine == "" {
		writeError(w, r, apicode.ServiceCallerRequired,
			"only a verified service-account token that an entry of DISPATCH_LISTENER_ACCOUNTS names reports a delivery")
		return
	}
	var report listenerwire.DeliveryReport
	if err := decodeJSON(r, &report); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if invalid := invalidDeliveryReport(report); invalid != "" {
		writeError(w, r, apicode.InvalidBody, invalid)
		return
	}
	if err := s.requireReportedSession(r.Context(), machine, report); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	recorded, err := s.recordDeliveryReport(r.Context(), report)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, listenerwire.DeliveryReportResponse{Recorded: recorded})
}

func invalidDeliveryReport(report listenerwire.DeliveryReport) string {
	if report.Reason != listenerwire.ReportBtwShownAsComment && !listenerwire.IsWithheldReason(report.Reason) {
		return fmt.Sprintf("reason %q is not one under which a listener reports a delivery", report.Reason)
	}
	if report.SessionID == "" || report.EventID == "" {
		return "a delivery report names the session_id the frame was for and the event_id it is stored under"
	}
	if id, err := uuid.Parse(report.Post.ID); err != nil || id.String() != report.Post.ID ||
		(report.Post.Kind != listenerwire.DispatchPostComment && report.Post.Kind != listenerwire.DispatchPostMessage) {
		return "post must name a comment or a message by its id, a lowercase UUID"
	}
	if _, err := model.ParseRoute(report.Target); err != nil {
		return "target: " + err.Error()
	}
	if report.Attempt < 1 || !fitsIntegerColumn(report.Attempt) || !validDelivery(report.Mode) {
		return "attempt must be a delivery attempt's number, and mode one of btw, aside, steer"
	}
	return ""
}

func (s *server) requireReportedSession(ctx context.Context, machine string, report listenerwire.DeliveryReport) error {
	if s.deps.Envoy == nil {
		return errorf(apicode.EnvoyUnavailable, "%s", listenerNotConfiguredText)
	}
	session, err := s.deps.Envoy.Session(ctx, report.SessionID)
	if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
		return errorf(apicode.EnvoyUnavailable,
			"the Envoy listener did not say which machine session %s is registered on: %s", report.SessionID, err.Error())
	}
	if err != nil || session.MachineID != machine {
		return errorf(apicode.NotAuthor, "session %s is not registered on the machine of the reporting listener", report.SessionID)
	}
	named, toSession := strings.CutPrefix(report.Target, "session:")
	if !toSession || named == report.SessionID {
		return nil
	}
	successors, err := s.deps.Envoy.Successors(ctx, named)
	if errors.Is(err, dispatchenvoy.ErrUnavailable) || (err == nil && successors.ReadPending) {
		return errorf(apicode.EnvoyUnavailable, "the Envoy listener did not say which sessions replaced %s", named)
	}
	if err != nil || successors.Principal == "" || !slices.Contains(successors.Successors, report.SessionID) {
		return errorf(apicode.NotAuthor, "session %s did not replace %s, which the attempt names", report.SessionID, named)
	}
	return nil
}

type reportedPost struct {
	comment *model.Comment
	message *model.Message
}

func (s *server) loadReportedPost(ctx context.Context, post listenerwire.DispatchPost) (reportedPost, error) {
	var loaded reportedPost
	var err error
	if post.Kind == listenerwire.DispatchPostMessage {
		var message model.Message
		message, err = s.loadMessage(ctx, s.deps.Store.Pool, "", post.ID)
		loaded.message = &message
	} else {
		var comment model.Comment
		comment, err = s.loadComment(ctx, s.deps.Store.Pool, post.ID)
		loaded.comment = &comment
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return reportedPost{}, errorf(apicode.DeliveryNotFound, "no %s %s holds a delivery attempt", post.Kind, post.ID)
	}
	return loaded, err
}

func (p reportedPost) owner() (event model.Event, owned bool) {
	if p.message != nil {
		return messageEvent(*p.message, "message.delivery", p.message.Author, nil), p.message.IssueKey != nil
	}
	return commentDeliveryReceipt(*p.comment, p.comment.Author, model.CommentDelivery{}),
		p.comment.IssueKey != nil || p.comment.ArtifactID != nil
}

func (s *server) recordDeliveryReport(ctx context.Context, report listenerwire.DeliveryReport) (int, error) {
	post, err := s.loadReportedPost(ctx, report.Post)
	if err != nil {
		return 0, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if owner, owned := post.owner(); owned {
		if err := s.deps.Events.LockOwners(ctx, tx, owner); err != nil {
			return 0, err
		}
	}
	_, schema, err := s.enterAttemptWrite(ctx, tx)
	if err != nil {
		return 0, err
	}
	frame := store.DeliveryFrameReport{ShownAsComment: report.Reason == listenerwire.ReportBtwShownAsComment}
	if !frame.ShownAsComment {
		frame.WithheldReason = report.Reason
	}
	recorded, err := store.RecordDeliveryFrameReport(ctx, tx, report.Post.ID, report.EventID, frame)
	if err != nil {
		return 0, err
	}
	if err := schema.lockAttemptRows(ctx, tx, `d.comment_id = $1 and d.target = $2`, report.Post.ID, report.Target); err != nil {
		return 0, err
	}
	side := schema.reportedSide(report.Post.Kind)
	if err := side.lock(ctx, tx, report); err != nil {
		return 0, err
	}
	var changed int
	var receipts []model.Event
	if frame.ShownAsComment {
		changed, err = recordShownAsComment(ctx, tx, schema, report)
	} else {
		report.Reason = recorded.WithheldReason
		changed, receipts, err = s.recordWithheld(ctx, tx, side, post, report)
	}
	if err != nil {
		return 0, err
	}
	for index, receipt := range receipts {
		if receipts[index], err = s.appendEvent(ctx, tx, receipt); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	for _, receipt := range receipts {
		s.publish(ctx, receipt)
	}
	return changed, nil
}

type reportedSide struct {
	witness        model.AttemptWitness
	table, post    string
	target, number func(row string) string
	sameKey        func(row string) string
	unanswered     string
}

const unansweredAttemptSQL = `d.reply_id is null and not (d.state = 'failed' and d.envelope_id is not null)`

func (schema sendSchema) reportedSide(kind string) reportedSide {
	keyless := `true`
	if schema.keyForm {
		keyless = `exists (select 1 from comments formless where formless.id = $1 and formless.send_key_form is null)`
	}
	if kind == listenerwire.DispatchPostComment {
		return reportedSide{
			witness: schema.witness, table: "comment_deliveries", post: "comment_id",
			target:     func(row string) string { return row + ".target" },
			number:     func(row string) string { return row + ".retry_number" },
			sameKey:    func(row string) string { return "(" + row + ".delivery = $4 or " + keyless + ")" },
			unanswered: unansweredAttemptSQL + ` and d.error_session_id is null`,
		}
	}
	side := reportedSide{
		witness: schema.witness, table: "message_deliveries", post: "message_id",
		target:     func(row string) string { return model.MessageAttemptTargetSQL(schema.witness, row) },
		number:     func(string) string { return "null::bigint" },
		sameKey:    func(row string) string { return row + ".delivery = $4" },
		unanswered: unansweredAttemptSQL,
	}
	if schema.witness {
		side.unanswered += ` and not exists (
			select 1 from comment_deliveries errored
			where errored.comment_id = d.message_id and errored.post_attempt = d.attempt and errored.error_session_id is not null)`
	}
	return side
}

func (side reportedSide) attemptsOf(row string) string {
	return row + `.` + side.post + ` = $1 and ` + side.target(row) + ` = $2`
}

func (side reportedSide) lock(ctx context.Context, tx pgx.Tx, report listenerwire.DeliveryReport) error {
	if err := store.ExecLockWait(ctx, tx, `
		select 1 from `+side.table+` d where `+side.attemptsOf("d")+` order by d.attempt for update of d
	`, report.Post.ID, report.Target); err != nil {
		return err
	}
	var held bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from `+side.table+` d where `+side.attemptsOf("d")+` and d.attempt = $3)
	`, report.Post.ID, report.Target, report.Attempt).Scan(&held); err != nil {
		return fmt.Errorf("read the attempt that a listener reports: %w", err)
	}
	if !held {
		return errorf(apicode.DeliveryNotFound, "%s %s has no delivery attempt %d at %s",
			report.Post.Kind, report.Post.ID, report.Attempt, report.Target)
	}
	return nil
}

func (side reportedSide) restsOnFrame() string {
	return `(` + side.attemptsOf("d") + ` and ` + side.sameKey("d") + `
		and (d.envelope_id is null or d.envelope_id = $5)
		and (d.attempt = $3 or d.envelope_id = $5 or (d.duplicate
			and ` + side.number("d") + ` is not distinct from (
				select ` + side.number("reported") + ` from ` + side.table + ` reported
				where ` + side.attemptsOf("reported") + ` and reported.attempt = $3)
			and not exists (
				select 1 from ` + side.table + ` other
				where ` + side.attemptsOf("other") + ` and ` + side.sameKey("other") + `
				  and ` + side.number("other") + ` is not distinct from ` + side.number("d") + `
				  and other.envelope_id is not null and other.envelope_id <> $5
				  and other.attempt < greatest(d.attempt, $3)
				  and (d.attempt < $3 or other.attempt > $3)))))`
}

func (side reportedSide) withheldSQL(cleared, returning string) string {
	return `
		update ` + side.table + ` d set state = 'failed', error = $6, envelope_id = null` + cleared + `
		where ` + side.restsOnFrame() + ` and ` + side.unanswered + `
		  and (d.state, d.error) is distinct from ('failed', $6::text)
		returning ` + returning
}

func recordShownAsComment(ctx context.Context, tx pgx.Tx, schema sendSchema, report listenerwire.DeliveryReport) (int, error) {
	if report.Post.Kind == listenerwire.DispatchPostMessage {
		address, paired, err := messageAttemptComment(ctx, tx, schema, report.Post.ID, report.Attempt)
		if err != nil || !paired {
			return 0, err
		}
		report.Target, report.Attempt = address.target, address.attempt
	}
	side := schema.reportedSide(listenerwire.DispatchPostComment)
	if report.Post.Kind == listenerwire.DispatchPostMessage {
		if err := side.lock(ctx, tx, report); err != nil {
			return 0, err
		}
	}
	tag, err := tx.Exec(ctx, `
		update comment_deliveries d set shown_as_comment = true
		where `+side.restsOnFrame()+` and `+side.unanswered+` and d.shown_as_comment is not true
	`, report.Post.ID, report.Target, report.Attempt, report.Mode, report.EventID)
	if err != nil {
		return 0, fmt.Errorf("store that a send of comment %s was shown as an ordinary comment: %w", report.Post.ID, err)
	}
	return int(tag.RowsAffected()), nil
}

func (s *server) recordWithheld(
	ctx context.Context, tx pgx.Tx, side reportedSide, post reportedPost, report listenerwire.DeliveryReport,
) (changed int, receipts []model.Event, err error) {
	if post.message != nil {
		return withholdMessage(ctx, tx, side, *post.message, report)
	}
	return s.withholdComment(ctx, tx, side, *post.comment, report)
}

func withheldArgs(report listenerwire.DeliveryReport) []any {
	return []any{report.Post.ID, report.Target, report.Attempt, report.Mode, report.EventID, report.Reason}
}

func withholdMessage(
	ctx context.Context, tx pgx.Tx, side reportedSide, message model.Message, report listenerwire.DeliveryReport,
) (changed int, receipts []model.Event, err error) {
	rows, err := tx.Query(ctx, side.withheldSQL("", messageDeliveryColumns), withheldArgs(report)...)
	if err != nil {
		return 0, nil, err
	}
	withheld, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.MessageDelivery, error) {
		return scanMessageDelivery(row)
	})
	if err != nil {
		return 0, nil, fmt.Errorf("record a withheld send of message %s: %w", message.ID, err)
	}
	numbers := make([]int, len(withheld))
	for index, attempt := range withheld {
		numbers[index] = attempt.Attempt
		receipt, err := withheldMessageReceipt(ctx, tx, message, attempt, report.Target)
		if err != nil {
			return 0, nil, err
		}
		receipts = append(receipts, receipt)
	}
	if side.witness && len(numbers) > 0 {
		if _, err := tx.Exec(ctx, `
			update comment_deliveries set kept_sequence = null
			where comment_id = $1 and post_attempt = any($2) and kept_sequence is not null
		`, message.ID, numbers); err != nil {
			return 0, nil, fmt.Errorf("take back the kept copy of a withheld send of message %s: %w", message.ID, err)
		}
	}
	return len(withheld), receipts, nil
}

func withheldMessageReceipt(
	ctx context.Context, tx pgx.Tx, message model.Message, attempt model.MessageDelivery, target string,
) (model.Event, error) {
	requester := message.Author
	if attempt.RequestedBy != nil {
		requester = *attempt.RequestedBy
	}
	titles, err := delivery.ResolveSessionTitles(ctx, tx, []string{attempt.SessionID})
	if err != nil {
		return model.Event{}, fmt.Errorf("read the title of the session that a send was withheld from: %w", err)
	}
	return messageDeliveryReceipt(message, requester, attempt, target, titles[attempt.SessionID]), nil
}

func (s *server) withholdComment(
	ctx context.Context, tx pgx.Tx, side reportedSide, comment model.Comment, report listenerwire.DeliveryReport,
) (changed int, receipts []model.Event, err error) {
	type withheldMention struct {
		attempt     model.CommentDelivery
		requestedBy *model.Actor
		asMessage   bool
	}
	asMessage := `false`
	if side.witness {
		asMessage = `(` + model.MessageIntentNamesCommentAttemptSQL(side.witness, "d") + ` or not exists (
			select 1 from comments owned where owned.id = d.comment_id and (owned.issue_key is not null or owned.artifact_id is not null)))`
	}
	rows, err := tx.Query(ctx, side.withheldSQL(`, kept_sequence = null`,
		inboxsql.CommentDeliveryColumns+`, requested_by, `+asMessage), withheldArgs(report)...)
	if err != nil {
		return 0, nil, err
	}
	withheld, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (withheldMention, error) {
		var mention withheldMention
		var err error
		mention.attempt, err = scanCommentDelivery(row, &mention.requestedBy, &mention.asMessage)
		return mention, err
	})
	if err != nil {
		return 0, nil, fmt.Errorf("record a withheld send of comment %s: %w", comment.ID, err)
	}
	for _, mention := range withheld {
		if mention.asMessage {
			receipt, found, err := s.pairedMessageReceipt(ctx, tx, mention.attempt)
			if err != nil {
				return 0, nil, err
			}
			if found {
				receipts = append(receipts, receipt)
			}
			continue
		}
		requester := comment.Author
		if mention.requestedBy != nil {
			requester = *mention.requestedBy
		}
		receipts = append(receipts, commentDeliveryReceipt(comment, requester, mention.attempt))
	}
	return len(withheld), receipts, nil
}

func (s *server) pairedMessageReceipt(
	ctx context.Context, tx pgx.Tx, attempt model.CommentDelivery,
) (receipt model.Event, found bool, err error) {
	number, err := store.LegacyAttempt(ctx, tx, attempt.CommentID, attempt.Target, attempt.Attempt)
	var paired model.MessageDelivery
	var message model.Message
	if err == nil {
		paired, err = loadMessageDeliveryAttempt(ctx, tx, attempt.CommentID, number)
	}
	if err == nil {
		message, err = s.loadMessage(ctx, tx, "", attempt.CommentID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Event{}, false, nil
	}
	if err != nil {
		return model.Event{}, false, fmt.Errorf("read the message attempt that attempt %d of comment %s is: %w", attempt.Attempt, attempt.CommentID, err)
	}
	receipt, err = withheldMessageReceipt(ctx, tx, message, paired, attempt.Target)
	return receipt, err == nil, err
}
