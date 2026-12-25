import { expect, test } from "bun:test";
import { pageSize } from "../../../shared/contract";
import { createHandler } from "../../http";
import { type Model, openModel, surfacePreparation, type TimeRange } from "../../model";
import type { Sources } from "../../sources/types";
import { fleetSchema, treeSchema } from "./contract";
import { routes } from "./index";
import type { FleetPlacement, FleetRuntime } from "./runtime";
import { migrations, prepareFleetWrite, readStored, staleMs } from "./storage";
import {
  type FleetFirst,
  type FleetSpendBucket,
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

// A session given a `first` has its first record read in this refresh: null when none was found.
type Member = FleetTranscript & { first?: FleetFirst };
function session(id: string, fields: Partial<Member> = {}): Member {
  return {
    host,
    id,
    title: id,
    parentId: null,
    startedAt: cut.from,
    endedAt: null,
    activity: { at: older, kind: "assistant" },
    call: null,
    reads: { records: true, calls: true },
    ...fields,
  };
}

const freshImport = [{ host, importStarted: cut.to, newestRecord: recent }];
const allTime = { from: 0, to: 8_640_000_000_000_000 };
interface Read extends Partial<Omit<FleetTranscripts, "sessions">> {
  sessions?: Member[];
  // Prices read in this refresh for the listed members, over every bucket.
  spend?: { members: { host: string; id: string }[]; buckets: FleetSpendBucket[] };
}
const transcripts = ({ sessions = [], spend, ...fields }: Read): FleetTranscripts => {
  const read = sessions.filter(({ first }) => first !== undefined);
  return {
    restart: false,
    prices: spend ? [{ ...allTime, ...spend }] : [],
    firsts: read.length
      ? [
          {
            members: read,
            rows: read.flatMap(({ host, id, first }) => (first ? [{ host, id, first }] : [])),
          },
        ]
      : [],
    progress: { pricesFrom: 0, firstsFrom: 0 },
    imports: freshImport,
    unlinked: [],
    coverage: [],
    ...fields,
    sessions: sessions.map(({ first: _first, ...member }) => member),
  };
};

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
      expect(page.counts).toEqual({
        sessions: 4,
        noSession: 0,
        noTranscript: 1,
        unlinked: 0,
        partial: 0,
      });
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
      const page = await roster(fetch);
      expect(page.counts.partial).toBe(2);
      const rows = new Map(page.sessions.rows.map((row) => [row.id, row]));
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
      expect(page.counts).toEqual({
        sessions: 2,
        noSession: 1,
        noTranscript: 0,
        unlinked: 1,
        partial: 0,
      });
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
    expect(page.sessions.rows).toHaveLength(pageSize);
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

test("prices and first records of a session that left every tree are dropped", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const count = (table: string) =>
    (model.db.query(`SELECT count(*) AS n FROM ${table}`).get() as { n: number }).n;
  await publish(
    model,
    cut,
    [placement("parent")],
    transcripts({
      sessions: [session("parent", { first: { at: cut.from, kind: "user", starter: null } })],
      spend: {
        members: [{ host, id: "parent" }],
        buckets: [{ host, id: "parent", bucket: bucket(older), usd: 3, responses: 3 }],
      },
    })
  );
  expect([count("fleet_member_spend"), count("fleet_member_first")]).toEqual([1, 1]);
  const next = { from: cut.from + spendBucketMs, to: cut.to + spendBucketMs };
  await publish(model, next, [], transcripts({}), "partial");
  expect([count("fleet_member_spend"), count("fleet_member_first")]).toEqual([0, 0]);
});

test("a refresh that starts the facts over drops every stored price and first record first", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const count = (table: string) =>
    (model.db.query(`SELECT count(*) AS n FROM ${table}`).get() as { n: number }).n;
  const members = [session("parent", { first: null }), session("child", { parentId: "parent" })];
  await publish(
    model,
    cut,
    [placement("parent")],
    transcripts({
      sessions: members,
      spend: {
        members,
        buckets: [{ host, id: "child", bucket: bucket(older), usd: 3, responses: 3 }],
      },
    })
  );
  expect([count("fleet_member_spend"), count("fleet_member_first")]).toEqual([1, 1]);
  await publish(
    model,
    { from: cut.from + spendBucketMs, to: cut.to + spendBucketMs },
    [placement("parent")],
    transcripts({
      sessions: [session("parent"), session("child", { parentId: "parent" })],
      restart: true,
      progress: { pricesFrom: cut.to, firstsFrom: cut.to },
    })
  );
  expect([count("fleet_member_spend"), count("fleet_member_first")]).toEqual([0, 0]);
});

