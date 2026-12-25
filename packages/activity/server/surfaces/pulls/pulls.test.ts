import { expect, test } from "bun:test";
import assert from "node:assert/strict";
import { createHandler } from "../../http";
import type { RefreshStep } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import {
  failedOutcomes,
  type PullsDetail,
  type PullsList,
  pullsCoverageSources,
  pullsDetailSchema,
  pullsListSchema,
} from "./contract";
import { migrations, routes } from "./index";
import { preparePulls } from "./schema";

const ms = Date.parse;
const repo = "cybermonklabs/legion";
const number = 11101;
const generationFrom = ms("2026-12-22T21:03:41.187Z");
const generationTo = ms("2026-12-23T21:03:41.187Z");
const headers = { "Tailscale-User-Login": "tester@example.com" };

type Credit = {
  repo?: string;
  number?: number;
  issue?: string;
  project?: string;
  terminal?: "merged" | "closed";
  terminalAt?: number;
};
type Snapshot = {
  repo?: string;
  number?: number;
  id: string;
  title?: string | null;
  state: string;
  updated: number | null;
  received: number;
};
type Event = {
  repo?: string;
  number?: number;
  id: string;
  kind: string;
  label?: string;
  outcome?: string | null;
  native: number | null;
  received: number;
  visible?: number;
  until?: number | null;
  unknownFrom?: number;
  runId?: string;
  attempt?: number;
};

