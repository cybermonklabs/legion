import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { type Model, openModel, type TimeRange } from "../../model";
import type { Sources } from "../../sources/types";
import { fleetSchema, treeSchema } from "./contract";
import { routes } from "./index";
import type { FleetPlacement, FleetRuntime } from "./runtime";
import { migrations, prepareFleetWrite } from "./storage";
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
const readThrough = Date.parse("2026-12-23T17:50:23.629Z");
const headers = { "Tailscale-User-Login": "operator@example.com" };
const bucket = (at: number) => Math.floor(at / spendBucketMs);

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
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  coverage: async () => [],
  transcript: async () => [],
};

function placement(id: string, machine = host): FleetPlacement {
  return {
    host: machine,
    id,
    title: id,
    kind: "box",
    startedAt: null,
    node: null,
    cpu: null,
    memory: null,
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
    activity: { at: older, kind: "assistant" },
    first: null,
    call: null,
    ...fields,
  };
}

const noSpend = { pass: "full", members: [], buckets: [] } satisfies FleetSpend;
const freshImport = [{ host, readThrough: cut.to, newestRecord: recent }];

async function publish(
  model: Model,
  range: TimeRange,
  placements: FleetPlacement[],
  transcripts: FleetTranscripts
) {
  const roster: FleetRuntime = { placements, coverage: [], observedAt: range.to };
  return model.refresh(sources, range, AbortSignal.timeout(5_000), [
    { prepare: async (refreshCut) => prepareFleetWrite(refreshCut, roster, transcripts) },
  ]);
}

async function serve(
  placements: FleetPlacement[],
  transcripts: FleetTranscripts,
  verify: (fetch: (path: string) => Promise<Response>, generation: string) => Promise<void>
) {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const generation = await publish(model, cut, placements, transcripts);
  const handle = createHandler(routes({ model }));
  await verify(
    (path) => Promise.resolve(handle(new Request(`${address}${path}`, { headers }))),
    generation.id
  );
}

const bounds = "from=2026-12-22T21%3A00%3A15.895Z&to=2026-12-23T21%3A00%3A15.895Z";

