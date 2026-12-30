import { expect, test } from "bun:test";
import assert from "node:assert/strict";
import { type ApiRoute, apiRoutes } from "../../../shared/routes";
import { pullsCoverageSources } from "./contract";
import {
  detailOf,
  type Event,
  fixture,
  listOf,
  ms,
  number,
  pullParams,
  refusal,
  repo,
} from "./route-fixture";
import { publishRows } from "./rows-fixture";

test("the review event: native time selects, the observation cutoff admits", async () => {
  const submitted = ms("2026-12-23T16:10:35Z");
  const received = ms("2026-12-23T16:10:39.827Z");
  const window = { from: "2026-12-23T16:10:34.000Z", to: "2026-12-23T16:10:37.000Z" };
  await fixture(
    {
      events: [
        {
          id: "review:7301",
          kind: "review",
          outcome: "approved",
          native: submitted,
          received,
        },
        {
          id: "decision:7301",
          kind: "decision",
          outcome: "approved",
          native: submitted,
          received,
        },
      ],
    },
    async ({ generation, get }) => {
      const params = { ...window, ...pullParams(generation) };
      const early = await detailOf(
        await get(apiRoutes.pullsDetail, { ...params, observedAt: window.to })
      );
      expect(early.events).toEqual([]);
      expect(early.pull.counts.reviews).toBeNull();
      const boundary = await detailOf(
        await get(apiRoutes.pullsDetail, { ...params, observedAt: "2026-12-23T16:10:39.826Z" })
      );
      expect(boundary.events).toEqual([]);
      expect(boundary.pull.counts.reviews).toBeNull();
      const received = await detailOf(
        await get(apiRoutes.pullsDetail, { ...params, observedAt: "2026-12-23T16:10:39.827Z" })
      );
      expect(received.events.map(({ id }) => id).sort()).toEqual(["decision:7301", "review:7301"]);
      const late = await detailOf(
        await get(apiRoutes.pullsDetail, { ...params, observedAt: "2026-12-23T21:03:51.187Z" })
      );
      expect(late.events.map(({ id }) => id).sort()).toEqual(["decision:7301", "review:7301"]);
      expect(late.pull).toMatchObject({
        decision: "approved",
        counts: { reviews: 1, decisions: 1 },
      });
      const list = await listOf(await get(apiRoutes.pulls, { ...window, observedAt: window.to }));
      expect(list.rows[0]?.counts.reviews).toBeNull();
      const outside = await listOf(
        await get(apiRoutes.pulls, { from: "2026-12-23T16:10:36.000Z", to: window.to })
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
        await get(apiRoutes.pulls, {
          from: "2026-12-23T16:30:00.000Z",
          to: "2026-12-23T19:15:00.000Z",
        })
      );
      expect(across.rows[0]?.counts.reviews).toBe(5);
      const inside = await listOf(
        await get(apiRoutes.pulls, {
          from: "2026-12-23T16:29:00.000Z",
          to: "2026-12-23T16:30:00.001Z",
        })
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
      const before = await listOf(await get(apiRoutes.pulls, { observedAt: between }));
      expect(before.rows[0]).toMatchObject({
        decision: "approved",
        counts: { attempts: 0, requests: 1 },
        changesRequested: 0,
      });
      const now = await listOf(await get(apiRoutes.pulls));
      expect(now.rows[0]).toMatchObject({
        decision: "changes_requested",
        counts: { attempts: 1, requests: 0 },
        changesRequested: 1,
      });
      const replaced = await listOf(
        await get(apiRoutes.pulls, { observedAt: new Date(started).toISOString() })
      );
      expect(replaced.rows[0]).toMatchObject({
        decision: "changes_requested",
        counts: { attempts: 1, requests: 0 },
        changesRequested: 1,
      });
      const atReplacement = await detailOf(
        await get(apiRoutes.pullsDetail, {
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
        await get(apiRoutes.pullsDetail, { ...pullParams(generation), observedAt: between })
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
      const rolling = await listOf(await get(apiRoutes.pulls, { observedAt }));
      expect(rolling.rows[0]?.counts).toMatchObject({ attempts: 1, requests: 2 });
      const partialHours = { from: "2026-12-23T17:15:00.000Z", to: "2026-12-23T18:45:00.000Z" };
      const partial = await listOf(await get(apiRoutes.pulls, { ...partialHours, observedAt }));
      expect(partial.rows[0]?.counts).toMatchObject({ attempts: 1, requests: 2 });
    }
  );
});

test("an exact read at the cutoff drops the version that its replacement superseded at the cutoff", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  await fixture(
    {
      events: [
        {
          id: "attempt:3:1",
          kind: "request",
          outcome: "queued",
          native: t("18:00:00"),
          received: t("18:00:05"),
          until: t("18:02:00"),
        },
        {
          id: "attempt:3:1",
          kind: "attempt",
          outcome: "in_progress",
          native: t("18:00:00"),
          received: t("18:02:00"),
        },
        { id: "review:31", kind: "review", native: t("18:01:00"), received: t("18:08:00") },
      ],
    },
    async ({ get }) => {
      const counts = async (observedAt: string) =>
        (await listOf(await get(apiRoutes.pulls, { observedAt }))).rows[0]?.counts;
      expect(await counts("2026-12-23T18:02:00.000Z")).toMatchObject({
        attempts: 1,
        requests: 0,
      });
      expect(await counts("2026-12-23T18:01:59.999Z")).toMatchObject({
        attempts: 0,
        requests: 1,
      });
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
      const list = await listOf(await get(apiRoutes.pulls, { sort: "name", order: "asc" }));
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
        expect.objectContaining({
          source: pullsCoverageSources.reviews,
          state: "unknown",
          through: null,
        })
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
      const now = await listOf(await get(apiRoutes.pulls));
      expect(now.rows[0]).toMatchObject({
        decision: "unknown",
        counts: { reviews: 1, decisions: 1, unresolved: 1 },
      });
      const at = (observedAt: string) =>
        get(apiRoutes.pullsDetail, { ...pullParams(generation), observedAt }).then(detailOf);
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

test("a dismissal cancels only the review it names, so a live decision of another review stands", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  const decision = (review: number, outcome: string, clock: string, pull?: number) => ({
    ...(pull === undefined ? {} : { number: pull }),
    id: `decision:${review}`,
    kind: "decision",
    outcome,
    native: t(clock),
    received: t(clock) + 2_000,
  });
  const dismissal = (review: number, clock: string, pull?: number) => ({
    ...(pull === undefined ? {} : { number: pull }),
    id: `dismissal:${review}`,
    kind: "decision",
    outcome: "dismissed",
    native: null,
    received: t(clock),
  });
  await fixture(
    {
      credits: [{}, { number: 42 }, { number: 43 }],
      events: [
        decision(8153902764, "changes_requested", "09:14:26"),
        decision(8365934812, "approved", "12:10:18"),
        dismissal(8153902764, "12:11:30"),
        dismissal(8274823705, "12:11:33"),
        decision(7001, "approved", "11:14:26", 42),
        dismissal(7001, "12:14:26", 42),
        decision(7002, "changes_requested", "10:14:26", 43),
        decision(7003, "approved", "11:14:26", 43),
        dismissal(7003, "12:14:26", 43),
      ],
    },
    async ({ get }) => {
      const decisions = async (observedAt?: string) =>
        (
          await listOf(
            await get(apiRoutes.pulls, {
              sort: "name",
              order: "asc",
              ...(observedAt ? { observedAt } : {}),
            })
          )
        ).rows.map((row) => [row.number, row.decision]);
      expect(await decisions()).toEqual([
        [42, "unknown"],
        [43, "changes_requested"],
        [number, "approved"],
      ]);
      expect(await decisions("2026-12-23T12:12:26.000Z")).toEqual([
        [42, "approved"],
        [43, "approved"],
        [number, "approved"],
      ]);
      expect(await decisions("2026-12-23T10:44:26.000Z")).toEqual([
        [42, null],
        [43, "changes_requested"],
        [number, "changes_requested"],
      ]);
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
        const { rows } = await listOf(await get(apiRoutes.pulls, observedAt ? { observedAt } : {}));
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
        (await listOf(await get(apiRoutes.pulls, { observedAt }))).receipt.coverage.find(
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
        await get(apiRoutes.pullsDetail, {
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
          receivedAt: "2026-12-23T19:41:00.000Z",
        },
        {
          id: "attempt:2:1",
          kind: "attempt_unknown",
          outcome: null,
          at: "2026-12-23T17:30:00.000Z",
          receivedAt: "2026-12-23T19:40:00.000Z",
        },
      ]);
    }
  );
});

test("a job and an attempt created in the window that started after the cutoff make their counts unknown at the cutoff", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  const units = (pull: number): Event[] => [
    {
      number: pull,
      id: "job:837260419841",
      kind: "job",
      outcome: "success",
      native: t("04:21:18"),
      received: t("04:21:28"),
    },
    {
      number: pull,
      id: "job:837260419842",
      kind: "job",
      outcome: "success",
      native: t("05:15:42"),
      unknownFrom: t("04:21:51"),
      received: t("05:17:00.417"),
    },
    {
      number: pull,
      id: "attempt:52:1",
      kind: "attempt",
      outcome: "success",
      native: t("05:15:18"),
      unknownFrom: t("04:21:58"),
      received: t("05:18:18"),
      runId: "52",
      attempt: 1,
    },
  ];
  const window = { from: "2026-12-23T04:20:51.000Z", to: "2026-12-23T04:22:21.000Z" };
  await fixture(
    {
      credits: [{}, { number: 97032 }],
      events: [
        ...units(number),
        ...units(97032),
        {
          number: 97032,
          id: "review:9",
          kind: "review",
          native: t("04:20:18"),
          received: t("04:21:38"),
        },
      ],
    },
    async ({ generation, get }) => {
      const units = async (observedAt?: string) =>
        (
          await listOf(
            await get(apiRoutes.pulls, {
              ...window,
              sort: "name",
              ...(observedAt ? { observedAt } : {}),
            })
          )
        ).rows.map(({ number, counts: { attempts, requests, jobs }, failedJobs }) => ({
          number,
          attempts,
          requests,
          jobs,
          failedJobs,
        }));
      const unknown = { attempts: null, requests: null, jobs: null, failedJobs: null };
      expect(await units(window.to)).toEqual([
        { number: 97032, ...unknown },
        { number, ...unknown },
      ]);
      const known = { attempts: 0, requests: 0, jobs: 1, failedJobs: 0 };
      expect(await units()).toEqual([
        { number: 97032, ...known },
        { number, ...known },
      ]);
      const detail = await detailOf(
        await get(apiRoutes.pullsDetail, {
          ...window,
          ...pullParams(generation),
          observedAt: window.to,
        })
      );
      expect(
        detail.events.map(({ id, kind, outcome, at, receivedAt }) => ({
          id,
          kind,
          outcome,
          at,
          receivedAt,
        }))
      ).toEqual([
        {
          id: "attempt:52:1",
          kind: "attempt_unknown",
          outcome: null,
          at: "2026-12-23T04:21:58.000Z",
          receivedAt: "2026-12-23T05:18:18.000Z",
        },
        {
          id: "job:837260419842",
          kind: "job_unknown",
          outcome: null,
          at: "2026-12-23T04:21:51.000Z",
          receivedAt: "2026-12-23T05:17:00.417Z",
        },
        {
          id: "job:837260419841",
          kind: "job",
          outcome: "success",
          at: "2026-12-23T04:21:18.000Z",
          receivedAt: "2026-12-23T04:21:28.000Z",
        },
      ]);
    }
  );
});

test("a job created before the window that started in it by the cutoff makes Jobs unknown at the cutoff", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  const known: Event = {
    id: "job:72",
    kind: "job",
    outcome: "success",
    native: t("04:21:18"),
    received: t("04:21:28"),
  };
  const started = (pull: number, clock: string, received: string): Event[] => [
    { ...known, number: pull },
    {
      number: pull,
      id: "job:73",
      kind: "job",
      outcome: "failure",
      native: t(clock),
      unknownFrom: t("04:08:18"),
      received: t(received),
    },
  ];
  await fixture(
    {
      credits: [{}, { number: 97032 }, { number: 97033 }],
      events: [
        ...started(number, "04:21:48", "05:13:18"),
        ...started(97032, "04:21:48", "05:13:18"),
        {
          number: 97032,
          id: "review:9",
          kind: "review",
          native: t("04:20:18"),
          received: t("04:21:38"),
        },
        ...started(97033, "05:15:42", "05:17:00.417"),
      ],
    },
    async ({ generation, get }) => {
      const observedAt = "2026-12-23T04:22:21.000Z";
      const jobs = async (to: string) =>
        (
          await listOf(
            await get(apiRoutes.pulls, {
              from: "2026-12-23T04:20:51.000Z",
              to,
              observedAt,
              sort: "name",
            })
          )
        ).rows.map(({ number, counts, failedJobs }) => [number, counts.jobs, failedJobs]);
      expect(await jobs(observedAt)).toEqual([
        [97033, 1, 0],
        [97032, null, null],
        [number, null, null],
      ]);
      expect(await jobs("2026-12-23T05:23:18.000Z")).toEqual([
        [97033, 1, 0],
        [97032, null, null],
        [number, null, null],
      ]);
      const listed = async (from: string) =>
        (
          await detailOf(
            await get(apiRoutes.pullsDetail, {
              ...pullParams(generation),
              from,
              to: observedAt,
              observedAt,
            })
          )
        ).events.map(({ id, kind, at, receivedAt }) => [id, kind, at, receivedAt]);
      expect(await listed("2026-12-23T04:20:51.000Z")).toEqual([
        ["job:73", "job_unknown", "2026-12-23T04:21:48.000Z", "2026-12-23T05:13:18.000Z"],
        ["job:72", "job", "2026-12-23T04:21:18.000Z", "2026-12-23T04:21:28.000Z"],
      ]);
      expect(await listed("2026-12-23T04:03:18.000Z")).toEqual([
        ["job:72", "job", "2026-12-23T04:21:18.000Z", "2026-12-23T04:21:28.000Z"],
        ["job:73", "job_unknown", "2026-12-23T04:08:18.000Z", "2026-12-23T05:13:18.000Z"],
      ]);
    }
  );
});

test("each source reads through its newest receipt at the cutoff, at every cutoff", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  await fixture(
    {
      credits: [{}, { number: 42, issue: "MAPLE-399", project: "MAPLE" }],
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
        (await listOf(await get(apiRoutes.pulls, params))).receipt.coverage.find(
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
        expect(await reviews({ project: "MAPLE", ...params })).toMatchObject({
          state: "partial",
          through: "2026-12-23T11:00:00.000Z",
        });
    }
  );
});

test("failed jobs are the failure and timed_out job conclusions, of the seven that docs.github.com/en/rest/actions/workflow-jobs documents", async () => {
  const at = ms("2026-12-23T18:00:00Z");
  const conclusions = [
    "failure",
    "timed_out",
    "success",
    "neutral",
    "cancelled",
    "skipped",
    "action_required",
  ];
  await fixture(
    {
      events: conclusions.map((outcome, i) => ({
        id: `job:${outcome}`,
        kind: "job",
        outcome,
        native: at + i,
        received: at + 60_000,
      })),
    },
    async ({ generation, get }) => {
      const list = await listOf(await get(apiRoutes.pulls));
      expect(list.rows[0]).toMatchObject({ counts: { jobs: 7 }, failedJobs: 2 });
      const findings = await detailOf(
        await get(apiRoutes.pullsDetail, { ...pullParams(generation), view: "findings" })
      );
      expect(findings.events.map(({ id }) => id)).toEqual(["job:timed_out", "job:failure"]);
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
      const now = await listOf(await get(apiRoutes.pulls, { sort: "name", order: "asc" }));
      expect(now.rows.map(({ number, state }) => [number, state])).toEqual([
        [2, "open"],
        [number, "merged"],
      ]);
      const before = await listOf(
        await get(apiRoutes.pulls, {
          sort: "name",
          order: "asc",
          observedAt: "2026-12-23T12:00:30.000Z",
        })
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
      const now = await listOf(await get(apiRoutes.pulls));
      expect(now.rows[0]).toMatchObject({ state: "closed", updatedAt: "2026-12-23T11:00:00.000Z" });
      const before = await listOf(
        await get(apiRoutes.pulls, { observedAt: "2026-12-23T12:00:30.000Z" })
      );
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
      const unicode = await listOf(await get(apiRoutes.pulls, { q: "ÄUSSERE".toLowerCase() }));
      expect(unicode.total).toBe(0);
      const folded = await listOf(await get(apiRoutes.pulls, { q: "ÄUßERE" }));
      expect(folded.rows.map(({ number }) => number)).toEqual([2]);
      expect((await listOf(await get(apiRoutes.pulls, { q: '"' }))).total).toBe(0);
      expect((await listOf(await get(apiRoutes.pulls, { q: "starling-7502" }))).total).toBe(2);
    }
  );
});

test("pages continue with the shared cursor and refuse another filter, cutoff or generation", async () => {
  const credits = Array.from({ length: 53 }, (_, i) => ({ number: i + 1 }));
  await fixture({ credits }, async ({ get, republish }) => {
    const first = await listOf(await get(apiRoutes.pulls, { sort: "name", order: "asc" }));
    expect(first.total).toBe(53);
    expect(first.rows.map((row) => row.number)).toEqual(
      Array.from({ length: 50 }, (_, i) => i + 1)
    );
    assert(first.next, "The first list page must have a continuation.");
    const params = { sort: "name", order: "asc", cursor: first.next };
    const second = await listOf(await get(apiRoutes.pulls, params));
    expect(second.rows.map((row) => row.number)).toEqual([51, 52, 53]);
    expect(second.next).toBeNull();
    expect((await get(apiRoutes.pulls, { ...params, q: "different" })).status).toBe(400);
    expect((await get(apiRoutes.pulls, { ...params, cursor: "not-a-continuation" })).status).toBe(
      400
    );
    const otherCutoff = { ...params, observedAt: "2026-12-23T12:00:00.000Z" };
    expect(await refusal(await get(apiRoutes.pulls, otherCutoff))).toEqual([400, "invalid_cursor"]);
    await republish();
    expect((await get(apiRoutes.pulls, params)).status).toBe(409);
  });
});

test("a unit counts from when its link to the pull request is visible, not from its receipt", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  await fixture(
    {
      events: [
        {
          id: "job:81",
          kind: "job",
          outcome: "failure",
          native: t("09:55:00"),
          received: t("10:00:00"),
          visible: t("10:30:00"),
        },
      ],
    },
    async ({ get }) => {
      const jobs = async (observedAt: string) => {
        const [row] = (await listOf(await get(apiRoutes.pulls, { observedAt }))).rows;
        return [row?.counts.jobs, row?.failedJobs];
      };
      expect(await jobs("2026-12-23T10:15:00.000Z")).toEqual([null, null]);
      expect(await jobs("2026-12-23T10:30:00.000Z")).toEqual([1, 1]);
    }
  );
});

test("record says whether a credited pull request is loaded and has a GitHub receipt at the cutoff", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  await fixture(
    {
      credits: [{}, { number: 42 }, { number: 43 }, { number: 44 }],
      unloaded: [43],
      snapshots: [43, 44].map((pull) => ({
        number: pull,
        id: String(pull),
        state: "open",
        updated: t("10:00:00"),
        received: t("10:00:05"),
      })),
      events: [{ id: "review:1", kind: "review", native: t("12:00:00"), received: t("12:00:05") }],
    },
    async ({ generation, get }) => {
      const records = async (observedAt?: string) =>
        (
          await listOf(
            await get(apiRoutes.pulls, {
              sort: "name",
              order: "asc",
              ...(observedAt ? { observedAt } : {}),
            })
          )
        ).rows.map((row) => [row.number, row.record]);
      expect(await records()).toEqual([
        [42, "none"],
        [43, "not_loaded"],
        [44, "loaded"],
        [number, "loaded"],
      ]);
      expect(await records("2026-12-23T11:00:00.000Z")).toEqual([
        [42, "none"],
        [43, "not_loaded"],
        [44, "loaded"],
        [number, "none"],
      ]);
      const detail = await detailOf(await get(apiRoutes.pullsDetail, pullParams(generation)));
      expect(detail.pull.record).toBe("loaded");
    }
  );
});

test("behind counts the selection's credited pull requests a refresh has not read again since they changed, from the earliest change", async () => {
  const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
  await publishRows(
    {
      credits: [{ number }, { number: 42 }, { number: 43, issue: "MAPLE-399", project: "MAPLE" }],
    },
    async ({ db, generation, get }) => {
      const listed = async (params: Record<string, string> = {}) => {
        const list = await listOf(
          await get(apiRoutes.pulls, { sort: "name", order: "asc", ...params })
        );
        return { behind: list.behind, rows: list.rows.map((row) => [row.number, row.behind]) };
      };
      const opened = async (pull: number) =>
        detailOf(
          await get(apiRoutes.pullsDetail, { ...pullParams(generation), number: String(pull) })
        );
      expect(await listed()).toEqual({
        behind: null,
        rows: [
          [42, false],
          [number, false],
        ],
      });
      const first = await opened(number);
      expect(first.behind).toBeNull();
      expect(first.pull.behind).toBe(false);
      const write = db.query(
        "INSERT INTO pulls_behind (repo, number, changed_at) VALUES (?, ?, ?)"
      );
      for (const [pull, clock] of [
        [number, "14:20:00"],
        [42, "14:05:00"],
        [43, "13:00:00"],
        [99, "12:00:00"],
      ] as const)
        write.run(repo, pull, t(clock));
      const root = { count: 2, since: "2026-12-23T14:05:00.000Z" };
      expect(await listed()).toEqual({
        behind: root,
        rows: [
          [42, true],
          [number, true],
        ],
      });
      expect((await listed({ state: "merged", q: "nothing matches" })).behind).toEqual(root);
      expect(await listed({ project: "MAPLE" })).toEqual({
        behind: { count: 1, since: "2026-12-23T13:00:00.000Z" },
        rows: [[43, true]],
      });
      expect((await listed({ scope: "all" })).behind).toEqual({
        count: 3,
        since: "2026-12-23T13:00:00.000Z",
      });
      const behindDetail = await opened(number);
      expect(behindDetail.behind).toEqual(root);
      expect(behindDetail.pull.behind).toBe(true);
      db.run("DELETE FROM pulls_behind WHERE number = ?", [number]);
      const caughtUp = await opened(number);
      expect(caughtUp.pull.behind).toBe(false);
      expect(caughtUp.behind).toEqual({ count: 1, since: "2026-12-23T14:05:00.000Z" });
    }
  );
});

test("credit coverage is partial while a credited pull request in the selection is not loaded", async () => {
  const native = ms("2026-12-23T18:00:00Z");
  await fixture(
    {
      credits: [{}, { number: 42 }, { number: 43, issue: "MAPLE-399", project: "MAPLE" }],
      events: [{ id: "review:1", kind: "review", native, received: native + 1 }],
      unloaded: [42, 43],
    },
    async ({ generation, get }) => {
      const credit = async (path: ApiRoute, params: Record<string, string>) =>
        (path === apiRoutes.pulls
          ? await listOf(await get(path, params))
          : await detailOf(await get(path, params))
        ).receipt.coverage.find(({ source }) => source === pullsCoverageSources.credit);
      const list = await listOf(await get(apiRoutes.pulls, { sort: "name", order: "asc" }));
      expect(list.rows.map((row) => [row.number, row.counts.reviews])).toEqual([
        [42, null],
        [number, 1],
      ]);
      const root = await credit(apiRoutes.pulls, {});
      expect(root?.state).toBe("partial");
      expect(root?.detail).toContain("1 of 2");
      expect((await credit(apiRoutes.pulls, { state: "open" }))?.state).toBe("partial");
      const maple = await credit(apiRoutes.pulls, { project: "MAPLE" });
      expect(maple?.state).toBe("partial");
      expect(maple?.detail).toContain("1 of 1");
      const opened = await credit(apiRoutes.pullsDetail, pullParams(generation));
      expect(opened?.state).toBe("partial");
      expect(opened?.detail).not.toContain("Not loaded yet");
    }
  );
  await fixture({ credits: [{}, { number: 42 }] }, async ({ get }) => {
    const list = await listOf(await get(apiRoutes.pulls));
    const credit = list.receipt.coverage.find(
      ({ source }) => source === pullsCoverageSources.credit
    );
    expect(credit?.state).toBe("partial");
    expect(credit?.detail).toMatch(/verify.*every pull request credit/);
    expect(credit?.detail).not.toContain("Not loaded yet");
  });
});

test("scope decides which pull requests a caller can list or open", async () => {
  await fixture(
    { credits: [{}, { number: 42, issue: "MAPLE-399", project: "MAPLE" }] },
    async ({ generation, get }) => {
      const wrong = await listOf(await get(apiRoutes.pulls, { root: "STARLING-7501" }));
      expect(wrong.total).toBe(0);
      expect(
        (await get(apiRoutes.pullsDetail, { root: "STARLING-7501", ...pullParams(generation) }))
          .status
      ).toBe(404);
      const outside = { ...pullParams(generation), number: "42" };
      const missing = await get(apiRoutes.pullsDetail, outside);
      expect(missing.status).toBe(404);
      expect(await missing.json()).toMatchObject({
        error: {
          code: "pull_not_found",
          message: expect.stringMatching(/no saved credit.*verify.*every pull request credit/i),
        },
      });
      const project = await listOf(await get(apiRoutes.pulls, { project: "MAPLE" }));
      expect(project.rows.map(({ number }) => number)).toEqual([42]);
      const ancestor = await listOf(await get(apiRoutes.pulls, { root: "STARLING-55" }));
      expect(ancestor.rows.map(({ number }) => number)).toEqual([number]);
      const later = await get(apiRoutes.pulls, { observedAt: "2026-12-23T21:03:51.188Z" });
      expect(later.status).toBe(400);
    }
  );
});
