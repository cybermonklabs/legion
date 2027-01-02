package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	markops "github.com/sjawhar/envoy/dispatchops/marks"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func (s *Server) planMarkWrite(ctx context.Context, actor model.Actor, write markWrite, dismissals *markDismissals) (markStep, error) {
	switch input := write.arm.(type) {
	case issueMarkV2Input:
		dismissals.issues = append(dismissals.issues, write.id)
		acting, err := s.ActSessionIn(ctx, actor, input.Actor)
		if err != nil {
			return nil, err
		}
		if err := lastReadSeqRefusal(input.LastReadSeq); err != nil {
			return nil, err
		}
		if input.PinnedItems != nil {
			if err := pinnedItemsRefusal(*input.PinnedItems); err != nil {
				return nil, err
			}
			for _, item := range *input.PinnedItems {
				apiform.WarnLoneCR(ctx, "pinned_items.id", item.ID)
			}
		}
		state := userIssueStateInput{Pinned: input.Pinned, LastReadSeq: input.LastReadSeq, Seq: input.Seq}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markops.MarkUpdatesV2, []model.Event, error) {
			_, event, err := s.writeUserIssueStateIn(ctx, tx, acting, write.id, state, input.PinnedItems)
			var stale *userStateStale
			if errors.As(err, &stale) {
				return markops.MarkUpdatesV2{}, nil, &markStale{mark: IssueMark(write.id, stale.state)}
			}
			if err != nil {
				return markops.MarkUpdatesV2{}, nil, err
			}
			return markops.MarkUpdatesV2{Updated: 1}, []model.Event{event}, nil
		}, nil
	case agentMarkV2Input:
		parsed, err := parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(input))
		if err != nil {
			return nil, err
		}
		dismissals.cutoffs = append(dismissals.cutoffs, parsed.clearedBefore, parsed.readThrough)
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markops.MarkUpdatesV2, []model.Event, error) {
			announced, err := s.writeUserAgentStateIn(ctx, tx, actor, write.id, parsed)
			if err != nil || !announced {
				return markops.MarkUpdatesV2{}, nil, err
			}
			return markops.MarkUpdatesV2{Updated: 1}, []model.Event{userAgentStateEvent(actor, write.id)}, nil
		}, nil
	case artifactMarkV2Input:
		if input.ReadVersion == nil || *input.ReadVersion < 0 || !core.FitsIntegerColumn(*input.ReadVersion) {
			return nil, core.Errorf(apicode.InvalidState, "%s", fmt.Sprintf("read_version must be a whole number from 0 to %d", core.MaxIntegerColumn))
		}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markops.MarkUpdatesV2, []model.Event, error) {
			_, err := writeDocumentRead(ctx, tx, model.CanonicalLogin(actor.ID), write.id, *input.ReadVersion)
			return markops.MarkUpdatesV2{Updated: 1}, nil, err
		}, nil
	case threadMarkV2Input:
		return s.planThreadMark(actor, write.id, input, dismissals)
	case messageMarkV2Input:
		return planMessageMark(write.id, input, dismissals)
	case AskMarkV2Input:
		dismissals.asks = append(dismissals.asks, write.id)
		return s.planAskMark(actor, write.id, input)
	case answerMarkV2Input:
		return s.planAnswerMark(actor, write, input, dismissals)
	}
	return nil, fmt.Errorf("a %s mark's write was read as %T, which no kind's arm is", write.kind, write.arm)
}

