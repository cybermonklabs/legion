/**
 * The rows whose pair `row` is outside `list`, as `row NOT IN (list)` selects them, NULLs
 * included: a row is selected only when no list row equals its pair and no list row with a NULL
 * could equal it. SQLite 3.53 checks a row-value NOT IN by reading the whole list again for each
 * row it does not find there, so a statement over thousands of sessions took seconds; this looks
 * each pair up once, and reads only the list's rows with a NULL for each row.
 *
 * `ctes` goes in the statement's WITH clause and names the list `name`; `test` goes in its WHERE
 * clause. The pair's two columns must be NOT NULL TEXT; `list` selects two columns. The list is
 * kept as TEXT, as the comparison with a TEXT column reads it: SQLite builds no automatic index on
 * a column without affinity, such as a `json_extract` result, compared with a TEXT column.
 */
export function unlisted(name: string, list: string, row: readonly [string, string]) {
  const [first, second] = row;
  return {
    ctes: `${name}_list (first, second) AS (${list}),
      ${name} AS MATERIALIZED (
        SELECT CAST(first AS TEXT) AS first, CAST(second AS TEXT) AS second FROM ${name}_list
      ),
      ${name}_nulls AS MATERIALIZED (
        SELECT first, second FROM ${name} WHERE first IS NULL OR second IS NULL
      )`,
    test: `(NOT EXISTS (
        SELECT 1 FROM ${name} l WHERE l.first = ${first} AND l.second = ${second}
      ) AND NOT EXISTS (
        SELECT 1 FROM ${name}_nulls l
        WHERE (l.first = ${first} OR l.first IS NULL) AND (l.second = ${second} OR l.second IS NULL)
      ))`,
  };
}
