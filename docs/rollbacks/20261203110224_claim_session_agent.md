20261203110224_claim_session_agent adds the column `claims.session_agent`, the agent whose session a claim holds, and the function `claim_agent_from_steps`, and a rollback past it runs the way back its header gives ([Rolling back the release that records the agent of a claim's session](#rolling-back-the-release-that-records-the-agent-of-a-claims-session)).
It records on each claim the agent of its latest kept start or of the latest plan row of its name.
It touches none of the six columns the phase entry's block drops, so that block holds over it.
That way back takes the key `agent` off each queued `supervise` row and drops the function, the column and the version row.
First follow [the release rollback order](20261207052831_step_runs.md#release-rollback-order), from `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`, before older main releases.
Then run next change follows repo, pull requests by repository and number, step commits, the status-write-ids conversion for each project, sign-off wake, release claims, pod resume claim, step suspension, production check of each merge, claim launch failure times, release holds, claim start, cap prompt, stacked merge snapshots, tree run, delivery branch, waited starts, step wait and held task, each only where recorded and absent from the destination release.
It runs this way back after them and before that of 20261203085337_phase_step_key.

#### Rolling back the release that records the agent of a claim's session

This release's migration `20261203110224_claim_session_agent.up.sql` adds `claims.session_agent`, the identity of the agent whose session the claim holds:
`key:<key>` for a keyed step and `step:<place>:<task>` otherwise.
A later version of a plan can give the name a stopped task's agent ran under to a new agent, and the column is what says which of the two the claim's session is, so the new agent starts in a session of its own and an agent that comes back to its own step resumes its own.
A claim an earlier release made records the agent that ran on it last, where the earlier release kept its latest start (`step_starts`:
the claim's token, the moment and the start's record, which names the generation, read at the place the start names and checked against the name that place's plan row holds);
else the agent the plan's rows give its name last (the latest row of the name, leaving out the owner's rows and rows that hold no name).
Either is written in the form a start names an agent by, `key:<key>` or `step:<place>:<task>`;
a claim whose name no start and no row gives records no agent, and the next start that brings it back takes its session.
So the agent that ran on the claim keeps its session, and the first start of any other agent that reaches the claim, a new agent that a later version gives the name, or an agent the rows named that had not started, starts a session of its own;
a `supervise` start the earlier release queued, which names no agent, and that makes its claim after the upgrade records on that claim the agent the same rule gives it then (`claim_agent_from_steps`, the database function the migration defines and fills the claims by).
What the record costs: where no start the earlier release kept names the agent that ran on a claim last (a run older than `step_starts`, or a place whose plan row a later version replaced), the claim records the agent the rows give its name last, so where that agent had not started at the upgrade, its first start resumes the session of the agent that ran on the claim before it, as the earlier release did, and that earlier agent, named again, starts a session of its own.
This release also reads the key `agent` of a `supervise` start, the agent of the start's step (`record.SuperviseRequest.Agent`).
An earlier release names each column of `claims` it reads and writes, so the column stands unread, but it decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and knows no such key, so a start left queued with it fails its decode at every attempt, and so does every read of its role's runs.
The migration writes no queued row, so a daemon on the earlier release, of any project on the database, reads each row it finds at the upgrade as that release wrote it;
it fills the claims of every project, as a migration runs once for each database and names no project, and the earlier release reads no column it does not name.

At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back in the migration's header (`migrations.WayBack`): it takes the key `agent` off each queued `supervise` row and leaves every other key, drops the function `claim_agent_from_steps` and the column, and deletes the migration's version row, so the roll-forward's `Migrate` adds the column and the function again and records the agents again.
A rollback runs the newer releases' ways back first, regardless of their migration stamps.
Run this one after the required ways back of `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`, then the older main releases in [the release rollback order](20261207052831_step_runs.md#release-rollback-order) and the sequence above.
Run it before `20261203085337_phase_step_key.up.sql` ([Rolling back the release that keys a phases row by its step](20261203085337_phase_step_key.md#rolling-back-the-release-that-keys-a-phases-row-by-its-step)), then run the remaining older releases' ways back.
The cap prompt's way back ([Rolling back the release that keeps the cap's prompt for its agent](20261204085751_cap_prompt.md#rolling-back-the-release-that-keeps-the-caps-prompt-for-its-agent)) deletes each queued `cap_prompt` row, then that kind's row of `outbox_kinds`, and that migration's version row.
What the way back costs is the record of each claim's agent and each stripped start's agent: the earlier release resumes the session a claim holds for whichever step's agent it starts next, and after the roll-forward a claim records only the agent its latest kept start or the plan's rows give it, or none, so the next start of that agent, or of any agent where it records none, resumes the session it holds and records that agent.
So a claim whose session was another agent's at the rollback, a step of a new agent that had not started yet, is resumed for the new agent once.
`claims.abandoned_session` carries a new key the roll-forward cannot restore, the agent whose session was left behind (`supervise.AbandonedSession.Agent`): the earlier release reads that column with a plain `json.Unmarshal` and drops the key at its next write of the claim, so after the roll-forward a session left behind that nobody was told of yet records no agent, and that new agent's first task tells it as a session of its own rather than another agent's (`supervise.AbandonedSession.OfAnotherAgent`).
Before a rollback, let each issue whose plan a later version changed reach its next step's start, or stop it.
