package bus

import (
	"math"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// maxHeaderBlock is the largest header block nats-server stores: v2.15.1 refuses a message whose
// header block passes 65,535 bytes (server/stream.go, jetstream_batching.go).
const maxHeaderBlock = math.MaxUint16

// The two sources whose envelopes carry a sender's id as their SourceEventID and the source and that
// id as their dedupe key (contracts.DedupeKeyNamesTheUpstreamEvent): the GitHub and Slack webhook
// routes, the routes of webhook intake.
const (
	githubSource = "github"
	slackSource  = "slack"
)

// TokenMsgID is the publication id of an envelope of route, a GitHub or Slack delivery from
// senderID on topic, whose listener key would not fit in a header (envelopeMsgID):
// <route>:token:<token>:<topic>, token being the sender's token (SenderToken). It starts with the
// route and a colon, where every listener key of the two routes starts with the route and a dot
// (github.<X-GitHub-Delivery> or slack.<event_id>, then :<topic>), so the two forms never meet.
func TokenMsgID(route, senderID, topic string) string {
	return route + ":token:" + SenderToken(senderID) + ":" + topic
}

// envelopeMsgID is the publication id publishJetStream stores item under, header being the other
// headers the publish carries, for an envelope whose dedupe key names its upstream event: the
// listener's key, ForwardMsgID over the dedupe key and the topic, wherever the whole header block
// the publish sends under that key fits in maxHeaderBlock, so every key that fits is the one every
// listener has published under; and for a GitHub or Slack envelope whose block would pass it, which
// no server ever stored, its token key (TokenMsgID). DedupeKey and SourceEventID keep the raw id
// either way.
func envelopeMsgID(item contracts.Envelope, header nats.Header) string {
	key := ForwardMsgID(item.DedupeKey, item.Topic)
	if item.Source != githubSource && item.Source != slackSource {
		return key
	}
	if headerBlock(header, key) <= maxHeaderBlock {
		return key
	}
	return TokenMsgID(item.Source, item.SourceEventID, item.Topic)
}

// headerBlock is the length of the header block nats.go v1.55.0 writes for a message carrying
// header and the message id msgID (nats.MsgIdHdr, which js.PublishMsg sets): each header as
// nats.go measures it (Msg.Size of a message holding header alone), its version line and the blank
// line that end it where header holds none, and the message id's line, its name, value and framing.
// The block is measured rather than taken as the key and a constant, so a header a publish carries
// is counted.
func headerBlock(header nats.Header, msgID string) int {
	block := (&nats.Msg{Header: header}).Size()
	if block == 0 {
		block = len("NATS/1.0\r\n") + len("\r\n")
	}
	return block + len(nats.MsgIdHdr) + len(": ") + len(msgID) + len("\r\n")
}
