// Package intake applies durable Envoy notifications and Go API observations.
// The shared wake reader remains active; the project reader applies only wakes
// above the retained boundary in the committed stream.
package intake
