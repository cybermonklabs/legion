20261210140337_pull_request_held_checks adds the column `pull_requests.held_checks`, a nullable JSON object that names the head of a CI settlement a tree's wait on a person kept from the roles that push to a pull request.
Nothing backfills it: no earlier release holds a CI message while a tree waits on a person, so every row the upgrade finds takes null.
An earlier release names the column in no statement, so it reads and writes `pull_requests` the same with the column in place, and leaves the column as it stands on each row it updates.
The migration touches none of the six columns that the phase entry's block drops, so that block holds over it.
It carries no way back: a rollback leaves the column standing.
A rollback ends the hold of every tree's wait on a person.
An earlier release reads no `unsent` in `merge_forward`, so it sends an ask recorded during a wait at its asked role's next ready, and each of its rewrites of `merge_forward` drops `unsent` and `holdTold`.
An earlier release also starts a new generation of an issue without clearing `held_checks`, so a mark can outlive the run it was made in.
After the roll forward, a mark left on a row is told once, where the tree no longer waits on a person: at the pull request's next settlement, or at the next ready of a worker of its issue that pushes.
To roll forward with no such message, clear the column first: `update pull_requests set held_checks = null`.
