20261209121943_production_close_notice adds the nullable column `production_checks.no_result_owed_at`.
It holds the close of a production check whose `close-wait-no-result` notice waits for the first usable read of the issue's checks that Dispatch answered after that close.
An earlier release names the column in no statement, so it reads and writes `production_checks` the same with the column in place and leaves the column as it stands.
The migration touches none of the six columns that the phase entry's block drops, so that block holds over it.
It carries no way back: a rollback leaves the column standing.
