package workflow

import "slices"

type ReviewDecision struct {
	State    string
	Head     string
	Refused  string
	Deferred DeferredStuck
}

type DeferredStuck struct {
	Repo    string
	Number  int64
	Head    string
	Record  string
	Version int64
}

type ReviewRead struct {
	Claim string
	Head  string
	Entry int64
}

type MergeForward struct {
	Head      string
	Role      string
	Phase     Phase
	Own       bool
	Withdrawn bool
	Landed    string
}

func reviewedConflictingHead(row Row, pr PullRequest) bool {
	return pr.State == PullRequestOpen && pr.ConflictingHead != "" && pr.ConflictingHead == pr.Head &&
		row.Record != "" && row.Commit == pr.Head && row.Decision.State == ""
}

func owedMergeForward(s State, t Task, pr PullRequest, at Phase) bool {
	mf := pr.MergeForward
	if pr.State != PullRequestOpen || mf.Head == "" || mf.Head != pr.Head || mf.Landed != "" {
		return false
	}
	asked := mf.Role
	if asked == "" {
		asked = Implementer
	}
	switch {
	case mf.Withdrawn:
		return false
	case asked == Merger:
		return at == Merging
	case mf.Own:
		step, ok := stepAt(t, t.At)
		return at == mf.Phase && ok && step.Role == asked
	}
	return true
}

func keepsOneCommit(s State, role string) bool {
	legion := []string{Architect, Planner, Implementer, Tester, Reviewer, Merger}
	return !slices.Contains(legion, role) && !slices.Contains(s.PlanRoles, role)
}
