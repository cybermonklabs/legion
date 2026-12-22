package workflowcore

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// ReportOf is the core's report of fact, the completion the route applies under key, its event key;
// fact.Issue is the subject the runner applies it to. A fact naming a handoff record is one whose
// record Dispatch took. The commit is the one the store keeps (storetext.Text), since the core
// compares it with kept receipts and rows.
func ReportOf(key string, fact intake.HandoffComplete) workflow.Report {
	r := workflow.Report{Key: key, Claim: string(fact.Claim), Role: string(fact.Role), Task: fact.Task,
		Generation: int64(fact.Generation), Serving: int64(fact.Serving), ClaimHolds: fact.ClaimHolds, Entry: fact.Entry,
		Commit: storetext.Text(fact.Commit), Verdict: fact.Verdict, Summary: fact.Summary, ReturnTo: int64(fact.ReturnTo),
		FailedTasks: fact.FailedTasks, Body: fact.Report, Record: fact.HandoffRecord, Version: int64(fact.HandoffVersion),
		Session: fact.Session, GitHubUnread: fact.GitHubUnread, OwnClaim: fact.OwnClaim}
	if fact.PlanRating != nil {
		r.Rating, r.Reason = int64(fact.PlanRating.Rating), fact.PlanRating.Reason
	}
	if read := fact.AttestationRead; read != nil {
		r.Read = workflow.AttestationRead{Task: read.Task, Position: int64(read.Position), Entry: read.Entry,
			Attempt: int64(read.Attempt), Head: read.Head, Inputs: inputsOf(read.Inputs)}
	}
	if parts := fact.Parts; parts != nil {
		// The caller reports a joined head, not a verdict. The core checks the
		// parts read before advancing the stand-in as a passed step.
		if fact.Role == claim.RoleSubOwner && r.Verdict == "" {
			r.Verdict = workflow.VerdictPass
		}
		r.Parts = &workflow.PartsRead{Head: parts.Head, Missing: parts.Missing}
		for _, in := range parts.Inputs {
			r.Parts.Inputs = append(r.Parts.Inputs, workflow.PartInput(in))
		}
		for _, b := range parts.Bound {
			r.Parts.Bound = append(r.Parts.Bound, workflow.BoundPart(b))
		}
	}
	return r
}

// inputsOf is heads, a map of task to head, as the core's list of inputs in key order; nil for none.
func inputsOf(heads map[string]string) []workflow.Input {
	var inputs []workflow.Input
	for key, head := range heads {
		inputs = append(inputs, workflow.Input{Key: key, Head: head})
	}
	slices.SortFunc(inputs, func(x, y workflow.Input) int { return cmp.Compare(x.Key, y.Key) })
	return inputs
}
