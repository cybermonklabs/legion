package notify

// capturedAnswersDir holds the answers of the listener's publish route to a role publish request,
// one <id>.json each (testdata/publish/README.md says the layout and how each fixture was captured
// from a live listener).
const capturedAnswersDir = "testdata/publish"

// capturedAnswerRule is how Publish reads one captured answer of the route.
type capturedAnswerRule struct {
	reading capturedReading
}

// capturedAnswerRules are the answers of the publish route to a role publish request, by id,
// and how Publish reads each one. The fixtures' listener commits are in testdata/publish/README.md.
// The route's answers come from packages/envoy/cmd/listener: apiauth.go's apiAuth and
// refuseIdentityToken, starting_gate.go's refuse, body_limit.go's readAPIBody, api.go's
// publishHandler and writeBusUnavailable, confirmed.go's roleSend, role_holder.go's
// writeRoleHolderError and writeRoleClaimUnreadable, and, for the two 413s of a message past the
// server's max payload, api.go's refuseTooLargeToPublish and confirmed.go's roleSend.refused.
// The older listener's 504 receipt_timeout is also retained.
// A change of the route's answers to this request is a change of this list and of its fixtures.
//
// 413-too-large-before-role and 413-forward-too-large are one answer from two places: the 413
// that writeBusUnavailable writes for bus.ErrTooLarge, in pastMaxPayload's words.
// refuseTooLargeToPublish refuses an envelope past the server's max payload as the route builds
// it, before the role is resolved; roleSend.refused answers the forward's own refusal of an
// envelope within that bound which the forward's dedupe key and Nats-Msg-Id header take past it.
// No member or word of the answer tells the two apart, only the size its error names against the
// request's own: capture.sh sends each a request on its own side of the bound
// (testdata/publish/README.md), and Publish reads both as ErrMessageRefused.
//
// The list holds no 400-forward-refused, the 400 that roleSend answers to a forward whose holder's
// agent subject NATS does not accept (bus.ErrInvalidSubject). No session can hold an id whose
// agent subject is invalid, so the route never gives that answer to this request: nats.go refuses
// such an id as a key ("nats: invalid key"), and the NATS server stores no record published to
// its subject ("no responders available"), as testdata/publish/README.md says.
var capturedAnswerRules = map[string]capturedAnswerRule{
	"503-starting":                            {reading: readRetried},
	"401-unauthorized":                        {reading: readRetried},
	"503-identity-unchecked":                  {reading: readRetried},
	"421-host":                                {reading: readRetried},
	"413-body":                                {reading: readMessageRefused},
	"200-holder":                              {reading: readHolder},
	"200-duplicate":                           {reading: readHolder},
	"404-unclaimed":                           {reading: readNoHolder},
	"404-lapsed-unresponsive":                 {reading: readUnresponsive},
	"404-lapsed-gone":                         {reading: readNoHolder},
	"403-capability":                          {reading: readRefusedByHolder},
	"403-publish-denied":                      {reading: readPublishDenied},
	"413-too-large-before-role":               {reading: readMessageRefused},
	"413-forward-too-large":                   {reading: readMessageRefused},
	"500-claim-unreadable":                    {reading: readRetried},
	"503-bus-unanswered":                      {reading: readRetried},
	"503-maybe-stored-in-process":             {reading: readRetried},
	"503-stored-copy-unreadable":              {reading: readRetried},
	"503-stored-copy-unreadable-maybe-stored": {reading: readRetried},
	"504-delivery-failed":                     {reading: readNotDelivered},
	"504-receipt-timeout":                     {reading: readNotDelivered},
}
