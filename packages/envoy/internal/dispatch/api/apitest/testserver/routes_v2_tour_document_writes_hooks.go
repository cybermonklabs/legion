//go:build testhooks

package testserver

import "net/http"

func init() { addTourSteps("document-writes", documentWriteTourSteps) }

func documentWriteTourSteps() []TourStep {
	var steps []TourStep
	for _, step := range documentsTourSteps() {
		if step.Method != http.MethodGet && step.Pattern == "/artifacts/{id}" {
			step.Pattern = "/documents/{id}"
			steps = append(steps, step)
		}
	}
	return steps
}
