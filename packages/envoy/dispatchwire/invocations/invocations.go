// Package invocations holds the wire shapes of a named invocation's steps, which Dispatch answers
// on GET /api/v2/me/invocations/{id} and names in a refusal of a later step.
package invocations

// Response is what a caller's invocation id holds. Digest is nil, and Steps holds only the step
// keys the read named, for an id that is no live invocation of the caller's.
type Response struct {
	ID     string  `json:"id" required:"true"`
	Digest *string `json:"digest" required:"true"`
	Steps  []Step  `json:"steps" required:"true" nullable:"false"`
}

// Step is one step key of an invocation. State is none, in_flight, answered, committed or
// recovered, and Status is the HTTP status of an answered step, nil for every other state.
type Step struct {
	Key    string `json:"key" required:"true"`
	State  string `json:"state" required:"true" enum:"none,in_flight,answered,committed,recovered"`
	Status *int   `json:"status" required:"true"`
}