const sources: Sources = {
  async *issues() {
    yield {
      key: "INFRA-8087",
      project: "INFRA",
      title: "Known issue",
      status: "in_progress",
      ancestors: ["INFRA-20"],
    };
  },
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

const store: StoreReader = async function* () {
  yield* [];
  throw new Error("Route tests read only the read model.");
};

async function fixture<T>(
  rows: { credits?: Credit[]; snapshots?: Snapshot[]; events?: Event[] },
  use: (input: {
    generation: string;
    get(path: string, params?: Record<string, string>): Promise<Response>;
    republish(): Promise<void>;
  }) => Promise<T>
) {
  const step: RefreshStep = {
    surface: "pulls",
    async prepare(cut) {
      return (db, generation) => {
        db.run("DELETE FROM pulls_credit; DELETE FROM pulls_snapshot; DELETE FROM pulls_event;");
        const credit = db.query(`INSERT INTO pulls_credit
          (repo, number, issue_key, project, terminal, terminal_at) VALUES (?, ?, ?, ?, ?, ?)`);
        for (const row of rows.credits ?? [{}])
          credit.run(
            row.repo ?? repo,
            row.number ?? number,
            row.issue ?? "INFRA-8087",
            row.project ?? "INFRA",
            row.terminal ?? null,
            row.terminalAt ?? null
          );
        const snapshot = db.query(
          "INSERT INTO pulls_snapshot (repo, number, id, title, search, state, updated, received) VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
        );
        for (const row of rows.snapshots ?? []) {
          const title = row.title ?? null;
          const pull = `${row.repo ?? repo}#${row.number ?? number}`;
          snapshot.run(
            row.repo ?? repo,
            row.number ?? number,
            row.id,
            title,
            `${pull} ${title ?? ""}`.toLowerCase(),
            row.state,
            row.updated,
            row.received
          );
        }
        const event = db.query(`INSERT INTO pulls_event
          (repo, number, undated, timeline, id, visible, received, until, unknown_from, kind, label,
            outcome, run_id, attempt)
          VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
        for (const row of rows.events ?? [])
          event.run(
            row.repo ?? repo,
            row.number ?? number,
            row.native === null ? 1 : 0,
            row.native ?? row.received,
            row.id,
            row.visible ?? row.received,
            row.received,
            row.until ?? null,
            row.unknownFrom ?? null,
            row.kind,
            row.label ?? "label",
            row.outcome ?? null,
            row.runId ?? null,
            row.attempt ?? null
          );
        const observedAt = cut.observedAt ?? cut.to;
        preparePulls(db, { generation, captured: observedAt, observedAt }, "all");
        return undefined;
      };
    },
  };
  const registry = registerSurfaces([{ routes, migrations, refresh: () => [step] }], store);
  const writer = registry.openWriter(":memory:");
  const publish = () =>
    writer.refresh(
      sources,
      { from: generationFrom, to: generationTo, observedAt: generationTo },
      new AbortController().signal
    );
  try {
    const { id: generation } = await publish();
    const handler = createHandler(registry.routes({ model: writer, sources }));
    return await use({
      generation,
      get(path, params = {}) {
        const search = new URLSearchParams({
          ...(params.project || params.scope ? {} : { root: "INFRA-8087" }),
          ...(params.hours || params.from ? {} : { hours: "24" }),
          ...params,
        });
        return handler(new Request(`http://localhost/api/${path}?${search}`, { headers }));
      },
      async republish() {
        await publish();
      },
    });
  } finally {
    writer.close();
  }
}

async function listOf(response: Response): Promise<PullsList> {
  const body: unknown = await response.json();
  assert.equal(response.status, 200, JSON.stringify(body));
  return pullsListSchema.parse(body);
}

async function detailOf(response: Response): Promise<PullsDetail> {
  const body: unknown = await response.json();
  assert.equal(response.status, 200, JSON.stringify(body));
  return pullsDetailSchema.parse(body);
}

async function refusal(response: Response) {
  const body = (await response.json()) as { error?: { code?: string } };
  return [response.status, body.error?.code];
}

const pullParams = (generation: string) => ({ repo, number: String(number), generation });

test("the INFRA-8087 review control: native time selects, the observation cutoff admits", async () => {
  const submitted = ms("2026-12-23T16:10:15Z");
  const received = ms("2026-12-23T16:10:19.827Z");
  const window = { from: "2026-12-23T16:10:14.000Z", to: "2026-12-23T16:10:17.000Z" };
  await fixture(
    {
      events: [
        {
          id: "review:6482745324",
          kind: "review",
          outcome: "approved",
          native: submitted,
          received,
        },
        {
          id: "decision:6482745324",
          kind: "decision",
          outcome: "approved",
          native: submitted,
          received,
        },
      ],
    },
    async ({ generation, get }) => {
      const params = { ...window, ...pullParams(generation) };
      const early = await detailOf(await get("pulls/detail", { ...params, observedAt: window.to }));
      expect(early.events).toEqual([]);
      expect(early.pull.counts.reviews).toBeNull();
      const boundary = await detailOf(
        await get("pulls/detail", { ...params, observedAt: "2026-12-23T16:10:19.826Z" })
      );
      expect(boundary.events).toEqual([]);
      expect(boundary.pull.counts.reviews).toBeNull();
      const received = await detailOf(
        await get("pulls/detail", { ...params, observedAt: "2026-12-23T16:10:19.827Z" })
      );
      expect(received.events.map(({ id }) => id).sort()).toEqual([
        "decision:6482745324",
        "review:6482745324",
      ]);
      const late = await detailOf(
        await get("pulls/detail", { ...params, observedAt: "2026-12-23T21:03:41.187Z" })
      );
      expect(late.events.map(({ id }) => id).sort()).toEqual([
        "decision:6482745324",
        "review:6482745324",
      ]);
      expect(late.pull).toMatchObject({
        decision: "approved",
        counts: { reviews: 1, decisions: 1 },
      });
      const list = await listOf(await get("pulls", { ...window, observedAt: window.to }));
      expect(list.rows[0]?.counts.reviews).toBeNull();
      const outside = await listOf(
        await get("pulls", { from: "2026-12-23T16:10:16.000Z", to: window.to })
      );
      expect(outside.rows[0]?.counts.reviews).toBe(0);
    }
  );
});

test("counts include partial hours at both window edges and exclude the window end", async () => {
  const hour = ms("2026-12-23T16:00:00Z");
  const minute = 60_000;
  const at = [
    hour + 30 * minute - 1,
    hour + 30 * minute,
    hour + 60 * minute,
    hour + 179 * minute,
    hour + 180 * minute,
    hour + 195 * minute - 1,
    hour + 195 * minute,
  ];
  await fixture(
    {
      events: at.map((native, i) => ({
        id: `review:${i}`,
        kind: "review",
        native,
        received: native + 1,
      })),
    },
    async ({ get }) => {
      const across = await listOf(
        await get("pulls", { from: "2026-12-23T16:30:00.000Z", to: "2026-12-23T19:15:00.000Z" })
      );
      expect(across.rows[0]?.counts.reviews).toBe(5);
      const inside = await listOf(
        await get("pulls", { from: "2026-12-23T16:29:00.000Z", to: "2026-12-23T16:30:00.001Z" })
      );
      expect(inside.rows[0]?.counts.reviews).toBe(2);
    }
  );
});

test("an earlier cutoff counts the version visible then, not the current one", async () => {
  const native = ms("2026-12-23T18:00:00Z");
  const queued = ms("2026-12-23T18:00:05Z");
  const started = ms("2026-12-23T18:05:00Z");
  const between = "2026-12-23T18:01:00.000Z";
  await fixture(
    {
      events: [
        {
          id: "attempt:9:1",
          kind: "request",
          outcome: "queued",
          native,
          received: queued,
          until: started,
        },
        { id: "attempt:9:1", kind: "attempt", outcome: "in_progress", native, received: started },
        {
          id: "attempt:9:2",
          kind: "attempt",
          outcome: "success",
          native: native - 86_400_000 * 2,
          received: queued,
        },
        { id: "decision:1", kind: "decision", outcome: "approved", native, received: queued },
        {
          id: "decision:2",
          kind: "decision",
          outcome: "changes_requested",
          native: native + 1,
          received: started,
        },
      ],
    },
    async ({ generation, get }) => {
      const before = await listOf(await get("pulls", { observedAt: between }));
      expect(before.rows[0]).toMatchObject({
        decision: "approved",
        counts: { attempts: 0, requests: 1 },
        changesRequested: 0,
      });
      const now = await listOf(await get("pulls"));
      expect(now.rows[0]).toMatchObject({
        decision: "changes_requested",
        counts: { attempts: 1, requests: 0 },
        changesRequested: 1,
      });
      const replaced = await listOf(
        await get("pulls", { observedAt: new Date(started).toISOString() })
      );
      expect(replaced.rows[0]).toMatchObject({
        decision: "changes_requested",
        counts: { attempts: 1, requests: 0 },
        changesRequested: 1,
      });
      const atReplacement = await detailOf(
        await get("pulls/detail", {
          ...pullParams(generation),
          observedAt: new Date(started).toISOString(),
        })
      );
      expect(
        atReplacement.events
          .filter(({ id }) => id === "attempt:9:1")
          .map(({ kind, outcome }) => [kind, outcome])
      ).toEqual([["attempt", "in_progress"]]);
      const detail = await detailOf(
        await get("pulls/detail", { ...pullParams(generation), observedAt: between })
      );
      expect(detail.events.map(({ id, kind }) => `${kind}:${id}`).sort()).toEqual([
        "decision:decision:1",
        "request:attempt:9:1",
      ]);
    }
  );
});

test("a version received before the cutoff's hour counts until its replacement arrives", async () => {
  const created = ms("2026-12-23T17:50:00Z");
  const startedInCutHour = ms("2026-12-23T18:05:00Z");
  const earlier = ms("2026-12-23T17:20:00Z");
  const startedOnNextHour = ms("2026-12-23T19:00:00Z");
  const startedAtCutoff = ms("2026-12-23T18:01:00Z");
  await fixture(
    {
      events: [
        {
          id: "attempt:7:1",
          kind: "request",
          outcome: "queued",
          native: created,
          received: ms("2026-12-23T17:55:00Z"),
          until: startedInCutHour,
        },
        {
          id: "attempt:7:1",
          kind: "attempt",
          outcome: "in_progress",
          native: created,
          received: startedInCutHour,
        },
        {
          id: "attempt:8:1",
          kind: "request",
          outcome: "queued",
          native: earlier,
          received: ms("2026-12-23T17:25:00Z"),
          until: startedOnNextHour,
        },
        {
          id: "attempt:6:1",
          kind: "request",
          outcome: "queued",
          native: earlier,
          received: ms("2026-12-23T17:26:00Z"),
          until: startedAtCutoff,
        },
        {
          id: "attempt:6:1",
          kind: "attempt",
          outcome: "in_progress",
          native: earlier,
          received: startedAtCutoff,
        },
        {
          id: "attempt:8:1",
          kind: "attempt",
          outcome: "in_progress",
          native: earlier,
          received: startedOnNextHour,
        },
      ],
    },
    async ({ get }) => {
      const observedAt = "2026-12-23T18:01:00.000Z";
      const rolling = await listOf(await get("pulls", { observedAt }));
      expect(rolling.rows[0]?.counts).toMatchObject({ attempts: 1, requests: 2 });
      const partialHours = { from: "2026-12-23T17:15:00.000Z", to: "2026-12-23T18:45:00.000Z" };
      const partial = await listOf(await get("pulls", { ...partialHours, observedAt }));
      expect(partial.rows[0]?.counts).toMatchObject({ attempts: 1, requests: 2 });
    }
  );
});

test("a unit with no record is unknown, not zero", async () => {
  const native = ms("2026-12-23T18:00:00Z");
  await fixture(
    {
      credits: [{}, { number: 42 }],
      events: [{ id: "attempt:9:1", kind: "attempt", native, received: native + 1 }],
    },
    async ({ get }) => {
      const list = await listOf(await get("pulls", { sort: "name", order: "asc" }));
      expect(list.rows.map(({ number, counts }) => [number, counts])).toEqual([
        [
          42,
          {
            reviews: null,
            decisions: null,
            attempts: null,
            requests: null,
            jobs: null,
            unresolved: null,
          },
        ],
        [
          number,
          { reviews: null, decisions: null, attempts: 1, requests: 0, jobs: null, unresolved: 0 },
        ],
      ]);
      expect(list.receipt.coverage).toContainEqual(
        expect.objectContaining({ source: "GitHub reviews", state: "unknown", through: null })
      );
    }
  );
});

test("a dismissal counts only as unresolved and leaves the current decision unknown", async () => {
  const submitted = ms("2026-12-23T15:00:00Z");
  await fixture(
    {
      events: [
        { id: "review:77", kind: "review", native: submitted, received: submitted + 5_000 },
        {
          id: "decision:77",
          kind: "decision",
          outcome: "approved",
          native: submitted,
          received: submitted + 5_000,
        },
        {
          id: "dismissal:77",
          kind: "decision",
          outcome: "dismissed",
          native: null,
          received: ms("2026-12-23T17:00:00Z"),
        },
      ],
    },
    async ({ generation, get }) => {
      const now = await listOf(await get("pulls"));
      expect(now.rows[0]).toMatchObject({
        decision: "unknown",
        counts: { reviews: 1, decisions: 1, unresolved: 1 },
      });
      const at = (observedAt: string) =>
        get("pulls/detail", { ...pullParams(generation), observedAt }).then(detailOf);
      expect((await at("2026-12-23T14:00:00.000Z")).pull.decision).toBeNull();
      const before = await at("2026-12-23T16:00:00.000Z");
      expect(before.pull).toMatchObject({
        decision: "approved",
        counts: { decisions: 1, unresolved: 0 },
      });
      const after = await at("2026-12-23T17:30:00.000Z");
      expect(after.pull).toMatchObject({
        decision: "unknown",
        counts: { decisions: 1, unresolved: 1 },
      });
    }
  );
});

test("an attempt or job the store kept only after it started is unknown before that receipt", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  await fixture(
    {
      events: [
        {
          id: "attempt:1:1",
          kind: "attempt",
          outcome: "success",
          native: t("15:30:00"),
          received: t("15:35:00"),
        },
        {
          id: "job:4",
          kind: "job",
          outcome: "success",
          native: t("15:31:00"),
          received: t("15:36:00"),
        },
        {
          id: "attempt:2:1",
          kind: "attempt",
          outcome: "failure",
          native: t("17:30:00"),
          unknownFrom: t("17:30:00"),
          received: t("19:40:00"),
          runId: "2",
          attempt: 1,
        },
        {
          id: "job:5",
          kind: "job",
          outcome: "failure",
          native: t("17:31:00"),
          unknownFrom: t("17:31:00"),
          received: t("19:41:00"),
          runId: "2",
        },
      ],
    },
    async ({ generation, get }) => {
      const units = async (observedAt?: string) => {
        const { rows } = await listOf(await get("pulls", observedAt ? { observedAt } : {}));
        const { attempts, requests, jobs } = rows[0]?.counts ?? {};
        return { attempts, requests, jobs, failedJobs: rows[0]?.failedJobs };
      };
      expect(await units()).toEqual({ attempts: 2, requests: 0, jobs: 2, failedJobs: 1 });
      const unknown = { attempts: null, requests: null, jobs: null, failedJobs: null };
      expect(await units("2026-12-23T18:20:00.000Z")).toEqual(unknown);
      expect(await units("2026-12-23T17:45:00.000Z")).toEqual(unknown);
      expect(await units("2026-12-23T19:40:00.000Z")).toEqual({
        attempts: 2,
        requests: 0,
        jobs: null,
        failedJobs: null,
      });
      expect(await units("2026-12-23T17:00:00.000Z")).toEqual({
        attempts: 1,
        requests: 0,
        jobs: 1,
        failedJobs: 0,
      });
      const attemptsCoverage = async (observedAt: string) =>
        (await listOf(await get("pulls", { observedAt }))).receipt.coverage.find(
          ({ source }) => source === pullsCoverageSources.attempts
        );
      expect(await attemptsCoverage("2026-12-23T18:20:00.000Z")).toMatchObject({
        state: "partial",
        through: "2026-12-23T17:30:00.000Z",
      });
      expect(await attemptsCoverage("2026-12-23T17:30:00.000Z")).toMatchObject({
        state: "partial",
        through: "2026-12-23T17:30:00.000Z",
      });
      const detail = await detailOf(
        await get("pulls/detail", {
          ...pullParams(generation),
          observedAt: "2026-12-23T18:20:00.000Z",
        })
      );
      expect(
        detail.events
          .filter(({ id }) => id === "attempt:2:1" || id === "job:5")
          .map(({ id, kind, outcome, at, receivedAt }) => ({ id, kind, outcome, at, receivedAt }))
      ).toEqual([
        {
          id: "job:5",
          kind: "job_unknown",
          outcome: null,
          at: "2026-12-23T17:31:00.000Z",
          receivedAt: "2026-12-23T17:31:00.000Z",
        },
        {
          id: "attempt:2:1",
          kind: "attempt_unknown",
          outcome: null,
          at: "2026-12-23T17:30:00.000Z",
          receivedAt: "2026-12-23T17:30:00.000Z",
        },
      ]);
    }
  );
});