func (s *Server) planThreadMark(actor model.Actor, id string, input markops.ThreadMarkV2Input, dismissals *markDismissals) (markStep, error) {
	if input.ReadThrough == nil && input.Dismissed == nil {
		return nil, core.Errorf(apicode.InvalidState, "%s", "read_through or dismissed is required")
	}
	if input.ReadThrough != nil {
		if err := checkAgentStateCutoff(s.Clock().Now(), "read_through", input.ReadThrough); err != nil {
			return nil, err
		}
	}
	switch {
	case input.Dismissed == nil:
	case !*input.Dismissed:
		dismissals.restore.threads = append(dismissals.restore.threads, id)
	case input.Version == nil || *input.Version < 0:
		code := apicode.InvalidState
		if input.Version == nil {
			code = apicode.PreconditionRequired
		}
		return nil, core.Errorf(code, "%s", "a dismissal of a thread requires version, the thread's version as GET "+
			"/api/v2/me/threads answered it, a non-negative integer: it is written only while the thread still holds it")
	default:
		dismissals.dismiss.threads = append(dismissals.dismiss.threads, id)
		dismissals.dismiss.seenVersions[id] = *input.Version
	}
	if input.ReadThrough == nil {
		return nil, nil
	}
	dismissals.read = append(dismissals.read, id)
	dismissals.cutoffs = append(dismissals.cutoffs, input.ReadThrough)
	return func(ctx context.Context, tx pgx.Tx, held markHeld) (markops.MarkUpdatesV2, []model.Event, error) {
		project, taken := held[id]
		if !taken {
			return markops.MarkUpdatesV2{}, nil, nil
		}
		event, err := writeThreadReadIn(ctx, tx, actor, id, project, *input.ReadThrough)
		changed, events := markEvents(event)
		return changed, events, err
	}, nil
}

func planMessageMark(id string, input markops.MessageMarkV2Input, dismissals *markDismissals) (markStep, error) {
	const requires = "a dismissal of a direct conversation requires newest_reply and unread_replies, each a message id: " +
		"the newest session reply the page drew in the thread and the replies it drew as unread"
	switch {
	case input.Dismissed == nil:
		return nil, core.Errorf(apicode.InvalidState, "%s", "dismissed is required")
	case !*input.Dismissed:
		dismissals.restore.roots = append(dismissals.restore.roots, id)
		return nil, nil
	}
	var missing []string
	if input.NewestReply == nil {
		missing = append(missing, "newest_reply")
	}
	if input.UnreadReplies == nil {
		missing = append(missing, "unread_replies")
	}
	if len(missing) > 0 {
		return nil, core.Errorf(apicode.PreconditionRequired, "%s", requires+"; missing "+strings.Join(missing, " and "))
	}
	newest, err := uuid.Parse(*input.NewestReply)
	if err != nil {
		return nil, core.Errorf(apicode.InvalidState, "%s", requires)
	}
	unread := make([]string, 0, len(*input.UnreadReplies))
	for _, reply := range *input.UnreadReplies {
		parsed, err := uuid.Parse(reply)
		if err != nil {
			return nil, core.Errorf(apicode.InvalidState, "%s", requires)
		}
		unread = append(unread, parsed.String())
	}
	dismissals.dismiss.roots = append(dismissals.dismiss.roots, id)
	dismissals.dismiss.seenNewest[id] = newest.String()
	dismissals.dismiss.seenUnread = append(dismissals.dismiss.seenUnread, unread...)
	return nil, nil
}

func (s *Server) planAskMark(actor model.Actor, id string, input markops.AskMarkV2Input) (markStep, error) {
	until, provided, err := apiform.TriState(input.SnoozedUntil, nil, func(raw json.RawMessage) (*time.Time, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339, text)
		return &at, err
	})
	if !provided {
		return nil, core.Errorf(apicode.SnoozeInput, "%s", "snoozed_until is required: the time to snooze the ask until, or null to un-snooze it")
	}
	if err != nil {
		return nil, core.Errorf(apicode.SnoozeInput, "%s", "snoozed_until must be an RFC3339 timestamp, or null to un-snooze the ask")
	}
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markops.MarkUpdatesV2, []model.Event, error) {
		event, err := conversationkit.Of(s.Server).AskUses().SnoozeIn(ctx, tx, id, until, actor)
		changed, events := markEvents(event)
		return changed, events, err
	}, nil
}

