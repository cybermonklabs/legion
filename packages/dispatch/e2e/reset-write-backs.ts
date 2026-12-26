import { sqlLiteral } from "./seed";

const rewrites = [
  { table: "suggestion_outcome_cursor", set: "event_id = NULL" },
  { table: "search_upkeep_state", set: "marking = true, activated_at = NULL" },
  {
    table: "podview_metric_refreshes",
    set: "attempted_at = '-infinity', held_until = '-infinity'",
  },
];

export function scopedTablesSql(
  storeTables: readonly string[],
  recorded: (names: readonly string[]) => string
): string {
  return `(ARRAY[${storeTables.map(sqlLiteral).join(", ")}]::regclass[] || ${recorded(rewrites.map((entry) => entry.table))})`;
}

export function writeBacksSql(after: (table: string) => string): string {
  return rewrites
    .map(
      (entry) =>
        `        IF to_regclass(${sqlLiteral(entry.table)}) IS NOT NULL THEN\n          UPDATE ${entry.table} SET ${entry.set};\n        END IF;\n${after(entry.table)}`
    )
    .join("\n");
}