test("each source reads through its newest receipt at the cutoff, at every cutoff", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  await fixture(
    {
      credits: [{}, { number: 42, issue: "VLX-999", project: "VLX" }],
      events: [
        { id: "review:1", kind: "review", native: t("10:00:00"), received: t("10:00:05") },
        { id: "review:2", kind: "review", native: t("15:00:00"), received: t("15:00:01") },
        { id: "review:3", kind: "review", native: t("15:00:00"), received: t("15:00:09") },
        {
          number: 42,
          id: "dismissal:4",
          kind: "decision",
          outcome: "dismissed",
          native: null,
          received: t("11:00:00"),
        },
      ],
    },
    async ({ get }) => {
      const reviews = async (params: Record<string, string>) =>
        (await listOf(await get("pulls", params))).receipt.coverage.find(
          ({ source }) => source === pullsCoverageSources.reviews
        );
      expect(await reviews({})).toMatchObject({
        state: "partial",
        through: "2026-12-23T15:00:09.000Z",
      });
      expect(await reviews({ observedAt: "2026-12-23T12:00:00.000Z" })).toMatchObject({
        state: "partial",
        through: "2026-12-23T10:00:05.000Z",
      });
      expect(await reviews({ observedAt: "2026-12-23T15:00:05.000Z" })).toMatchObject({
        state: "partial",
        through: "2026-12-23T15:00:01.000Z",
      });
      expect(await reviews({ observedAt: "2026-12-23T09:00:00.000Z" })).toMatchObject({
        state: "unknown",
        through: null,
      });
      for (const params of [{}, { observedAt: "2026-12-23T12:00:00.000Z" }] as Record<
        string,
        string
      >[])
        expect(await reviews({ project: "VLX", ...params })).toMatchObject({
          state: "partial",
          through: "2026-12-23T11:00:00.000Z",
        });
    }
  );
});

