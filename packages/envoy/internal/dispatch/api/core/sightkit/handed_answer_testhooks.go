//go:build testhooks

package sightkit

import "net/http"

type handedHooks struct {
	report func(problem string) (fails bool)
}

func (h *handedHooks) broken(problem string) bool { return h.report == nil || h.report(problem) }

// ReportBrokenHandOverForTest gives report what the handler of r does against the rules of a hand-over. The request
// answers 500 where report is true, as it does without a report, and ends as it does in production where report is false.
func ReportBrokenHandOverForTest(r *http.Request, report func(problem string) (fails bool)) {
	if handed, _ := r.Context().Value(HandedAnswerKey{}).(*HandedAnswer); handed != nil {
		handed.hooks.report = report
	}
}
