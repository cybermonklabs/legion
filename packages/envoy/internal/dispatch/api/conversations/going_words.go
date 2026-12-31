package conversations

import "github.com/sjawhar/envoy/internal/dispatch/goingapi"

var goingMessageWords = map[string]string{
	"body": "message", "connected_only": "only while connected", "delivery": "delivery", "in_reply_to": "in reply to",
	"in_reply_to_block": "part replied to", "occurrence": "occurrence", "quote": "quote", "target": "recipient",
}

var goingDelivery = map[string]goingapi.Choice{"delivery": {Values: map[string]string{"steer": "a steer", "btw": "a BTW", "aside": "an aside"}, Default: "steer"}}
