import { expect, test } from "bun:test";
import assert from "node:assert/strict";
import { apiRoutes } from "../../../shared/routes";
import { detailOf, type Event, fixture, ms, pullParams, refusal } from "./route-fixture";

const t = (clock: string) => ms(`2026-12-23T${clock}Z`);
const event = (id: string, kind: string, outcome: string, clock: string): Event => ({
  id,
  kind,
  outcome,
  native: t(clock),
  received: t(clock) + 5_000,
  runId: "5",
  attempt: 1,
});
const action = (id: string, name: string, reason: string, clock: string) => ({
  id,
  action: name,
  reason,
  received: t(clock),
});

test("the findings view lists change requests, failed attempts and jobs, and holding queue actions, newest first", async () => {
  await fixture(
    {
      events: [
        event("decision:1", "decision", "changes_requested", "16:00:00"),
        event("decision:2", "decision", "approved", "16:30:00"),
        {
          id: "dismissal:1",
          kind: "decision",
          outcome: "dismissed",
          native: null,
          received: t("16:45:00"),
        },
        event("job:3", "job", "failure", "17:00:00"),
        event("job:4", "job", "success", "17:10:00"),
        event("attempt:5:1", "attempt", "timed_out", "17:20:00"),
        {
          ...event("job:6", "job", "failure", "17:40:00"),
          unknownFrom: t("17:40:00"),
          received: t("19:00:00"),
        },
      ],
      queue: [
        {
          ...action("queue:early", "dequeued", "CI_FAILURE", "17:00:00"),
          received: ms("2026-12-22T20:00:00Z"),
        },
        action("queue:b", "enqueued", "", "18:05:00"),
        action("queue:a", "dequeued", "CI_FAILURE", "18:10:00"),
        action("queue:c", "auto_merge_disabled", "Pull request was closed", "18:20:00"),
        action("queue:d", "auto_merge_disabled", "Base branch changed", "18:30:00"),
        action("queue:e", "dequeued", "MERGE_CONFLICT", "18:31:00"),
        action("queue:f", "dequeued", "CI_TIMEOUT", "18:32:00"),
        action("queue:g", "dequeued", "INVALID_MERGE_COMMIT", "18:33:00"),
        action("queue:h", "dequeued", "MANUAL", "18:34:00"),
        action("queue:i", "auto_merge_enabled", "", "18:35:00"),
      ],
    },
    async ({ generation, get }) => {
      const ids = async (params: Record<string, string>) =>
        (
          await detailOf(await get(apiRoutes.pullsDetail, { ...pullParams(generation), ...params }))
        ).events.map(({ id, kind }) => `${kind} ${id}`);
      expect(await ids({ view: "findings" })).toEqual([
        "job job:6",
        "attempt attempt:5:1",
        "job job:3",
        "decision decision:1",
        "queue queue:g",
        "queue queue:f",
        "queue queue:e",
        "queue queue:d",
        "queue queue:a",
      ]);
      const earlier = "2026-12-23T18:15:00.000Z";
      expect(await ids({ view: "findings", observedAt: earlier })).toEqual([
        "attempt attempt:5:1",
        "job job:3",
        "decision decision:1",
        "queue queue:a",
      ]);
      expect(await ids({ observedAt: earlier })).toEqual([
        "job_unknown job:6",
        "attempt attempt:5:1",
        "job job:4",
        "job job:3",
        "decision decision:2",
        "decision decision:1",
        "queue queue:a",
        "queue queue:b",
        "decision dismissal:1",
      ]);
      const all = await detailOf(await get(apiRoutes.pullsDetail, pullParams(generation)));
      expect(all.events.find(({ id }) => id === "queue:a")).toEqual({
        id: "queue:a",
        kind: "queue",
        label: "CI_FAILURE",
        outcome: "dequeued",
        at: null,
        receivedAt: "2026-12-23T18:10:00.000Z",
        revision: null,
        url: "https://github.com/cybermonklabs/legion/pull/97031",
        runId: null,
        attempt: null,
        finding: true,
      });
      expect(all.events.map(({ id }) => id)).not.toContain("queue:early");
      const marked = async (observedAt?: string) =>
        (
          await detailOf(
            await get(apiRoutes.pullsDetail, {
              ...pullParams(generation),
              ...(observedAt ? { observedAt } : {}),
            })
          )
        ).events.map(({ id, finding }) => `${id} ${finding}`);
      expect(await marked()).toEqual([
        "job:6 true",
        "attempt:5:1 true",
        "job:4 false",
        "job:3 true",
        "decision:2 false",
        "decision:1 true",
        "queue:i false",
        "queue:h false",
        "queue:g true",
        "queue:f true",
        "queue:e true",
        "queue:d true",
        "queue:c false",
        "queue:a true",
        "queue:b false",
        "dismissal:1 false",
      ]);
      expect(await marked(earlier)).toEqual([
        "job:6 false",
        "attempt:5:1 true",
        "job:4 false",
        "job:3 true",
        "decision:2 false",
        "decision:1 true",
        "queue:a true",
        "queue:b false",
        "dismissal:1 false",
      ]);
    }
  );
});

test("the findings view pages with its own cursor, which another view refuses", async () => {
  const events = Array.from({ length: 51 }, (_, i) =>
    event(`job:${100 + i}`, "job", "failure", `17:${String(i).padStart(2, "0")}:00`)
  );
  events.push(event("job:200", "job", "success", "17:55:00"));
  await fixture(
    { events, queue: [action("queue:a", "dequeued", "CI_FAILURE", "18:10:00")] },
    async ({ generation, get }) => {
      const findings = { ...pullParams(generation), view: "findings" };
      const first = await detailOf(await get(apiRoutes.pullsDetail, findings));
      expect(first.events.map(({ id }) => id)).toEqual(
        Array.from({ length: 50 }, (_, i) => `job:${150 - i}`)
      );
      assert(first.next, "The first findings page must have a continuation.");
      const second = await detailOf(
        await get(apiRoutes.pullsDetail, { ...findings, cursor: first.next })
      );
      expect(second.events.map(({ id }) => id)).toEqual(["job:100", "queue:a"]);
      expect(second.next).toBeNull();
      const all = { ...pullParams(generation), cursor: first.next };
      expect(await refusal(await get(apiRoutes.pullsDetail, all))).toEqual([400, "invalid_cursor"]);
      expect(
        await refusal(await get(apiRoutes.pullsDetail, { ...findings, view: "failed" }))
      ).toEqual([400, "invalid_parameter"]);
    }
  );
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
    const first = await detailOf(await get(apiRoutes.pullsDetail, pullParams(generation)));
    expect(first.events.map(({ id }) => id)).toEqual(
      Array.from({ length: 50 }, (_, i) => `review:${1000 + i}`)
    );
    assert(first.next, "The first detail page must have a continuation.");
    const second = await detailOf(
      await get(apiRoutes.pullsDetail, { ...pullParams(generation), cursor: first.next })
    );
    expect(second.events.map(({ id }) => id)).toEqual(["review:1050", "review:1051", "check:700"]);
    expect(second.next).toBeNull();
    expect(second.pull.counts.unresolved).toBe(1);
    const observedAt = new Date(at + 5).toISOString();
    const otherCutoff = { ...pullParams(generation), cursor: first.next, observedAt };
    expect(await refusal(await get(apiRoutes.pullsDetail, otherCutoff))).toEqual([
      400,
      "invalid_cursor",
    ]);
  });
});
