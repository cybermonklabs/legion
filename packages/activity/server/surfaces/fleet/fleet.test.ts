import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { Sources } from "../../sources/types";
import { fleetSchema, treeSchema } from "./contract";
import { routes } from "./index";
import type { FleetPlacement, FleetRuntime } from "./runtime";
import { migrations, prepareFleetWrite } from "./storage";
import type { FleetTranscript, FleetTranscripts } from "./transcripts";

const cut = { from: Date.parse("2026-12-22T21:00:15.895Z"), to: Date.parse("2026-12-23T21:00:15.895Z"), previous: null };
const staleId = "stale-file";
const host = "test-box";
const address = "http://localhost";
const recent = cut.to - 60_000;
const recorded = Date.parse("2026-12-23T16:55:50.886Z");
const older = cut.to - 7_200_000;
const historicalFileCheck = Date.parse("2026-12-23T17:52:38.336Z");
const headers = { "Tailscale-User-Login": "operator@example.com" };

const sources: Sources = {
  async *issues() {
    yield { key: "TEST-1", project: "TEST", title: "Parent issue", status: "in_progress", ancestors: [] };
    yield { key: "TEST-2", project: "TEST", title: "Child", status: "in_progress", ancestors: ["TEST-1"] };
  },
  async *memberships() {
    yield { issueKey: "TEST-2", host, sessionId: "parent", title: "Parent", role: null, startedAt: cut.from, endedAt: null, evidence: ["claim"] };
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  coverage: async () => [],
  transcript: async () => [],
};

function placement(id: string, machine = host): FleetPlacement {
  return { host: machine, id, title: id, kind: "box", startedAt: null, node: null, cpu: null, memory: null };
}

function session(id: string, fields: Partial<FleetTranscript> = {}): FleetTranscript {
  return { host, id, title: id, parentId: null, startedAt: cut.from, endedAt: null,
    activity: { at: older, kind: "Model response" }, first: null, call: null, checkedThrough: null, ...fields };
}

async function serve(placements: FleetPlacement[], transcripts: FleetTranscripts, verify: (fetch: (path: string) => Promise<Response>, generation: string) => Promise<void>) {
  const model = openModel(":memory:", migrations);
  using lease = { [Symbol.dispose]: () => model.close() };
  const roster: FleetRuntime = { placements, coverage: [], observedAt: cut.to };
  const generation = await model.refresh(sources, cut, AbortSignal.timeout(5_000), [
    { prepare: async () => prepareFleetWrite(cut, roster, transcripts) },
  ]);
  const handle = createHandler(routes({ model }));
  await verify((path) => Promise.resolve(handle(new Request(`${address}${path}`, { headers }))), generation.id);
}

const bounds = "from=2026-12-22T21%3A00%3A15.895Z&to=2026-12-23T21%3A00%3A15.895Z";

test("a host import cannot certify silence in another file", async () => {
  await serve([placement(staleId), placement("quiet"), placement("recent")], {
    sessions: [
      session(staleId, { activity: { at: recorded, kind: "Tool result" }, checkedThrough: historicalFileCheck, first: { at: cut.from, kind: "assistant", starter: null } }),
      session("quiet", { checkedThrough: cut.to }),
      session("recent", { call: { at: recent, firstAt: older, repeats: 2, tool: "bash", arguments: "1 argument field" } }),
    ], prices: [], coverage: [{ source: "Fleet transcript imports", host, through: new Date(cut.to).toISOString(), state: "complete", detail: null }],
  }, async (fetch) => {
    const response = await fetch(`/api/fleet?${bounds}`);
    expect(response.status).toBe(200);
    const roster = fleetSchema.parse(await response.json());
    expect(roster.hosts).toEqual([{ host, state: "complete", through: new Date(cut.to).toISOString(), sessions: 3 }]);
    const rows = new Map(roster.sessions.rows.map((row) => [row.id, row]));
    expect(rows.get(staleId)).toMatchObject({ state: "unknown", starter: null, activity: { at: "2026-12-23T16:55:50.886Z" } });
    expect(rows.get("quiet")?.state).toBe("quiet");
    expect(rows.get("recent")).toMatchObject({ state: "recent", call: { tool: "bash", repeats: 2 } });
    expect(roster.counts).toEqual({ total: 3, quiet: 1, unknown: 1 });
  });
});

test("roster pages keep the generation, do not carry trees and never substitute for an empty scope", async () => {
  const roster = Array.from({ length: 62 }, (_, i) => placement(`agent-${String(i).padStart(2, "0")}`));
  roster.push(placement("parent"));
  await serve(roster, { sessions: [], prices: [], coverage: [] }, async (fetch, generation) => {
    const first = await fetch(`/api/fleet?${bounds}`);
    expect(first.status).toBe(200);
    const page = fleetSchema.parse(await first.json());
    expect(page.counts.total).toBe(63);
    expect(page.sessions.rows).toHaveLength(50);
    expect(page.sessions.next).not.toBeNull();
    const second = fleetSchema.parse(await (await fetch(`/api/fleet?${bounds}&cursor=${page.sessions.next}`)).json());
    expect(second.receipt.generation).toBe(generation);
    expect(new Set([...page.sessions.rows, ...second.sessions.rows].map((row) => row.id)).size).toBe(63);
    expect(second.sessions.next).toBeNull();
    const scoped = fleetSchema.parse(await (await fetch(`/api/fleet?${bounds}&root=TEST-1`)).json());
    expect(scoped.sessions.rows.map(({ id, issueKeys }) => [id, issueKeys])).toEqual([["parent", ["TEST-2"]]]);
    const wrong = fleetSchema.parse(await (await fetch(`/api/fleet?${bounds}&root=TEST-999`)).json());
    expect(wrong.counts.total).toBe(0);
    expect(wrong.receipt.label).toBe("TEST-999");
  });
});

test("loads the selected tree's immediate children with the recorded price and member count", async () => {
  const otherHost = "other-box";
  await serve([placement("parent"), placement("child"), placement("child", otherHost), placement("unrelated")], {
    sessions: [
      session("parent", { first: { at: cut.from, kind: "launch", starter: "Fleet operator" } }),
      session("child", { parentId: "parent", first: { at: cut.from, kind: "assistant", starter: null } }),
      session("child", { host: otherHost }),
      session("grandchild", { parentId: "child" }),
      session("unrelated"),
    ],
    prices: [
      { host, id: "parent", at: cut.from, usd: 183.4066172 },
      { host, id: "child", at: older, usd: 24.724324 },
      { host, id: "parent", at: cut.to, usd: 700 },
      { host: otherHost, id: "child", at: older, usd: 500 },
    ], coverage: [],
  }, async (fetch, generation) => {
    const base = `/api/fleet/tree?${bounds}&host=${host}&session=parent&generation=${generation}`;
    const response = await fetch(base);
    expect(response.status).toBe(200);
    const tree = treeSchema.parse(await response.json());
    expect(tree.spend).toEqual({ usd: 208.1309412, members: 3, pricedMembers: 2 });
    expect(tree.root.starter?.by).toBe("Fleet operator");
    expect(tree.children.rows).toEqual([{ host, id: "child", title: "child", parent: { host, id: "parent", title: "parent" }, starter: null, hasChildren: true }]);
    const expanded = treeSchema.parse(await (await fetch(`${base}&branchHost=${host}&branchSession=child`)).json());
    expect(expanded.children.rows.map(({ id }) => id)).toEqual(["grandchild"]);
    expect((await fetch(`${base}&branchHost=${otherHost}&branchSession=child`)).status).toBe(404);
    expect((await fetch(`${base}&root=TEST-999`)).status).toBe(404);
    expect((await fetch(base.replace(generation, "older"))).status).toBe(409);
  });
});

test("another host's copy cannot supply activity for a live placement without a link", async () => {
  const copied = "copy-matching-id";
  const proven = "copy-with-machine";
  const box = "archive";
  await serve([placement(copied), placement(proven)], {
    sessions: [
      session(copied, { host: box, checkedThrough: cut.to }),
      session(proven, { host: box, placementHost: host, checkedThrough: cut.to }),
    ],
    prices: [], coverage: [],
  }, async (fetch) => {
    const response = await fetch(`/api/fleet?${bounds}`);
    expect(response.status).toBe(200);
    const { sessions } = fleetSchema.parse(await response.json());
    const rows = new Map(sessions.rows.map((row) => [row.id, row]));
    expect(rows.get(copied)).toMatchObject({ state: "unknown", importHost: null, activity: null });
    expect(rows.get(proven)).toMatchObject({ state: "quiet", importHost: box, host });
  });
});
