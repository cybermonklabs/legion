/** The reset's write-backs (`e2e/reset.ts`), apart from the reset so a test can run their SQL on a
 *  schema of its own without the harness the reset imports. */
import { sqlLiteral } from "./seed";

// The singleton rows the reset keeps and writes back to the value their migration seeded, because
// that value names a place in the event log this reset restarts, or a state of the rows it empties.
// The suggestion outcome sweep's cursor (migration 0154) is the highest event id a pass judged, and
// a pass reads only the events above it (internal/dispatch/api/suggestion_outcomes.go): left where
// an earlier scenario moved it, it would pass over every event of the next one below that id. Its
// pass needs the row, so it is written back rather than deleted. Search upkeep's one state row
// (migration 20261222214000_search_upkeep_tables) says whether the base counts, the issue classes
// and the windows' write times the reset empties (`tables`) were filled: left activated, it would
// let the worker add the next scenario's marks to counts and classes that hold none of the rows
// they stand for, so its marking and its activation go back to a fresh migration's, marking on and
// no activation, and the holder activates again from the emptied tables (internal/dispatch/upkeep,
// activate.go). Each row is locked beside the tables the reset empties, so a pass or a batch
// holding it waits for the reset rather than meeting it in a cycle.
const rewrites = [
  { table: "suggestion_outcome_cursor", set: "event_id = NULL" },
  { table: "search_upkeep_state", set: "marking = true, activated_at = NULL" },
];

/** The tables the reset touches beside the closure, as one regclass array: the store's tables
 *  (`storeTables`), which every schema the reset runs on holds, and the write-backs under
 *  `recorded`, the rule the reset's other lists follow on an older server's schema (README,
 *  "older server builds"), because a write-back table can be newer than that schema. The reset
 *  locks them, and its schema check counts them as covered. */
export function scopedTablesSql(
  storeTables: readonly string[],
  recorded: (names: readonly string[]) => string
): string {
  return `(ARRAY[${storeTables.map(sqlLiteral).join(", ")}]::regclass[] || ${recorded(rewrites.map((entry) => entry.table))})`;
}

/** Each write-back's UPDATE, run only where its table exists, each followed by `after(table)`.
 *  `scopedTablesSql` has already failed the reset for a write-back table that is absent with its
 *  creating migration recorded, so this skips only a table an older server's schema never had. */
export function writeBacksSql(after: (table: string) => string): string {
  return rewrites
    .map(
      (entry) =>
        `        IF to_regclass(${sqlLiteral(entry.table)}) IS NOT NULL THEN\n          UPDATE ${entry.table} SET ${entry.set};\n        END IF;\n${after(entry.table)}`
    )
    .join("\n");
}
