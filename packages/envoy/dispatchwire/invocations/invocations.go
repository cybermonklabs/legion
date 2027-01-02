// Package invocations holds the wire shape of a named invocation's step, which Dispatch names in a
// refusal of a later step.
package invocations

// Step is one step key of an invocation that wrote. State is in_flight, answered, committed or
// recovered, and Status is the HTTP status of an answered step, nil for every other state.
type Step struct {
	Key    string `json:"key" required:"true"`
	State  string `json:"state" required:"true" enum:"in_flight,answered,committed,recovered"`
	Status *int   `json:"status" required:"true"`
}
