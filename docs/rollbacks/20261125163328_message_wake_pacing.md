20261125163328_message_wake_pacing, of dispatch://INFRA-5682, adds `claims.message_mark_at`, null on every claim, and `pod_resumes.queued`, false on every resume, and touches none of the six, so the block holds over it and leaves the columns standing.
The earlier release names neither column in a statement.
A rollback past it runs the header's way back using the [rollback order](README.md#rollback-order), with every daemon stopped.
It makes held catch-ups due at once, since the earlier release publishes only due notices and pacing holds these rows at 2100.
It strips `paced_turns`, a key the earlier release refuses, from queued catch-ups and clears every claim's message mark.

The way back drops no column and deletes no version row, so the store then reports `20261125163328`.
