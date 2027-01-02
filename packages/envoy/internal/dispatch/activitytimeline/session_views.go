package activitytimeline

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

type recheckedViews struct {
	views Views
	run   *sessionRun
}

func (v recheckedViews) scope(ctx context.Context) (activity.Scope, error) {
	if err := v.run.recheck(ctx); err != nil {
		return activity.Scope{}, err
	}
	return v.run.scope, nil
}

func (v recheckedViews) Loads(ctx context.Context, _ activity.Scope, hostRefs []string) ([]LoadRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.Loads(ctx, scope, hostRefs)
}

func (v recheckedViews) LoadStarts(ctx context.Context, _ activity.Scope, hostRefs []string) ([]LoadStartRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.LoadStarts(ctx, scope, hostRefs)
}

func (v recheckedViews) HostInvalidations(ctx context.Context, _ activity.Scope, hostRefs []string) ([]HostInvalidationRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.HostInvalidations(ctx, scope, hostRefs)
}

func (v recheckedViews) Sessions(ctx context.Context, _ activity.Scope, sessions []SessionKey, children bool) ([]SessionRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.Sessions(ctx, scope, sessions, children)
}

func (v recheckedViews) SessionBatches(ctx context.Context, _ activity.Scope, sessions []SessionKey) ([]SessionBatchRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.SessionBatches(ctx, scope, sessions)
}

func (v recheckedViews) SessionResets(ctx context.Context, _ activity.Scope, sessions []SessionKey) ([]SessionResetRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.SessionResets(ctx, scope, sessions)
}

func (v recheckedViews) SessionInvalidations(ctx context.Context, _ activity.Scope, sessions []SessionKey) ([]SessionInvalidationRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.SessionInvalidations(ctx, scope, sessions)
}

func (v recheckedViews) IssueLinks(ctx context.Context, _ activity.Scope, sessions []SessionKey) ([]IssueLinkRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.IssueLinks(ctx, scope, sessions)
}

func (v recheckedViews) MessageFacts(ctx context.Context, _ activity.Scope, sessions []SessionKey, since time.Time) ([]MessageFactRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.MessageFacts(ctx, scope, sessions, since)
}

func (v recheckedViews) ActivityMinutes(ctx context.Context, _ activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionMinute, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.ActivityMinutes(ctx, scope, sessions, window)
}

func (v recheckedViews) Compactions(ctx context.Context, _ activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionCompaction, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.Compactions(ctx, scope, sessions, window)
}

func (v recheckedViews) ToolCalls(ctx context.Context, _ activity.Scope, sessions []SessionKey, window activity.Window) ([]ToolCallRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.ToolCalls(ctx, scope, sessions, window)
}

func (v recheckedViews) SkillOffers(ctx context.Context, _ activity.Scope, sessions []SessionKey) ([]SkillOfferRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.SkillOffers(ctx, scope, sessions)
}

func (v recheckedViews) StateSets(ctx context.Context, _ activity.Scope, sessions []SessionKey) ([]StateSetRow, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.StateSets(ctx, scope, sessions)
}

func (v recheckedViews) IntervalCuts(ctx context.Context) ([]IntervalCutRow, error) {
	if _, err := v.scope(ctx); err != nil {
		return nil, err
	}
	return v.views.IntervalCuts(ctx)
}

func (v recheckedViews) IntervalEpochs(ctx context.Context) ([]IntervalEpochRow, error) {
	if _, err := v.scope(ctx); err != nil {
		return nil, err
	}
	return v.views.IntervalEpochs(ctx)
}

func (v recheckedViews) TranscriptEntries(ctx context.Context, _ activity.Scope, sessions []SessionKey, window activity.Window, after TranscriptCursor, limit int) ([]TranscriptEntry, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.TranscriptEntries(ctx, scope, sessions, window, after, limit)
}

func (v recheckedViews) SessionHours(ctx context.Context, _ activity.Scope, window activity.Window, page activity.SessionPage, hostRef string) ([]SessionHour, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.SessionHours(ctx, scope, window, page, hostRef)
}

func (v recheckedViews) StageVisits(ctx context.Context, _ activity.Scope, window activity.Window) ([]StageVisit, error) {
	scope, err := v.scope(ctx)
	if err != nil {
		return nil, err
	}
	return v.views.StageVisits(ctx, scope, window)
}
