package eventkit

import (
	"bytes"

	"github.com/sjawhar/envoy/internal/contracts"
)

func WithoutIssueEligibility(stored []byte) ([]byte, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(stored), []byte("{")) {
		return stored, nil
	}
	return contracts.WithoutMembers(stored, "eligible", "unmet_blockers")
}
