import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { browserSources } from "../e2e/scenario";
import { cutHostsSql } from "../server/sources/cut-guard";
import type { Sources } from "../server/sources/types";
import { hostLoadsSql } from "../server/surfaces/experiment/storage";
import { workSnapshotsSql } from "../server/surfaces/overview/work/source";
import { fixtureSources, fixtureStore } from "./fixture";
import { judgeReads, type PreviewRead, verifyPreviewReceipt } from "./preview";
import { withFixture } from "./support";

function smallSources(from: number, to: number): Sources {
  return {
    ...fixtureSources(from, to),
    async *issues() {
      yield {
        key: "PERF-1000",
        project: "PERF",
        title: "Fixture issue",
        status: "in_progress",
        ancestors: [],
      };
    },
    async *memberships() {},
    async *intervalRevisions() {},
    async *activity() {},
    async *intervals() {},
  };
}

test("the preview fixture rejects when the Overview step fails", async () => {
  await expect(
    withFixture(async () => true, {
      sources: smallSources,
      store(from, to) {
        const store = fixtureStore(from, to);
        return (sql, ...args) => {
          if (sql === workSnapshotsSql) throw new Error("Fixture read refused");
          return store(sql, ...args);
        };
      },
    })
  ).rejects.toThrow(/the overview surface/);
});

test("the preview fixture rejects when the Overview write fails", async () => {
  await expect(
    withFixture(async () => true, {
      sources(from, to) {
        const path = process.env.ACTIVITY_DB_PATH ?? expect.unreachable();
        using db = new Database(path);
        db.run(`
          CREATE TRIGGER refuse_overview_publish BEFORE INSERT ON surface_preparations
          WHEN NEW.surface = 'overview' AND NEW.generation_id IS NOT NULL
          BEGIN
            SELECT RAISE(ABORT, 'Fixture write refused');
          END
        `);
        return smallSources(from, to);
      },
    })
  ).rejects.toThrow(/write the overview surface/u);
});

test("the preview fixture publishes each prepared surface with the generation", async () => {
  await withFixture(
    async ({ dbPath, generation }) => {
      using db = new Database(dbPath, { readonly: true });
      const surfaces = db
        .query<{ surface: string }, [string]>(
          "SELECT surface FROM surface_preparations WHERE generation_id = ? ORDER BY surface"
        )
        .all(generation);
      expect(surfaces.map(({ surface }) => surface)).toEqual([
        "experiment",
        "experiment-messages",
        "experiment-record",
        "overview",
        "overview-deploys",
        "pulls",
        "timeline",
      ]);
    },
    { sources: smallSources }
  );
});

test("the browser fixture publishes the Experiment surface, which checks its member's host at the cut", async () => {
  const reads: string[] = [];
  await withFixture(
    async ({ dbPath, generation }) => {
      using db = new Database(dbPath, { readonly: true });
      const prepared = db
        .query<{ surface: string }, [string]>(
          "SELECT surface FROM surface_preparations WHERE generation_id = ? AND surface = 'experiment'"
        )
        .all(generation);
      expect(prepared).toEqual([{ surface: "experiment" }]);
    },
    {
      sources: browserSources,
      store(from, to) {
        const store = fixtureStore(from, to);
        return (sql, ...args) => {
          reads.push(sql);
          return store(sql, ...args);
        };
      },
    }
  );
  expect(reads).toContain(cutHostsSql);
  expect(reads).toContain(hostLoadsSql);
});

const indexed = {
  url: "https://example.test/fixture",
  scenario: "indexed",
  headersMs: 15,
} as const;

test("an indexed read at 300.0 ms fits the preview budget", () => {
  expect(judgeReads([{ ...indexed, bodyMs: 300.0 }])).toEqual([]);
});

test("an indexed read at 300.1 ms names the URL and scenario", () => {
  const [reason] = judgeReads([{ ...indexed, bodyMs: 300.1 }]);
  expect(reason).toContain(indexed.url);
  expect(reason).toContain(indexed.scenario);
});

test("a scan control at 1000 ms does not count toward the indexed budget", () => {
  expect(judgeReads([{ ...indexed, scenario: "scan control", bodyMs: 1_000 }])).toEqual([]);
});

test("a read with a missing scenario fails even below budget", () => {
  const read = { url: indexed.url, headersMs: indexed.headersMs, bodyMs: 200 };
  const malformed = read as PreviewRead;
  const [reason] = judgeReads([malformed]);
  expect(reason).toContain(indexed.url);
  expect(reason).toContain("scenario");
});

test("the preview receipt check refuses an answer without one-minute load", () => {
  const receipt = { revision: "build", caller: "reader", started: "start" };
  expect(() => verifyPreviewReceipt({ ...receipt, load1: 0.25 }, "build", "reader")).not.toThrow();
  expect(() => verifyPreviewReceipt(receipt, "build", "reader")).toThrow(/load1/);
});
