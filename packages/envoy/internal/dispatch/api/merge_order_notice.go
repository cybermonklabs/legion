package api

// merge_order_notice.go sends the one notice an abnormal merge wait gets
// (dispatch://INFRA-6597, "Receipt reads and one architect notice"). The merge window's posting
// transaction reserves each notice as a merge_order_attention row with a message id of its own
// (delivery.RecordIssueMergeReceipts); this sweep stores each due row once, under that id, to the
// first destination that exists:
//
//  1. the closest daemon-proven architect (issue_role_holders, role architect, daemon_proven) of
//     the dependent or of the nearest issue above it in the dependent's own project that has one
//     (mergeOrderNoticeSession), as a targeted message to that session;
//  2. else the session that holds the dependent's claim, the same way;
//  3. else the person the dependent's asks wait on (its assignee, else its project's default
//     assignee, askedOfPersonExpression), as an open ask on the dependent: a message can target
//     only a role or a session, and an ask is what puts a question in a person's Inbox.
//
// It decides nothing about the merge: the window's check is the one thing that holds it, and this
// notice wakes no merger. Exactly once means one stored message or ask under the reserved id: a
// pass that finds one already there - stored by a process that died before it marked the row, or
// by another process's pass that won the dependent's owner lock - completes the row and stores
// nothing more. A notice on a dependent that has closed is moot, since that issue merges nothing
// more: the pass ends its row with why and stores nothing (mergeOrderNoticeMoot).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// mergeOrderNoticeActor writes every merge order notice: Dispatch's own sweep, which no person or
// session asked for.
var mergeOrderNoticeActor = model.Actor{Kind: "system", ID: "merge-order-notice"}

// mergeOrderNoticeBatch bounds the due rows one pass takes, by fewest tries and then oldest; a pass
// that fills it leaves the rest to the next.
const mergeOrderNoticeBatch = 100

// mergeOrderAttention is one row of merge_order_attention as the sweep reads it.
type mergeOrderAttention struct {
	Dependent, Predecessor string
	RelationCreatedAt      time.Time
	Reason, Detail         string
	MessageID              string
}

// mergeOrderNoticeRecipient is the destination a notice was stored for, as the row records it:
// {"kind": "session", "id": <session>} for a targeted message, {"kind": "user", "id": <login>}
// for an ask.
type mergeOrderNoticeRecipient struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// runMergeOrderAttention is one pass of the sweep (Background.RunMergeOrderAttention): each due
// row, by fewest tries and then oldest, is stored once as a notice (noticeMergeOrder) and its row
// marked, or, where the notice is moot, ended with why. A row that no destination took counts its
// try and keeps the reason, and stays due for the next pass, behind every row tried fewer times,
// so rows that keep failing never keep a newer one out of a pass. The mark is taken only by a row
// still due, so two passes at once count one try and one outcome.
func (s *server) runMergeOrderAttention(ctx context.Context) error {
	due, err := dueMergeOrderAttention(ctx, s.deps.Store.Pool)
	if err != nil {
		return err
	}
	for _, row := range due {
		recipient, moot, noticeErr := s.noticeMergeOrder(ctx, row)
		if noticeErr != nil {
			if _, err := s.deps.Store.Pool.Exec(ctx, `
				update merge_order_attention set attempts = attempts + 1, last_error = $2
				where message_id = $1::uuid and delivered_at is null and ended_at is null
			`, row.MessageID, noticeErr.Error()); err != nil {
				return fmt.Errorf("record the failed merge order notice %s: %w", row.MessageID, err)
			}
			continue
		}
		if moot != "" {
			if _, err := s.deps.Store.Pool.Exec(ctx, `
				update merge_order_attention
				set attempts = attempts + 1, ended_at = now(), ended_reason = $2, last_error = null
				where message_id = $1::uuid and delivered_at is null and ended_at is null
			`, row.MessageID, moot); err != nil {
				return fmt.Errorf("end the moot merge order notice %s: %w", row.MessageID, err)
			}
			continue
		}
		recorded, err := json.Marshal(recipient)
		if err != nil {
			return err
		}
		if _, err := s.deps.Store.Pool.Exec(ctx, `
			update merge_order_attention
			set attempts = attempts + 1, delivered_at = now(), recipient = $2, last_error = null
			where message_id = $1::uuid and delivered_at is null and ended_at is null
		`, row.MessageID, recorded); err != nil {
			return fmt.Errorf("mark the merge order notice %s: %w", row.MessageID, err)
		}
	}
	return nil
}

