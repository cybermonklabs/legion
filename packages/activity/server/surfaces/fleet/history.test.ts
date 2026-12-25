import { expect, setSystemTime, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createHandler } from "../../http";
import { type Model, openModel, surfacePreparation } from "../../model";
import { fillSurfaceHistory } from "../../model/surface-history";
import type { Params, StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { type Fleet, type FleetTree, fleetSchema, treeSchema } from "./contract";
import { migrations, refresh, routes } from "./index";
import type { FleetPlacement, FleetRuntime } from "./runtime";
import { membersPerRead } from "./transcripts";

// A store history in import batches, and Fleet's statements answered from it the way the store
// answers them. Each read moves the clock on, a price or first-record read the most, so a refresh
// reads only a few parts of its backlog in its budget.
const host = "history-box";
const minute = 60_000;
const hour = 60 * minute;
const day = 24 * hour;
const base = Date.parse("2026-12-20T00:00:00.000Z");
const readCostMs = (name: string | undefined) =>
  name === "spend" ? 25_000 : name === "firsts" ? 8_000 : 500;

interface SessionEntry {
  batch: number;
  id: string;
  parentId: string | null;
  title: string | null;
  startedAt: number;
  endedAt: number | null;
  lines: number;
}
interface UsageEntry {
  batch: number;
  id: string;
  ts: number;
  cost: number;
  response: string;
}
interface MessageEntry {
  batch: number;
  id: string;
  ts: number | null;
  kind: string;
  role: string;
  line: number;
}
interface ResetEntry {
  batch: number;
  id: string;
  scope: string | null;
}
interface History {
  loads: Map<number, number>;
  sessions: SessionEntry[];
  usage: UsageEntry[];
  messages: MessageEntry[];
  resets: ResetEntry[];
}

function random(seed: number) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const ids = (params: Params, name: string) => (params[name] as unknown[] | undefined) ?? [];
const memberIds = (params: Params) =>
  new Set(ids(params, "members").map((pair) => (pair as string[])[1]));

function storeFor(
  history: History,
  failing: (name: string | undefined, params: Params) => boolean,
  firstReads = new Map<string, number>()
): StoreReader {
  return async function* <T>(
    sql: string,
    params: Params,
    decode: (raw: unknown) => T,
    signal: AbortSignal
  ) {
    signal.throwIfAborted();
    const name = /^-- fleet: (\w+)/.exec(sql)?.[1];
    if (failing(name, params)) throw new Error("the store refused the read");
    if (name === "firsts")
      for (const id of memberIds(params))
        firstReads.set(String(id), (firstReads.get(String(id)) ?? 0) + 1);
    // Reads started together see the same clock; each moves it on when it ends.
    await new Promise((resolve) => setImmediate(resolve));
    setSystemTime(new Date(Date.now() + readCostMs(name)));
    for (const row of answer(history, name, sql, params)) yield decode(row);
  };
}

function answer(
  history: History,
  name: string | undefined,
  sql: string,
  params: Params
): unknown[] {
  const observedAt = Number(params.observedAt);
  const to = Number(params.to);
  const from = Number(params.from);
  const committed = (batch: number) => (history.loads.get(batch) ?? Infinity) < observedAt;
  const rows = history.sessions.filter(({ batch }) => committed(batch));
  const newest = (entries: SessionEntry[]) =>
    entries.reduce((a, b) =>
      b.batch > a.batch || (b.batch === a.batch && b.lines > a.lines) ? b : a
    );
  const byId = (entries: SessionEntry[]) => {
    const grouped = new Map<string, SessionEntry[]>();
    for (const entry of entries) grouped.set(entry.id, [...(grouped.get(entry.id) ?? []), entry]);
    return grouped;
  };
  const resetBatch = (id: string, prices: boolean) =>
    Math.max(
      0,
      ...history.resets
        .filter(
          (reset) =>
            reset.id === id && committed(reset.batch) && (prices || reset.scope !== "usage")
        )
        .map(({ batch }) => batch)
    );
  const endedAt = (entry: SessionEntry) =>
    entry.endedAt !== null && entry.endedAt < to ? entry.endedAt : null;
  switch (name) {
    case "sessions": {
      const wanted = new Set(ids(params, "ids") as string[]);
      return [...byId(rows.filter(({ id }) => wanted.has(id))).values()]
        .map(newest)
        .filter(({ startedAt }) => startedAt < to)
        .map((entry) => ({
          host,
          id: entry.id,
          path: `/history/${entry.id}.jsonl`,
          format: "omp",
          machine: null,
          title: entry.title,
          parentId: entry.parentId,
          startedAt: entry.startedAt,
          endedAt: endedAt(entry),
          batch: entry.batch,
          lines: entry.lines,
        }));
    }
    case "children": {
      const parents = new Set(ids(params, "parents") as string[]);
      const children = rows.filter(
        ({ parentId, startedAt }) => parentId !== null && parents.has(parentId) && startedAt < to
      );
      if (!sql.includes("AS title")) {
        const edges = new Map(
          children.map(({ id, parentId }) => [`${id}/${parentId}`, { host, id, parentId }])
        );
        return [...edges.values()];
      }
      return [...byId(children).values()].map(newest).map((entry) => ({
        host,
        id: entry.id,
        parentId: entry.parentId,
        title: entry.title,
        startedAt: entry.startedAt,
        endedAt: endedAt(entry),
      }));
    }
    case "metadata": {
      const wanted = memberIds(params);
      return [...byId(rows.filter(({ id }) => wanted.has(id))).values()]
        .map(newest)
        .filter(({ startedAt }) => startedAt < to)
        .map((entry) => ({
          host,
          id: entry.id,
          title: entry.title,
          parentId: entry.parentId,
          startedAt: entry.startedAt,
          endedAt: endedAt(entry),
          batch: Math.max(entry.batch, resetBatch(entry.id, true)),
          recordReset: resetBatch(entry.id, false),
        }));
    }
    case "changed": {
      const since = Number(params.since);
      const fresh = (batch: number) => {
        const at = history.loads.get(batch);
        return at !== undefined && at >= since && at < observedAt;
      };
      const changed = new Set(
        [...history.sessions, ...history.usage, ...history.messages, ...history.resets]
          .filter(({ batch }) => fresh(batch))
          .map(({ id }) => id)
      );
      return [...changed].map((id) => ({ host, id }));
    }
    case "spend": {
      const wanted = memberIds(params);
      const latest = new Map<string, UsageEntry>();
      for (const entry of history.usage) {
        if (!wanted.has(entry.id) || !committed(entry.batch)) continue;
        if (entry.batch < resetBatch(entry.id, true) || entry.ts < from || entry.ts >= to) continue;
        const key = `${entry.id}/${entry.response}`;
        const kept = latest.get(key);
        if (!kept || entry.batch > kept.batch) latest.set(key, entry);
      }
      const buckets = new Map<
        string,
        { host: string; id: string; bucket: number; usd: number; responses: number }
      >();
      for (const { id, ts, cost } of latest.values()) {
        const bucket = Math.floor(ts / 300_000);
        const key = `${id}/${bucket}`;
        const sum = buckets.get(key) ?? { host, id, bucket, usd: 0, responses: 0 };
        sum.usd += cost;
        sum.responses += 1;
        buckets.set(key, sum);
      }
      return [...buckets.values()];
    }
    case "firsts": {
      const wanted = memberIds(params);
      const out: unknown[] = [];
      for (const id of wanted) {
        const records = [
          ...history.messages
            .filter(
              (entry) =>
                entry.id === id &&
                committed(entry.batch) &&
                entry.batch >= resetBatch(id, false) &&
                (entry.ts === null || entry.ts < to)
            )
            .map((entry) => ({
              line: entry.line,
              seq: 0,
              ts: entry.ts,
              kind: entry.kind,
              role: entry.role,
            })),
          ...history.usage
            .filter(
              (entry) =>
                entry.id === id &&
                committed(entry.batch) &&
                entry.batch >= resetBatch(id, true) &&
                entry.ts < to
            )
            .map((entry, index) => ({
              line: 1_000 + index,
              seq: 1,
              ts: entry.ts,
              kind: "assistant",
              role: "assistant",
            })),
        ].sort((a, b) => a.line - b.line || a.seq - b.seq);
        const first = records[0];
        if (first)
          out.push({ host, id, firstAt: first.ts, firstKind: first.kind, firstRole: first.role });
      }
      return out;
    }
    case "imports": {
      const loaded = [...history.loads.values()].filter((at) => at < observedAt);
      return loaded.length ? [{ host, through: Math.max(...loaded) - 1, newestRecord: null }] : [];
    }
    default:
      return [];
  }
}

const sources: Sources = {
  async *issues() {},
  async *memberships() {},
  async *transcriptSpans() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  coverage: async () => [],
  transcript: async () => [],
};
const headers = { "Tailscale-User-Login": "operator@example.com" };

function liveRoster(ids: string[], at: number): FleetRuntime {
  const placements: FleetPlacement[] = ids.map((id) => ({
    host,
    id,
    title: null,
    kind: "box",
    registration: "live",
    startedAt: null,
    node: null,
    cpu: null,
    memory: null,
  }));
  return { placements, coverage: [], observedAt: at, state: "complete" };
}

// A launch tree that grows over three days: new sessions, prices imported and re-imported, first
// records that arrive in a later batch than their session, record and price resets.
function generate(seed: number, offset = 0) {
  const next = random(seed);
  const pick = <T>(items: T[]) => items[Math.floor(next() * items.length)] as T;
  const history: History = { loads: new Map(), sessions: [], usage: [], messages: [], resets: [] };
  const ids = ["root"];
  let batch = 0;
  let response = 0;
  const cost = () => Math.ceil(next() * 64) / 8;
  const times: number[] = [];
  // Six cuts: each case must finish inside Bun's 5 s cap for a case in the Bazel lane.
  for (let step = 0; step < 6; step++) {
    const at = base + 3 * day + 2 * hour + step * 4 * hour + offset;
    times.push(at);
    for (let load = 0; load < 2; load++) {
      batch++;
      history.loads.set(batch, at - (2 - load) * 30 * minute);
      const now = at - (2 - load) * 30 * minute - minute;
      if (batch === 1)
        history.sessions.push({
          batch,
          id: "root",
          parentId: null,
          title: "Root",
          startedAt: base,
          endedAt: null,
          lines: 1,
        });
      for (let n = 0; n < 1 + Math.floor(next() * 3); n++) {
        const id = `s${seed}-${ids.length}`;
        const startedAt = now - Math.floor(next() * 3 * day);
        ids.push(id);
        history.sessions.push({
          batch,
          id,
          parentId: pick(ids.slice(0, -1)),
          title: next() < 0.3 ? null : `Session ${id}`,
          startedAt,
          endedAt: next() < 0.5 ? startedAt + hour : null,
          lines: 1,
        });
        // A first record imported with its session, later, or never.
        const late = next();
        if (late < 0.6)
          history.messages.push({
            batch,
            id,
            ts: startedAt + minute,
            kind: pick(["user", "assistant"]),
            role: pick(["user", "user:agent", "assistant"]),
            line: 1,
          });
        else if (late < 0.9)
          history.messages.push({
            batch: batch + 1,
            id,
            ts: startedAt + minute,
            kind: "user",
            role: "user:agent",
            line: 1,
          });
      }
      for (let n = 0; n < 4; n++) {
        const id = pick(ids);
        const ts = now - Math.floor(next() * 3 * day);
        history.usage.push({ batch, id, ts, cost: cost(), response: `r${response++}` });
      }
      if (load === 1) {
        // Responses just after this cut, just after its window's start, and early in the hour
        // that holds the window's start, so a price read or a drop that ends or starts inside an
        // hour shows.
        history.usage.push({
          batch: batch + 1,
          id: pick(ids),
          ts: at + 30_000,
          cost: cost(),
          response: `r${response++}`,
        });
        history.usage.push({
          batch,
          id: pick(ids),
          ts: at - day + 30_000,
          cost: cost(),
          response: `r${response++}`,
        });
        history.usage.push({
          batch,
          id: pick(ids),
          ts: Math.floor((at - day) / hour) * hour + 2 * minute,
          cost: cost(),
          response: `r${response++}`,
        });
      }
      if (next() < 0.3) {
        // Prices imported again: a reset of prices alone, then the same responses at new costs.
        const id = pick(ids);
        const kept = history.usage.filter((entry) => entry.id === id && entry.batch < batch);
        history.resets.push({ batch, id, scope: "usage" });
        for (const entry of kept) history.usage.push({ ...entry, batch, cost: cost() });
      }
      if (next() < 0.15) {
        const id = pick(ids.slice(1));
        history.resets.push({ batch, id, scope: null });
        history.messages.push({
          batch,
          id,
          ts: now - hour,
          kind: "user",
          role: "user:scheduled",
          line: 1,
        });
      }
    }
  }
  // Every message's batch must exist.
  history.loads.set(batch + 1, times.at(-1)! + minute);
  return { history, times, live: ["root", ids[1] as string] };
}

async function collect(model: Model, window: { from: number; to: number }) {
  const handle = createHandler(routes({ model }));
  const bounds = `from=${new Date(window.from).toISOString()}&to=${new Date(window.to).toISOString()}`;
  const get = async (path: string) => {
    const response = await handle(new Request(`http://localhost${path}`, { headers }));
    expect(response.status).toBe(200);
    return response.json();
  };
  const roster = fleetSchema.parse(await get(`/api/fleet?scope=all&${bounds}`)) as Fleet;
  const generation = roster.receipt.generation;
  const trees: unknown[] = [];
  for (const row of roster.sessions.rows) {
    if (!row.tree) continue;
    const tree = `/api/fleet/tree?scope=all&${bounds}&host=${row.host}&session=${row.id}&generation=${generation}`;
    const first = treeSchema.parse(await get(tree)) as FleetTree;
    const members: unknown[] = [];
    const queue = [...first.children.rows];
    while (queue.length) {
      const member = queue.shift()!;
      members.push(member);
      if (!member.hasChildren) continue;
      const branch = treeSchema.parse(
        await get(`${tree}&branchHost=${member.host}&branchSession=${member.id}`)
      ) as FleetTree;
      queue.push(...branch.children.rows);
    }
    trees.push({ root: first.root, spend: first.spend, members });
  }
  const { receipt: _receipt, observedAt: _observed, ...page } = roster;
  return { page, trees };
}

// A refresh, then the writer's wait before the next one, in which the history step fills older days.
async function refreshAndWait(
  model: Model,
  path: string,
  store: StoreReader,
  runtime: FleetRuntime,
  cut: { from: number; to: number },
  waitMs: number
) {
  setSystemTime(new Date(cut.to));
  const steps = refresh(store, async () => runtime);
  await model.refresh(sources, { ...cut, observedAt: cut.to }, AbortSignal.timeout(30_000), [
    ...steps,
  ]);
  await fillSurfaceHistory(
    model,
    path,
    () => steps,
    Date.now() + waitMs,
    AbortSignal.timeout(30_000)
  );
}

async function models() {
  const dir = await mkdtemp(join(process.env.TMPDIR ?? tmpdir(), "fleet-history-"));
  const paths = [join(dir, "carried.sqlite"), join(dir, "cold.sqlite")] as const;
  const carried = openModel(paths[0], migrations);
  const cold = openModel(paths[1], migrations);
  return {
    paths,
    carried,
    cold,
    async done() {
      carried.close();
      cold.close();
      await rm(dir, { recursive: true, force: true });
    },
  };
}

// The cuts of the first six are on the hour; the last six are off it, as production's are, and the
// first wait has no time, so a refresh comes before any history part.
for (const [seed, offset] of [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12].map(
  (seed) => [seed, seed > 6 ? 17 * minute + 23_456 : 0] as const
)) {
  test(`history ${seed}: refreshes carried over three days equal a cold read at the last cut`, async () => {
    const { history, times, live } = generate(seed, offset);
    let failing = false;
    const store = storeFor(history, () => failing);
    const { paths, carried, cold, done } = await models();
    // The history is a test only if refreshes were partial and failed on the way.
    let partial = false;
    let failed = false;
    try {
      for (const [step, at] of times.entries()) {
        // One refresh in four cannot read the store, and the retention doubles for the last two.
        // Each wait has time for about one day of history.
        failing = step % 4 === 2;
        const span = step >= times.length - 2 ? 2 * day : day;
        await refreshAndWait(
          carried,
          paths[0],
          store,
          liveRoster(live, at),
          { from: at - span, to: at },
          step === 0 && offset ? 0 : 40_000
        );
        const preparation = surfacePreparation(carried.db, "fleet");
        partial ||= (preparation?.completeFrom ?? null) !== null;
        failed ||= (preparation?.failedAt ?? null) !== null;
      }
      failing = false;
      const last = times.at(-1)!;
      const window = { from: last - 2 * day, to: last };
      // The carried model catches up, and a cold one fills from nothing, each with time to finish.
      await refreshAndWait(carried, paths[0], store, liveRoster(live, last), window, 600_000);
      const coldReads = new Map<string, number>();
      await refreshAndWait(
        cold,
        paths[1],
        storeFor(history, () => false, coldReads),
        liveRoster(live, last),
        window,
        600_000
      );
      // A cold fill reads each member's first record once: the history step skips those the
      // refresh read.
      expect([...new Set(coldReads.values())]).toEqual([1]);
      expect(surfacePreparation(carried.db, "fleet")?.completeFrom ?? null).toBeNull();
      expect(surfacePreparation(cold.db, "fleet")?.completeFrom ?? null).toBeNull();
      expect(await collect(carried, window)).toEqual(await collect(cold, window));
      expect({ partial, failed }).toEqual({ partial: true, failed: true });
    } finally {
      setSystemTime();
      await done();
    }
  });
}

test("a tree read for a window after Fleet's last kept refresh answers with the data's age", async () => {
  const { history, times, live } = generate(7);
  let failing = false;
  const store = storeFor(history, () => failing);
  const { paths, carried: model, done } = await models();
  try {
    const [first, second] = times as [number, number];
    await refreshAndWait(
      model,
      paths[0],
      store,
      liveRoster(live, first),
      { from: first - day, to: first },
      600_000
    );
    failing = true;
    setSystemTime(new Date(second));
    await model.refresh(
      sources,
      { from: second - day, to: second, observedAt: second },
      AbortSignal.timeout(30_000),
      [...refresh(store, async () => liveRoster(live, second))]
    );
    const handle = createHandler(routes({ model }));
    const generation = model.current()?.id;
    const bounds = `from=${new Date(first + minute).toISOString()}&to=${new Date(second).toISOString()}`;
    const response = await handle(
      new Request(
        `http://localhost/api/fleet/tree?scope=all&${bounds}&host=${host}&session=root&generation=${generation}`,
        { headers }
      )
    );
    expect(response.status).toBe(200);
    const tree = treeSchema.parse(await response.json());
    expect(tree.receipt.surfaceData).toMatchObject({ reason: expect.any(String) });
  } finally {
    setSystemTime();
    await done();
  }
});

test("a refresh that starts the facts over retracts the checkpoint, and the history fill completes again", async () => {
  const many = 15_001;
  const history: History = { loads: new Map(), sessions: [], usage: [], messages: [], resets: [] };
  const at = base + 3 * day;
  history.loads.set(1, at - 2 * hour);
  history.loads.set(2, at + 30 * minute);
  history.sessions.push({
    batch: 1,
    id: "root",
    parentId: null,
    title: "Root",
    startedAt: base,
    endedAt: null,
    lines: 1,
  });
  for (let n = 0; n < many; n++) {
    const startedAt = at - 2 * day + n;
    history.sessions.push({
      batch: 1,
      id: `m-${n}`,
      parentId: "root",
      title: null,
      startedAt,
      endedAt: startedAt + hour,
      lines: 1,
    });
    // Batch 2 imports every member again.
    history.sessions.push({
      batch: 2,
      id: `m-${n}`,
      parentId: "root",
      title: null,
      startedAt,
      endedAt: startedAt + hour,
      lines: 2,
    });
  }
  history.usage.push({ batch: 1, id: "root", ts: at - 3 * hour, cost: 1, response: "r0" });
  const store = storeFor(history, () => false);
  const { paths, carried: model, done } = await models();
  try {
    const window = { from: at - 2 * day, to: at };
    // A refresh with no wait leaves the history partial.
    await refreshAndWait(model, paths[0], store, liveRoster(["root"], at), window, 0);
    const partial = surfacePreparation(model.db, "fleet")?.completeFrom ?? null;
    expect(partial).not.toBeNull();
    const later = { from: window.from + hour, to: at + hour };
    setSystemTime(new Date(later.to));
    await model.refresh(sources, { ...later, observedAt: later.to }, AbortSignal.timeout(30_000), [
      ...refresh(store, async () => liveRoster(["root"], later.to)),
    ]);
    // Every member changed, so the stored facts start over and the checkpoint moves to the cut's end.
    expect(surfacePreparation(model.db, "fleet")?.completeFrom).toBe(later.to);
    await fillSurfaceHistory(
      model,
      paths[0],
      () => refresh(store, async () => liveRoster(["root"], later.to)),
      Date.now() + 3_600_000,
      AbortSignal.timeout(60_000)
    );
    expect(surfacePreparation(model.db, "fleet")?.completeFrom ?? null).toBeNull();
  } finally {
    setSystemTime();
    await done();
  }
});

test("a window-start part that stalls while the window moves leaves the fill open until it lands", async () => {
  // An hourly refresh of a 6-hour window. The old member's first record cannot be read for six
  // refreshes, so the part that holds the window's start fails while the window moves on.
  const history: History = { loads: new Map(), sessions: [], usage: [], messages: [], resets: [] };
  const start = base + 3 * day + 17 * minute;
  history.loads.set(1, start - hour);
  history.sessions.push(
    {
      batch: 1,
      id: "root",
      parentId: null,
      title: "Root",
      startedAt: start - 2 * hour,
      endedAt: null,
      lines: 1,
    },
    {
      batch: 1,
      id: "old",
      parentId: "root",
      title: "Old",
      startedAt: base,
      endedAt: null,
      lines: 1,
    }
  );
  history.messages.push(
    { batch: 1, id: "root", ts: start - 2 * hour + minute, kind: "user", role: "user", line: 1 },
    { batch: 1, id: "old", ts: base + minute, kind: "user", role: "user:agent", line: 1 }
  );
  history.usage.push({ batch: 1, id: "old", ts: start - 3 * hour, cost: 2, response: "r0" });
  let stalled = true;
  const store = storeFor(
    history,
    (name, params) => stalled && name === "firsts" && memberIds(params).has("old")
  );
  const { paths, carried, cold, done } = await models();
  try {
    for (let refresh = 0; refresh < 7; refresh++) {
      const at = start + refresh * hour;
      await refreshAndWait(
        carried,
        paths[0],
        store,
        liveRoster(["root"], at),
        { from: at - 6 * hour, to: at },
        600_000
      );
      // The old member's first record is not read, so the fill is not complete.
      expect(surfacePreparation(carried.db, "fleet")?.completeFrom ?? null).not.toBeNull();
    }
    stalled = false;
    const last = start + 7 * hour;
    const window = { from: last - 6 * hour, to: last };
    await refreshAndWait(carried, paths[0], store, liveRoster(["root"], last), window, 600_000);
    await refreshAndWait(cold, paths[1], store, liveRoster(["root"], last), window, 600_000);
    expect(surfacePreparation(carried.db, "fleet")?.completeFrom ?? null).toBeNull();
    expect(await collect(carried, window)).toEqual(await collect(cold, window));
  } finally {
    setSystemTime();
    await done();
  }
});

// A root with 60 children started across the window, each live, with first records at minute one;
// child-00's first record has no time.
function sixtyChildren(at: number): History {
  const history: History = { loads: new Map(), sessions: [], usage: [], messages: [], resets: [] };
  history.loads.set(1, at - hour);
  history.sessions.push({
    batch: 1,
    id: "root",
    parentId: null,
    title: "Root",
    startedAt: at - 2 * day,
    endedAt: null,
    lines: 1,
  });
  for (let n = 0; n < 60; n++) {
    const id = `child-${String(n).padStart(2, "0")}`;
    const startedAt = at - 2 * day + n * 30 * minute;
    history.sessions.push({
      batch: 1,
      id,
      parentId: "root",
      title: null,
      startedAt,
      endedAt: null,
      lines: 1,
    });
    history.messages.push({
      batch: 1,
      id,
      ts: n === 0 ? null : startedAt + minute,
      kind: "user",
      role: "user:agent",
      line: 1,
    });
  }
  return history;
}
const sixty = Array.from({ length: 60 }, (_, n) => `child-${String(n).padStart(2, "0")}`);

// A refresh with no wait, which leaves older first records to the history fill, the routes, and
// one history part.
async function pagesAcrossAPart(live: string[]) {
  const at = base + 3 * day + 17 * minute;
  const store = storeFor(sixtyChildren(at), () => false);
  const { paths, carried: model, done } = await models();
  const window = { from: at - 2 * day, to: at };
  await refreshAndWait(model, paths[0], store, liveRoster(live, at), window, 0);
  const handle = createHandler(routes({ model }));
  const bounds = `from=${new Date(window.from).toISOString()}&to=${new Date(window.to).toISOString()}`;
  const generation = model.current()?.id;
  const historyPart = () =>
    fillSurfaceHistory(
      model,
      paths[0],
      () => refresh(store, async () => liveRoster(live, at)),
      Date.now() + 600_000,
      AbortSignal.timeout(30_000)
    );
  const get = (path: string) => handle(new Request(`http://localhost${path}`, { headers }));
  return { bounds, generation, historyPart, get, done };
}

test("a second page of a tree read across a history part is refused as stale", async () => {
  const { bounds, generation, historyPart, get, done } = await pagesAcrossAPart(["root"]);
  try {
    const tree = `/api/fleet/tree?scope=all&${bounds}&host=${host}&session=root&generation=${generation}`;
    const roster = fleetSchema.parse(await (await get(`/api/fleet?scope=all&${bounds}`)).json());
    const first = treeSchema.parse(
      await (await get(`${tree}&checkpoint=${roster.checkpoint}`)).json()
    );
    expect(first.checkpoint).toBe(roster.checkpoint);
    expect(first.children.next).not.toBeNull();
    await historyPart();
    expect((await get(`${tree}&cursor=${first.children.next}`)).status).toBe(409);
    // A first page asked for at the roster's old checkpoint is refused too.
    expect((await get(`${tree}&checkpoint=${roster.checkpoint}`)).status).toBe(409);
    expect((await get(tree)).status).toBe(200);
  } finally {
    setSystemTime();
    await done();
  }
});

test("a second roster page read across a history part is refused as stale", async () => {
  const { bounds, historyPart, get, done } = await pagesAcrossAPart(["root", ...sixty]);
  try {
    const first = fleetSchema.parse(await (await get(`/api/fleet?scope=all&${bounds}`)).json());
    expect(first.checkpoint).not.toBeNull();
    expect(first.sessions.next).not.toBeNull();
    await historyPart();
    const second = await get(`/api/fleet?scope=all&${bounds}&cursor=${first.sessions.next}`);
    expect(second.status).toBe(409);
  } finally {
    setSystemTime();
    await done();
  }
});

test("an untimed first record keeps its kind through both routes", async () => {
  const { bounds, generation, historyPart, get, done } = await pagesAcrossAPart([
    "root",
    "child-00",
  ]);
  try {
    await historyPart();
    const roster = fleetSchema.parse(await (await get(`/api/fleet?scope=all&${bounds}`)).json());
    expect(roster.sessions.rows.find(({ id }) => id === "child-00")).toMatchObject({
      launchRead: true,
      firstEvent: { at: null, kind: "user" },
      starter: { at: null, kind: "agent" },
    });
    const tree = treeSchema.parse(
      await (
        await get(
          `/api/fleet/tree?scope=all&${bounds}&host=${host}&session=root&generation=${generation}`
        )
      ).json()
    );
    expect(tree.children.rows.find(({ id }) => id === "child-00")).toMatchObject({
      launchRead: true,
      firstEvent: { at: null, kind: "user" },
      starter: { at: null, kind: "agent" },
    });
  } finally {
    setSystemTime();
    await done();
  }
});

test("after a restart with the cut off the hour, the data is said to start no later than the cut", async () => {
  const at = base + 3 * day + 17 * minute + 23_456;
  const store = storeFor(sixtyChildren(at), () => false);
  const { paths, carried: model, done } = await models();
  try {
    await refreshAndWait(
      model,
      paths[0],
      store,
      liveRoster(["root"], at),
      { from: at - 2 * day, to: at },
      0
    );
    expect(surfacePreparation(model.db, "fleet")?.completeFrom).toBe(at);
  } finally {
    setSystemTime();
    await done();
  }
});

test("changes that do not fit one refresh start the facts over, and the next wait completes them", async () => {
  const at = base + 3 * day + 17 * minute;
  const later = at + hour;
  const history: History = { loads: new Map(), sessions: [], usage: [], messages: [], resets: [] };
  history.loads.set(1, at - hour);
  history.sessions.push({
    batch: 1,
    id: "root",
    parentId: null,
    title: "Root",
    startedAt: at - 2 * day,
    endedAt: null,
    lines: 1,
  });
  // Enough members that their prices take more than one refresh's budget to read again.
  for (let n = 0; n < 5 * membersPerRead; n++) {
    const id = `m-${n}`;
    const startedAt = at - day + n * 10_000;
    history.sessions.push({
      batch: 1,
      id,
      parentId: "root",
      title: null,
      startedAt,
      endedAt: null,
      lines: 1,
    });
    history.messages.push({
      batch: 1,
      id,
      ts: startedAt + minute,
      kind: "user",
      role: "user",
      line: 1,
    });
    if (n % 100 === 0)
      history.usage.push({ batch: 1, id, ts: startedAt + 2 * minute, cost: 1, response: `r${n}` });
  }
  // Batch 2, imported between the two refreshes, writes every member again.
  history.loads.set(2, at + 30 * minute);
  for (let n = 0; n < 5 * membersPerRead; n++) {
    const startedAt = at - day + n * 10_000;
    history.sessions.push({
      batch: 2,
      id: `m-${n}`,
      parentId: "root",
      title: null,
      startedAt,
      endedAt: null,
      lines: 2,
    });
  }
  const store = storeFor(history, () => false);
  const { paths, carried, cold, done } = await models();
  try {
    await refreshAndWait(
      carried,
      paths[0],
      store,
      liveRoster(["root"], at),
      { from: at - 2 * day, to: at },
      600_000
    );
    expect(surfacePreparation(carried.db, "fleet")?.completeFrom ?? null).toBeNull();
    const window = { from: later - 2 * day, to: later };
    await refreshAndWait(carried, paths[0], store, liveRoster(["root"], later), window, 0);
    // The refresh kept its write, said that nothing is complete yet, and left the rest to the wait.
    expect(surfacePreparation(carried.db, "fleet")).toMatchObject({
      generation: carried.current()?.id,
      completeFrom: later,
    });
    await refreshAndWait(carried, paths[0], store, liveRoster(["root"], later), window, 600_000);
    await refreshAndWait(cold, paths[1], store, liveRoster(["root"], later), window, 600_000);
    expect(surfacePreparation(carried.db, "fleet")?.completeFrom ?? null).toBeNull();
    expect(await collect(carried, window)).toEqual(await collect(cold, window));
  } finally {
    setSystemTime();
    await done();
  }
});
