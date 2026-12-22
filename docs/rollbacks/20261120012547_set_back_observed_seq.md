# Rolling back the release that lets the owning architect's status stand

This release takes the owning architect's `done`, `backlog`, `icebox` or `triage` on a child as it takes a person's move.
A set-back is the status row that writes the daemon's status back over a status that the daemon does not take (`record.ReassertStatusWrite`).
The daemon queues a set-back in these cases.
A session with a claim in the issue's tree writes a status, other than the owning architect's move of a child out of the workflow.
A session with no claim in the tree writes a status on a root that runs or that waits on a person.
The daemon's own hand-over `todo` on a child of a closed tree arrives stale, for example after the root of that tree came back.
In this release each set-back carries `observedSeq`, the Dispatch sequence of the write it undoes.
Before each write, the daemon reads the issue's events after that sequence.
When a later event changed the status and the daemon did not write that event, the row ends and writes nothing.
So a set-back never writes over a move that came after the write it undoes.
Its migration `20261120012547_set_back_observed_seq` changes no table and runs no statement.

**The key `observedSeq` must go before the earlier image is pinned.**
The earlier release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`).
A set-back that carries `observedSeq` fails that decode at every attempt, and the earlier release retries it on its backoff until the roll forward.
The way back in the header of `20261120012547_set_back_observed_seq.up.sql` takes the key off each set-back of one project: run it with that project's daemon stopped, in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), before the earlier image is pinned, with `<PROJECT>` replaced by that project's key.

The statement removes the key and keeps every other field of the row, its attempts and its time to run.
The earlier release then decodes and runs each set-back of the project.
It writes the daemon's status as that release writes it, with no read of the events after the write it undoes.

**Each project rolls back on its own.**
Several projects' daemons can share one database ([Daemon-launched controller](../kubernetes/daemon-launched-controller.md#daemon-launched-controller), step 3), and the outbox is one table for all of them, but each daemon runs only its own project's rows (`DueRows` in `record/store_outbox_readers.go`).
So one project can roll back while another stays on this release, and the statement names the project: a daemon left on this release keeps the check on its own set-backs.
