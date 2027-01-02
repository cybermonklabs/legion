// Package agents holds the JSON shapes of what Dispatch's agents read and write of themselves.
package agents

import "time"

// UnsubscribeRequest is a request to an agent to end its subscription to some topics, which its own
// program has not reported as done.
type UnsubscribeRequest struct {
	EventID     string    `json:"event_id" doc:"The id that the request's message has on Envoy. The report of the request names it."`
	Topics      []string  `json:"topics" nullable:"false" doc:"The topics whose subscription the program ends."`
	RequestedAt time.Time `json:"requested_at"`
}
