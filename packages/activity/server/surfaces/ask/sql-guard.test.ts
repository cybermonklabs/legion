import { expect, test } from "bun:test";
import { HttpError } from "../../http";
import { checkExploratorySql } from "./sql-guard";

function refusal(sql: string): HttpError {
  try {
    checkExploratorySql(sql);
  } catch (error) {
    if (error instanceof HttpError) return error;
    throw error;
  }
  throw new Error(`The guard accepted ${JSON.stringify(sql.slice(0, 80))}`);
}

const writeKeywords = [
  "ATTACH",
  "DETACH",
  "PRAGMA",
  "VACUUM",
  "INSERT",
  "UPDATE",
  "DELETE",
  "CREATE",
  "DROP",
  "ALTER",
  "REINDEX",
  "ANALYZE",
  "BEGIN",
  "COMMIT",
  "ROLLBACK",
  "SAVEPOINT",
  "RELEASE",
  "TRANSACTION",
];

// Fails if a keyword check matches only upper case, or stops at the first clause.
test.each(writeKeywords)("refuses the keyword %s after a valid start", (keyword) => {
  const error = refusal(`SELECT * FROM issues /* rows */ ${keyword.toLowerCase()} x`);
  expect(error.status).toBe(422);
  expect(error.code).toBe("invalid_sql");
  expect(error.message).toContain(keyword);
});

// Fails if the guard lets a statement other than a query through, or reads its first keyword wrongly.
test.each([
  ["empty text", ""],
  ["only a comment", "  -- nothing here\n/* or here */ "],
  ["a second statement", "SELECT 1; SELECT 2"],
  ["a second statement after a string with a semicolon", "SELECT 'a;b'; DELETE FROM issues"],
  ["an EXPLAIN statement", "EXPLAIN SELECT 1"],
  ["a parenthesized start", "(SELECT 1)"],
  ["REPLACE as a statement", "WITH r AS (SELECT 1) REPLACE INTO issues SELECT * FROM r"],
  ["REPLACE at the end", "SELECT 1 REPLACE"],
  ["an unclosed string that hides a keyword", "SELECT 'x FROM issues; DROP TABLE issues"],
  ["an unclosed quoted name", 'SELECT "x FROM issues'],
  ["an unclosed bracket name", "SELECT [x FROM issues"],
  ["text over 20,000 characters", `SELECT '${"x".repeat(19_992)}'`],
])("refuses %s", (_case, sql) => {
  const error = refusal(sql);
  expect(error.status).toBe(422);
  expect(error.code).toBe("invalid_sql");
  expect(error.message.length).toBeGreaterThan(0);
});

// Fails if a function check reads only bare names: SQLite calls a function by a quoted name too.
test.each([
  ["load_extension", "SELECT load_extension('x')"],
  ["readfile", "SELECT readfile('/etc/passwd')"],
  ["writefile", "SELECT writefile('out', 'text')"],
  ["edit", "SELECT EDIT('text')"],
  ["fts3_tokenizer", "SELECT fts3_tokenizer('simple')"],
  ["load_extension", "SELECT \"load_extension\"('x')"],
  ["readfile", "SELECT [readfile]('x')"],
  ["edit", "SELECT `edit`('x')"],
  ["writefile", "SELECT writefile /* comment */ ('out', 'text')"],
])("refuses the function %s in %s", (name, sql) => {
  const error = refusal(sql);
  expect(error.code).toBe("invalid_sql");
  expect(error.message).toContain(name);
});

// Fails if the length limit counts more than the text, or if the 20,000-character boundary moves.
test("accepts a query of exactly 20,000 characters", () => {
  const sql = `SELECT '${"x".repeat(19_991)}'`;
  expect(sql.length).toBe(20_000);
  expect(checkExploratorySql(sql)).toBe(sql);
});

// Fails if END, CASE or the replace() function count as write keywords.
test("accepts a CTE with CASE ... END and a replace( call, without its trailing semicolon", () => {
  const sql = `WITH counts AS (
  SELECT project, CASE WHEN status = 'done' THEN 1 ELSE 0 END AS done,
    replace (title, 'a', 'b') AS renamed
  FROM issues
)
SELECT project, sum(done) FROM counts GROUP BY project`;
  expect(checkExploratorySql(`${sql};`)).toBe(sql);
  expect(checkExploratorySql(`${sql} ; -- end\n`)).toBe(sql);
});

// Fails if the tokenizer reads a keyword inside a string, a quoted name or a comment.
test("accepts keywords inside strings, quoted names and comments", () => {
  const sql = `SELECT 'DROP TABLE x; it''s DELETE' AS "update", [insert], \`create\`, "a""PRAGMA" FROM issues -- ATTACH x
/* VACUUM; INSERT */ WHERE title <> 'BEGIN'`;
  expect(checkExploratorySql(sql)).toBe(sql);
});

// Fails if the function check refuses a name that the query does not call.
test("accepts a column named like a refused function when the query does not call it", () => {
  const sql = 'SELECT edit, "readfile" AS load_extension FROM issues';
  expect(checkExploratorySql(sql)).toBe(sql);
});

test.each([
  "VALUES (1, 'a'), (2, 'b')",
  "select project from issues",
  "WITH x AS (SELECT 1) SELECT * FROM x",
])("accepts a query that starts with SELECT, WITH or VALUES: %s", (sql) => {
  expect(checkExploratorySql(sql)).toBe(sql);
});
