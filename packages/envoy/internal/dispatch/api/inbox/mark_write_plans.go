package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func (s *Server) planMarkWrite(w http.ResponseWriter, r *http.Request, actor model.Actor, write markWrite, dismissals *markDismissals) (markStep, bool) {
	switch input := write.arm.(type) {
	case issueMarkV2Input:
		dismissals.issues = append(dismissals.issues, write.id)
		acting, ok := s.ActSessionFromBody(w, r, actor, input.Actor)
		if !ok {
			return nil, false
		}
		if err := lastReadSeqRefusal(input.LastReadSeq); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		if input.PinnedItems != nil {
			if err := pinnedItemsRefusal(*input.PinnedItems); err != nil {
				s.WriteHandlerError(w, r, err)
				return nil, false
			}
			for _, item := range *input.PinnedItems {
				apiform.WarnLoneCR(r.Context(), "pinned_items.id", item.ID)
			}
		}
		state := userIssueStateInput{Pinned: input.Pinned, LastReadSeq: input.LastReadSeq, Seq: input.Seq}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
			_, event, err := s.writeUserIssueStateIn(ctx, tx, acting, write.id, state, input.PinnedItems)
			var stale *userStateStale
			if errors.As(err, &stale) {
				return markUpdatesV2{}, nil, &markStale{mark: IssueMark(write.id, stale.state)}
			}
			if err != nil {
				return markUpdatesV2{}, nil, err
			}
			return markUpdatesV2{Updated: 1}, []model.Event{event}, nil
		}, true
	case agentMarkV2Input:
		parsed, err := parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(input))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		dismissals.cutoffs = append(dismissals.cutoffs, parsed.clearedBefore, parsed.readThrough)
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
			announced, err := s.writeUserAgentStateIn(ctx, tx, actor, write.id, parsed)
			if err != nil || !announced {
				return markUpdatesV2{}, nil, err
			}
			return markUpdatesV2{Updated: 1}, []model.Event{userAgentStateEvent(actor, write.id)}, nil
		}, true
	case artifactMarkV2Input:
		if input.ReadVersion == nil || *input.ReadVersion < 0 || !core.FitsIntegerColumn(*input.ReadVersion) {
			core.WriteError(w, r, apicode.InvalidState, fmt.Sprintf("read_version must be a whole number from 0 to %d", core.MaxIntegerColumn))
			return nil, false
		}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
			_, err := writeDocumentRead(ctx, tx, model.CanonicalLogin(actor.ID), write.id, *input.ReadVersion)
			return markUpdatesV2{Updated: 1}, nil, err
		}, true
	case threadMarkV2Input:
		return s.planThreadMark(w, r, actor, write.id, input, dismissals)
	case messageMarkV2Input:
		return planMessageMark(w, r, write.id, input, dismissals)
	case AskMarkV2Input:
		dismissals.asks = append(dismissals.asks, write.id)
		return s.planAskMark(w, r, actor, write.id, input)
	case answerMarkV2Input:
		return s.planAnswerMark(w, r, actor, write, input, dismissals)
	}
	s.WriteHandlerError(w, r, fmt.Errorf("a %s mark's write was read as %T, which no kind's arm is", write.kind, write.arm))
	return nil, false
}

