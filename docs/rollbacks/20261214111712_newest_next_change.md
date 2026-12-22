20261214111712_newest_next_change keeps, in `issues.newest_next_change`, the generation that the issue's newest next change opened.

## Rolling back the generation of the newest next change

`issues.next_change` names the open next change, and goes back to none when that change ends or a re-admission opens the next generation.
`issues.newest_next_change` keeps the generation that the newest next change opened through both, and only rises.
GitHub keeps each task branch that a generation before that change gave at the head the change's merge left, so no later generation of the issue gives such a name again.

Stop every daemon that uses the database.
Run the way back in the header of `20261214111712_newest_next_change.up.sql`, in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
It drops `issues.newest_next_change` and the migration's version row, and changes no other row.
A release before this one counts the names of the generations before a next change only while that change is open.
So after the rollback, a re-admission that follows an ended next change can give a task a branch name, `legion/<KEY>.<task>`, that the generation before the change gave, and GitHub can still hold that branch at the head the change's merge left.
A roll forward fills the column only for an issue whose next change is still open; an issue whose next change ended keeps 0.

The migration header is the authoritative executable way back; this page keeps no SQL copy.
