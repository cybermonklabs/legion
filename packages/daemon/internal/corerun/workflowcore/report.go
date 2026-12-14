package workflowcore

import (
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// ReportOf is the core's report of fact, the completion the route applies under key, its event key;
// fact.Issue is the subject the runner applies it to. The fact's generation is the run the claim
// serves, which the route took as the issue's, and a fact naming a handoff record is one whose
// record Dispatch took. AttestationRead reaches no field: this core holds no attestation.
func ReportOf(key string, fact intake.HandoffComplete) workflow.Report {
	r := workflow.Report{Key: key, Claim: string(fact.Claim), Role: string(fact.Role), Task: fact.Task,
		Generation: int64(fact.Generation), Serving: int64(fact.Generation), Entry: fact.Entry, Commit: fact.Commit,
		Verdict: fact.Verdict, Summary: fact.Summary, ReturnTo: int64(fact.ReturnTo), FailedTasks: fact.FailedTasks,
		Body: fact.Report, Record: fact.HandoffRecord, Version: int64(fact.HandoffVersion), Session: fact.Session,
		GitHubUnread: fact.GitHubUnread, MustRate: fact.MustRate}
	if fact.HandoffRecord != "" {
		r.Write = workflow.WriteWritten
	}
	if fact.PlanRating != nil {
		r.Rating, r.Reason = int64(fact.PlanRating.Rating), fact.PlanRating.Reason
	}
	return r
}
