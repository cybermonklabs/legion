package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	roleFailedEventType   = "issue.role_failed"
	catchUpFailuresListed = 20
)

func (r *outbox) withCatchUpFailures(ctx context.Context, issue string, payload record.Notice) (record.Notice, error) {
	queued, err := store.QueuedRoleFailures(ctx, r.pool, issue)
	if err != nil {
		return payload, err
	}
	byID := make(map[string]record.CatchUpFailure, len(queued))
	for _, failure := range queued {
		cause, _ := redact.Bytes(failure.Cause, dispatchRoleFailureCauseBytes)
		id := failure.ID()
		byID[id] = record.CatchUpFailure{ID: id, Role: failure.Role, Session: failure.Session, Cause: cause, At: failure.At.UTC()}
	}
	var unread error
	if r.dispatch != nil {
		recorded, err := recordedRoleFailures(ctx, r.dispatch, issue)
		if err != nil {
			unread = err
			r.log.Warn("outbox catch-up names no failure Dispatch records: the read of them failed", "issue", issue, "error", err)
		}
		for _, failure := range recorded {
			byID[failure.ID] = failure
		}
	}
	failures := slices.Collect(maps.Values(byID))
	slices.SortFunc(failures, func(a, b record.CatchUpFailure) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.ID, b.ID))
	})
	if len(failures) == 0 && unread == nil {
		return payload, nil
	}
	delivered := *payload.CatchUp
	delivered.FailuresTotal = len(failures)
	delivered.Failures = failures[:min(len(failures), catchUpFailuresListed)]
	payload.CatchUp = &delivered
	payload.Reason += catchUpFailuresSentence(issue, len(delivered.Failures), delivered.FailuresTotal, unread)
	return payload, nil
}

func catchUpFailuresSentence(issue string, listed, total int, unread error) string {
	var said string
	switch {
	case total == 0:
	case listed == total:
		said = fmt.Sprintf("\n\n%d failed or unproductive exits of the roles of %s are on record; `failures` lists them, newest first. Read their causes before you start that work again.",
			total, issue)
	default:
		said = fmt.Sprintf("\n\n%d failed or unproductive exits of the roles of %s are on record; `failures` lists the newest %d, newest first. Read the rest in Dispatch, as the `%s` events of %s. Read their causes before you start that work again.",
			total, issue, listed, roleFailedEventType, issue)
	}
	if unread != nil {
		said += fmt.Sprintf("\n\nThe daemon could not read the failures Dispatch records for %s (%v): read the `%s` events of %s in Dispatch.",
			issue, unread, roleFailedEventType, issue)
	}
	return said
}

func recordedRoleFailures(ctx context.Context, client dispatch.Client, issue string) ([]record.CatchUpFailure, error) {
	events, err := client.EventsAfter(ctx, issue, 0)
	if err != nil {
		return nil, fmt.Errorf("read the events of %s: %w", issue, err)
	}
	var failures []record.CatchUpFailure
	for _, raw := range events {
		var event struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, fmt.Errorf("decode an event of %s: %w", issue, err)
		}
		if event.Type != roleFailedEventType {
			continue
		}
		var failed struct {
			ID      string    `json:"id"`
			Role    string    `json:"role"`
			Session string    `json:"session"`
			Cause   string    `json:"cause"`
			At      time.Time `json:"at"`
		}
		if err := json.Unmarshal(event.Payload, &failed); err != nil {
			return nil, fmt.Errorf("decode an %s event of %s: %w", roleFailedEventType, issue, err)
		}
		failures = append(failures, record.CatchUpFailure{ID: failed.ID, Role: claim.Role(failed.Role), Session: failed.Session,
			Cause: failed.Cause, At: failed.At.UTC()})
	}
	return failures, nil
}
