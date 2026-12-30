import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import type { ExactWindow, Ns } from "../../model/time-ns";
import {
  partsOf,
  partsUnknownOf,
  type SessionInput,
  type StateInterval,
  splitSession,
  type TimeSplit,
} from "../../model/time-split";
import {
  experimentTimeSplitMigrations,
  experimentTimeSplitSurface,
  readStoredSplits,
  type StoredSplit,
  storedSession,
  writeStoredSession,
} from "./time-split-store";

const hour = 3_600_000;
const nsPerMs = 1_000_000n;
const base = Date.UTC(2026, 11, 26, 0, 0, 0);
const classes = ["bash", "edit", "python", "read"];
const rateLimit = "stopReason: error\n429 Rate limit reached for requests";

/** The split's tables, kept by the published generation `g` with the surface prepared for it. */
function storeDb() {
  const db = new Database(":memory:", { strict: true });
  db.exec(`CREATE TABLE generation (id TEXT NOT NULL);
    CREATE TABLE surface_preparations (surface TEXT NOT NULL, generation_id TEXT);
    INSERT INTO generation VALUES ('g');`);
  for (const { sql } of experimentTimeSplitMigrations) db.exec(sql);
  db.run("INSERT INTO experiment_time_split_read VALUES (1, 'g', 0)");
  db.run("INSERT INTO surface_preparations VALUES (?, 'g')", [experimentTimeSplitSurface]);
  return db;
}

/** A seeded generator, so a failing case can be run again from its seed. */
function random(seed: number) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4_294_967_296;
  };
}

function input(intervals: StateInterval[], over: Partial<SessionInput> = {}): SessionInput {
  const from = Math.min(...intervals.map((i) => i.from));
  const to = Math.max(...intervals.map((i) => i.to));
  return {
    kind: "other",
    repository: "acme/exp-a",
    span: { from, to },
    set: { classifier: "r6-2026-12-22.2", classified: { from, to }, intervals, facts: null },
    messages: [],
    edges: [],
    lastMessage: null,
    callClasses: new Map(),
    jobs: [],
    envoyCalls: [],
    cutCalls: [],
    unparsed: [],
    declaredWaits: [],
    pullRequests: new Map(),
    legion: null,
    lostIntervals: [],
    asks: [],
    toolCalls: [],
    covered: {
      jobs: { from: -Infinity, to: Infinity },
      admission: { from: -Infinity, to: Infinity },
    },
    ...over,
  };
}

const interval = (state: string, from: number, to: number): StateInterval => ({
  state,
  from,
  to,
  waitKind: state === "message_wait" ? "unknown" : "",
  targets: [],
});

/**
 * A session of three to five hours of model, tool, message-wait and interrupted time, with failed
 * requests after any of them, calls, and now and then an input the module cannot read.
 */
function session(next: () => number): SessionInput {
  const start = base + Math.floor(next() * hour);
  const intervals: StateInterval[] = [];
  const messages: Exclude<SessionInput["messages"], { missing: string }>[number][] = [];
  const toolCalls: { callId: string; class: string; from: number; to: number }[] = [];
  let at = start;
  while (at < start + 3 * hour + next() * 2 * hour) {
    const pick = next();
    const state =
      pick < 0.4
        ? "model"
        : pick < 0.75
          ? "tool_work"
          : pick < 0.9
            ? "message_wait"
            : "interrupted";
    const length = 1 + Math.floor(next() * (next() < 0.2 ? 50 * 60_000 : 90_000));
    intervals.push(interval(state, at, at + length));
    if (state !== "tool_work" && next() < 0.3)
      messages.push({ at: at + length, role: "assistant", kind: "error", text: rateLimit });
    if (state === "tool_work")
      for (let n = Math.floor(next() * 4); n > 0; n--) {
        const from = at - 5_000 + Math.floor(next() * (length + 5_000));
        toolCalls.push({
          callId: `c${toolCalls.length}`,
          class: classes[Math.floor(next() * classes.length)] ?? "bash",
          from,
          to: from + 1 + Math.floor(next() * length),
        });
      }
    at += length;
  }
  const value = input(intervals, {
    messages: next() < 0.1 ? { missing: "the messages read was refused" } : messages,
    toolCalls: next() < 0.1 ? { missing: "the tool calls read was refused" } : toolCalls,
  });
  const unread = next();
  if (unread < 0.03) return { ...value, span: { missing: "the span read was refused" } };
  if (unread < 0.06) return { ...value, set: { missing: "the set read was refused" } };
  if (unread < 0.09 && !("missing" in value.set))
    return { ...value, set: { ...value.set, classifier: "r6-2099-01-01.1" } };
  return value;
}

