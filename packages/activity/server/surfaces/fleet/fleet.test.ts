import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { type Model, openModel, surfacePreparation, type TimeRange } from "../../model";
import type { Sources } from "../../sources/types";
import { fleetSchema, treeSchema } from "./contract";
import { routes } from "./index";
import type { FleetPlacement, FleetRuntime } from "./runtime";
import { migrations, prepareFleetWrite, readStored, staleMs } from "./storage";
import {
  type FleetSpend,
  type FleetTranscript,
  type FleetTranscripts,
  spendBucketMs,
} from "./transcripts";

const cut = {
  from: Date.parse("2026-12-22T21:00:15.895Z"),
  to: Date.parse("2026-12-23T21:00:15.895Z"),
  previous: null,
};
const staleId = "stale-witness";
const host = "test-box";
const address = "http://localhost";
const recent = cut.to - 60_000;
const recorded = Date.parse("2026-12-23T16:55:50.886Z");
const older = cut.to - 7_200_000;
const importStarted = Date.parse("2026-12-23T17:50:23.629Z");
const headers = { "Tailscale-User-Login": "operator@example.com" };
const bucket = (at: number) => Math.floor(at / spendBucketMs);
const iso = (at: number) => new Date(at).toISOString();

const sources: Sources = {
  async *issues() {
    yield {
      key: "TEST-1",
      project: "TEST",
      title: "Parent issue",
      status: "in_progress",
      ancestors: [],
    };
    yield {
      key: "TEST-2",
      project: "TEST",
      title: "Child",
      status: "in_progress",
      ancestors: ["TEST-1"],
    };
  },
  async *memberships() {
    yield {
      issueKey: "TEST-2",
      host,
      sessionId: "parent",
      title: "Parent",
      role: null,
      startedAt: cut.from,
      endedAt: null,
      evidence: ["claim"],
    };
    // The stored link ends before the window, but the session goes on working in it.
    yield {
      issueKey: "TEST-1",
      host,
      sessionId: "linked-early",
      title: "Linked early",
      role: null,
      startedAt: cut.from - 10_000,
      endedAt: cut.from - 5_000,
      evidence: ["title"],
    };
  },
  async *transcriptSpans() {
    yield { host, sessionId: "parent", from: cut.from, to: cut.to - 1 };
    yield { host, sessionId: "linked-early", from: cut.from - 10_000, to: cut.to - 1 };
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  coverage: async () => [],
  transcript: async () => [],
};

function placement(
  id: string,
  machine = host,
  fields: Partial<FleetPlacement> = {}
): FleetPlacement {
  return {
    host: machine,
    id,
    title: id,
    kind: "box",
    registration: "live",
    startedAt: null,
    node: null,
    cpu: null,
    memory: null,
    ...fields,
  };
}

function session(id: string, fields: Partial<FleetTranscript> = {}): FleetTranscript {
  return {
    host,
    id,
    title: id,
    parentId: null,
    startedAt: cut.from,
    endedAt: null,
    batch: 1,
    recordReset: 0,
    activity: { at: older, kind: "assistant" },
    call: null,
    reads: { records: true, calls: true },
    ...fields,
  };
}

const noSpend = { members: [], buckets: [] } satisfies FleetSpend;
const freshImport = [{ host, importStarted: cut.to, newestRecord: recent }];
// A session given a `first` counts as read for its first event in this refresh.
const transcripts = (fields: Partial<FleetTranscripts>): FleetTranscripts => ({
  sessions: [],
  spend: noSpend,
  imports: freshImport,
  unlinked: [],
  coverage: [],
  ...fields,
  firsts: (fields.sessions ?? [])
    .filter(({ first }) => first !== undefined)
    .map(({ host, id, recordReset }) => ({ host, id, recordReset })),
});

async function publish(
  model: Model,
  range: TimeRange,
  placements: FleetPlacement[],
  read: FleetTranscripts,
  state: FleetRuntime["state"] = "complete"
) {
  const roster: FleetRuntime = { placements, coverage: [], observedAt: range.to, state };
  return model.refresh(sources, range, AbortSignal.timeout(5_000), [
    {
      surface: "fleet",
      prepare: async (refreshCut) => prepareFleetWrite(refreshCut, roster, read),
    },
  ]);
}

async function serve(
  placements: FleetPlacement[],
  read: FleetTranscripts,
  verify: (fetch: (path: string) => Promise<Response>, generation: string) => Promise<void>
) {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const generation = await publish(model, cut, placements, read);
  const handle = createHandler(routes({ model }));
  await verify(
    (path) => Promise.resolve(handle(new Request(`${address}${path}`, { headers }))),
    generation.id
  );
}

const bounds = "from=2026-12-22T21%3A00%3A15.895Z&to=2026-12-23T21%3A00%3A15.895Z";
const roster = async (fetch: (path: string) => Promise<Response>, query = "") => {
  const response = await fetch(`/api/fleet?${bounds}${query}`);
  expect(response.status).toBe(200);
  return fleetSchema.parse(await response.json());
};

test("a row shows its last imported record, and its host shows its newest record and import start", async () => {
  await serve(
    [placement(staleId), placement("long-gap"), placement("recent"), placement("no-copy")],
    transcripts({
      sessions: [
        session(staleId, {
          activity: { at: recorded, kind: "tool_result" },
          first: { at: cut.from, kind: "assistant", starter: null },
        }),
        session("long-gap", { activity: { at: recorded - 3_600_000, kind: "assistant" } }),
        session("recent", {
          activity: null,
          call: {
            at: importStarted - 1_000,
            firstAt: older,
            repeats: 2,
            tool: "bash",
            arguments: { kind: "text", fields: 0 },
          },
        }),
      ],
      imports: [{ host, importStarted, newestRecord: importStarted - 1_000 }],
    }),
    async (fetch) => {
      const page = await roster(fetch);
      expect(page.hosts).toEqual([
        {
          host,
          importStarted: iso(importStarted),
          newestRecord: iso(importStarted - 1_000),
          stale: true,
          sessions: 3,
        },
      ]);
      expect(page.rosterState).toBe("complete");
      expect(page.order).toBe("silence");
      expect(page.sessions.rows.map(({ id }) => id)).toEqual([
        "long-gap",
        staleId,
        "recent",
        "no-copy",
      ]);
      const rows = new Map(page.sessions.rows.map((row) => [row.id, row]));
      expect(rows.get(staleId)).toMatchObject({
        activity: { at: iso(recorded), kind: "tool_result" },
        transcript: "matched",
        starter: null,
        firstEvent: { at: iso(cut.from), kind: "assistant" },
      });
      expect(rows.get("recent")).toMatchObject({
        activity: { at: iso(importStarted - 1_000), kind: "tool_call" },
        call: { tool: "bash", repeats: 2, arguments: { kind: "text", fields: 0 } },
      });
      expect(rows.get("no-copy")).toMatchObject({ transcript: "none", activity: null });
      expect(page.counts).toEqual({ sessions: 4, noSession: 0, noTranscript: 1, unlinked: 0 });
      const latest = await roster(fetch, "&order=latest");
      expect(latest.sessions.rows.map(({ id }) => id)).toEqual([
        "recent",
        staleId,
        "long-gap",
        "no-copy",
      ]);
      expect((await fetch(`/api/fleet?${bounds}&order=quiet`)).status).toBe(400);
    }
  );
});

test("the oldest-record order counts from each host's own newest record", async () => {
  const lagging = "lagging-box";
  await serve(
    [placement("lagging-current", lagging), placement("fresh-but-quiet")],
    transcripts({
      sessions: [
        session("lagging-current", {
          host: lagging,
          activity: { at: older - 3_600_000, kind: "assistant" },
        }),
        session("fresh-but-quiet", { activity: { at: older, kind: "assistant" } }),
      ],
      imports: [
        { host: lagging, importStarted: cut.to, newestRecord: older - 3_600_000 },
        { host, importStarted: cut.to, newestRecord: recent },
      ],
    }),
    async (fetch) => {
      const page = await roster(fetch);
      expect(page.sessions.rows.map(({ id }) => id)).toEqual([
        "fresh-but-quiet",
        "lagging-current",
      ]);
    }
  );
});

test("a host is stale when its import started long before the cut or its newest record is far behind the import", async () => {
  const cases = [
    { importStarted: cut.to, newestRecord: recent, stale: false },
    { importStarted: cut.to - staleMs - 1, newestRecord: cut.to - staleMs - 1, stale: true },
    { importStarted: cut.to, newestRecord: cut.to - staleMs - 1, stale: true },
  ];
  for (const { stale, ...entry } of cases) {
    await serve(
      [placement("one")],
      transcripts({ sessions: [session("one")], imports: [{ host, ...entry }] }),
      async (fetch) => {
        expect((await roster(fetch)).hosts.map((row) => row.stale)).toEqual([stale]);
      }
    );
  }
});

test("a host with no committed import stays in the host list with unknown times", async () => {
  await serve(
    [placement("one")],
    transcripts({ sessions: [session("one")], imports: [] }),
    async (fetch) => {
      expect((await roster(fetch)).hosts).toEqual([
        { host, importStarted: null, newestRecord: null, stale: true, sessions: 1 },
      ]);
    }
  );
});

test("a failed read shows the record or call as unknown, never an older value", async () => {
  await serve(
    [placement("records-failed"), placement("calls-failed")],
    transcripts({
      sessions: [
        session("records-failed", {
          activity: null,
          call: {
            at: recent,
            firstAt: null,
            repeats: 0,
            tool: "bash",
            arguments: { kind: "empty", fields: 0 },
          },
          reads: { records: false, calls: true },
        }),
        session("calls-failed", { call: null, reads: { records: true, calls: false } }),
      ],
    }),
    async (fetch) => {
      const rows = new Map((await roster(fetch)).sessions.rows.map((row) => [row.id, row]));
      expect(rows.get("records-failed")).toMatchObject({ activity: null, transcript: "partial" });
      expect(rows.get("records-failed")?.call).not.toBeNull();
      expect(rows.get("calls-failed")).toMatchObject({ call: null, transcript: "partial" });
      expect(rows.get("calls-failed")?.activity).not.toBeNull();
      expect((await roster(fetch, "&order=latest")).sessions.rows.map(({ id }) => id)).toEqual([
        "calls-failed",
        "records-failed",
      ]);
    }
  );
});

test("a pod with no session and a copy that cannot be linked each say so", async () => {
  await serve(
    [
      placement("pod-a", "pod-a", {
        kind: "pod",
        registration: "none",
        title: null,
        cpu: "2",
        memory: "4Gi",
      }),
      placement("unlinked", "pod-b", { kind: "pod" }),
      placement("unresponsive", host, { registration: "unresponsive" }),
    ],
    transcripts({
      sessions: [session("unresponsive")],
      unlinked: [{ host: "pod-b", id: "unlinked" }],
    }),
    async (fetch) => {
      const page = await roster(fetch);
      const rows = new Map(page.sessions.rows.map((row) => [row.id, row]));
      expect(rows.get("pod-a")).toMatchObject({
        registration: "none",
        transcript: "none",
        cpu: "2",
        memory: "4Gi",
      });
      expect(rows.get("unlinked")).toMatchObject({ registration: "live", transcript: "unlinked" });
      expect(rows.get("unresponsive")).toMatchObject({
        registration: "unresponsive",
        transcript: "matched",
      });
      expect(page.counts).toEqual({ sessions: 2, noSession: 1, noTranscript: 0, unlinked: 1 });
    }
  );
});

test("roster pages keep the generation, do not carry trees and never substitute for an empty scope", async () => {
  const placements = Array.from({ length: 62 }, (_, i) =>
    placement(`agent-${String(i).padStart(2, "0")}`)
  );
  placements.push(placement("parent"), placement("linked-early"));
  await serve(placements, transcripts({ imports: [] }), async (fetch, generation) => {
    const page = await roster(fetch);
    expect(page.counts).toMatchObject({ sessions: 64, noTranscript: 64 });
    expect(page.sessions.rows).toHaveLength(50);
    expect(page.sessions.next).not.toBeNull();
    const second = await roster(fetch, `&cursor=${page.sessions.next}`);
    expect(second.receipt.generation).toBe(generation);
    expect(
      new Set([...page.sessions.rows, ...second.sessions.rows].map((row) => row.id)).size
    ).toBe(64);
    expect(second.sessions.next).toBeNull();
    expect(
      (await fetch(`/api/fleet?${bounds}&order=latest&cursor=${page.sessions.next}`)).status
    ).toBe(400);
    const scoped = await roster(fetch, "&root=TEST-1");
    expect(scoped.sessions.rows.map(({ id, issueKeys }) => [id, issueKeys])).toEqual([
      ["linked-early", ["TEST-1"]],
      ["parent", ["TEST-2"]],
    ]);
    const wrong = await roster(fetch, "&root=TEST-999");
    expect(wrong.counts.sessions).toBe(0);
    expect(wrong.receipt.label).toBe("TEST-999");
  });
});

test("a partial roster keeps the stored prices of trees it did not see; a complete one drops them", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  await publish(
    model,
    cut,
    [placement("parent")],
    transcripts({
      sessions: [session("parent", { first: null })],
      spend: {
        members: [{ host, id: "parent", batch: 1 }],
        buckets: [{ host, id: "parent", bucket: bucket(older), usd: 3, responses: 3 }],
      },
    })
  );
  const stored = () => readStored(model.db, null);
  const next = { from: cut.from + spendBucketMs, to: cut.to + spendBucketMs };
  await publish(model, next, [], transcripts({}), "partial");
  expect(stored().priced.size).toBe(1);
  expect(stored().firsts.size).toBe(1);
  await publish(
    model,
    { from: next.from + spendBucketMs, to: next.to + spendBucketMs },
    [],
    transcripts({})
  );
  expect(stored().priced.size).toBe(0);
  expect(stored().firsts.size).toBe(0);
});

