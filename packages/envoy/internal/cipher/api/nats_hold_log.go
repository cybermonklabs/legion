package api

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
)

const (
	holdRowUnread = "unread"
	holdRowNone   = "none"
)

func logHoldStored(change, from string, stored natshold.Row) {
	slog.Info("broker: a "+change+" of the hold row was stored", holdChangeFields(from, stored)...)
}

func logHoldRefused(change, code, from string, asked natshold.Row) {
	slog.Warn("broker: a "+change+" of the hold row was refused", append([]any{"code", code}, holdChangeFields(from, asked)...)...)
}

func holdChangeFields(from string, row natshold.Row) []any {
	return answer.ClipFields([]any{
		"hold", row.HoldID, "from", from, "to", row.Phase, "gen", row.Gen, "operator", row.UpdatedBy, "reason", row.Reason,
	})
}
