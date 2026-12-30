package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	telemetryConfigured    = "configured"
	telemetryNotConfigured = "not_configured"
	telemetryFailed        = "failed"
)

const (
	telemetryNotConfiguredNote  = "telemetry not configured"
	telemetryPrivateProjectNote = "This board shows no time per stage and no averages, because the project is private."
)

type telemetryStatus struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

func telemetryStatusOf(reader *telemetry.Reader, private bool, err error) telemetryStatus {
	switch {
	case reader == nil:
		note := telemetryNotConfiguredNote
		return telemetryStatus{State: telemetryNotConfigured, Note: &note}
	case private:
		note := telemetryPrivateProjectNote
		return telemetryStatus{State: telemetryNotConfigured, Note: &note}
	case err != nil:
		note := "telemetry read failed: " + err.Error()
		return telemetryStatus{State: telemetryFailed, Note: &note}
	default:
		return telemetryStatus{State: telemetryConfigured}
	}
}