// dueMergeOrderAttention reads the due rows - neither delivered nor ended - by fewest tries and
// then oldest, at most mergeOrderNoticeBatch.
func dueMergeOrderAttention(ctx context.Context, q queryer) ([]mergeOrderAttention, error) {
	rows, err := q.Query(ctx, `
		select dependent, predecessor, relation_created_at, reason, detail, message_id::text
		from merge_order_attention where delivered_at is null and ended_at is null
		order by attempts, created_at, message_id limit $1
	`, mergeOrderNoticeBatch)
	if err != nil {
		return nil, fmt.Errorf("read the due merge order notices: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeOrderAttention, error) {
		var due mergeOrderAttention
		return due, row.Scan(&due.Dependent, &due.Predecessor, &due.RelationCreatedAt, &due.Reason, &due.Detail, &due.MessageID)
	})
}

// noticeMergeOrder stores row's notice under its reserved id and answers where it went, or finds
// the notice already stored there and answers where that one went, or answers why the notice is
// moot and stores nothing. It does not mark the row.
func (s *server) noticeMergeOrder(ctx context.Context, row mergeOrderAttention) (mergeOrderNoticeRecipient, string, error) {
	if recipient, stored, err := s.storedMergeOrderNotice(ctx, row); err != nil || stored {
		return recipient, "", err
	}
	if moot, err := mergeOrderNoticeMoot(ctx, s.deps.Store.Pool, row.Dependent); err != nil || moot != "" {
		return mergeOrderNoticeRecipient{}, moot, err
	}
	session, err := mergeOrderNoticeSession(ctx, s.deps.Store.Pool, row.Dependent)
	if err != nil {
		return mergeOrderNoticeRecipient{}, "", err
	}
	var recipient mergeOrderNoticeRecipient
	if session != "" {
		recipient, err = s.noticeMergeOrderSession(ctx, row, session)
	} else {
		recipient, err = s.noticeMergeOrderPerson(ctx, row)
	}
	return recipient, "", err
}

// mergeOrderNoticeMoot is why a notice on dependent's merge order is moot, or "" while one is
// needed: a closed dependent merges nothing more, so no order of its merge holds anything. A
// notice already stored under the row's id completes its row before this is asked
// (noticeMergeOrder), so a dependent that closed after its notice was stored still counts it.
func mergeOrderNoticeMoot(ctx context.Context, q queryer, dependent string) (string, error) {
	var closed bool
	if err := q.QueryRow(ctx, `select closed_at is not null from issues where key = $1`, dependent).Scan(&closed); err != nil {
		return "", fmt.Errorf("read whether %s, the dependent of a merge order notice, is closed: %w", dependent, err)
	}
	if closed {
		return dependent + " is closed, so it merges nothing more and its merge order needs no notice", nil
	}
	return "", nil
}

// mergeOrderNoticeSession is the session a notice on dependent goes to: the closest architect of
// the dependent or of an issue above it, else the session that holds its claim; "" for neither.
// The architect is the dependent's as owningArchitectSQL decides it: the chain is issueChainSQL's
// from the dependent's own row, which stays in the dependent's project and stops at parentDepthCap
// links, so the architect of an issue of another project is told nothing of the dependent, and a
// holder counts only where a daemon's own token published it (daemon_proven).
func mergeOrderNoticeSession(ctx context.Context, q queryer, dependent string) (string, error) {
	var session string
	err := q.QueryRow(ctx, `
		with recursive `+issueChainSQL(`select key, parent_key, labels, project_key, 0 as depth from issues where key = $1`)+`
		select session from (
			select h.session, c.depth as rank from chain c
			join issue_role_holders h on h.issue_key = c.key and h.role = 'architect' and h.daemon_proven
			union all
			select i.claimed_by->>'id', `+parentDepthCapSQL+` + 1 from issues i
			where i.key = $1 and i.claimed_by->>'kind' = 'session'
		) destinations
		order by rank, session limit 1
	`, dependent).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the session a merge order notice on %s goes to: %w", dependent, err)
	}
	return session, nil
}

