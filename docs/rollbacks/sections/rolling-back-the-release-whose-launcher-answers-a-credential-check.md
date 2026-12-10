# Rolling back the release whose launcher answers a credential check

The launcher advertises `credentialCheck` in its hello and answers `launcher_credential_check`.
It reads a slot's `hosts.yml` once as a bounded regular file.
It compares the token's SHA-256 digest with the supplied digest.

The sandbox and tmux runtimes add slot-credential writes and checks using their launch and refresh bundle writers.
Tmux checks use the recorded launch directory, or recover the adopted process's actual directory without adding stored metadata.
The daemon calls none of these slot operations and binds no `runtime.ActsAs`.
Launches and refreshes keep their App selection.

This release adds no database migration or persisted workflow state.
A rollback runs no database statement.

An earlier daemon ignores the hello's `credentialCheck` member and sends no check.
An earlier worker image's launcher advertises no `credentialCheck` capability.
For that launcher, sandbox's `SlotHoldsCredential` returns `ErrAwaitsPodUpdate` without sending the new frame.
A capable launcher's lost or replaced connection returns `ErrSlotCredentialPending`, not `ErrAwaitsPodUpdate`.