test("failed jobs count each outcome of failedOutcomes and not GitHub's success conclusion", async () => {
  const at = ms("2026-12-23T18:00:00Z");
  const outcomes = [...failedOutcomes, "success"];
  await fixture(
    {
      events: outcomes.map((outcome, i) => ({
        id: `job:${i}`,
        kind: "job",
        outcome,
        native: at + i,
        received: at + 60_000,
      })),
    },
    async ({ get }) => {
      const list = await listOf(await get("pulls"));
      expect(list.rows[0]).toMatchObject({
        counts: { jobs: outcomes.length },
        failedJobs: failedOutcomes.length,
      });
    }
  );
});

test("pull state follows the newest update, and census evidence is not historical", async () => {
  const opened = ms("2026-12-23T10:00:00Z");
  const merged = ms("2026-12-23T12:00:00Z");
  await fixture(
    {
      credits: [{ terminal: "merged", terminalAt: merged }, { number: 2 }],
      snapshots: [
        { id: "1", title: "Older title", state: "open", updated: opened, received: opened + 5 },
        { number: 2, id: "2", state: "closed", updated: merged, received: merged + 5 },
        { number: 2, id: "3", state: "open", updated: merged + 60_000, received: merged + 60_005 },
      ],
    },
    async ({ get }) => {
      const now = await listOf(await get("pulls", { sort: "name", order: "asc" }));
      expect(now.rows.map(({ number, state }) => [number, state])).toEqual([
        [2, "open"],
        [number, "merged"],
      ]);
      const before = await listOf(
        await get("pulls", { sort: "name", order: "asc", observedAt: "2026-12-23T12:00:30.000Z" })
      );
      expect(before.rows.map(({ number, state, title }) => [number, state, title])).toEqual([
        [2, "closed", null],
        [number, "open", "Older title"],
      ]);
    }
  );
});