// noticeMergeOrderSession stores row's notice as a message on the dependent targeted at session,
// sent in the Aside mode through the stored-message writer, which stores the message and its
// first pending delivery together and sends it after its commit; the delivery sweep owns any
// retry.
func (s *server) noticeMergeOrderSession(ctx context.Context, row mergeOrderAttention, session string) (mergeOrderNoticeRecipient, error) {
	target, mode := "session:"+session, "aside"
	input := createMessageInput{Body: mergeOrderNoticeMessage(row), Target: &target, Delivery: &mode}
	delivery, err := validateCreateMessage(&input)
	if err != nil {
		return mergeOrderNoticeRecipient{}, err
	}
	dependent := row.Dependent
	if _, _, err := s.createStoredMessage(ctx, row.MessageID, &dependent, input, delivery, false, mergeOrderNoticeActor); err != nil {
		return s.mergeOrderNoticeRace(ctx, row, err)
	}
	return mergeOrderNoticeRecipient{Kind: "session", ID: session}, nil
}

// noticeMergeOrderPerson stores row's notice as an open ask on the dependent, waiting on the
// person its asks wait on. An ask that would wait on nobody is not opened, and an ask on a
// dependent that closed after the pass read it open is refused: either leaves the row due, and
// the next pass ends the second as moot.
func (s *server) noticeMergeOrderPerson(ctx context.Context, row mergeOrderAttention) (mergeOrderNoticeRecipient, error) {
	ask, _, err := s.storeAsk(ctx, issueOwner(row.Dependent), createAskInput{
		Question: mergeOrderNoticeQuestion(row),
		Options:  mergeOrderNoticeOptions(row),
		Urgency:  "high",
	}, askWrite{actor: mergeOrderNoticeActor, chosenID: row.MessageID, requirePerson: true})
	if err != nil {
		return s.mergeOrderNoticeRace(ctx, row, err)
	}
	return mergeOrderNoticeRecipient{Kind: "user", ID: ask.WaitingOnPerson}, nil
}

// mergeOrderNoticeRace answers a store that failed: where another pass stored the notice under
// the same id first (the insert's unique violation), that notice's destination; otherwise the
// failure, with no destination.
func (s *server) mergeOrderNoticeRace(ctx context.Context, row mergeOrderAttention, failed error) (mergeOrderNoticeRecipient, error) {
	if isUniqueViolation(failed) {
		if recipient, stored, err := s.storedMergeOrderNotice(ctx, row); err != nil || stored {
			return recipient, err
		}
	}
	return mergeOrderNoticeRecipient{}, fmt.Errorf("no destination took the merge order notice on %s: %w", row.Dependent, failed)
}

