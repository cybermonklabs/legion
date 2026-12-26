# Rolling back the phase handoff report

When a rollback removes `20261217084902_phase_handoff_report`, the way back in its header adds `phases.last_handoff` again, empty on every row, and drops `handoff_report` and `handoff_session` with the reports they hold.
The release before reads an empty `last_handoff` as a role that has named no record, so no completion of it is refused `HANDOFF_NOT_NEW`; the reports themselves are lost, and the handoff records stay on their Dispatch issues, where that release's workers write them again with `dispatch handoff-write`.
Move the projects to this release while they are paused, as that way back's header says: a worker mid-step at the rollback completed through a daemon that writes the record for it.
