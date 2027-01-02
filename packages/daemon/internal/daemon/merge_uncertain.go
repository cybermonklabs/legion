package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const mergeUncertainQuestionTopic = "dispatch-issue-question"

type mergeUncertainQuestion struct {
	Text      string    `json:"question"`
	AttemptAt time.Time `json:"attempt_at"`
}

func (r *outbox) deliverMergeUncertain(ctx context.Context, row record.OutboxRow, value record.MergeUncertain) error {
	architect, err := claim.NewToken(r.project, row.Issue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	roleTopic := notify.RoleTopicPrefix + string(architect)
	first := row.FirstPublish
	if first == nil {
		chosen, err := r.chooseMergeUncertainDelivery(ctx, row, value, architect, roleTopic)
		if err != nil {
			return err
		}
		first = &chosen
	}
	switch first.Topic {
	case roleTopic:
		return nil // E control c-routed-actions merge-architect: the route to the live issue architect is deleted.
	case mergeUncertainQuestionTopic:
		return r.postMergeUncertainQuestion(ctx, row, *first)
	default:
		return fmt.Errorf("uncertain merge of %s has an invalid saved destination %q", row.Issue, first.Topic)
	}
}

func (r *outbox) chooseMergeUncertainDelivery(ctx context.Context, row record.OutboxRow, value record.MergeUncertain, architect claim.Token, roleTopic string) (record.FirstPublish, error) {
	if r.supervisor == nil || r.notices == nil {
		return record.FirstPublish{}, errors.New("uncertain merge routing requires the supervisor and role service")
	}
	held, err := r.heldClaim(ctx, nil, architect)
	if err != nil {
		return record.FirstPublish{}, err
	}
	var holder notify.Holder
	if holdsRole(held) && held.Session != "" {
		holder, err = r.notices.RoleHolder(ctx, string(architect))
		if err != nil {
			return record.FirstPublish{}, err
		}
	}

	message := noticeSummary(record.MergeUnreadNotice, row.Issue)
	evidence := mergeUncertainEvidence(row.Issue, value)
	var delivery record.FirstPublish
	var payload any
	if holder.Session != "" && holder.Session == held.Session && holder.State == notify.StateLive && !holder.Gone {
		delivery = record.FirstPublish{Topic: roleTopic, Message: message, DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
		payload = struct {
			record.Notice
			record.MergeUncertain
		}{Notice: record.Notice{Kind: record.MergeUnreadNotice, Role: claim.RoleArchitect,
			Reason: evidence + " Find the missing details or ask the person responsible for the issue."}, MergeUncertain: value}
	} else {
		delivery = record.FirstPublish{Topic: mergeUncertainQuestionTopic, Message: message, DedupeKey: messageKey(r.dispatchProject, row.ID)}
		payload = mergeUncertainQuestion{
			Text:      evidence + " What should Legion record for the missing " + strings.Join(value.Missing, " and ") + "?",
			AttemptAt: r.now().UTC(),
		}
	}
	kept, _, err := r.keepFirstPublish(ctx, row, delivery, payload, nil)
	return kept, err
}

func mergeUncertainEvidence(issue string, value record.MergeUncertain) string {
	merge := value.Evidence.Merge
	detail := fmt.Sprintf("Pull request #%d is the saved merge for %s", merge.Number, issue)
	if value.Repo != "" {
		detail += " in " + value.Repo
	}
	if merge.SHA != "" {
		detail += ", merge commit " + merge.SHA
	}
	if merge.Head != "" {
		detail += ", head " + merge.Head
	}
	if merge.Base != "" {
		detail += ", base " + merge.Base
	}
	return detail + fmt.Sprintf(". At reopen sequence %d, the saved record was missing the %s.", value.ReopenSeq, strings.Join(value.Missing, " and "))
}

func (r *outbox) publishMergeUncertain(ctx context.Context, row record.OutboxRow, first record.FirstPublish) error {
	if r.notices == nil {
		return errors.New("uncertain merge routing has no role publisher")
	}
	if _, sent := r.sentBefore(ctx, row); sent {
		return nil
	}
	if err := r.heldBack(ctx, first.Topic, first.DedupeKey); err != nil {
		return err
	}
	payload := json.RawMessage(first.Payload)
	published, err := r.notices.Publish(ctx, first.Topic, first.Message, payload, first.DedupeKey)
	if err != nil {
		return r.noteRefusal(ctx, row, err)
	}
	if published.Holder == "" || published.Kept {
		return fmt.Errorf("the role service did not confirm an architect received the uncertain merge of %s", row.Issue)
	}
	r.recordRoleNotice(ctx, row, first.Topic, first, published, payload, []claim.Role{claim.RoleArchitect})
	return nil
}

func (r *outbox) postMergeUncertainQuestion(ctx context.Context, row record.OutboxRow, first record.FirstPublish) error {
	var saved mergeUncertainQuestion
	if err := json.Unmarshal([]byte(first.Payload), &saved); err != nil {
		return fmt.Errorf("read the saved uncertain merge question of %s: %w", row.Issue, err)
	}
	remaining := saved.AttemptAt.Add(assigneeReceiptWindow).Sub(r.now())
	if remaining <= 0 {
		return fmt.Errorf("uncertain merge question for %s: %w", row.Issue, errAssigneeReceiptExpired)
	}
	client, ok := r.dispatch.(dispatch.IssueQuestionWriter)
	if !ok {
		return fmt.Errorf("the Dispatch client cannot open a question for the assignee of %s", row.Issue)
	}
	ctx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	if err := client.PostIssueQuestion(ctx, row.Issue, saved.Text, first.DedupeKey); err != nil {
		return fmt.Errorf("post the uncertain merge question for %s: %w", row.Issue, err)
	}
	return nil
}
