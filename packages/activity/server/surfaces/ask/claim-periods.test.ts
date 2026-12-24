import { afterEach, expect, setDefaultTimeout, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type Model, openModel } from "../../model";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Complete } from "./gateway";
import { answer } from "./job";
import { createQuery } from "./query";
import { recordedTreeKeys } from "./recorded-fixture";

// Each test builds a read model; its migrations alone took over 5 s on a loaded machine.
setDefaultTimeout(30_000);

const temp = temporaryDirectories("activity-ask-claims");
const window = { from: "2025-01-01T21:00:22.014Z", to: "2025-01-02T21:00:22.014Z" };
const from = Date.parse(window.from);
const to = Date.parse(window.to);
const hour = 3_600_000;
const session = "2c4e28ba-1111-4222-8333-944455556666";
const models: Model[] = [];
afterEach(() => {
  for (const model of models.splice(0)) model.close();
});

const store: StoreReader = async function* (sql, params, decode) {
  if (sql.includes("transcripts.messages"))
    yield decode({ id: "e1", kind: "assistant", at: from + 1, text: `Entry of ${params.session}` });
};

/** One session with one claim-only link to DEMO-16, claimed twice inside the window, and activity
 * before, inside and between the claims (3, 7 and 5 events). */
function fixture(): SurfaceDependencies {
  const model = openModel(join(temp(), "model.sqlite"));
  models.push(model);
  const { db } = model;
  db.run(
    "UPDATE generation SET id = 'gen-now', start_at = ?, end_at = ?, observed_at = ?, published_at = ?, session_spans_generation_id = 'gen-now', membership_claims_generation_id = 'gen-now'",
    [from, to, to + 10_000, to + 10_000]
  );
  for (const key of recordedTreeKeys)
    db.run("INSERT INTO issues VALUES (?, 'DEMO', ?, 'testing')", [key, `Title of ${key}`]);
  for (const key of recordedTreeKeys)
    if (key !== "DEMO-3" && key !== "DEMO-11")
      db.run("INSERT INTO issue_ancestors VALUES ('DEMO-11', ?)", [key]);
  db.run(
    `INSERT INTO memberships VALUES ('DEMO-16', 'host-a', ?, 'Session S', 'tester', ?, NULL, '["claim"]')`,
    [session, from]
  );
  db.run("INSERT INTO session_spans VALUES ('host-a', ?, ?, ?)", [session, from, to]);
  const claims: [number, number][] = [
    [from + hour, from + 3 * hour],
    [from + 5 * hour, from + 7 * hour],
  ];
  for (const [start, end] of claims)
    db.run("INSERT INTO membership_claims VALUES ('DEMO-16', 'host-a', ?, ?, ?)", [
      session,
      start,
      end,
    ]);
  const activity: [number, number][] = [
    [from + 60_000, 3],
    [from + 2 * hour, 7],
    [from + 4 * hour, 5],
  ];
  for (const [at, events] of activity)
    db.run("INSERT INTO activity VALUES ('host-a', ?, ?, ?)", [session, at, events]);
  return { model, sources: createSources({}, store), store, dispatchOrigin: "https://d.example" };
}

const noModel: Complete = async () => {
  throw new Error("Unexpected model call");
};
const sql =
  (text: string): Complete =>
  async (system) =>
    system.startsWith("Write one SQLite") ? { sql: text } : { text: "Rows." };

async function ask(question: string, complete: Complete = noModel, mode?: "exploratory") {
  const { answer: result } = await answer(
    fixture(),
    {
      type: "run",
      id: "07859af4-4b77-4007-9390-d7017aaabe11",
      input: mode ? { question, mode } : { question },
      selection: { scope: { kind: "roots", roots: ["DEMO-3", "DEMO-11"] }, window },
      deadline: Date.now() + 60_000,
    },
    () => undefined,
    createQuery({ complete })
  );
  return result;
}

// Fails if a claim-only link with two claim periods counts as two links, lists its session twice,
// or lets the session's activity between the two claims count toward the issue.
test("a link claimed twice in the window is one link, and only activity inside the claims counts", async () => {
  const investigation = await ask("Investigate DEMO-16.");
  expect(investigation.kind).toBe("verified");
  expect(investigation.text).toContain("1 recorded issue–session link overlaps the window");
  const sessions = investigation.queries.find(({ source }) => source.includes("issue–session"));
  expect(sessions?.rows).toHaveLength(1);
  const named = await ask(`What did session ${session} do?`);
  expect(named.text).not.toMatch(/\b2 recorded issue–session links\b/);
  const links = await ask(
    "How many session links are there?",
    sql("SELECT count(*) AS n FROM session_links"),
    "exploratory"
  );
  expect(links.queries.at(-1)?.rows).toEqual([{ n: 1 }]);
  const activity = await ask(
    "How many activity events are there?",
    sql("SELECT sum(events) AS n FROM session_activity"),
    "exploratory"
  );
  expect(activity.queries.at(-1)?.rows).toEqual([{ n: 7 }]);
});
