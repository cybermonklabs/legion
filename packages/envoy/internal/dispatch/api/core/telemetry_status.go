package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

const (
	telemetryConfigured    = "configured"
	telemetryNotConfigured = "not_configured"
	telemetryFailed        = "failed"
)

const (
	telemetryNotConfiguredNote  = "telemetry not configured"
	telemetryPrivateProjectNote = "This board shows no time per stage and no averages, because the project is private."
	telemetryPrivateCardsNote   = "This board shows no time per stage for a card of a private project."
	telemetryFailedNote         = "telemetry read failed"
)

type telemetryStatus struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

func telemetryStatusOf(reader *telemetry.Reader, private, privateCards, misses bool, err error) telemetryStatus {
	switch {
	case reader == nil:
		note := telemetryNotConfiguredNote
		return telemetryStatus{State: telemetryNotConfigured, Note: &note}
	case private:
		note := telemetryPrivateProjectNote
		return telemetryStatus{State: telemetryNotConfigured, Note: &note}
	case err != nil:
		note := telemetryFailedNote
		if !misses {
			note += ": " + err.Error()
		}
		return telemetryStatus{State: telemetryFailed, Note: &note}
	case privateCards:
		note := telemetryPrivateCardsNote
		return telemetryStatus{State: telemetryConfigured, Note: &note}
	default:
		return telemetryStatus{State: telemetryConfigured}
	}
}
