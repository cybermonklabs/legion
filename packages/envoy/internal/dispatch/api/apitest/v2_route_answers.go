//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
)

func TourLoginRecord(record, state string) cipherwire.RecordResponse {
	return cipherwire.RecordResponse{
		RecordID: record, Kind: "launcher_credential", State: state, Approver: "alice",
		Identifiers: []string{"tour-host"}, Reason: "the tour's machine", RulesVersion: "tour",
		ExpiresAt: time.Now().UTC().Add(time.Hour), RequestedAt: time.Now().UTC(),
	}
}