test("a refresh that fails keeps the members already written, and a raised batch makes a member unread again", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const members = [
    session("parent", { first: { at: cut.from, kind: "user", starter: "agent" } }),
    session("child", { parentId: "parent" }),
  ];
  await publish(
    model,
    cut,
    [placement("parent")],
    transcripts({
      sessions: members,
      spend: {
        members: [{ host, id: "parent", batch: 1 }],
        buckets: [{ host, id: "parent", bucket: bucket(older), usd: 3, responses: 3 }],
      },
    })
  );
  const kept = model.current()?.id;
  const failed = await model.refresh(
    sources,
    { from: cut.from + spendBucketMs, to: cut.to + spendBucketMs },
    AbortSignal.timeout(5_000),
    [
      {
        surface: "fleet",
        prepare: async () => Promise.reject(new Error("the store refused the read")),
      },
    ]
  );
  expect(failed.id).not.toBe(kept);
  expect(surfacePreparation(model.db, "fleet")).toMatchObject({ generation: kept });
  expect([...readStored(model.db, null).priced.entries()]).toEqual([
    [JSON.stringify([host, "parent"]), 1],
  ]);
  const handle = createHandler(routes({ model }));
  const read = async (generation: string) =>
    treeSchema.parse(
      await (
        await handle(
          new Request(
            `${address}/api/fleet/tree?${bounds}&host=${host}&session=parent&generation=${generation}`,
            { headers }
          )
        )
      ).json()
    );
  const current = model.current()?.id ?? "";
  const before = await read(current);
  expect(before.receipt.surfaceData).toMatchObject({
    dataFrom: expect.any(String),
    reason: expect.any(String),
  });
  expect(before.spend).toMatchObject({ members: 2, pricedMembers: 1, unread: 1 });
  expect(before.root).toMatchObject({ launchRead: true, starter: { kind: "agent" } });
  expect(before.children.rows[0]).toMatchObject({ launchRead: false, firstEvent: null });
  const rosterPage = async (generation: string) =>
    fleetSchema.parse(
      await (
        await handle(
          new Request(`${address}/api/fleet?${bounds}&generation=${generation}`, { headers })
        )
      ).json()
    );
  const rosterRow = async (generation: string) =>
    (await rosterPage(generation)).sessions.rows.find(({ id }) => id === "parent");
  expect((await rosterPage(current)).receipt.surfaceData).toMatchObject({
    reason: expect.any(String),
  });
  expect((await rosterRow(current))?.treeUnread).toBe(1);
  const raised = await publish(
    model,
    { from: cut.from + 2 * spendBucketMs, to: cut.to + 2 * spendBucketMs },
    [placement("parent")],
    transcripts({
      sessions: [
        session("parent", { batch: 2, recordReset: 2 }),
        session("child", { parentId: "parent" }),
      ],
    })
  );
  const after = await read(raised.id);
  expect(after.spend).toMatchObject({ members: 2, pricedMembers: 0, unread: 2 });
  expect(after.root).toMatchObject({ launchRead: false, starter: null, firstEvent: null });
  expect((await rosterRow(raised.id))?.treeUnread).toBe(2);
});

