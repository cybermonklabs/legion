import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import { sessionSpans } from "../../model/session-spans";
import { costHour, day, experimentModel, hour, prepared, toolHour, workHour } from "./read.fixture";
import { experimentSurface } from "./storage";
import { verifiedRoutes } from "./v2-tools.fixture";

const caller = { "Tailscale-User-Login": "operator@example.com" };
const item = "/api/v2/activity/experiments/forest-exp-a";
const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-26T04:00:00Z", include: "sessions" };

/**
 * `forest-exp-a` with `count` members on one host, each with an hour of work, a tool call and a
 * model call in each of the window's hours, and a cut note on every other one: the rows the item
 * read takes for each session.
 */
function membersModel(count: number) {
  const model = experimentModel();
  const spans = sessionSpans(model.db, "g");
  model.db.run("DELETE FROM experiment_memberships");
  for (let index = 0; index < count; index += 1) {
    const key = ["box-1", `s-${index}`] as const;
    model.db.run(
      "INSERT INTO experiment_memberships VALUES ('forest-exp-a', ?, ?, NULL, 'prover', ?, NULL, '[\"experiment_path\"]')",
      [...key, day.from]
    );
    model.db.run(`INSERT INTO ${spans} VALUES (?, ?, ?, ?)`, [...key, day.from, day.to]);
    model.db.run("INSERT INTO session_work_coverage VALUES (?, ?, ?)", [...key, day.to]);
    for (let start = day.from; start < day.from + 4 * hour; start += hour) {
      workHour(model, key, start);
      toolHour(model, key, start);
      costHour(model, key, start, 0.25);
    }
    if (index % 2 === 1)
      model.db.run("INSERT INTO session_cut_notes VALUES (?, ?, 'g', 'unknown', 'rowless', NULL)", [
        ...key,
      ]);
  }
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  return model;
}

/** The statements `db` runs while `read` runs: each run of a prepared statement, and each `run`. */
async function statementsDuring(db: Database, read: () => Promise<unknown>) {
  let statements = 0;
  const wrapped = new WeakSet<object>();
  const original = { query: db.query, prepare: db.prepare, run: db.run, exec: db.exec };
  const counted = <S extends object>(statement: S): S => {
    if (wrapped.has(statement)) return statement;
    wrapped.add(statement);
    const methods = statement as Record<string, unknown>;
    for (const name of ["all", "get", "run", "values", "iterate"]) {
      const method = methods[name];
      if (typeof method !== "function") continue;
      methods[name] = (...args: unknown[]) => {
        statements += 1;
        return method.apply(statement, args);
      };
    }
    return statement;
  };
  const target = db as unknown as Record<string, unknown>;
  target.query = (...args: Parameters<Database["query"]>) =>
    counted(original.query.apply(db, args));
  target.prepare = (...args: Parameters<Database["prepare"]>) =>
    counted(original.prepare.apply(db, args));
  for (const name of ["run", "exec"] as const)
    target[name] = (...args: Parameters<Database["run"]>) => {
      statements += 1;
      return original[name].apply(db, args);
    };
  try {
    await read();
  } finally {
    Object.assign(target, original);
  }
  return statements;
}

async function itemStatements(model: Model) {
  const handle = createHandler(verifiedRoutes(model));
  const url = new URL(item, "http://activity.test");
  for (const [key, value] of Object.entries(window)) url.searchParams.append(key, value);
  let status = 0;
  const statements = await statementsDuring(model.db, async () => {
    status = (await handle(new Request(url, { headers: caller }))).status;
  });
  return { status, statements };
}

test("an item read sends the same statements for 20 sessions as for 2", async () => {
  using two = membersModel(2);
  using twenty = membersModel(20);
  // The comparison reads ten items, so a statement per session would make it grow with the
  // experiment until it misses the route's deadline. The store's check of the saved tool time
  // (`proveItemTools`, then `verifiedToolsOf` in the read) adds its statements once per read.
  // The v2 seam reads no source the reader already read (`SessionReads`): the work, its gaps, the
  // tool time, the cost and the missing calls are read once.
  expect([await itemStatements(two), await itemStatements(twenty)]).toEqual([
    { status: 200, statements: 84 },
    { status: 200, statements: 84 },
  ]);
});
