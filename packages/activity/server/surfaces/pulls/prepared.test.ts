import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { migrate } from "../../model";
import { pullsCoverageSources, pullsListSchema } from "./contract";
import { routes } from "./index";
import { migrations } from "./schema";
import { replayStates } from "./sql-fixture";
import { fillPullsPerRead, storageSequences, storageStates } from "./sql-fixture-scenarios";
import { pullsWriter } from "./sql-fixture-store";

const states = await replayStates();

test("every credited pull request is listed while a fill has not loaded it, with unknown units, and the credit coverage is partial", async () => {
  const steps = storageSequences["new credits beyond one budget"];
  const census = (storageStates["fifteen new credits"]?.().credits ?? []).map(
    ({ number }) => number
  );
  const writer = pullsWriter(states, routes, { pullsPerRead: fillPullsPerRead });
  try {
    for (const step of steps) await writer.publish(step);
    const loaded = new Set(
      writer.db
        .query<{ number: number }, []>("SELECT number FROM pulls_load")
        .all()
        .map(({ number }) => number)
    );
    const waiting = census.filter((number) => !loaded.has(number));
    expect(waiting.length).toBeGreaterThan(0);
    const cut = steps.at(-1)?.cut;
    if (!cut) throw new Error("The sequence has a last step.");
    const query = new URLSearchParams({
      root: "DEMO-1",
      from: new Date(cut.from).toISOString(),
      to: new Date(cut.to).toISOString(),
    });
    const response = await writer.fetch(
      new Request(`http://localhost/api/pulls?${query}`, {
        headers: { "Tailscale-User-Login": "fixture@example.com" },
      })
    );
    const body: unknown = await response.json();
    expect(response.status).toBe(200);
    const list = pullsListSchema.parse(body);
    expect(list.rows.map(({ number }) => number).sort((a, b) => a - b)).toEqual(
      [...census].sort((a, b) => a - b)
    );
    for (const row of list.rows.filter(({ number }) => waiting.includes(number)))
      expect([row.counts, row.failedJobs, row.changesRequested, row.record, row.behind]).toEqual([
        {
          reviews: null,
          decisions: null,
          attempts: null,
          requests: null,
          jobs: null,
          unresolved: null,
        },
        null,
        null,
        "not_loaded",
        false,
      ]);
    expect(
      list.rows.filter(({ number }) => !waiting.includes(number)).map(({ record }) => record)
    ).not.toContain("not_loaded");
    const credit = list.receipt.coverage.find(
      ({ source }) => source === pullsCoverageSources.credit
    );
    expect(credit?.state).toBe("partial");
  } finally {
    await writer.close();
  }
});

test("an upgraded read model drops the hold columns no reader reads and keeps each pull request row", () => {
  const db = new Database(":memory:");
  try {
    migrate(
      db,
      migrations.filter(({ id }) => id !== "pulls.006")
    );
    const holdColumns = () =>
      db
        .query<{ name: string }, []>("SELECT name FROM pragma_table_info('pulls_pull')")
        .all()
        .map(({ name }) => name)
        .filter((name) => name.startsWith("hold_"));
    expect(holdColumns()).toHaveLength(9);
    db.run(`INSERT INTO pulls_pull (repo, number, search, state, github_state, changed_at, loaded,
      hold_kind) VALUES ('example/project', 7, '', 'open', 'open', 0, 1, 'check')`);
    migrate(db, migrations);
    expect(holdColumns()).toEqual([]);
    expect(db.query("SELECT repo, number FROM pulls_pull").values()).toEqual([
      ["example/project", 7],
    ]);
  } finally {
    db.close();
  }
});
