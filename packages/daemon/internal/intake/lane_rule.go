package intake

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/laneaccept"
)

// laneRefusedLine is the line a message refused by the lane's rule writes (consumerRun.laneRefused).
const laneRefusedLine = "intake: a message on Dispatch's or GitHub's lane is no publish of that lane's publisher; it was acknowledged and not applied"

// The readers a refusal is counted for: the Dispatch durable's issue intake, which takes Dispatch's
// lane (issue events and project updates), and the GitHub durable's repository intake.
const (
	issueReader      = "daemon_issue"
	repositoryReader = "daemon_repository"
)

// laneReader is the reader of a message on subject, a subject laneaccept covers.
func laneReader(subject string) string {
	if strings.HasPrefix(subject, githubLanePrefix) {
		return repositoryReader
	}
	return issueReader
}

const githubLanePrefix = "notifications.github."

// laneRefusals counts, for one durable consumer, the messages the lane's rule refused, by reader
// and reason. It is safe for use by several goroutines at once, and a nil one counts nothing.
type laneRefusals struct {
	mu     sync.Mutex
	counts map[laneRefusal]uint64
}

type laneRefusal struct {
	reader string
	reason laneaccept.Reason
}

// add counts one refusal of reason for reader and answers the running count of the two.
func (l *laneRefusals) add(reader string, reason laneaccept.Reason) uint64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.counts == nil {
		l.counts = map[laneRefusal]uint64{}
	}
	key := laneRefusal{reader, reason}
	l.counts[key]++
	return l.counts[key]
}

// laneRefused applies the lane's rule (laneaccept.Notification) to a message on Dispatch's lane
// or GitHub's lane, before anything decodes it. Any user that may make a JetStream API request
// can have the notification stream store a copy of its choosing there, by naming a lane subject as
// the reply of a direct get of a key it wrote; such a copy carries the direct get's headers, or
// none, and so never the Nats-Msg-Id the lane's publisher puts on its envelope. A message the rule
// refuses is counted for its reader and reason, logged at WARN with the running count, and
// acknowledged, its open failure deleted where it may have one, with nothing applied, recorded or
// given up: refused says so, and handled whether the acknowledgement was sent. Every other message
// is not refused, and goes on to its decode. A genuine message stored again, by a pull with its
// reply on its own subject, passes the rule, since it is the publisher's message: its fact is
// applied once by its id in processed_events.
func (r consumerRun) laneRefused(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata) (refused, handled bool) {
	subject := message.Subject()
	if !laneaccept.Covers(subject) {
		return false, false
	}
	header := message.Headers()
	_, reason := laneaccept.Notification(subject, header, message.Data())
	if reason == laneaccept.OK {
		return false, false
	}
	reader := laneReader(subject)
	attributes := []any{"reader", reader, "reason", string(reason), "refused_count", r.lane.add(reader, reason), "msg_id", header.Get(nats.MsgIdHdr)}
	if reason == laneaccept.DirectGetHeader {
		// The stream and subject a direct get answered from name the key its requester wrote.
		attributes = append(attributes, "direct_get_stream", header.Get("Nats-Stream"), "direct_get_subject", header.Get("Nats-Subject"))
	}
	logMessage(r.spec.Logger, slog.LevelWarn, laneRefusedLine, message, attributes...)
	return true, acknowledged(ctx, message, metadata, r, r.mayHaveFailed(metadata), false)
}

// errLaneRefused is the error of a replay of a give-up whose message the lane's rule refuses
// (storedLaneReason): no release applies it, so the record stays open for the operator to discard.
var errLaneRefused = errors.New("the lane's rule refused the message, which is no publish of its lane's publisher; discard it")

// storedLaneReason is the lane's rule applied to a message a give-up record keeps: its subject,
// its header block as record.IntakeHeaders wrote it, and its payload. A subject the rule does not
// cover is OK; a header block that does not decode is read as none, which carries no id.
func storedLaneReason(subject string, headers, payload []byte) laneaccept.Reason {
	if !laneaccept.Covers(subject) {
		return laneaccept.OK
	}
	var header nats.Header
	if len(headers) > 0 {
		if decoded, err := nats.DecodeHeadersMsg(headers); err == nil {
			header = decoded
		}
	}
	_, reason := laneaccept.Notification(subject, header, payload)
	return reason
}
