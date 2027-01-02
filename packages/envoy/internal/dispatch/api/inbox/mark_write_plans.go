package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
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
			apiform.WarnLoneCR(r.Context(), "pinned_items", (*input.PinnedItems)...)
		}
		state := userIssueStateInput{Pinned: input.Pinned, LastReadSeq: input.LastReadSeq, Dismissed: input.PinnedItems, Seq: input.Seq}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			_, event, err := s.writeUserIssueStateIn(ctx, tx, acting, write.id, state)
			var stale *userStateStale
			if errors.As(err, &stale) {
				return 0, nil, &markStale{mark: IssueMark(write.id, stale.state)}
			}
			if err != nil {
				return 0, nil, err
			}
			return 1, []model.Event{event}, nil
		}, true
	case agentMarkV2Input:
		parsed, err := parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(input))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		dismissals.cutoffs = append(dismissals.cutoffs, parsed.clearedBefore, parsed.readThrough)
		dismissals.readReplies = append(dismissals.readReplies, parsed.readReplies...)
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			announced, err := s.writeUserAgentStateIn(ctx, tx, actor, write.id, parsed)
			if err != nil || !announced {
				return 0, nil, err
			}
			return 1, []model.Event{userAgentStateEvent(actor, write.id)}, nil
		}, true
	case documentMarkV2Input:
		if input.ReadVersion == nil || *input.ReadVersion < 0 || !core.FitsIntegerColumn(*input.ReadVersion) {
			core.WriteError(w, r, apicode.InvalidState, fmt.Sprintf("read_version must be a whole number from 0 to %d", core.MaxIntegerColumn))
			return nil, false
		}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			_, err := marks.ReadDocument(ctx, tx, model.CanonicalLogin(actor.ID), write.id, *input.ReadVersion)
			return 1, nil, err
		}, true
	case threadMarkV2Input:
		return s.planThreadMark(w, r, actor, write.id, input, dismissals)
	case messageMarkV2Input:
		return planMessageMark(w, r, actor, write.id, input, dismissals)
	case AskMarkV2Input:
		dismissals.asks = append(dismissals.asks, write.id)
		return s.planAskMark(w, r, actor, write.id, input)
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
		core.WriteError(w, r, apicode.InvalidState, "dismissed true and muted true take version, the thread's version as GET "+
			"/api/v2/me/threads answered it, a non-negative integer: a dismissal is written only while the thread still holds it")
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
	return func(ctx context.Context, tx pgx.Tx, held markHeld) (int, []model.Event, error) {
		project, taken := held[id]
		if !taken {
			return 0, nil, nil
		}
		var written []*model.Event
		if unmute {
			event, err := writeThreadUnmuteIn(ctx, tx, actor, id, project)
			if err != nil {
				return 0, nil, err
			}
			written = append(written, event)
		}
		if input.ReadThrough != nil {
			event, err := writeThreadReadIn(ctx, tx, actor, id, project, *input.ReadThrough)
			if err != nil {
				return 0, nil, err
			}
			written = append(written, event)
		}
		changed, events := 0, []model.Event(nil)
		for _, event := range written {
			one, announced := markEvents(event)
			changed, events = changed+one, append(events, announced...)
		}
		return changed, events, nil
	}, true
}

func planMessageMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input messageMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	const takes = "dismissed true and muted true take newest_reply and unread_replies, each a message id: the newest " +
		"session reply the page drew in the thread and the replies it drew as unread"
	muting := input.Muted != nil && *input.Muted
	switch {
	case input.Dismissed == nil && input.Muted == nil:
		core.WriteError(w, r, apicode.InvalidState, "dismissed or muted is required")
		return nil, false
	case muting && input.Dismissed != nil && !*input.Dismissed:
		core.WriteError(w, r, apicode.InvalidState, "muted true keeps the conversation dismissed: dismissed false beside it is refused")
		return nil, false
	}
	var step markStep
	if input.Muted != nil && !*input.Muted {
		dismissals.unmuteRoots = append(dismissals.unmuteRoots, id)
		step = unmuteConversationStep(actor, id)
	}
	var rows *inboxDismissRows
	switch {
	case muting:
		rows = &dismissals.mute
	case input.Dismissed == nil:
		return step, true
	case !*input.Dismissed:
		dismissals.restore.roots = append(dismissals.restore.roots, id)
		return step, true
	default:
		rows = &dismissals.dismiss
	}
	if input.NewestReply == nil || input.UnreadReplies == nil {
		core.WriteError(w, r, apicode.InvalidState, takes)
		return nil, false
	}
	newest, err := uuid.Parse(*input.NewestReply)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidState, takes)
		return nil, false
	}
	unread := make([]string, 0, len(*input.UnreadReplies))
	for _, reply := range *input.UnreadReplies {
		parsed, err := uuid.Parse(reply)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidState, takes)
			return nil, false
		}
		unread = append(unread, parsed.String())
	}
	rows.roots = append(rows.roots, id)
	rows.seenNewest[id] = newest.String()
	rows.seenUnread = append(rows.seenUnread, unread...)
	return step, true
}

func unmuteConversationStep(actor model.Actor, root string) markStep {
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
		session, err := marks.UnmuteConversation(ctx, tx, model.CanonicalLogin(actor.ID), root)
		if err != nil || session == "" {
			return 0, nil, err
		}
		return 1, []model.Event{userAgentStateEvent(actor, session)}, nil
	}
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
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
		event, err := conversationkit.Of(s.Server).AskUses().SnoozeIn(ctx, tx, id, until, actor)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

const restoreThroughAll = "infinity"

func (s *Server) patchMarksByFilter(w http.ResponseWriter, r *http.Request, actor model.Actor, filter *inboxThreadFilters, set markSetV2) (int, bool) {
	var filters inboxThreadFilters
	if filter != nil {
		filters = *filter
	}
	scope, err := parseInboxReadScope(filters)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
		core.WriteError(w, r, apicode.InvalidState, "set takes read_through, dismissed_through, or dismissed false "+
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