/** What the seam must send for `split`, from the module's own answer for that window. */
function expected(split: TimeSplit): StoredSplit {
  const unknown = new Map(partsUnknownOf(split).map((u) => [u.part, u.reason]));
  const failedNs = split.slices
    .filter((s) => s.group === "work" && s.member === "failed_model_request")
    .reduce((total, s) => total + s.endNs - s.startNs, 0n);
  const model = unknown.get("model_work");
  const failed = unknown.get("failed_request_in_model");
  const tools = split.toolsWorkUnknown;
  return {
    workNs: split.groupsUnknown === null ? split.groupsNs.work : 0n,
    modelWork:
      model === undefined
        ? { ns: split.sumsNs.model_work, reason: null }
        : { ns: null, reason: model },
    failedInModel:
      failed === undefined ? { ns: failedNs, reason: null } : { ns: null, reason: failed },
    toolWork:
      tools === null
        ? {
            byClass: new Map(
              split.tools.filter((t) => (t.workNs ?? 0n) > 0n).map((t) => [t.class, t.workNs ?? 0n])
            ),
            reason: null,
          }
        : { byClass: null, reason: tools.reason },
  };
}

function comparable(split: StoredSplit | undefined) {
  if (split === undefined || "unread" in split) return split;
  return {
    ...split,
    toolWork:
      split.toolWork.byClass === null
        ? split.toolWork
        : {
            reason: null,
            byClass: Object.fromEntries(
              [...split.toolWork.byClass]
                .filter(([, ns]) => ns > 0n)
                .sort(([a], [b]) => (a < b ? -1 : 1))
            ),
          },
  };
}

function stored(db: Database, host: string, id: string, read: ExactWindow, value: SessionInput) {
  const from = Number(read.fromNs / nsPerMs);
  const to = Number(read.toNs / nsPerMs);
  const span = "missing" in value.span ? null : value.span.to;
  const stored = storedSession({ from, to, spanTo: span, retry: false }, splitSession(value, read));
  writeStoredSession(db, host, id, stored);
}

test("the stored split, cut to any exact window inside its read, is the module's split of that window", () => {
  for (let seed = 1; seed <= 120; seed++) {
    const next = random(seed);
    const db = storeDb();
    const value = session(next);
    const read: ExactWindow = {
      fromNs: BigInt(base - hour) * nsPerMs,
      toNs: BigInt(base + 7 * hour) * nsPerMs,
    };
    stored(db, "box-1", "s", read, value);
    for (let n = 0; n < 6; n++) {
      const span = read.toNs - read.fromNs;
      const a =
        read.fromNs +
        BigInt(Math.floor(next() * Number(span / 1000n))) * 1000n +
        BigInt(Math.floor(next() * 1000));
      const b = a + BigInt(Math.floor(next() * Number((read.toNs - a) / 1000n))) * 1000n;
      const window = { fromNs: a, toNs: b > a ? b : a + 1n };
      const got = readStoredSplits(db, [{ host: "box-1", sessionId: "s", periods: [window] }]);
      expect({ seed, n, split: comparable(got.get("box-1\u0000s")) }).toEqual({
        seed,
        n,
        split: comparable(expected(splitSession(value, window))),
      });
    }
  }
});

