// Package graph holds values of Dispatch that the dispatch-graph module owns
// (.dispatch/architecture/dispatch-graph.md claims this package): the limits, codes,
// patterns and names that packages/contracts states once and scripts/gen-go.ts writes into
// values_generated.go, so a change to one rebuilds only the code that reads it.
//
// It also holds the rules a step record and a rating of the plan are held to (step_answers.go,
// plan_rating.go, step_place.go), which the workflow store applies and the Legion daemon reads
// through github.com/sjawhar/envoy/steprecord.
package graph