test("a row shows its last record and its host's read time, and a host whose data is behind says so", async () => {
  await serve(
    [placement(staleId), placement("long-gap"), placement("recent"), placement("no-copy")],
    {
      sessions: [
        session(staleId, {
          activity: { at: recorded, kind: "tool_result" },
          first: { at: cut.from, kind: "assistant", starter: null },
        }),
        session("long-gap", { activity: { at: recorded - 3_600_000, kind: "assistant" } }),
        session("recent", {
          activity: null,
          call: {
            at: readThrough - 1_000,
            firstAt: older,
            repeats: 2,
            tool: "bash",
            arguments: null,
          },
        }),
      ],
      spend: noSpend,
      imports: [{ host, readThrough, newestRecord: readThrough - 1_000 }],
      coverage: [],
    },
    async (fetch) => {
      const response = await fetch(`/api/fleet?${bounds}`);
      expect(response.status).toBe(200);
      const roster = fleetSchema.parse(await response.json());
      expect(roster.hosts).toEqual([
        {
          host,
          readThrough: new Date(readThrough).toISOString(),
          newestRecord: new Date(readThrough - 1_000).toISOString(),
          behind: true,
          sessions: 3,
        },
      ]);
      expect(roster.order).toBe("silence");
      expect(roster.sessions.rows.map(({ id }) => id)).toEqual([
        "long-gap",
        staleId,
        "recent",
        "no-copy",
      ]);
      const witness = roster.sessions.rows.find(({ id }) => id === staleId);
      expect(witness).toMatchObject({
        activity: { at: "2026-12-23T16:55:50.886Z", kind: "tool_result" },
        readThrough: new Date(readThrough).toISOString(),
        starter: null,
        firstEvent: { at: new Date(cut.from).toISOString(), kind: "assistant" },
      });
      expect(roster.sessions.rows.find(({ id }) => id === "recent")).toMatchObject({
        activity: { at: new Date(readThrough - 1_000).toISOString(), kind: "tool_call" },
        call: { tool: "bash", repeats: 2 },
      });
      expect(roster.counts).toEqual({ total: 4, noTranscript: 1 });
      const latest = fleetSchema.parse(
        await (await fetch(`/api/fleet?${bounds}&order=latest`)).json()
      );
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

test("a host read close to the cut with a recent record is not behind", async () => {
  await serve(
    [placement("recent")],
    { sessions: [session("recent")], spend: noSpend, imports: freshImport, coverage: [] },
    async (fetch) => {
      const roster = fleetSchema.parse(await (await fetch(`/api/fleet?${bounds}`)).json());
      expect(roster.hosts.map(({ behind }) => behind)).toEqual([false]);
    }
  );
});

test("roster pages keep the generation, do not carry trees and never substitute for an empty scope", async () => {
  const roster = Array.from({ length: 62 }, (_, i) =>
    placement(`agent-${String(i).padStart(2, "0")}`)
  );
  roster.push(placement("parent"));
  await serve(
    roster,
    { sessions: [], spend: noSpend, imports: [], coverage: [] },
    async (fetch, generation) => {
      const first = await fetch(`/api/fleet?${bounds}`);
      expect(first.status).toBe(200);
      const page = fleetSchema.parse(await first.json());
      expect(page.counts).toMatchObject({ total: 63, noTranscript: 63 });
      expect(page.sessions.rows).toHaveLength(50);
      expect(page.sessions.next).not.toBeNull();
      const second = fleetSchema.parse(
        await (await fetch(`/api/fleet?${bounds}&cursor=${page.sessions.next}`)).json()
      );
      expect(second.receipt.generation).toBe(generation);
      expect(
        new Set([...page.sessions.rows, ...second.sessions.rows].map((row) => row.id)).size
      ).toBe(63);
      expect(second.sessions.next).toBeNull();
      expect(
        (await fetch(`/api/fleet?${bounds}&order=latest&cursor=${page.sessions.next}`)).status
      ).toBe(400);
      const scoped = fleetSchema.parse(
        await (await fetch(`/api/fleet?${bounds}&root=TEST-1`)).json()
      );
      expect(scoped.sessions.rows.map(({ id, issueKeys }) => [id, issueKeys])).toEqual([
        ["parent", ["TEST-2"]],
      ]);
      const wrong = fleetSchema.parse(
        await (await fetch(`/api/fleet?${bounds}&root=TEST-999`)).json()
      );
      expect(wrong.counts.total).toBe(0);
      expect(wrong.receipt.label).toBe("TEST-999");
    }
  );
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
    {
      sessions: [
        session("parent", {
          first: { at: cut.from, kind: "user", starter: "Agent-attributed input" },
        }),
        session("child", {
          parentId: "parent",
          first: { at: cut.from, kind: "assistant", starter: null },
        }),
        session("child", { host: otherHost }),
        session("grandchild", { parentId: "child" }),
        session("unrelated"),
      ],
      spend: {
        pass: "full",
        members: [...members, { host: otherHost, id: "child", batch: 1 }],
        buckets: [
          { host, id: "parent", bucket: bucket(cut.from), usd: 183.4066172, responses: 1317 },
          { host, id: "child", bucket: bucket(older), usd: 24.724324, responses: 206 },
          { host, id: "parent", bucket: bucket(cut.from) - 1, usd: 700, responses: 1 },
          { host: otherHost, id: "child", bucket: bucket(older), usd: 500, responses: 1 },
          { host, id: "grandchild", bucket: bucket(older), usd: 0, responses: 1 },
        ],
      },
      imports: freshImport,
      coverage: [],
    },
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
        window: {
          from: new Date(bucket(cut.from) * spendBucketMs).toISOString(),
          to: new Date(cut.to).toISOString(),
        },
      });
      expect(tree.root.starter?.by).toBe("Agent-attributed input");
      expect(tree.children.rows).toEqual([
        {
          host,
          id: "child",
          title: "child",
          parent: { host, id: "parent", title: "parent" },
          starter: null,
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

test("a refresh replaces only the members it read and counts a changed member it did not read as unread", async () => {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const tree = (batches: Record<string, number>) => [
    session("parent", { batch: batches.parent }),
    session("child", { parentId: "parent", batch: batches.child }),
    session("grandchild", { parentId: "child", batch: batches.grandchild }),
  ];
  await publish(model, cut, [placement("parent")], {
    sessions: tree({ parent: 1, child: 1, grandchild: 1 }),
    imports: freshImport,
    coverage: [],
    spend: {
      pass: "full",
      members: [
        { host, id: "parent", batch: 1 },
        { host, id: "child", batch: 1 },
        { host, id: "grandchild", batch: 1 },
      ],
      buckets: [
        { host, id: "parent", bucket: bucket(older), usd: 1, responses: 1 },
        { host, id: "child", bucket: bucket(older), usd: 2, responses: 2 },
        { host, id: "grandchild", bucket: bucket(older), usd: 4, responses: 4 },
      ],
    },
  });
  const next = { from: cut.from + spendBucketMs, to: cut.to + spendBucketMs };
  const generation = await publish(model, next, [placement("parent")], {
    sessions: tree({ parent: 1, child: 2, grandchild: 2 }),
    imports: freshImport,
    coverage: [],
    spend: {
      pass: "delta",
      members: [{ host, id: "child", batch: 2 }],
      buckets: [{ host, id: "child", bucket: bucket(recent), usd: 8, responses: 8 }],
    },
  });
  const handle = createHandler(routes({ model }));
  const window = `from=${encodeURIComponent(new Date(next.from).toISOString())}&to=${encodeURIComponent(new Date(next.to).toISOString())}`;
  const response = await handle(
    new Request(
      `${address}/api/fleet/tree?${window}&host=${host}&session=parent&generation=${generation.id}`,
      { headers }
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
    {
      sessions: [
        session(copied, { host: box }),
        session(linked, { host: box, placementHost: host }),
      ],
      spend: noSpend,
      imports: [{ host: box, readThrough: cut.to, newestRecord: older }],
      coverage: [],
    },
    async (fetch) => {
      const response = await fetch(`/api/fleet?${bounds}`);
      expect(response.status).toBe(200);
      const { sessions } = fleetSchema.parse(await response.json());
      const rows = new Map(sessions.rows.map((row) => [row.id, row]));
      expect(rows.get(copied)).toMatchObject({
        importHost: null,
        activity: null,
        readThrough: null,
      });
      expect(rows.get(linked)).toMatchObject({
        importHost: box,
        host,
        readThrough: new Date(cut.to).toISOString(),
      });
    }
  );
});
