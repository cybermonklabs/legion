package api

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
)

const (
	holdRowUnread = "unread"
	holdRowNone   = "none"
)

type holdChange struct {
	s      *server
	w      http.ResponseWriter
	name   string
	from   string
	asked  natshold.Row
	stored bool
}

func (c *holdChange) answerChange(row natshold.Row) {
	slog.Info("broker: a "+c.name+" of the hold row was stored", c.fields()...)
	writeJSON(c.w, http.StatusOK, holdRowAnswer(row))
}

func (c *holdChange) refuseChange(status int, code, message string) {
	c.logRefused(code)
	writeHoldRefusal(c.w, status, code, message, nil)
}

func (c *holdChange) refuseChangeOnRow(status int, code, message string, conflict *natshold.Conflict) {
	c.logRefused(c.s.writeHoldConflict(c.w, status, code, message, conflict))
}

func (c *holdChange) failChangeUnavailable(doing string, err error) {
	c.logRefused("DATABASE_UNAVAILABLE")
	writeUnavailable(c.w, "DATABASE_UNAVAILABLE", doing, err)
}

func (c *holdChange) failChangeInternal(doing string, err error) {
	c.logRefused("INTERNAL")
	writeInternal(c.w, doing, err)
}

func (c *holdChange) logRefused(code string) {
	outcome := "refused"
	if c.stored {
		outcome = "stored, and its answer refused"
	}
	slog.Warn("broker: a "+c.name+" of the hold row was "+outcome, append([]any{"code", code}, c.fields()...)...)
}

func (c *holdChange) fields() []any {
	return answer.ClipFields([]any{
		"hold", c.asked.HoldID, "from", c.from, "to", c.asked.Phase, "gen", c.asked.Gen, "operator", c.asked.UpdatedBy, "reason", c.asked.Reason,
	})
}
