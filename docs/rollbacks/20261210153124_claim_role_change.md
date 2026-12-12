20261210153124_claim_role_change adds the column `claims.role_change`, the record that a claim took another role and whether its agent has been told that the GitHub tokens of its earlier role are no longer its to use, null on every row; it touches none of the six columns the phase entry's block drops, so that block holds over it; a rollback past it runs the way back its header gives in [the release rollback order](20261207052831_step_runs.md#release-rollback-order), which takes `refusedPod` off each queued supervise row, drops the column and deletes its version row, so that the roll-forward adds the column again, null on every row ([Rolling back the release that records a claim's role change](#rolling-back-the-release-that-records-a-claims-role-change)).

#### Rolling back the release that records a claim's role change

This release's migration `20261210153124_claim_role_change.up.sql` adds the column `claims.role_change`, null on every row.

One agent of an issue keeps one claim across the roles of its steps: a claim that runs nothing takes the role of its agent's next step, of the production check's look it is started for, or of the retro after the issue's close.
It keeps its session where its next launch resumes on Oh My Pi; a launch on Claude Code as another role than the session ran as, or on another backend than the session ran on, starts the agent in a fresh session on the same claim.
A session the claim keeps can hold in its transcript a GitHub token of the earlier role's App that the agent printed, which GitHub accepts for up to an hour.
`claims.role_change` records that the claim took another role and whether its agent has been told so: the first prompt the agent takes in its new role says every such token is no longer its to use and that its gh and git now act as the new role's App, and the turn that takes that prompt marks the record told.

The release before this one names each column of `claims` it reads and writes, so it neither reads nor writes `role_change`, and every row it inserts takes null.
A daemon of this release reads and writes the column with every claim, so it fails every read and write of a claim once the way back has dropped it: every daemon on the database rolls back together.
This release also records in `claims.session_run` the role and the backend each session last ran as, under the keys `role` and `backend`: the release before decodes `session_run` with plain `json.Unmarshal`, so it ignores both keys and drops them at its next write of the claim.
A session whose run names neither, as every session the release before recorded, is judged at its next launch on what that release's record shows, and that launch records both again.
Its backend is the one its session file shows: Claude Code for a file of the shape Claude Code writes its transcripts in, `<CLAUDE_CONFIG_DIR>/projects/<cwd>/<session>.jsonl`, and Oh My Pi for any other file.
Its role is the role its claim held before the first role change this release made that the agent has not yet been told of, and otherwise the role the claim holds, since the release before never changes a claim's role.
So the roll-forward starts a session fresh only where its launch runs on another backend than that session ran on, or on Claude Code as another role than it ran as.

This release also writes a new key of a supervise start, `refusedPod`, the uid of the issue pod whose refusal of a claim's launch queued the start: a pod whose launcher of the claim's slot was built before the credential wait or before role-init by the start's role refused a launch that would start the slot as another App or another role.
An earlier release refuses a queued row that carries it.

At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back in the migration's header (`migrations.WayBack`): it takes `refusedPod` off each queued supervise row, drops `claims.role_change` and deletes the migration's version row, so the roll-forward's `Migrate` runs this file again and adds the column, null on every row.
It ships with the release that stores step runs, so run it where [the release rollback order](20261207052831_step_runs.md#release-rollback-order) places it, in the reverse of the store's recorded application order, only where recorded and absent from the destination release.
The way back leaves `claims.role` unchanged.
What the way back costs is each record not yet told: the agent of a claim that took another role before the rollback is not told after the roll-forward that the tokens of its earlier role are no longer its to use.
The record of the change goes with the column too, so where the release before has written such a claim since, its session reads after the roll-forward as one that ran as the role the claim holds, and a launch on Claude Code resumes it rather than start a fresh session.