func (s *Server) planThreadMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input threadMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	if input.ReadThrough == nil && input.Dismissed == nil && input.Muted == nil {
		core.WriteError(w, r, apicode.InvalidState, "read_through, dismissed or muted is required")
		return nil, false
	}
	if input.ReadThrough != nil {
		if err := checkAgentStateCutoff(s.Clock().Now(), "read_through", input.ReadThrough); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
	}
	muting := input.Muted != nil && *input.Muted
	switch {
	case muting && input.Dismissed != nil && !*input.Dismissed:
		core.WriteError(w, r, apicode.InvalidState, "muted true keeps the thread dismissed: dismissed false beside it is refused")
		return nil, false
	case (muting || input.Dismissed != nil && *input.Dismissed) && (input.Version == nil || *input.Version < 0):
		code := apicode.InvalidState
		if input.Version == nil {
			code = apicode.PreconditionRequired
		}
		core.WriteError(w, r, code, "a dismissal of a thread, and a mute, requires version, the thread's version as GET "+
			"/api/v2/me/threads answered it, a non-negative integer: it is written only while the thread still holds it")
		return nil, false
	case muting:
		dismissals.mute.threads = append(dismissals.mute.threads, id)
		dismissals.mute.seenVersions[id] = *input.Version
	case input.Dismissed == nil:
	case !*input.Dismissed:
		dismissals.restore.threads = append(dismissals.restore.threads, id)
	default:
		dismissals.dismiss.threads = append(dismissals.dismiss.threads, id)
		dismissals.dismiss.seenVersions[id] = *input.Version
	}
	unmute := input.Muted != nil && !*input.Muted
	if unmute {
		dismissals.unmute = append(dismissals.unmute, id)
	}
	if input.ReadThrough != nil {
		dismissals.read = append(dismissals.read, id)
		dismissals.cutoffs = append(dismissals.cutoffs, input.ReadThrough)
	}
	if input.ReadThrough == nil && !unmute {
		return nil, true
	}
	return func(ctx context.Context, tx pgx.Tx, held markHeld) (markUpdatesV2, []model.Event, error) {
		project, taken := held[id]
		if !taken {
			return markUpdatesV2{}, nil, nil
		}
		var written []*model.Event
		if unmute {
			event, err := writeThreadUnmuteIn(ctx, tx, actor, id, project)
			if err != nil {
				return markUpdatesV2{}, nil, err
			}
			written = append(written, event)
		}
		if input.ReadThrough != nil {
			event, err := writeThreadReadIn(ctx, tx, actor, id, project, *input.ReadThrough)
			if err != nil {
				return markUpdatesV2{}, nil, err
			}
			written = append(written, event)
		}
		var updated markUpdatesV2
		var events []model.Event
		for _, event := range written {
			one, announced := markEvents(event)
			updated.Updated += one.Updated
			events = append(events, announced...)
		}
		return updated, events, nil
	}, true
}

func planMessageMark(w http.ResponseWriter, r *http.Request, id string, input messageMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	const requires = "a dismissal of a direct conversation requires newest_reply and unread_replies, each a message id: " +
		"the newest session reply the page drew in the thread and the replies it drew as unread"
	switch {
	case input.Dismissed == nil:
		core.WriteError(w, r, apicode.InvalidState, "dismissed is required")
		return nil, false
	case !*input.Dismissed:
		dismissals.restore.roots = append(dismissals.restore.roots, id)
		return nil, true
	}
	var missing []string
	if input.NewestReply == nil {
		missing = append(missing, "newest_reply")
	}
	if input.UnreadReplies == nil {
		missing = append(missing, "unread_replies")
	}
	if len(missing) > 0 {
		core.WriteError(w, r, apicode.PreconditionRequired, requires+"; missing "+strings.Join(missing, " and "))
		return nil, false
	}
	newest, err := uuid.Parse(*input.NewestReply)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidState, requires)
		return nil, false
	}
	unread := make([]string, 0, len(*input.UnreadReplies))
	for _, reply := range *input.UnreadReplies {
		parsed, err := uuid.Parse(reply)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidState, requires)
			return nil, false
		}
		unread = append(unread, parsed.String())
	}
	dismissals.dismiss.roots = append(dismissals.dismiss.roots, id)
	dismissals.dismiss.seenNewest[id] = newest.String()
	dismissals.dismiss.seenUnread = append(dismissals.dismiss.seenUnread, unread...)
	return nil, true
}

