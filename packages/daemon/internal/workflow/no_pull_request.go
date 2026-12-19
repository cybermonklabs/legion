package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task with no step implementer that needs no task has no pull request (plan.Supported), such as
// the owner's acceptance alone on a root whose code all lands in its children. Its move into its
// merge finds none, so nothing merges: the task is done where it stands, and the issue waits in
// verifying until its close waits for nothing, as a merged issue does. This file is that rule as
// a step of the transition table, which reads only the snapshot the engine gives it
// (Snapshot.HasPullRequest); the engine applies the row (enterUnmerged).

// hasPullRequest and noPullRequest are the guards of the two rows of a move into the merge
// (intoMerge). The engine reads a task that can have a pull request as having one
// (opensNoPullRequest), so a pull request whose record has not come yet merges as before.
func hasPullRequest(s Snapshot) bool { return s.HasPullRequest }
func noPullRequest(s Snapshot) bool  { return !s.HasPullRequest }

// opensNoPullRequest says whether w's task is one no pull request is opened for: a stored task
// with no step of the type implementation that needs no task.
func (w Walk) opensNoPullRequest() bool {
	return w.Stored && len(w.Needs) == 0 && record.OwnersRetro(w.Steps)
}

// intoMerge is the rows of row, the move of the task that merges into merging out of the step or
// the retro before it, whose own guard admits every snapshot: the move itself where the issue has
// a pull request, and where it has none the move into verifying, the task done where it stands.
func intoMerge(row Row) []Row {
	none := Row{From: row.From, Trigger: row.Trigger, Guard: noPullRequest, To: phase.Verifying, FromPlace: row.FromPlace,
		ToPlace: row.FromPlace, Effects: []EffectKind{EffectNotice}}
	row.Guard = hasPullRequest
	return []Row{row, none}
}

// closesUnmerged says whether r is the move of a task with no pull request into verifying in
// place of its merge (intoMerge).
func (r Row) closesUnmerged() bool {
	return r.To == phase.Verifying && r.FromPlace.Kind != record.PlaceMerge
}
