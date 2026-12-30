/**
 * A JSON list of `[host, session]` pairs with NULLs, and sessions it names in each way.
 * `(host, session_id) NOT IN (list)` is NULL, so it keeps the row, when no list pair equals the
 * row and a pair with a NULL could: `[null, "named-by-null"]` could name box-1's session, and
 * `["box-9", null]` any session of box-9. NOT IN drops only `box-2`'s.
 */
export const nullPairs = JSON.stringify([
  ["box-1", "listed"],
  [null, "named-by-null"],
  ["box-9", null],
]);

export const nullPairSessions = [
  ["box-1", "listed"],
  ["box-1", "named-by-null"],
  ["box-2", "dropped"],
  ["box-9", "any"],
] as const;
