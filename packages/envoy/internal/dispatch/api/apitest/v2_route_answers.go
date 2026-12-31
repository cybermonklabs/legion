//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
)

func TourLoginRecord(record, state string) wire.RecordResponse {
	return wire.RecordResponse{
		RecordID: record, Kind: "launcher_credential", State: state, Approver: "alice",
		Identifiers: []string{"tour-host"}, Reason: "the tour's machine", RulesVersion: "tour",
		ExpiresAt: time.Now().UTC().Add(time.Hour), RequestedAt: time.Now().UTC(),
	}
}
