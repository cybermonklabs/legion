import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type AnswerCache, openAnswerCache } from "../../answer-cache";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import { commitStamp, stampCommit } from "../../model/commit-stamp";
import type { StoreReader } from "../../sources/store";
import { readyReplicaProjection } from "../../sources/store.fixture";
import { compileQuery } from "../../v2-query";
import { comparisonPath, comparisonRequest, comparisonSearch } from "./comparison-answers";
import { comparisonWarmer } from "./comparison-warm";
import { routes } from "./index";
import { mergeFactsSurface } from "./merges";
import {
  costHour,
  day,
  hour,
  measured,
  mergesRead,
  prepared,
  proofMerged,
  provedExperimentModel,
  toolHour,
  workHour,
} from "./read.fixture";
import { withSettings } from "./settings.fixture";
import { experimentSurface } from "./storage";
import { comparisonQuery } from "./v2";
import { saveToolCut, verifyingStore } from "./v2-tools.fixture";

const directories = temporaryDirectories("activity-comparison-answers", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const caller = { "Tailscale-User-Login": "operator@example.com" };
const label = "ACME/experiment:forest-exp-a";
const changeAt = "2026-12-26T04:00:00Z";
const twoSelections = {
  experiment: label,
  from: "2026-12-26T00:00:00Z",
  to: changeAt,
  compare_from: changeAt,
  compare_to: "2026-12-26T08:00:00Z",
};
const beforeAfter = { ...twoSelections, change_at: changeAt };
const forms: Record<string, Record<string, string>> = {
  before_after: beforeAfter,
  two_selections: twoSelections,
  // Bounds off the hour, in whole milliseconds; both selections last 3 h 42 min 59.877 s.
  unaligned: {
    ...beforeAfter,
    from: "2026-12-26T00:17:00.123Z",
    compare_to: "2026-12-26T07:42:59.877Z",
  },
  // The label against the experiment's own ID over the read model's whole day.
  day_long: {
    experiment: label,
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-27T00:00:00Z",
    compare_experiment: "forest-exp-a",
    compare_from: "2026-12-26T00:00:00Z",
    compare_to: "2026-12-27T00:00:00Z",
  },
};
const never = { ...beforeAfter, experiment: "ACME/experiment:never-launched" };

const declared = compileQuery(comparisonQuery, comparisonPath);
const decoded = (query: Record<string, string>) =>
  declared.decode(new URLSearchParams(query).toString());
const keyOf = (query: Record<string, string>) => comparisonRequest(decoded(query));
const sha = (body: string) => createHash("sha256").update(body).digest("hex");

/**
 * The label `ACME/experiment:forest-exp-a` over two adjacent four-hour selections with 20
 * delivered proofs each, one session's work, tool time and cost in each hour of both, and its
 * tool rows saved as the refresh saves them: the comparison model of `v2.test.ts`.
 */
function comparisonModel() {
  const model = provedExperimentModel();
  const { db } = model;
  db.run(
    "INSERT INTO issues (issue_key, project, title, status) VALUES ('ACME-1', 'ACME', 'An issue', 'todo')"
  );
  db.run(
    `INSERT INTO experiment_memberships
       (experiment_id, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'ACME/experiment:' || experiment_id, host, session_id, title, role, started_at,
       ended_at, '["issue_label"]'
     FROM experiment_memberships WHERE instr(experiment_id, '/') = 0`
  );
  db.run(
    `INSERT INTO experiment_label_ties
     SELECT experiment_id, 'ACME-1', host, session_id, role, started_at, ended_at
     FROM experiment_memberships WHERE evidence = '["issue_label"]'`
  );
  db.run("UPDATE generation SET experiment_label_ties_generation_id = id");
  db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  prepared(model, experimentSurface, "g", day.to);
  db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  for (let index = 0; index < 8; index += 1) {
    const start = day.from + index * hour;
    workHour(model, measured, start, hour);
    toolHour(model, measured, start);
    costHour(model, measured, start, 0.5);
  }
  mergesRead(model);
  db.run("UPDATE experiment_merge_reads SET project = 'ACME'");
  prepared(model, mergeFactsSurface("ACME"), "g", day.to + hour);
  for (let number = 1; number <= 40; number += 1)
    proofMerged(model, number, day.from + (number > 20 ? 4 * hour : 0) + (number % 20) * 60_000);
  saveToolCut(db);
  return model;
}

/** A writer commit inside the current generation, such as a history part. */
const commit = (model: Model, change: () => void = () => undefined) =>
  model.db.transaction(() => {
    change();
    stampCommit(model.db);
  })();

/**
 * An answers file of its own, whose `want` calls the test counts: a request served from the cache
 * records no wanted query, so `asked` grows by one for each request that computed its answer.
 */
async function countedCache() {
  const path = join(await directories(), "model.sqlite.answers");
  const cache = openAnswerCache(path, "rev-test");
  const asked: string[] = [];
  const answers: AnswerCache = {
    ...cache,
    want(request, url) {
      asked.push(request);
      cache.want(request, url);
    },
  };
  // The first call opens the file and creates its tables.
  cache.has("", "");
  const raw = (run: (db: Database) => unknown) => {
    const db = new Database(path);
    try {
      return run(db);
    } finally {
      db.close();
    }
  };
  return {
    answers,
    asked,
    kept: () =>
      raw((db) =>
        db
          .query<{ request: string }, []>("SELECT request FROM answers ORDER BY request")
          .all()
          .map(({ request }) => request)
      ) as string[],
    rewrite: (change: (body: string) => string) =>
      raw((db) => {
        for (const { request, body } of db
          .query<{ request: string; body: string }, []>("SELECT request, body FROM answers")
          .all())
          db.run("UPDATE answers SET body = ? WHERE request = ?", [change(body), request]);
      }),
    [Symbol.dispose]: () => cache.close(),
  };
}

const handlerOf = (
  model: Model,
  store: StoreReader,
  answers?: AnswerCache,
  options: { deadlineMs?: number } = {}
) => createHandler(routes({ model, store, answers }), options);

async function ask(
  handler: (request: Request) => Promise<Response>,
  query: Record<string, string>
) {
  const url = new URL(comparisonPath, "http://activity.test");
  for (const [key, value] of Object.entries(query)) url.searchParams.set(key, value);
  const response = await handler(new Request(url, { headers: caller }));
  return { status: response.status, body: await response.text() };
}

test.each(Object.entries(forms))(
  "the %s comparison served from the cache has the same bytes as the answer without one, and the hash gate catches a 1-unit difference",
  async (_form, query) => {
    using model = comparisonModel();
    using cache = await countedCache();
    const uncached = await ask(handlerOf(model, verifyingStore), query);
    expect(uncached.status).toBe(200);
    const cached = handlerOf(model, verifyingStore, cache.answers);
    const first = await ask(cached, query);
    const second = await ask(cached, query);
    // The first request computed its answer; the second was served the kept bytes.
    expect(cache.asked).toHaveLength(1);
    expect([sha(first.body), sha(second.body)]).toEqual([sha(uncached.body), sha(uncached.body)]);
    // Control: one figure of the kept answer one unit off is served, and the gate sees it.
    cache.rewrite((body) =>
      body.replace(/:(\d)/, (_text, digit) => `:${(Number(digit) + 1) % 10}`)
    );
    const planted = await ask(cached, query);
    expect(cache.asked).toHaveLength(1);
    expect(sha(planted.body)).not.toBe(sha(uncached.body));
  }
);

test("each query key the comparison declares, and the experiment project setting, changes the answer's key, and the warm process's query string gives the same key", () => {
  const names = declared.parameters.map(({ name }) => name);
  // A key added to the route's declaration must be added here, with a value of its own.
  expect(names.toSorted()).toEqual(
    [
      "change_at",
      "compare_experiment",
      "compare_from",
      "compare_to",
      "experiment",
      "from",
      "to",
    ].toSorted()
  );
  const base: Record<string, string> = { ...beforeAfter, compare_experiment: label };
  const other: Record<string, string> = {
    experiment: "ACME/experiment:forest-exp-b",
    from: "2026-12-26T00:00:00.001Z",
    to: "2026-12-26T04:00:00.001Z",
    compare_experiment: "forest-exp-a",
    compare_from: "2026-12-26T04:00:00.001Z",
    compare_to: "2026-12-26T08:00:00.001Z",
    change_at: "2026-12-26T04:00:00.001Z",
  };
  for (const name of names)
    expect([name, keyOf({ ...base, [name]: other[name] as string })]).not.toEqual([
      name,
      keyOf(base),
    ]);
  for (const name of ["compare_experiment", "change_at"]) {
    const { [name]: _left, ...rest } = base;
    expect([name, keyOf(rest)]).not.toEqual([name, keyOf(base)]);
  }
  expect(withSettings({ ACTIVITY_EXPERIMENT_PROJECT: "ACME" }, () => keyOf(base))).not.toBe(
    withSettings({ ACTIVITY_EXPERIMENT_PROJECT: "OTHER" }, () => keyOf(base))
  );
  // One instant written another way is the same request.
  expect(keyOf({ ...base, from: "2026-12-26T01:00:00.000+01:00" })).toBe(keyOf(base));
  for (const query of [base, ...Object.values(forms)])
    expect(comparisonRequest(declared.decode(comparisonSearch(decoded(query))))).toBe(keyOf(query));
});

test("an answer kept before a hold is not served during it, and one kept during the hold is not served after its release", async () => {
  using model = comparisonModel();
  using cache = await countedCache();
  const handler = handlerOf(model, verifyingStore, cache.answers);
  const before = await ask(handler, beforeAfter);
  expect((await ask(handler, beforeAfter)).body).toBe(before.body);
  expect(cache.asked).toHaveLength(1);
  commit(model, () =>
    model.db.run(
      "INSERT INTO session_cut_notes VALUES ('box-1', 'measured', 'g', 'held', 'loading', ?)",
      [day.from + 2 * hour]
    )
  );
  const held = await ask(handlerOf(model, verifyingStore), beforeAfter);
  // Control: the hold changes the answer.
  expect(held.body).not.toBe(before.body);
  expect((await ask(handler, beforeAfter)).body).toBe(held.body);
  expect((await ask(handler, beforeAfter)).body).toBe(held.body);
  expect(cache.asked).toHaveLength(2);
  commit(model, () => model.db.run("DELETE FROM session_cut_notes WHERE session_id = 'measured'"));
  expect((await ask(handler, beforeAfter)).body).toBe(before.body);
  expect(cache.asked).toHaveLength(3);
});

test("an answer whose stamp moved while it was computed is not kept, and a kept answer whose stamp moves while the store rechecks it is not served", async () => {
  using model = comparisonModel();
  using cache = await countedCache();
  let duringCheck: (() => void) | undefined;
  const store: StoreReader = async function* (sql, params, decode, signal) {
    if (sql.startsWith("/* experiment:tool-cut */")) {
      const run = duringCheck;
      duringCheck = undefined;
      run?.();
    }
    yield* verifyingStore(sql, params, decode, signal);
  };
  const handler = handlerOf(model, store, cache.answers);
  duringCheck = () => commit(model);
  expect((await ask(handler, beforeAfter)).status).toBe(200);
  expect(cache.kept()).toEqual([]);
  await ask(handler, beforeAfter);
  expect(cache.kept()).toEqual([keyOf(beforeAfter)]);
  expect(cache.asked).toHaveLength(2);
  duringCheck = () => commit(model);
  expect((await ask(handler, beforeAfter)).status).toBe(200);
  expect(cache.asked).toHaveLength(3);
});

test("when the store verifies other hosts for a kept answer's saved tool time, every kept answer is dropped and the answer is computed anew", async () => {
  using model = comparisonModel();
  const { toolCut } = model.db
    .query<{ toolCut: number }, []>("SELECT tool_cut AS toolCut FROM experiment_read_window")
    .get() ?? { toolCut: Number.NaN };
  // The compared selection's last hour holds tool time saved at an older observation, which a
  // privacy fence in the store can remove.
  const older = toolCut - 1;
  model.db.run("UPDATE experiment_tool_hours SET observed_at = ? WHERE hour = ?", [
    older,
    day.from + 7 * hour,
  ]);
  let fenced: number | null = null;
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("FROM events.activity_replica_status_v1"))
      yield decode(readyReplicaProjection);
    else if (sql.startsWith("/* experiment:tool-cut */")) {
      if (params.observed === fenced) throw new Error("The tool observation is no longer visible.");
      yield decode({ rows: 0 });
    } else throw new Error(`Unexpected store read: ${sql.slice(0, 60)}`);
  };
  using cache = await countedCache();
  const handler = handlerOf(model, store, cache.answers);
  const open = await ask(handler, beforeAfter);
  await ask(handler, twoSelections);
  expect(cache.kept()).toEqual([keyOf(beforeAfter), keyOf(twoSelections)].toSorted());
  fenced = older;
  const uncached = await ask(handlerOf(model, store), beforeAfter);
  // Control: the fence changes the answer.
  expect(uncached.body).not.toBe(open.body);
  expect((await ask(handler, beforeAfter)).body).toBe(uncached.body);
  expect(cache.kept()).toEqual([keyOf(beforeAfter)]);
});

