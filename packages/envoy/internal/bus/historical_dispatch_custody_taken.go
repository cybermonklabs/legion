package bus

import (
	"strings"

	"github.com/nats-io/nats.go"
)

// ControllerHistoricalMailTakenOperation records that a session took a copy Dispatch released from
// historical mail custody to its direct mailbox. The request is a ControllerArchitectReturnRequest
// whose StreamID and Sequence place the copy the session took and whose MessageID is the release's
// custody permit; the answer is a ControllerArchitectReturnAnswer.
const ControllerHistoricalMailTakenOperation = "historical-mail-taken"

// HistoricalMailReleasePermit returns the custody permit of a copy Dispatch released from historical
// mail custody to the direct mailbox of sessionID, read from the headers the broker stored with it.
func HistoricalMailReleasePermit(subject, sessionID string, header nats.Header) (string, bool) {
	if addressed, direct := HistoricalDirectMailboxSession(subject); !direct || addressed != sessionID || header == nil {
		return "", false
	}
	permit := header.Get(batchID)
	if !strings.HasPrefix(permit, "historical-mail-") || header.Get(batchSequence) != "2" || header.Get(batchCommit) != "1" {
		return "", false
	}
	return permit, true
}