test("a refresh that fails keeps what is stored and says how old it is; an unread first record says so", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  await publish(
    model,
    cut,
    [placement("parent")],
    transcripts({
      sessions: [
        session("parent", { first: { at: cut.from, kind: "user", starter: "agent" } }),
        session("child", { parentId: "parent" }),
      ],
      spend: {
        members: [{ host, id: "parent" }],
        buckets: [{ host, id: "parent", bucket: bucket(older), usd: 3, responses: 3 }],
      },
      // The child started before the first records read so far.
      progress: { pricesFrom: 0, firstsFrom: cut.from + 1 },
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
  expect(readStored(model.db, cut.to)?.members.size).toBe(2);
  const handle = createHandler(routes({ model }));
  const get = async (path: string) =>
    (await handle(new Request(`${address}${path}`, { headers }))).json();
  const current = model.current()?.id ?? "";
  const tree = treeSchema.parse(
    await get(`/api/fleet/tree?${bounds}&host=${host}&session=parent&generation=${current}`)
  );
  expect(tree.receipt.surfaceData).toMatchObject({
    dataFrom: expect.any(String),
    reason: expect.any(String),
  });
  expect(tree.spend).toMatchObject({ members: 2, pricedMembers: 1, usd: 3 });
  expect(tree.root).toMatchObject({ launchRead: true, starter: { kind: "agent" } });
  expect(tree.children.rows[0]).toMatchObject({ launchRead: false, firstEvent: null });
  const page = fleetSchema.parse(await get(`/api/fleet?${bounds}&generation=${current}`));
  expect(page.receipt.surfaceData).toMatchObject({ reason: expect.any(String) });

  // A later refresh that reads the child's first record, and finds none, says so.
  const later = await publish(
    model,
    { from: cut.from + 2 * spendBucketMs, to: cut.to + 2 * spendBucketMs },
    [placement("parent")],
    transcripts({
      sessions: [session("parent"), session("child", { parentId: "parent", first: null })],
      progress: { pricesFrom: 0, firstsFrom: cut.from + 1 },
    })
  );
  const after = treeSchema.parse(
    await get(`/api/fleet/tree?${bounds}&host=${host}&session=parent&generation=${later.id}`)
  );
  expect(after.root).toMatchObject({ launchRead: true, starter: { kind: "agent" } });
  expect(after.children.rows[0]).toMatchObject({ launchRead: true, firstEvent: null });
});

test("loads the selected tree's immediate children with the recorded price and member counts", async () => {
  const otherHost = "other-box";
  const members = ["parent", "child", "grandchild", "unrelated"].map((id) => ({ host, id }));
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
        members: [...members, { host: otherHost, id: "child" }],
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
      // Spend counts whole five-minute buckets, so the window widens to their grid.
      expect(tree.spend).toEqual({
        usd: expect.closeTo(208.1309412, 9),
        members: 3,
        pricedMembers: 3,
        responses: 1524,
        window: {
          from: iso(bucket(cut.from) * spendBucketMs),
          to: iso(Math.ceil(cut.to / spendBucketMs) * spendBucketMs),
        },
      });
      // A narrower window sums only its own buckets.
      const later = `from=${encodeURIComponent(iso(cut.from + 3_600_000))}&to=${encodeURIComponent(iso(cut.to))}`;
      const narrow = treeSchema.parse(await (await fetch(base.replace(bounds, later))).json());
      expect(narrow.spend).toMatchObject({ usd: expect.closeTo(24.724324, 9), pricedMembers: 2 });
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

test("a price read replaces its members' buckets in the range it read, and buckets before the window go", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const tree = [
    session("parent"),
    session("child", { parentId: "parent" }),
    session("grandchild", { parentId: "child" }),
  ];
  await publish(
    model,
    cut,
    [placement("parent")],
    transcripts({
      sessions: tree,
      spend: {
        members: tree,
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
  const spend = async (read: FleetTranscripts) => {
    const generation = await publish(model, next, [placement("parent")], read);
    const handle = createHandler(routes({ model }));
    const window = `from=${encodeURIComponent(iso(next.from))}&to=${encodeURIComponent(iso(next.to))}`;
    const response = await handle(
      new Request(
        `${address}/api/fleet/tree?${window}&host=${host}&session=parent&generation=${generation.id}`,
        { headers }
      )
    );
    expect(response.status).toBe(200);
    return treeSchema.parse(await response.json()).spend;
  };
  // The child's prices from the window's start are read again: its older bucket is replaced.
  expect(
    await spend({
      ...transcripts({ sessions: tree }),
      prices: [
        {
          members: [{ host, id: "child" }],
          from: bucket(next.from) * spendBucketMs,
          to: next.to,
          buckets: [{ host, id: "child", bucket: bucket(recent), usd: 8, responses: 8 }],
        },
      ],
    })
  ).toMatchObject({ usd: 13, members: 3, pricedMembers: 3, responses: 13 });
  // A day read for every member replaces every member's buckets in that day only.
  expect(
    await spend({
      ...transcripts({ sessions: tree }),
      prices: [
        {
          members: null,
          from: bucket(older) * spendBucketMs,
          to: (bucket(older) + 1) * spendBucketMs,
          buckets: [{ host, id: "grandchild", bucket: bucket(older), usd: 32, responses: 1 }],
        },
      ],
    })
  ).toMatchObject({ usd: 40, members: 3, pricedMembers: 2, responses: 9 });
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
