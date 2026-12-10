20261210140337_pull_request_held_checks adds the column `pull_requests.held_checks`, a nullable JSON object that names the head of a CI settlement a tree's wait on a person kept from the roles that push to a pull request.
Nothing backfills it: no earlier release holds a CI message while a tree waits on a person, so every row the upgrade finds takes null.
An earlier release names the column in no statement, so it reads and writes `pull_requests` the same with the column in place, and leaves the column as it stands on each row it updates.
The migration touches none of the six columns that the phase entry's block drops, so that block holds over it.
It carries no way back: a rollback leaves the column standing, and a mark left on it is told once at the end of a later wait on the same head, after the roll forward.
Before rolling back, end each tree's wait on a person or clear its merge-forward ask: an ask recorded during a wait (`merge_forward`'s `unsent` true) is sent by no earlier release.
