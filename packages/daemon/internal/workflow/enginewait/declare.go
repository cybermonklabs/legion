package enginewait

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func DeclareEngineWait(ctx context.Context, pool *store.Pool, project, claim string, declared record.EngineWait) (record.EngineWait, *intake.Refusal, error) {
	refuse := func(status int, code, message string) (record.EngineWait, *intake.Refusal, error) {
		return record.EngineWait{}, &intake.Refusal{Status: status, Code: code, Message: message}, nil
	}
	declared.WaitingOn = strings.TrimSpace(declared.WaitingOn)
	if declared.WaitingOn == "" {
		return refuse(http.StatusBadRequest, "WAIT_TEXT_REQUIRED", "waitingOn must say what you wait for; nothing was recorded")
	}
	declared.DeclaredAt = declared.DeclaredAt.UTC().Truncate(time.Microsecond)
	declared.Deadline = declared.Deadline.UTC().Truncate(time.Microsecond)
	if declared.Deadline.Sub(declared.DeclaredAt) > record.MaxWaitAhead {
		return refuse(http.StatusBadRequest, "WAIT_TOO_FAR", "wakeAt must be at most 24 hours after the declaration; nothing was recorded")
	}
	if strings.TrimSpace(declared.ID) == "" {
		return refuse(http.StatusBadRequest, "", "waitId is required")
	}
	if len(declared.EndsOn) == 0 {
		return refuse(http.StatusBadRequest, "", "invalid request body: endsOn must contain at least one predicate")
	}
	for i, predicate := range declared.EndsOn {
		if predicate.Type != "work.obligation_opened" {
			return refuse(http.StatusBadRequest, "", "invalid request body: endsOn must name work.obligation_opened predicates")
		}
		if predicate.ID != "" {
			id, err := uuid.Parse(predicate.ID)
			if err != nil || id == uuid.Nil {
				return refuse(http.StatusBadRequest, "", "invalid request body: an obligation predicate id must be a UUID")
			}
			declared.EndsOn[i].ID = id.String()
		}
	}
	var stored record.EngineWait
	var accepted bool
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, accepted, err = record.DeclareEngineWait(ctx, tx, project, claim, declared)
		return err
	})
	if errors.Is(err, record.ErrEngineWaitAttemptNotRunning) {
		return refuse(http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "the current attempt is not ready to declare a new wait; nothing was recorded")
	}
	if err != nil {
		return record.EngineWait{}, nil, err
	}
	if !accepted {
		message := "the claim has no attempt in the current run; nothing was recorded"
		if stored.ID != "" {
			message = "waitId is already taken; declare the wait with a new waitId"
		}
		return refuse(http.StatusConflict, "WAIT_NOT_OPEN_PHASE", message)
	}
	return stored, nil, nil
}
