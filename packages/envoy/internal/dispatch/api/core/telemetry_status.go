package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	TelemetryConfigured    = "configured"
	TelemetryNotConfigured = "not_configured"
	TelemetryFailed        = "failed"
)

const (
	telemetryNotConfiguredNote  = "telemetry not configured"
	telemetryPrivateProjectNote = "This board shows no time per stage and no averages, because the project is private."
	telemetryPrivateCardsNote   = "This board shows no time per stage for a card of a private project."
	telemetryFailedNote         = "telemetry read failed"
)

type TelemetryStatus struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

// TelemetryStatusOf is the status of a read that has no private project to leave out.
func TelemetryStatusOf(reader *telemetry.Reader, err error) TelemetryStatus {
	return telemetryStatusOf(reader, false, false, false, err)
}

func telemetryStatusOf(reader *telemetry.Reader, private, privateCards, misses bool, err error) TelemetryStatus {
	switch {
	case reader == nil:
		note := telemetryNotConfiguredNote
		return TelemetryStatus{State: TelemetryNotConfigured, Note: &note}
	case private:
		note := telemetryPrivateProjectNote
		return TelemetryStatus{State: TelemetryNotConfigured, Note: &note}
	case err != nil:
		note := telemetryFailedNote
		if !misses {
			note += ": " + err.Error()
		}
		return TelemetryStatus{State: TelemetryFailed, Note: &note}
	case privateCards:
		note := telemetryPrivateCardsNote
		return TelemetryStatus{State: TelemetryConfigured, Note: &note}
	default:
		return TelemetryStatus{State: TelemetryConfigured}
	}
}
