package api

// 20261214094821 backlog-pause: a person's or the project controller's move of an issue in the
// workflow to backlog pauses it (R36 of the agent controller's requirements): the issue keeps its
// generation, plan, tasks, steps and claims; a role's shim pushes each working copy's unpushed
// commits and edits to origin, on the branch `legion-saved/<KEY>/<working copy>`; then its agents
// stop with their sessions kept, its pod goes and its slot is given back. A todo brings it back at
// the same place once admission gives it a slot, and its launches put each working copy back on
// its saved branch. Each issue of `GET /legion/v1/state` and of `GET /legion/v1/issues/{key}/record`
// gains `backlog`, `{pausedAt, savedAt?, saveFailure?}` (`api.BacklogView`, projected from the
// record's `issues.backlog_paused_at`, `backlog_saved_at` and `backlog_save_failure`,
// record.Issue.Backlog): absent where no pause stands; `savedAt` absent while the save has still
// to succeed; `saveFailure` says why the pause's work is not yet safe on origin, a failed save or
// work its pod holds from after the save, which keeps the pod and the slot. The issue keeps its
// slot until the close of its pod finds nothing unsaved. The migration 20261214120200_backlog_pause
// adds the columns. Why: a paused issue runs no agent and, until its work is safe, holds a slot,
// and without the key a reader of the state cannot
// tell either from a fault. The owning architect's backlog
// write on its child is set back like any other session's status write, with a notice that only a
// person or the project controller pauses work. A caller whose contract (the one it states, else
// its pod's) is below this entry is served each issue without `backlog` on both routes (the
// entry's band, `withoutBacklog`), since a reader of an older contract parses the issue with a
// strict schema and would refuse the whole body for a key it does not name. The key holds no
// enumerated field. `packages/contracts/src/legion-api.ts` mirrors it on `legionIssue`, optional.
// No route, no request and no other key or value of any answer moves.
//
// backlogPauseContract is this entry's id, never a contract number: each build numbers the entry
// by its place in main's merge order (entryNumber), and every row below names the entry by this
// constant, so no line moves when another entry merges before it.
const backlogPauseContract = 20261214094821

func init() {
	registerEntry(contractEntry{
		id: backlogPauseContract, slug: "backlog-pause",
		bands: []stateNarrowing{
			{contract: backlogPauseContract, issue: withoutBacklog, dropped: "the issues' backlog"},
		},
	})
}

// withoutBacklog is the issue with no `backlog`, the one key backlogPauseContract added to each
// issue. It is a pointer with `omitempty`, so nil takes the key off, and the band reports a move
// only for an issue that carries it. Issue is a value, so the state the source answered is left as
// it was.
func withoutBacklog(issue Issue) (Issue, bool) {
	moved := issue.Backlog != nil
	issue.Backlog = nil
	return issue, moved
}