test("a tool interval that starts at an epoch nanosecond that is no multiple of the class count gives each class its epoch positions", () => {
  const db = storeDb();
  const from = base + 1;
  const value = input([interval("tool_work", from, from + 10)], {
    toolCalls: classes.slice(0, 3).map((name, i) => ({
      callId: `c${i}`,
      class: name,
      from,
      to: from + 10,
    })),
  });
  const read = { fromNs: BigInt(base) * nsPerMs, toNs: BigInt(base + hour) * nsPerMs };
  stored(db, "box-1", "s", read, value);
  const startNs = BigInt(from) * nsPerMs;
  expect(startNs % 3n).toBe(1n);
  // A remainder that went to the first class by name would give `bash` the odd nanosecond in the
  // whole interval and in [start + 1, start + 5); the module's epoch positions give it elsewhere.
  for (const [window, shares] of [
    [{ fromNs: startNs, toNs: startNs + 10_000_000n }, [3_333_333n, 3_333_334n, 3_333_333n]],
    [{ fromNs: startNs + 1n, toNs: startNs + 5n }, [1n, 1n, 2n]],
  ] as const) {
    const module = splitSession(value, window).tools.map((t) => [t.class, t.workNs]);
    expect(module).toEqual([
      ["bash", shares[0]],
      ["edit", shares[1]],
      ["python", shares[2]],
    ]);
    const got = readStoredSplits(db, [{ host: "box-1", sessionId: "s", periods: [window] }]).get(
      "box-1\u0000s"
    );
    const sent = got !== undefined && "toolWork" in got ? got.toolWork.byClass : got;
    expect(sent instanceof Map ? ([...sent] as unknown) : sent).toEqual(module);
  }
});

test("two periods of one session add, and a period the reads do not cover is unread with the span read", () => {
  const db = storeDb();
  const value = input([
    interval("model", base + 10 * 60_000, base + 70 * 60_000),
    interval("tool_work", base + 70 * 60_000, base + 130 * 60_000),
  ]);
  const read = { fromNs: BigInt(base) * nsPerMs, toNs: BigInt(base + 2 * hour) * nsPerMs };
  stored(db, "box-1", "s", read, value);
  const minute = (m: number): Ns => BigInt(base + m * 60_000) * nsPerMs;
  const periods = [
    { fromNs: minute(30), toNs: minute(40) },
    { fromNs: minute(65), toNs: minute(75) },
  ];
  const got = readStoredSplits(db, [{ host: "box-1", sessionId: "s", periods }]).get(
    "box-1\u0000s"
  );
  expect(got !== undefined && "workNs" in got ? [got.workNs, got.modelWork] : got).toEqual([
    20n * 60_000n * nsPerMs,
    { ns: 15n * 60_000n * nsPerMs, reason: null },
  ]);
  const beyond = readStoredSplits(db, [
    { host: "box-1", sessionId: "s", periods: [{ fromNs: minute(100), toNs: minute(130) }] },
  ]);
  expect(beyond.get("box-1\u0000s")).toEqual({
    unread:
      "the time split of this session is read from 2026-12-26T00:00:00.000Z to 2026-12-26T02:00:00.000Z, not the whole window",
  });
  expect(
    readStoredSplits(db, [
      { host: "box-1", sessionId: "other", periods: [periods.slice(0, 1)].flat() },
    ])
  ).toEqual(new Map());
});

test("several reasons join in the module's order, by source and then by text, across hours", () => {
  const db = storeDb();
  const value = input([interval("model", base, base + 2 * hour)]);
  const read = { fromNs: BigInt(base) * nsPerMs, toNs: BigInt(base + 2 * hour) * nsPerMs };
  const whole = splitSession(value, read);
  const [model] = whole.slices;
  if (model === undefined) throw new Error("the module gave no model slice");
  // Source order and text order disagree, so a join by text alone gives the other order.
  const gap = (fromMs: number, toMs: number, input: "edges" | "messages", reason: string) => ({
    ...model,
    member: "failed_model_request" as const,
    startNs: BigInt(base + fromMs) * nsPerMs,
    endNs: BigInt(base + toMs) * nsPerMs,
    unknownMembers: ["failed_model_request" as const, "model_work" as const],
    sources: [{ input, key: "s", defect: "unread" as const }],
    reason,
  });
  const split = {
    ...whole,
    slices: [
      gap(0, 60_000, "messages", "alpha"),
      gap(hour + 60_000, hour + 120_000, "edges", "zeta"),
    ],
  };
  const read2 = { from: base, to: base + 2 * hour, spanTo: null, retry: false };
  writeStoredSession(db, "box-1", "s", storedSession(read2, split));
  const module = partsUnknownOf(split).find((u) => u.part === "failed_request_in_model")?.reason;
  expect(module).toBe("zeta; alpha");
  const got = readStoredSplits(db, [{ host: "box-1", sessionId: "s", periods: [read] }]).get(
    "box-1\u0000s"
  );
  expect(got !== undefined && "failedInModel" in got ? got.failedInModel : got).toEqual({
    ns: null,
    reason: module ?? "",
  });
});