test("an answer whose store check failed is not kept, a kept answer is not served while the check fails, and a refusal or a 503 keeps nothing", async () => {
  using model = comparisonModel();
  let failing = true;
  const store: StoreReader = async function* (sql, params, decode, signal) {
    if (failing && sql.includes("FROM events.activity_replica_status_v1"))
      throw new Error("The replica status view is unavailable.");
    yield* verifyingStore(sql, params, decode, signal);
  };
  using cache = await countedCache();
  const handler = handlerOf(model, store, cache.answers);
  const failed = await ask(handler, beforeAfter);
  expect(failed.status).toBe(200);
  expect(cache.kept()).toEqual([]);
  failing = false;
  const verified = await ask(handler, beforeAfter);
  // Control: the failed check changes the answer.
  expect(verified.body).not.toBe(failed.body);
  expect(cache.kept()).toEqual([keyOf(beforeAfter)]);
  failing = true;
  expect((await ask(handler, beforeAfter)).body).toBe(failed.body);
  failing = false;
  cache.answers.drop();
  const refusals = [
    await ask(handler, never),
    await ask(handler, { ...twoSelections, compare_to: "2026-12-26T09:00:00Z" }),
    await ask(handlerOf(model, store, cache.answers, { deadlineMs: 1 }), beforeAfter),
  ];
  expect(refusals.map(({ status }) => status)).toEqual([404, 400, 503]);
  expect(cache.kept()).toEqual([]);
});

