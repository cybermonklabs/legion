import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { unlisted } from "./unlisted";

type Pair = [string | null, string | null];

const rows: Pair[] = [
  ["box-1", "s-1"],
  ["box-1", "s-2"],
  ["box-2", "s-1"],
  ["box-2", "s-2"],
  ["box-3", "s-3"],
];
// List pairs with each way a column can be NULL.
const listPairs: Pair[] = [
  ["box-1", "s-1"],
  ["box-1", null],
  [null, "s-1"],
  [null, null],
  ["box-2", "s-2"],
];

test("unlisted selects the rows a row-value NOT IN selects, for every list of up to three pairs with NULLs", () => {
  const db = new Database(":memory:");
  try {
    db.run("CREATE TABLE r (host TEXT NOT NULL, session_id TEXT NOT NULL)");
    db.run("CREATE TABLE l (host TEXT, session_id TEXT)");
    for (const pair of rows) db.run("INSERT INTO r VALUES (?, ?)", pair);
    const list = "SELECT host, session_id FROM l";
    const helper = unlisted("listed", list, ["r.host", "r.session_id"]);
    const selected = (where: string, ctes = "") =>
      db
        .query<{ host: string; session_id: string }, []>(
          `${ctes} SELECT host, session_id FROM r WHERE ${where} ORDER BY host, session_id`
        )
        .all();
    let lists = 0;
    let nullsDecide = 0;
    for (let mask = 0; mask < 1 << listPairs.length; mask++) {
      const chosen = listPairs.filter((_, index) => mask & (1 << index));
      if (chosen.length > 3) continue;
      db.run("DELETE FROM l");
      for (const pair of chosen) db.run("INSERT INTO l VALUES (?, ?)", pair);
      const notIn = selected(`(host, session_id) NOT IN (${list})`);
      expect(selected(helper.test, `WITH ${helper.ctes}`)).toEqual(notIn);
      // The control: a NOT EXISTS that ignores the list's NULLs selects other rows here.
      const exact = selected(
        "NOT EXISTS (SELECT 1 FROM l WHERE l.host = r.host AND l.session_id = r.session_id)"
      );
      if (JSON.stringify(exact) !== JSON.stringify(notIn)) nullsDecide++;
      lists++;
    }
    expect(lists).toBe(26);
    expect(nullsDecide).toBeGreaterThan(0);
  } finally {
    db.close();
  }
});

test("unlisted reads a JSON list's missing and null elements as NOT IN does", () => {
  const db = new Database(":memory:");
  try {
    db.run("CREATE TABLE r (host TEXT NOT NULL, session_id TEXT NOT NULL)");
    for (const pair of rows) db.run("INSERT INTO r VALUES (?, ?)", pair);
    const list =
      "SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?1)";
    const helper = unlisted("listed", list, ["r.host", "r.session_id"]);
    // `["box-2"]` has no session: it could name either box-2 session. `[null, "s-3"]` could name
    // the box-3 session.
    const members = JSON.stringify([["box-1", "s-1"], ["box-2"], [null, "s-3"]]);
    const selected = (sql: string) =>
      db.query<{ host: string; session_id: string }, [string]>(sql).all(members);
    expect(
      selected(
        `WITH ${helper.ctes} SELECT host, session_id FROM r WHERE ${helper.test} ORDER BY host, session_id`
      )
    ).toEqual([{ host: "box-1", session_id: "s-2" }]);
    expect(
      selected(
        `SELECT host, session_id FROM r WHERE (host, session_id) NOT IN (${list}) ORDER BY host, session_id`
      )
    ).toEqual([{ host: "box-1", session_id: "s-2" }]);
  } finally {
    db.close();
  }
});
