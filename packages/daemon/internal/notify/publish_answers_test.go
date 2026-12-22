package notify

// capturedAnswersDir holds the answers of the listener's publish route to a role publish request,
// one <id>.json each (testdata/publish/README.md says the layout and how each fixture was captured
// from a live listener).
const capturedAnswersDir = "testdata/publish"

// capturedAnswerRule is how Publish reads a captured answer of the publish route.
type capturedAnswerRule struct {
	reading capturedReading
}

// capturedAnswerRules are the captured answers of the publish route to a role publish request,
// keyed by fixture id, used by TestPublishSendsTheCapturedRequest and
// TestPublishAnswersTheHolderTheListenerForwardedTo.
var capturedAnswerRules = map[string]capturedAnswerRule{
	"503-starting":                            {reading: readRetried},
	"401-unauthorized":                        {reading: readFinal},
	"503-identity-unchecked":                  {reading: readRetried},
	"421-host":                                {reading: readFinal},
	"413-body":                                {reading: readMessageRefused},
	"200-holder":                              {reading: readHolder},
	"200-duplicate":                           {reading: readHolder},
	"404-unclaimed":                           {reading: readNoHolder},
	"404-lapsed-unresponsive":                 {reading: readUnresponsive},
	"404-lapsed-gone":                         {reading: readNoHolder},
	"403-capability":                          {reading: readRefusedByHolder},
	"403-publish-denied":                      {reading: readPublishDenied},
	"413-forward-too-large":                   {reading: readMessageRefused},
	"413-forward-relay-room":                  {reading: readMessageRefused},
	"500-claim-unreadable":                    {reading: readRetried},
	"503-bus-unanswered":                      {reading: readRetried},
	"503-maybe-stored-in-process":             {reading: readRetried},
	"503-stored-copy-unreadable":              {reading: readRetried},
	"503-stored-copy-unreadable-maybe-stored": {reading: readRetried},
	"504-delivery-failed":                     {reading: readNotDelivered},
	"504-receipt-timeout":                     {reading: readNotDelivered},
	"409-stream-refused":                      {reading: readStreamRefused},
	"503-keep-failed":                         {reading: readRetried},
	"503-keep-failed-maybe-stored":            {reading: readRetried},
}