test("loads the selected tree's immediate children with the recorded price and member counts", async () => {
  const otherHost = "other-box";
  const members = ["parent", "child", "grandchild", "unrelated"].map((id) => ({
    host,
    id,
    batch: 1,
  }));
  await serve(
    [
      placement("parent"),
      placement("child"),
      placement("child", otherHost),
      placement("unrelated"),
    ],
    transcripts({
      sessions: [
        session("parent", { first: { at: cut.from, kind: "user", starter: "scheduled" } }),
        session("child", {
          parentId: "parent",
          first: { at: cut.from + 1_000, kind: "user", starter: "agent" },
        }),
        session("child", { host: otherHost }),
        session("grandchild", { parentId: "child" }),
        session("unrelated"),
      ],
      spend: {
        members: [...members, { host: otherHost, id: "child", batch: 1 }],
        buckets: [
          { host, id: "parent", bucket: bucket(cut.from), usd: 183.4066172, responses: 1317 },
          { host, id: "child", bucket: bucket(older), usd: 24.724324, responses: 206 },
          { host, id: "parent", bucket: bucket(cut.from) - 1, usd: 700, responses: 1 },
          { host: otherHost, id: "child", bucket: bucket(older), usd: 500, responses: 1 },
          { host, id: "grandchild", bucket: bucket(older), usd: 0, responses: 1 },
        ],
      },
    }),
    async (fetch, generation) => {
      const base = `/api/fleet/tree?${bounds}&host=${host}&session=parent&generation=${generation}`;
      const response = await fetch(base);
      expect(response.status).toBe(200);
      const tree = treeSchema.parse(await response.json());
      expect(tree.spend).toEqual({
        usd: expect.closeTo(208.1309412, 9),
        members: 3,
        pricedMembers: 3,
        unread: 0,
        responses: 1524,
        window: { from: iso(cut.from), to: iso(cut.to) },
      });
      expect(tree.root.starter).toEqual({ at: iso(cut.from), kind: "scheduled" });
      expect(tree.children.rows).toEqual([
        {
          host,
          id: "child",
          title: "child",
          parent: { host, id: "parent", title: "parent" },
          launchRead: true,
          firstEvent: { at: iso(cut.from + 1_000), kind: "user" },
          starter: { at: iso(cut.from + 1_000), kind: "agent" },
          hasChildren: true,
        },
      ]);
      const expanded = treeSchema.parse(
        await (await fetch(`${base}&branchHost=${host}&branchSession=child`)).json()
      );
      expect(expanded.children.rows.map(({ id }) => id)).toEqual(["grandchild"]);
      expect((await fetch(`${base}&branchHost=${otherHost}&branchSession=child`)).status).toBe(404);
      expect((await fetch(`${base}&root=TEST-999`)).status).toBe(404);
      expect((await fetch(base.replace(generation, "older"))).status).toBe(409);
    }
  );
});