test("a failed request that R6 labels a wait or an interruption is not failed time in model", () => {
  const db = storeDb();
  const t = base + 30 * 60_000;
  const failure = (at: number) => ({ at, role: "assistant", kind: "error", text: rateLimit });
  const value = input(
    [
      interval("model", t, t + 10_000),
      interval("message_wait", t + 10_000, t + 20_000),
      interval("interrupted", t + 20_000, t + 30_000),
      interval("model", t + 30_000, t + 40_000),
    ],
    { messages: [failure(t + 20_000), failure(t + 30_000), failure(t + 40_000)] }
  );
  const read = { fromNs: BigInt(base) * nsPerMs, toNs: BigInt(base + hour) * nsPerMs };
  stored(db, "box-1", "s", read, value);
  const module = splitSession(value, read);
  // Three failed requests of 10 s each; only the one inside R6 `model` is in the work group.
  expect(module.sumsNs.failed_model_request).toBe(30_000n * nsPerMs);
  expect(partsOf(module).failed_request_in_model).toBe(10_000);
  // A bound inside the hour reads the slices; the whole hour reads the sums.
  for (const window of [
    read,
    { fromNs: BigInt(t) * nsPerMs, toNs: BigInt(t + 40_000) * nsPerMs },
  ]) {
    const got = readStoredSplits(db, [{ host: "box-1", sessionId: "s", periods: [window] }]).get(
      "box-1\u0000s"
    );
    expect(got !== undefined && "failedInModel" in got ? got.failedInModel : got).toEqual({
      ns: 10_000n * nsPerMs,
      reason: null,
    });
  }
});

test("a tool-work slice with its own gap and no call open takes its gap's reason, as the module's summary does", () => {
  // No input the module reads gives such a slice; its summary (`summarize` in time-split.ts) sets
  // the tool-work reason from a slice's gap before it looks at the slice's open calls.
  const db = storeDb();
  const value = input([interval("tool_work", base, base + 60_000)]);
  const read = { fromNs: BigInt(base) * nsPerMs, toNs: BigInt(base + hour) * nsPerMs };
  const whole = splitSession(value, read);
  const [slice] = whole.slices;
  if (slice === undefined || slice.member !== "tool_work" || slice.openClasses.length > 0)
    throw new Error("the module gave no tool-work slice with no call open");
  const split = {
    ...whole,
    slices: [
      {
        ...slice,
        unknownMembers: ["tool_work" as const],
        sources: [{ input: "toolCalls" as const, key: "c1", defect: "corrupt" as const }],
        reason: "the call c1 has no class",
      },
    ],
  };
  const read2 = { from: base, to: base + hour, spanTo: null, retry: false };
  writeStoredSession(db, "box-1", "s", storedSession(read2, split));
  for (const window of [read, { fromNs: read.fromNs, toNs: read.fromNs + 30_000n * nsPerMs }]) {
    const got = readStoredSplits(db, [{ host: "box-1", sessionId: "s", periods: [window] }]).get(
      "box-1\u0000s"
    );
    expect(got !== undefined && "toolWork" in got ? got.toolWork : got).toEqual({
      byClass: null,
      reason: "the call c1 has no class",
    });
  }
});

test("a kept read counts only while the surface's preparation names the published generation", () => {
  const db = storeDb();
  const value = input([interval("model", base, base + 60_000)]);
  const read = { fromNs: BigInt(base) * nsPerMs, toNs: BigInt(base + hour) * nsPerMs };
  stored(db, "box-1", "s", read, value);
  const session = [{ host: "box-1", sessionId: "s", periods: [read] }];
  expect(readStoredSplits(db, session).size).toBe(1);
  db.run("UPDATE surface_preparations SET generation_id = 'older'");
  expect(readStoredSplits(db, session)).toEqual(new Map());
  db.run("UPDATE surface_preparations SET generation_id = 'g'");
  db.run("UPDATE experiment_time_split_read SET generation_id = 'older'");
  expect(readStoredSplits(db, session)).toEqual(new Map());
});