test("pull state follows the newest native update, not the newest receipt", async () => {
  await fixture(
    {
      snapshots: [
        {
          id: "6",
          state: "closed",
          updated: ms("2026-12-23T11:00:00Z"),
          received: ms("2026-12-23T11:00:05Z"),
        },
        {
          id: "7",
          state: "open",
          updated: ms("2026-12-23T10:00:00Z"),
          received: ms("2026-12-23T12:00:10Z"),
        },
        {
          id: "8",
          state: "draft",
          updated: ms("2026-12-23T09:00:00Z"),
          received: ms("2026-12-23T12:00:50Z"),
        },
      ],
    },
    async ({ get }) => {
      const now = await listOf(await get("pulls"));
      expect(now.rows[0]).toMatchObject({ state: "closed", updatedAt: "2026-12-23T11:00:00.000Z" });
      const before = await listOf(await get("pulls", { observedAt: "2026-12-23T12:00:30.000Z" }));
      expect(before.rows[0]).toMatchObject({
        state: "closed",
        updatedAt: "2026-12-23T11:00:00.000Z",
      });
    }
  );
});

test("search folds Unicode case and does not match the issue list's JSON text", async () => {
  const at = ms("2026-12-23T10:00:00Z");
  await fixture(
    {
      credits: [{}, { number: 2 }],
      snapshots: [
        { number: 2, id: "1", title: "Äußere Prüfung", state: "open", updated: at, received: at },
      ],
    },
    async ({ get }) => {
      const unicode = await listOf(await get("pulls", { q: "ÄUSSERE".toLowerCase() }));
      expect(unicode.total).toBe(0);
      const folded = await listOf(await get("pulls", { q: "ÄUßERE" }));
      expect(folded.rows.map(({ number }) => number)).toEqual([2]);
      expect((await listOf(await get("pulls", { q: '"' }))).total).toBe(0);
      expect((await listOf(await get("pulls", { q: "infra-8087" }))).total).toBe(2);
    }
  );
});