func (s *Server) planAnswerMark(actor model.Actor, write markWrite, input markops.AnswerMarkV2Input, dismissals *markDismissals) (markStep, error) {
	if input.Agreed == nil {
		return nil, core.Errorf(apicode.InvalidInput, "%s", "agreed is required: true marks the answer, and false takes the mark off")
	}
	dismissals.answers = append(dismissals.answers, write.answer)
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markops.MarkUpdatesV2, []model.Event, error) {
		agreement, err := conversationkit.Of(s.Server).AskUses().AgreeIn(ctx, tx, write.answer, *input.Agreed, actor)
		switch {
		case errors.Is(err, asks.ErrNone):
			return markops.MarkUpdatesV2{}, nil, missingAnswer(write.sent)
		case err != nil:
			return markops.MarkUpdatesV2{}, nil, err
		case agreement.Changed:
			return markops.MarkUpdatesV2{Updated: 1}, nil, nil
		case agreement.Kept:
			return markops.MarkUpdatesV2{Kept: []markops.KeptAgreementV2{{Kind: write.kind, ID: write.id}}}, nil, nil
		}
		return markops.MarkUpdatesV2{}, nil, nil
	}, nil
}

const restoreThroughAll = "infinity"

func parseMarksScope(types []string, filters markops.InboxThreadFilters) (inboxReadScope, error) {
	switch {
	case len(types) == 0:
		return parseInboxReadScope(filters)
	case len(filters.Kind) > 0:
		return inboxReadScope{}, core.Errorf(apicode.InvalidInput, "narrow the threads by type or by filter.kind, not by both")
	default:
		return parseInboxTypedScope(inboxTypedThreadFilters{Type: types, InboxScopeFilters: filters.InboxScopeFilters})
	}
}

func (s *Server) writeMarksByFilter(ctx context.Context, actor model.Actor, types []string, filter *markops.InboxThreadFilters, set markops.MarkSetV2) (int, error) {
	var filters markops.InboxThreadFilters
	if filter != nil {
		filters = *filter
	}
	scope, err := parseMarksScope(types, filters)
	if err != nil {
		return 0, core.Errorf(apicode.InvalidInput, "%s", err)
	}
	checked := func(name string, mark *string) error { return checkAgentStateCutoff(s.Clock().Now(), name, mark) }
	dismiss := func(plan inboxDismissRequest) (int, []model.Event, time.Time, error) {
		return s.dismissInboxThreads(ctx, actor, inboxDismissPlanOf(plan), inboxDismissRows{}, scope)
	}
	var changed int
	var events []model.Event
	var committed time.Time
	switch {
	case set.ReadThrough != nil && set.DismissedThrough == nil && set.Dismissed == nil:
		if err = checked("read_through", set.ReadThrough); err == nil {
			changed, events, committed, err = s.markInboxReadThreads(ctx, actor, *set.ReadThrough, scope)
		}
	case set.ReadThrough == nil && set.DismissedThrough != nil && (set.Dismissed == nil || *set.Dismissed):
		if err = checked("dismissed_through", set.DismissedThrough); err == nil {
			changed, events, committed, err = dismiss(inboxDismissRequest{DismissThrough: set.DismissedThrough})
		}
	case set.ReadThrough == nil && set.Dismissed != nil && !*set.Dismissed:
		through := restoreThroughAll
		if set.DismissedThrough != nil {
			err, through = checked("dismissed_through", set.DismissedThrough), *set.DismissedThrough
		}
		if err == nil {
			changed, events, committed, err = dismiss(inboxDismissRequest{DismissThrough: &through, Restore: true})
		}
	default:
		err = core.Errorf(apicode.InvalidInput, "set takes read_through, dismissed_through, or dismissed false "+
			"(with dismissed_through to bound the restore), one of the three")
	}
	if err != nil {
		return 0, err
	}
	s.PublishAt(ctx, committed, events...)
	return changed, nil
}