test("a refresh replaces only the members it read, counts a changed member it did not read as unread, and a full pass drops buckets before the window", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const tree = (batches: Record<string, number>) => [
    session("parent", { batch: batches.parent }),
    session("child", { parentId: "parent", batch: batches.child }),
    session("grandchild", { parentId: "child", batch: batches.grandchild }),
  ];
  await publish(
    model,
    cut,
    [placement("parent")],
    transcripts({
      sessions: tree({ parent: 1, child: 1, grandchild: 1 }),
      spend: {
        members: [
          { host, id: "parent", batch: 1 },
          { host, id: "child", batch: 1 },
          { host, id: "grandchild", batch: 1 },
        ],
        buckets: [
          { host, id: "parent", bucket: bucket(older), usd: 1, responses: 1 },
          { host, id: "child", bucket: bucket(older), usd: 2, responses: 2 },
          { host, id: "grandchild", bucket: bucket(older), usd: 4, responses: 4 },
          { host, id: "parent", bucket: bucket(cut.from) - 1, usd: 16, responses: 16 },
        ],
      },
    })
  );
  const stored = () =>
    model.db.query("SELECT count(*) AS n FROM fleet_member_spend").get() as { n: number };
  expect(stored().n).toBe(3);
  const next = { from: cut.from + spendBucketMs, to: cut.to + spendBucketMs };
  const generation = await publish(
    model,
    next,
    [placement("parent")],
    transcripts({
      sessions: tree({ parent: 1, child: 2, grandchild: 2 }),
      spend: {
        members: [{ host, id: "child", batch: 2 }],
        buckets: [{ host, id: "child", bucket: bucket(recent), usd: 8, responses: 8 }],
      },
    })
  );
  const handle = createHandler(routes({ model }));
  const window = `from=${encodeURIComponent(iso(next.from))}&to=${encodeURIComponent(iso(next.to))}`;
  const response = await handle(
    new Request(
      `${address}/api/fleet/tree?${window}&host=${host}&session=parent&generation=${generation.id}`,
      {
        headers,
      }
    )
  );
  expect(response.status).toBe(200);
  const { spend } = treeSchema.parse(await response.json());
  expect(spend).toMatchObject({ usd: 9, members: 3, pricedMembers: 2, unread: 1, responses: 9 });
});

test("another host's copy supplies a placement's record only through the reader's placement link", async () => {
  const copied = "copy-matching-id";
  const linked = "copy-with-link";
  const box = "archive";
  await serve(
    [placement(copied), placement(linked)],
    transcripts({
      sessions: [
        session(copied, { host: box }),
        session(linked, { host: box, placementHost: host }),
      ],
      imports: [{ host: box, importStarted: cut.to, newestRecord: older }],
    }),
    async (fetch) => {
      const rows = new Map((await roster(fetch)).sessions.rows.map((row) => [row.id, row]));
      expect(rows.get(copied)).toMatchObject({ importHost: null, activity: null });
      expect(rows.get(linked)).toMatchObject({
        importHost: box,
        host,
        activity: { at: iso(older), kind: "assistant" },
      });
    }
  );
});
