20261209121943_production_close_notice adds the column `production_checks.owed_closes`, a JSON array that defaults to empty.
It holds each close of a production check whose `close-wait-no-result` notice waits for the first usable read of the issue's checks made after that close, with the close's own time, outcome, generation and merge commit and the issue's entry into verifying it was made in.
Nothing backfills it: an earlier release judged each of its own closes when the close happened.
An earlier release names the column in no statement, so it reads and writes `production_checks` the same with the column in place, leaves the column as it stands on each row it updates, and a row it inserts takes the empty array.
The migration touches none of the six columns that the phase entry's block drops, so that block holds over it.
It carries no way back: a rollback leaves the column standing.