func (s *Server) planAskMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input AskMarkV2Input) (markStep, bool) {
	until, provided, err := apiform.TriState(input.SnoozedUntil, nil, func(raw json.RawMessage) (*time.Time, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339, text)
		return &at, err
	})
	if !provided {
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until is required: the time to snooze the ask until, or null to un-snooze it")
		return nil, false
	}
	if err != nil {
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp, or null to un-snooze the ask")
		return nil, false
	}
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
		event, err := conversationkit.Of(s.Server).AskUses().SnoozeIn(ctx, tx, id, until, actor)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

func (s *Server) planAnswerMark(w http.ResponseWriter, r *http.Request, actor model.Actor, write markWrite, input answerMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	if input.Agreed == nil {
		core.WriteError(w, r, apicode.InvalidInput, "agreed is required: true marks the answer, and false takes the mark off")
		return nil, false
	}
	dismissals.answers = append(dismissals.answers, write.answer)
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
		agreement, err := conversationkit.Of(s.Server).AskUses().AgreeIn(ctx, tx, write.answer, *input.Agreed, actor)
		switch {
		case errors.Is(err, asks.ErrNone):
			return markUpdatesV2{}, nil, missingAnswer(write.sent)
		case err != nil:
			return markUpdatesV2{}, nil, err
		case agreement.Changed:
			return markUpdatesV2{Updated: 1}, nil, nil
		case agreement.Kept:
			return markUpdatesV2{Kept: []keptAgreementV2{{Kind: write.kind, ID: write.id}}}, nil, nil
		}
		return markUpdatesV2{}, nil, nil
	}, true
}

const restoreThroughAll = "infinity"

func parseMarksScope(types []string, filters inboxThreadFilters) (inboxReadScope, error) {
	switch {
	case len(types) == 0:
		return parseInboxReadScope(filters)
	case len(filters.Kind) > 0:
		return inboxReadScope{}, core.Errorf(apicode.InvalidInput, "narrow the threads by type or by filter.kind, not by both")
	default:
		return parseInboxTypedScope(inboxTypedThreadFilters{Type: types, inboxScopeFilters: filters.inboxScopeFilters})
	}
}

func (s *Server) patchMarksByFilter(w http.ResponseWriter, r *http.Request, actor model.Actor, types []string, filter *inboxThreadFilters, set markSetV2) (int, bool) {
	var filters inboxThreadFilters
	if filter != nil {
		filters = *filter
	}
	scope, err := parseMarksScope(types, filters)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidInput, err.Error())
		return 0, false
	}
	checked := func(name string, mark *string) bool {
		if err := checkAgentStateCutoff(s.Clock().Now(), name, mark); err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
		return true
	}
	var changed int
	var events []model.Event
	var committed time.Time
	switch {
	case set.ReadThrough != nil && set.DismissedThrough == nil && set.Dismissed == nil:
		if !checked("read_through", set.ReadThrough) {
			return 0, false
		}
		changed, events, committed, err = s.markInboxReadThreads(r, actor, *set.ReadThrough, scope)
	case set.ReadThrough == nil && set.DismissedThrough != nil && (set.Dismissed == nil || *set.Dismissed):
		if !checked("dismissed_through", set.DismissedThrough) {
			return 0, false
		}
		changed, events, committed, err = s.dismissInboxThreads(r, actor,
			inboxDismissPlanOf(inboxDismissRequest{DismissThrough: set.DismissedThrough}), inboxDismissRows{}, scope)
	case set.ReadThrough == nil && set.Dismissed != nil && !*set.Dismissed:
		through := restoreThroughAll
		if set.DismissedThrough != nil {
			if !checked("dismissed_through", set.DismissedThrough) {
				return 0, false
			}
			through = *set.DismissedThrough
		}
		changed, events, committed, err = s.dismissInboxThreads(r, actor,
			inboxDismissPlanOf(inboxDismissRequest{DismissThrough: &through, Restore: true}), inboxDismissRows{}, scope)
	default:
		core.WriteError(w, r, apicode.InvalidInput, "set takes read_through, dismissed_through, or dismissed false "+
			"(with dismissed_through to bound the restore), one of the three")
		return 0, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	s.PublishAt(r.Context(), committed, events...)
	return changed, true
}