test("a comparison that answered 503 is warmed once for each stamp and then served kept, and a refused one is tried once for each stamp", async () => {
  using model = comparisonModel();
  using cache = await countedCache();
  const busy = await ask(
    handlerOf(model, verifyingStore, cache.answers, { deadlineMs: 1 }),
    beforeAfter
  );
  expect(busy.status).toBe(503);
  expect(cache.answers.wanted().map(({ request }) => request)).toEqual([keyOf(beforeAfter)]);
  const warm = comparisonWarmer({ model, store: verifyingStore, answers: cache.answers });
  const signal = AbortSignal.timeout(60_000);
  expect([await warm(signal), await warm(signal)]).toEqual([true, false]);
  const uncached = await ask(handlerOf(model, verifyingStore), beforeAfter);
  const served = await ask(handlerOf(model, verifyingStore, cache.answers), beforeAfter);
  expect([served.status, served.body]).toEqual([200, uncached.body]);
  // Only the 503 computed for a client.
  expect(cache.asked).toHaveLength(1);
  commit(model);
  expect([await warm(signal), await warm(signal)]).toEqual([true, false]);
  expect(cache.answers.has(keyOf(beforeAfter), commitStamp(model.db) ?? "")).toBe(true);
  expect((await ask(handlerOf(model, verifyingStore, cache.answers), never)).status).toBe(404);
  expect([await warm(signal), await warm(signal)]).toEqual([true, false]);
  expect(cache.kept()).toEqual([keyOf(beforeAfter)]);
  commit(model);
  // Both are tried again at the new stamp, each once.
  expect([await warm(signal), await warm(signal), await warm(signal)]).toEqual([true, true, false]);
  expect(cache.kept()).toEqual([keyOf(beforeAfter)]);
});