// storedMergeOrderNotice finds the notice already stored under row's reserved id - a message or
// an ask on the dependent by the sweep's actor - and answers its destination. Anything else under
// that id is refused.
func (s *server) storedMergeOrderNotice(ctx context.Context, row mergeOrderAttention) (mergeOrderNoticeRecipient, bool, error) {
	var kind string
	var issue, target, askedOf *string
	var author []byte
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select 'message', issue_key, author, target, null::text from messages where id = $1::uuid
		union all
		select 'ask', issue_key, author, null::text, asked_of from asks where id = $1::uuid
	`, row.MessageID).Scan(&kind, &issue, &author, &target, &askedOf)
	if errors.Is(err, pgx.ErrNoRows) {
		return mergeOrderNoticeRecipient{}, false, nil
	}
	if err != nil {
		return mergeOrderNoticeRecipient{}, false, fmt.Errorf("read what is stored under the merge order notice %s: %w", row.MessageID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(author, &actor); err != nil {
		return mergeOrderNoticeRecipient{}, false, err
	}
	if issue == nil || *issue != row.Dependent || actor != mergeOrderNoticeActor {
		return mergeOrderNoticeRecipient{}, false, fmt.Errorf("%s %s is not the merge order notice on %s", kind, row.MessageID, row.Dependent)
	}
	if kind == "message" {
		session, ok := strings.CutPrefix(messageTarget(target), "session:")
		if !ok {
			return mergeOrderNoticeRecipient{}, false, fmt.Errorf("the merge order notice %s targets %q, not a session", row.MessageID, messageTarget(target))
		}
		return mergeOrderNoticeRecipient{Kind: "session", ID: session}, true, nil
	}
	person, err := askWaitingOnPerson(ctx, s.deps.Store.Pool, issueOwner(row.Dependent), askedOf)
	if err != nil {
		return mergeOrderNoticeRecipient{}, false, err
	}
	return mergeOrderNoticeRecipient{Kind: "user", ID: person}, true, nil
}

// mergeOrderNoticeWhat says what happened to row's order, naming both issues as links.
func mergeOrderNoticeWhat(row mergeOrderAttention) string {
	dependent, predecessor := "dispatch://"+row.Dependent, "dispatch://"+row.Predecessor
	switch row.Reason {
	case delivery.MergeAttentionClosedUnmerged:
		return fmt.Sprintf("%s, which %s must merge after, was closed without merging, so %s's merge waits for a merge that will not come.", predecessor, dependent, dependent)
	case delivery.MergeAttentionCancelled:
		return fmt.Sprintf("%s, which %s must merge after, was cancelled, so %s's merge waits for a merge that will not come.", predecessor, dependent, dependent)
	case delivery.MergeAttentionParked:
		return fmt.Sprintf("%s, which %s must merge after, is parked, so %s's merge waits until it is taken up again.", predecessor, dependent, dependent)
	case delivery.MergeAttentionUnreadable:
		return fmt.Sprintf("The merge window could not read whether %s has merged, so it gives %s's pull request no new success until it can.", predecessor, dependent)
	case delivery.MergeAttentionCoverageLost:
		return fmt.Sprintf("%s's repository no longer requires the merge window's check, so nothing holds %s's merge until %s has merged.", dependent, dependent, predecessor)
	case delivery.MergeAttentionUnenforceable:
		return fmt.Sprintf("%s and %s share a pull request head, or their orders form a cycle, so one queue entry cannot merge %s first.", dependent, predecessor, predecessor)
	case delivery.MergeAttentionQueuedAlias:
		return fmt.Sprintf("A pull request at %s's head stays queued, so the merge window's check cannot hold %s until %s has merged.", dependent, dependent, predecessor)
	}
	return fmt.Sprintf("%s's merge order after %s needs attention (%s).", dependent, predecessor, row.Reason)
}

// mergeOrderNoticeDetail is the window's own words on row, as a sentence, or "".
func mergeOrderNoticeDetail(row mergeOrderAttention) string {
	if strings.TrimSpace(row.Detail) == "" {
		return ""
	}
	return "\n\nThe merge window said: " + row.Detail
}

// mergeOrderNoticeOptions are the three things a reader can do about row's order, with what each
// costs.
func mergeOrderNoticeOptions(row mergeOrderAttention) []model.AskOption {
	return []model.AskOption{
		{Label: "Turn the order into blocked_by", Description: fmt.Sprintf("%s then waits for %s to be done before it starts, not only before it merges.", row.Dependent, row.Predecessor)},
		{Label: "Remove the order", Description: fmt.Sprintf("Nothing then holds %s's merge for %s.", row.Dependent, row.Predecessor)},
		{Label: "Keep it", Description: fmt.Sprintf("The order stays as it is, and %s's merge keeps waiting as described above.", row.Dependent)},
	}
}

// mergeOrderNoticeMessage is the notice's body for a session: what happened, the window's words,
// and the three choices with their cost.
func mergeOrderNoticeMessage(row mergeOrderAttention) string {
	var body strings.Builder
	body.WriteString(mergeOrderNoticeWhat(row))
	body.WriteString(mergeOrderNoticeDetail(row))
	body.WriteString("\n\nChoose one:\n")
	labels := []string{"Turn the order into `blocked_by`", "Remove the order", "Keep it"}
	for index, option := range mergeOrderNoticeOptions(row) {
		fmt.Fprintf(&body, "\n- **%s**: %s", labels[index], option.Description)
	}
	body.WriteString("\n\nChange the lists with `dispatch issue-update --issue " + row.Dependent + "`, sending both lists and `--expected-sequence`.")
	return body.String()
}

// mergeOrderNoticeQuestion is the notice's question for a person: what happened, the window's
// words, and the question.
func mergeOrderNoticeQuestion(row mergeOrderAttention) string {
	return mergeOrderNoticeWhat(row) + mergeOrderNoticeDetail(row) +
		fmt.Sprintf("\n\nWhat should happen to the order of %s after %s?", "dispatch://"+row.Dependent, "dispatch://"+row.Predecessor)
}