test("pages continue with the shared cursor and refuse another filter, cutoff or generation", async () => {
  const credits = Array.from({ length: 53 }, (_, i) => ({ number: i + 1 }));
  await fixture({ credits }, async ({ get, republish }) => {
    const first = await listOf(await get("pulls", { sort: "name", order: "asc" }));
    expect(first.total).toBe(53);
    expect(first.rows.map((row) => row.number)).toEqual(
      Array.from({ length: 50 }, (_, i) => i + 1)
    );
    assert(first.next, "The first list page must have a continuation.");
    const params = { sort: "name", order: "asc", cursor: first.next };
    const second = await listOf(await get("pulls", params));
    expect(second.rows.map((row) => row.number)).toEqual([51, 52, 53]);
    expect(second.next).toBeNull();
    expect((await get("pulls", { ...params, q: "different" })).status).toBe(400);
    expect((await get("pulls", { ...params, cursor: "not-a-continuation" })).status).toBe(400);
    const otherCutoff = { ...params, observedAt: "2026-12-23T12:00:00.000Z" };
    expect(await refusal(await get("pulls", otherCutoff))).toEqual([400, "invalid_cursor"]);
    await republish();
    expect((await get("pulls", params)).status).toBe(409);
  });
});

test("detail pages run through same-time events before undated receipts and refuse another cutoff", async () => {
  const at = ms("2026-12-23T18:00:00Z");
  const events: Event[] = Array.from({ length: 52 }, (_, i) => ({
    id: `review:${1000 + i}`,
    kind: "review",
    native: at,
    received: at + 5,
  }));
  events.push({ id: "check:700", kind: "unresolved", native: null, received: at + 10 });
  await fixture({ events }, async ({ generation, get }) => {
    const first = await detailOf(await get("pulls/detail", pullParams(generation)));
    expect(first.events.map(({ id }) => id)).toEqual(
      Array.from({ length: 50 }, (_, i) => `review:${1000 + i}`)
    );
    assert(first.next, "The first detail page must have a continuation.");
    const second = await detailOf(
      await get("pulls/detail", { ...pullParams(generation), cursor: first.next })
    );
    expect(second.events.map(({ id }) => id)).toEqual(["review:1050", "review:1051", "check:700"]);
    expect(second.next).toBeNull();
    expect(second.pull.counts.unresolved).toBe(1);
    const observedAt = new Date(at + 5).toISOString();
    const otherCutoff = { ...pullParams(generation), cursor: first.next, observedAt };
    expect(await refusal(await get("pulls/detail", otherCutoff))).toEqual([400, "invalid_cursor"]);
  });
});

test("scope decides which pull requests a caller can list or open", async () => {
  await fixture(
    { credits: [{}, { number: 42, issue: "VLX-999", project: "VLX" }] },
    async ({ generation, get }) => {
      const wrong = await listOf(await get("pulls", { root: "INFRA-6331" }));
      expect(wrong.total).toBe(0);
      expect(
        (await get("pulls/detail", { root: "INFRA-6331", ...pullParams(generation) })).status
      ).toBe(404);
      const outside = { ...pullParams(generation), number: "42" };
      expect(await refusal(await get("pulls/detail", outside))).toEqual([404, "pull_not_found"]);
      const project = await listOf(await get("pulls", { project: "VLX" }));
      expect(project.rows.map(({ number }) => number)).toEqual([42]);
      const ancestor = await listOf(await get("pulls", { root: "INFRA-20" }));
      expect(ancestor.rows.map(({ number }) => number)).toEqual([number]);
      const later = await get("pulls", { observedAt: "2026-12-23T21:03:41.188Z" });
      expect(later.status).toBe(400);
    }
  );
});
