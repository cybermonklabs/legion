package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	TelemetryConfigured    = "configured"
	TelemetryNotConfigured = "not_configured"
	TelemetryFailed        = "failed"
)

const telemetryNotConfiguredNote = "telemetry not configured"

type TelemetryStatus struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

func TelemetryStatusOf(reader *telemetry.Reader, err error) TelemetryStatus {
	switch {
	case reader == nil:
		note := telemetryNotConfiguredNote
		return TelemetryStatus{State: TelemetryNotConfigured, Note: &note}
	case err != nil:
		note := "telemetry read failed: " + err.Error()
		return TelemetryStatus{State: TelemetryFailed, Note: &note}
	default:
		return TelemetryStatus{State: TelemetryConfigured}
	}
}
