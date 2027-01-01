import { expect, test } from "bun:test";
import { cutGuard, cutHostsSql, cutSessionsSql, type OpenLoadWait, refuseCut } from "./cut-guard";
import { createSources } from "./index";
import { queries } from "./queries";
import {
  HostCoverageError,
  operatorCause,
  type Params,
  SessionCoverageError,
  type StoreReader,
} from "./store";
import { inline, quote, runOn, storeTest } from "./store-fixture.test-helper";
import type { SessionKey } from "./types";

const observedAt = 1_900_000_000_000;
const signal = AbortSignal.timeout(10_000);

type HostRow = {
  host: string;
  state: "committed" | "open";
  loads: number;
  batch: number;
  at: number;
  block: number;
  hash: string;
};
type SessionRow = { host: string; sessionId: string; reason: string };

// A store that answers the host rows given in turn (the last one repeats). It refuses a statement
// past the thousandth, far more than any test here needs, so a guard that polls without end fails
// its test and does not run until memory runs out.
function fakeStore(hosts: HostRow[][], sessions: SessionRow[] = []) {
  const calls: { sql: string; params: Params }[] = [];
  let hostReads = 0;
  const read: StoreReader = <T>(sql: string, params: Params, decode: (raw: unknown) => T) => {
    if (calls.length >= 1_000) throw new Error("The guard sent more than 1,000 statements.");
    calls.push({ sql, params });
    const requested = params.hosts as readonly string[];
    let rows: unknown[];
    if (sql === cutHostsSql) {
      const state = hosts[Math.min(hostReads, hosts.length - 1)] ?? [];
      hostReads++;
      rows = state.filter((row) => requested.includes(row.host));
    } else {
      const keys = new Set(
        requested.map((host, i) => `${host}\u0000${(params.sessions as string[])[i]}`)
      );
      rows = sessions.filter((row) => keys.has(`${row.host}\u0000${row.sessionId}`));
    }
    return (async function* () {
      for (const row of rows) yield decode(row);
    })();
  };
  return { read, calls };
}

const committed = (host: string, loads: number, block = loads * 10, hash = `h${loads}`) =>
  ({ host, state: "committed", loads, batch: loads, at: observedAt - 1_000, block, hash }) as const;
const open = (host: string, batch: number) =>
  ({ host, state: "open", loads: 1, batch, at: observedAt - 500, block: 0, hash: "" }) as const;
const key = (host: string, sessionId: string): SessionKey => ({ host, sessionId });

test("a host with no load committed before the cut refuses the read: no baseline is no zero", async () => {
  const { read } = fakeStore([[committed("a", 3)]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true } });
  const verdict = await guard.before([key("a", "s1"), key("b", "s2")], signal);
  expect(verdict).toEqual({
    proven: false,
    hosts: [{ host: "b", status: "no_baseline" }],
    sessions: [],
  });
  expect(() => refuseCut(verdict)).toThrow(HostCoverageError);
});

test("a load that commits before the cut but shows during the read refuses it at the after-check", async () => {
  const { read } = fakeStore([[committed("a", 3)], [committed("a", 4)]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true } });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({ proven: true });
  const verdict = await guard.after(signal);
  expect(verdict).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "generation_changed" }],
    sessions: [],
  });
});

test("a restore with the same count, highest batch and load time still refuses the read", async () => {
  const { read } = fakeStore([[committed("a", 3, 30, "before")], [committed("a", 3, 41, "after")]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true } });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({ proven: true });
  expect(await guard.after(signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "generation_changed" }],
    sessions: [],
  });
  const same = fakeStore([[committed("a", 3, 30, "before")]]);
  const control = cutGuard(same.read, { observedAt, depends: { messages: true } });
  await control.before([key("a", "s1")], signal);
  expect(await control.after(signal)).toEqual({ proven: true });
});

test("an open load on a host at either check refuses the read", async () => {
  const atBefore = fakeStore([[committed("a", 3), open("a", 4)], [committed("a", 3)]]);
  const first = cutGuard(atBefore.read, { observedAt, depends: { messages: true } });
  expect(await first.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
  });
  const atAfter = fakeStore([[committed("a", 3)], [committed("a", 3), open("a", 4)]]);
  const second = cutGuard(atAfter.read, { observedAt, depends: { messages: true } });
  expect(await second.before([key("a", "s1")], signal)).toEqual({ proven: true });
  expect(await second.after(signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
  });
});

test("the after-check names the sessions a later batch can have changed, with their reasons", async () => {
  const { read, calls } = fakeStore(
    [[committed("a", 3)]],
    [
      { host: "a", sessionId: "s1", reason: "reset" },
      { host: "a", sessionId: "s1", reason: "unproven_call" },
      { host: "a", sessionId: "s3", reason: "newer_session_row" },
    ]
  );
  const guard = cutGuard(read, { observedAt, depends: { messages: true, toolCalls: true } });
  await guard.before([key("a", "s1"), key("a", "s2"), key("a", "s3")], signal);
  const verdict = await guard.after(signal);
  expect(verdict).toEqual({
    proven: false,
    hosts: [],
    sessions: [
      { host: "a", sessionId: "s1", reason: "reset" },
      { host: "a", sessionId: "s1", reason: "unproven_call" },
      { host: "a", sessionId: "s3", reason: "newer_session_row" },
    ],
  });
  expect(() => refuseCut(verdict)).toThrow(SessionCoverageError);
  expect(new Set(calls.map(({ params }) => params.observedAt))).toEqual(new Set([observedAt]));
  expect(calls.map(({ params }) => params.sessions)).toEqual([
    undefined,
    undefined,
    ["s1", "s2", "s3"],
  ]);
});

test("each host is checked before the first part that reads it, and every host again after", async () => {
  const { read, calls } = fakeStore([[committed("a", 3), committed("b", 2)]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true } });
  await guard.before([key("a", "s1")], signal);
  await guard.before([key("a", "s2"), key("b", "s3")], signal);
  await guard.before([key("a", "s4")], signal);
  expect(await guard.after(signal)).toEqual({ proven: true });
  expect(calls.filter(({ sql }) => sql === cutHostsSql).map(({ params }) => params.hosts)).toEqual([
    ["a"],
    ["b"],
    ["a", "b"],
  ]);
});

test("the session statement takes at most 2,048 keys, and each key once", async () => {
  const keys = Array.from({ length: 2_051 }, (_, i) => key("a", `s${i}`));
  const { read, calls } = fakeStore([[committed("a", 3)]]);
  const guard = cutGuard(read, { observedAt, depends: { toolCalls: true } });
  await guard.before(keys, signal);
  await guard.before(keys.slice(0, 5), signal);
  await guard.after(signal);
  const parts = calls
    .filter(({ sql }) => sql !== cutHostsSql)
    .map(({ params }) => params.sessions as string[]);
  expect(parts.map((part) => part.length)).toEqual([2_048, 3]);
  expect(parts.flat()).toEqual(keys.map(({ sessionId }) => sessionId));
});

test("a read with no key reads nothing and is proven", async () => {
  const { read, calls } = fakeStore([[]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true } });
  expect(await guard.before([], signal)).toEqual({ proven: true });
  expect(await guard.after(signal)).toEqual({ proven: true });
  expect(calls).toEqual([]);
});

test("the refusal errors name their hosts and sessions without query text", () => {
  const hosts = new HostCoverageError([
    { host: "a", status: "open_load" },
    { host: "b", status: "no_baseline" },
  ]);
  expect(operatorCause(hosts)).toBe("HostCoverageError (a open_load, b no_baseline)");
  const sessions = new SessionCoverageError([
    { host: "a", sessionId: "s1", reason: "reset" },
    { host: "a", sessionId: "s1", reason: "unproven_call" },
    { host: "b", sessionId: "s2", reason: "unproven_call" },
  ]);
  expect(sessions.keys).toEqual([key("a", "s1"), key("b", "s2")]);
  expect(operatorCause(sessions)).toBe("SessionCoverageError (2 sessions)");
});

function pointsStore(hosts: HostRow[][], sessions: SessionRow[] = []) {
  const guard = fakeStore(hosts, sessions);
  const order: string[] = [];
  const read: StoreReader = <T>(
    sql: string,
    params: Params,
    decode: (raw: unknown) => T,
    readSignal: AbortSignal
  ) => {
    if (sql !== queries.activity) {
      order.push(sql === cutHostsSql ? "hosts" : "sessions");
      return guard.read(sql, params, decode, readSignal);
    }
    order.push("activity");
    const keys = (params.hosts as string[]).map((host, i) => ({
      host,
      sessionId: (params.sessions as string[])[i],
      at: observedAt - 60_000,
      count: 1,
    }));
    return (async function* () {
      for (const row of keys) yield decode(row);
    })();
  };
  return { read, order, calls: guard.calls };
}

const pointsCut = (sessions: SessionKey[]) => ({
  from: observedAt - 3_600_000,
  to: observedAt,
  previous: null,
  observedAt,
  sessions,
});

test("the points read checks its hosts before its first part and after its last", async () => {
  const store = pointsStore([[committed("a", 3)]]);
  const points = await Array.fromAsync(
    createSources({}, store.read).activity(pointsCut([key("a", "s1"), key("a", "s2")]), signal)
  );
  expect(points.map(({ sessionId }) => sessionId)).toEqual(["s1", "s2"]);
  expect(store.order).toEqual(["hosts", "activity", "hosts", "sessions"]);
  expect(store.calls.at(-1)?.params.sessions).toEqual(["s1", "s2"]);
});

test("the points read fails whole when the after-check sees a changed generation", async () => {
  const store = pointsStore([[committed("a", 3)], [committed("a", 4)]]);
  await expect(
    Array.fromAsync(createSources({}, store.read).activity(pointsCut([key("a", "s1")]), signal))
  ).rejects.toBeInstanceOf(HostCoverageError);
});

test("the points read fails whole for a host of its keys with no load before the cut, not empty", async () => {
  const store = pointsStore([[committed("a", 3)]]);
  const rows: unknown[] = [];
  const error = await (async () => {
    for await (const row of createSources({}, store.read).activity(
      pointsCut([key("a", "s1"), key("never-captured", "s2")]),
      signal
    ))
      rows.push(row);
  })().catch((cause: unknown) => cause);
  expect(error).toBeInstanceOf(HostCoverageError);
  expect((error as HostCoverageError).hosts).toEqual([
    { host: "never-captured", status: "no_baseline" },
  ]);
  expect(rows).toEqual([]);
  expect(store.order).toEqual(["hosts"]);
});

test("the points read gives every point and then names the sessions a later batch changed", async () => {
  const store = pointsStore(
    [[committed("a", 3)]],
    [{ host: "a", sessionId: "s2", reason: "reset" }]
  );
  const rows: { sessionId: string }[] = [];
  const error = await (async () => {
    for await (const row of createSources({}, store.read).activity(
      pointsCut([key("a", "s1"), key("a", "s2")]),
      signal
    ))
      rows.push(row);
  })().catch((cause: unknown) => cause);
  expect(rows.map(({ sessionId }) => sessionId)).toEqual(["s1", "s2"]);
  expect(error).toBeInstanceOf(SessionCoverageError);
  expect((error as SessionCoverageError).keys).toEqual([key("a", "s2")]);
});

function waitClock(start = observedAt + 60_000) {
  let now = start;
  const lines: string[] = [];
  const wait: OpenLoadWait = {
    waits: 3,
    intervalMs: 5_000,
    cutAgeMs: 30 * 60_000,
    now: () => now,
    sleep: async (ms, sleepSignal) => {
      sleepSignal.throwIfAborted();
      if (!(ms >= 0)) throw new RangeError(`The guard asked to sleep ${ms} ms.`);
      now += ms;
    },
    log: (line) => lines.push(line),
  };
  return { wait, lines, now: () => now, advance: (ms: number) => (now += ms) };
}

test("an open load at the before-check that commits after the cut lets the read go on at the same cut", async () => {
  const clock = waitClock();
  const { read, calls } = fakeStore([
    [committed("a", 3), open("a", 4)],
    [committed("a", 3), open("a", 4)],
    [committed("a", 3)],
  ]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true }, wait: clock.wait });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({ proven: true });
  expect(await guard.after(signal)).toEqual({ proven: true });
  expect(calls.filter(({ sql }) => sql === cutHostsSql).length).toBe(4);
  expect(new Set(calls.map(({ params }) => params.observedAt))).toEqual(new Set([observedAt]));
  expect(clock.now()).toBe(observedAt + 70_000);
  expect(clock.lines).toEqual([
    "Activity waited 10 s at the cut for the load of a (batch 4) to commit (wait 1 of 3).",
  ]);
});

test("a load still open when the cut is 30 minutes old refuses the read, and the refusal says how long it waited", async () => {
  const clock = waitClock(observedAt + 29 * 60_000);
  const { read } = fakeStore([[committed("a", 3), open("a", 4)]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true }, wait: clock.wait });
  const verdict = await guard.before([key("a", "s1")], signal);
  expect(verdict).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 60_000,
  });
  expect(clock.now()).toBe(observedAt + 30 * 60_000);
  expect(clock.lines).toEqual([
    "Activity stopped waiting at the cut for the load of a (batch 4) to commit after 60 s: the cut is 30 minutes old.",
  ]);
  const error = (() => {
    try {
      refuseCut(verdict);
    } catch (cause) {
      return cause;
    }
  })();
  expect(error).toBeInstanceOf(HostCoverageError);
  expect((error as HostCoverageError).waitedMs).toBe(60_000);
});

test("a guard without a wait refuses an open load at once", async () => {
  const { read, calls } = fakeStore([[committed("a", 3), open("a", 4)], [committed("a", 3)]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true } });
  expect((await guard.before([key("a", "s1")], signal)).proven).toBe(false);
  expect(calls.length).toBe(1);
});

test("an open load at the after-check that commits with a reset of a read session refuses only that session", async () => {
  const clock = waitClock();
  const { read, calls } = fakeStore(
    [[committed("a", 3)], [committed("a", 3), open("a", 4)], [committed("a", 3)]],
    [{ host: "a", sessionId: "s2", reason: "reset" }]
  );
  const guard = cutGuard(read, { observedAt, depends: { messages: true }, wait: clock.wait });
  expect(await guard.before([key("a", "s1"), key("a", "s2")], signal)).toEqual({ proven: true });
  expect(await guard.after(signal)).toEqual({
    proven: false,
    hosts: [],
    sessions: [{ host: "a", sessionId: "s2", reason: "reset" }],
  });
  expect(calls.map(({ sql }) => (sql === cutHostsSql ? "hosts" : "sessions"))).toEqual([
    "hosts",
    "hosts",
    "hosts",
    "sessions",
  ]);
});

test("the generation must stay the same through a wait", async () => {
  const clock = waitClock();
  const { read } = fakeStore([
    [committed("a", 3)],
    [committed("a", 3), open("a", 4)],
    [committed("a", 3, 41, "restored")],
  ]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true }, wait: clock.wait });
  await guard.before([key("a", "s1")], signal);
  expect(await guard.after(signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "generation_changed" }],
    sessions: [],
    waitedMs: 5_000,
  });
});

test("a read waits at most its fixed number of times", async () => {
  const clock = waitClock();
  const { read, calls } = fakeStore([
    [committed("a", 3), open("a", 4)],
    [committed("a", 3), open("a", 5)],
    [committed("a", 3), open("a", 6)],
    [committed("a", 3), open("a", 7)],
    [committed("a", 3)],
  ]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true }, wait: clock.wait });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 15_000,
  });
  expect(calls.length).toBe(4);
});

test("a read whose cut is already 30 minutes old does not wait", async () => {
  const clock = waitClock(observedAt + 30 * 60_000);
  const { read, calls } = fakeStore([[committed("a", 3), open("a", 4)], [committed("a", 3)]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true }, wait: clock.wait });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
  });
  expect(calls.length).toBe(1);
});

// Fails if a wait runs on past the end its read names: a read with a budget would then pass it.
test("a wait ends by the end its read names, before the cut is 30 minutes old, and says why", async () => {
  const clock = waitClock();
  const { read, calls } = fakeStore([[committed("a", 3), open("a", 4)]]);
  const waitEndsAt = observedAt + 67_000;
  const guard = cutGuard(read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 7_000,
  });
  // The check, then a poll after 5 s and one after the 2 s left.
  expect(calls.length).toBe(3);
  expect(clock.now()).toBe(waitEndsAt);
  expect(clock.lines).toEqual([
    "Activity stopped waiting at the cut for the load of a (batch 4) to commit after 7 s: the read has no time left to wait.",
  ]);
  // With no time left, the check refuses at once.
  const late = waitClock(waitEndsAt);
  const again = fakeStore([[committed("a", 3), open("a", 4)]]);
  const lateGuard = cutGuard(again.read, {
    observedAt,
    depends: { messages: true },
    wait: late.wait,
    waitEndsAt,
  });
  expect(await lateGuard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
  });
  expect(again.calls.length).toBe(1);
  expect(late.lines).toEqual([]);
});

// Fails if a wait sends a poll that it cannot end by the end its read names: with polls of 0.7 s,
// a poll sent at that end would end the wait 0.7 s past it.
test("a wait sends no poll that its longest host statement so far could not end by the end its read names", async () => {
  const clock = waitClock();
  const store = fakeStore([[committed("a", 3), open("a", 4)]]);
  // Each host statement takes 0.7 s on the wait's clock.
  const read: StoreReader = (...args) => {
    clock.advance(700);
    return store.read(...args);
  };
  const waitEndsAt = clock.now() + 8_000;
  const guard = cutGuard(read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 7_300,
  });
  // The check ends at 0.7 s, a poll after 5 s ends at 6.4 s, and the last sleep of 0.9 s leaves the
  // last poll 0.7 s, so it ends at the end the read names.
  expect(store.calls.length).toBe(3);
  expect(clock.now()).toBe(waitEndsAt);
  expect(clock.lines).toEqual([
    "Activity stopped waiting at the cut for the load of a (batch 4) to commit after 7 s: the read has no time left to wait.",
  ]);
  // With less time left after the check than its 0.7 s, the check refuses at once, with no wait.
  const short = waitClock();
  const again = fakeStore([[committed("a", 3), open("a", 4)]]);
  const shortRead: StoreReader = (...args) => {
    short.advance(700);
    return again.read(...args);
  };
  const shortGuard = cutGuard(shortRead, {
    observedAt,
    depends: { messages: true },
    wait: short.wait,
    waitEndsAt: short.now() + 1_200,
  });
  expect(await shortGuard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
  });
  expect(again.calls.length).toBe(1);
  expect(short.lines).toEqual([]);
  // A poll slower than the check bounds the polls after it: a check of 0.2 s and polls of 1.5 s.
  const slow = waitClock();
  const third = fakeStore([[committed("a", 3), open("a", 4)]]);
  const slowRead: StoreReader = (...args) => {
    slow.advance(third.calls.length === 0 ? 200 : 1_500);
    return third.read(...args);
  };
  const slowEndsAt = slow.now() + 9_000;
  const slowGuard = cutGuard(slowRead, {
    observedAt,
    depends: { messages: true },
    wait: slow.wait,
    waitEndsAt: slowEndsAt,
  });
  await slowGuard.before([key("a", "s1")], signal);
  // The check ends at 0.2 s, a poll after 5 s ends at 6.7 s, and the last sleep of 0.8 s leaves the
  // last poll 1.5 s.
  expect(third.calls.length).toBe(3);
  expect(slow.now()).toBe(slowEndsAt);
});

// A store whose host statements take, in turn, the times given on the wait's clock (the last one
// repeats), and answer the host rows given in turn (the last one repeats).
function timedStore(
  clock: { advance: (ms: number) => unknown },
  hosts: HostRow[][],
  times: number[]
) {
  const store = fakeStore(hosts);
  const read: StoreReader = (...args) => {
    clock.advance(times[Math.min(store.calls.length, times.length - 1)] ?? 0);
    return store.read(...args);
  };
  return { read, calls: store.calls };
}

// Fails if a wait bounds its polls by its own check's first statement and its own polls alone: the
// second wait of one check would sleep the 0.3 s left and send a 0.7 s poll at 6 s that ends 0.7 s
// past the end.
test("a second wait of one check bounds its polls by the guard's longest host statement so far", async () => {
  const clock = waitClock();
  const start = clock.now();
  // The check takes no time and finds load 4 open; a poll of 0.7 s finds it committed and load 5 open.
  const store = timedStore(
    clock,
    [
      [committed("a", 3), open("a", 4)],
      [committed("a", 3), open("a", 5)],
    ],
    [0, 700]
  );
  const waitEndsAt = start + 6_000;
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 5_700,
  });
  // The poll ends at 5.7 s, and 0.3 s is left: less than the 0.7 s poll, so the second wait sends none.
  expect(store.calls.length).toBe(2);
  expect(clock.now()).toBe(start + 5_700);
});

// Fails if a poll's bound is the last poll's time and not the longest: after a 1.5 s poll and a
// 0.1 s one, a third poll sent with 1.4 s left would take 1.5 s and end past the end.
test("a short poll after a long one keeps the long one as the bound of the next poll", async () => {
  const clock = waitClock();
  const start = clock.now();
  const store = timedStore(clock, [[committed("a", 3), open("a", 4)]], [0, 1_500, 100, 1_500]);
  const waitEndsAt = start + 9_000;
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect((await guard.before([key("a", "s1")], signal)).proven).toBe(false);
  // Polls end at 6.5 s and 7.6 s; 1.4 s is then left, less than the 1.5 s bound.
  expect(store.calls.length).toBe(3);
  expect(clock.now()).toBe(start + 7_600);
});

// Fails if only the first poll of each wait is timed: after a 0.1 s poll and a 1.5 s one of the
// same wait, a third poll sent with 2.3 s left would take 1.5 s and end 1.4 s past the end.
test("a slow later poll of one wait bounds the next poll of that wait", async () => {
  const clock = waitClock();
  const start = clock.now();
  // The check takes no time and finds load 4 open; it stays open. The first poll takes 0.1 s and
  // each later one 1.5 s.
  const store = timedStore(clock, [[committed("a", 3), open("a", 4)]], [0, 100, 1_500]);
  const waitEndsAt = start + 14_000;
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 14_000,
  });
  // Polls end at 5.1 s and 11.6 s. The third sleeps the 0.9 s that leaves it 1.5 s, and ends at
  // the end exactly.
  expect(store.calls.length).toBe(4);
  expect(clock.now()).toBe(waitEndsAt);
  expect(clock.lines).toEqual([
    "Activity stopped waiting at the cut for the load of a (batch 4) to commit after 14 s: the read has no time left to wait.",
  ]);
});

// Fails if the after-check bounds its polls by its own first statement alone: with a 0.7 s
// before-check and a 10 ms after-check, its poll would end 0.69 s past the end.
test("the after-check bounds its polls by the before-check's longer host statement", async () => {
  const clock = waitClock();
  const start = clock.now();
  const store = timedStore(
    clock,
    [[committed("a", 3)], [committed("a", 3), open("a", 4)]],
    [700, 10, 700]
  );
  const waitEndsAt = start + 700 + 10 + 4_800;
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({ proven: true });
  expect(await guard.after(signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 4_800,
  });
  // The after-check ends at 0.71 s; it sleeps 4.1 s and its 0.7 s poll ends at the end exactly.
  expect(store.calls.length).toBe(3);
  expect(clock.now()).toBe(waitEndsAt);
});

// Fails if the after-check's own first statement does not count: with 0.5 s left after a 0.7 s
// after-check, it would sleep 0.5 s and send a poll that ends 0.7 s past the end.
test("an after-check with less time left than its own host statement refuses at once", async () => {
  const clock = waitClock();
  const start = clock.now();
  const store = timedStore(
    clock,
    [[committed("a", 3)], [committed("a", 3), open("a", 4)]],
    [0, 700]
  );
  const waitEndsAt = start + 700 + 500;
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({ proven: true });
  expect(await guard.after(signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
  });
  expect(store.calls.length).toBe(2);
  expect(clock.now()).toBe(start + 700);
  expect(clock.lines).toEqual([]);
});

// Fails if a later check forgets an earlier check's slower host statement: a second `before` of
// 10 ms, a `before` of 0.1 s after a `hosts` check of 2 s, or a `hosts` check of 10 ms after a
// `before` of 0.7 s, would bound its polls by its own statement and end its last poll 0.69 s,
// 1.1 s or 0.69 s past the end.
test("a later check bounds its polls by an earlier check's longer host statement", async () => {
  // A `before` of host a takes 0.7 s. A `before` of host b takes 10 ms and finds b's load open,
  // and its polls take 0.7 s.
  const clock = waitClock();
  const start = clock.now();
  const store = timedStore(
    clock,
    [[committed("a", 3), committed("b", 3), open("b", 4)]],
    [700, 10, 700]
  );
  const waitEndsAt = start + 700 + 10 + 4_800;
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({ proven: true });
  expect(await guard.before([key("b", "s2")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "b", status: "open_load" }],
    sessions: [],
    waitedMs: 4_800,
  });
  // The second check ends at 0.71 s; it sleeps 4.1 s and its 0.7 s poll ends at the end exactly.
  expect(store.calls.length).toBe(3);
  expect(clock.now()).toBe(waitEndsAt);
  // A `hosts` check of host b takes 2 s. A `before` of host a takes 0.1 s and finds a's load open,
  // and its polls take 2 s.
  const later = waitClock();
  const from = later.now();
  const hostsFirst = timedStore(
    later,
    [[committed("a", 3), open("a", 4), committed("b", 3)]],
    [2_000, 100, 2_000]
  );
  const endsAt = from + 8_000;
  const hostsGuard = cutGuard(hostsFirst.read, {
    observedAt,
    depends: { messages: true },
    wait: later.wait,
    waitEndsAt: endsAt,
  });
  expect(await hostsGuard.hosts(["b"], signal)).toEqual({ proven: true });
  expect(await hostsGuard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 5_900,
  });
  // The `before` ends at 2.1 s; it sleeps 3.9 s and its 2 s poll ends at the end exactly.
  expect(hostsFirst.calls.length).toBe(3);
  expect(later.now()).toBe(endsAt);
  // A `before` of host a takes 0.7 s. A `hosts` check of host b takes 10 ms and finds b's load
  // open, and its polls take 0.7 s.
  const third = waitClock();
  const at = third.now();
  const beforeFirst = timedStore(
    third,
    [[committed("a", 3), committed("b", 3), open("b", 4)]],
    [700, 10, 700]
  );
  const thirdEndsAt = at + 700 + 10 + 4_800;
  const beforeGuard = cutGuard(beforeFirst.read, {
    observedAt,
    depends: { messages: true },
    wait: third.wait,
    waitEndsAt: thirdEndsAt,
  });
  expect(await beforeGuard.before([key("a", "s1")], signal)).toEqual({ proven: true });
  expect(await beforeGuard.hosts(["b"], signal)).toEqual({
    proven: false,
    hosts: [{ host: "b", status: "open_load" }],
    sessions: [],
    waitedMs: 4_800,
  });
  // The `hosts` check ends at 0.71 s; it sleeps 4.1 s and its 0.7 s poll ends at the end exactly.
  expect(beforeFirst.calls.length).toBe(3);
  expect(third.now()).toBe(thirdEndsAt);
});

// Fails if the polls of a later wait are not timed: the third wait would bound its poll by the
// first wait's 0.1 s poll, not the second wait's 1.5 s one, and end it 1.4 s past the end.
test("a slow poll of one wait bounds the polls of the waits after it", async () => {
  const clock = waitClock();
  const start = clock.now();
  // The check takes no time and finds load 4 open. The first wait's poll (0.1 s) finds load 5
  // open; the second wait's poll (1.5 s) finds load 6 open, and so does the third's.
  const store = timedStore(
    clock,
    [
      [committed("a", 3), open("a", 4)],
      [committed("a", 3), open("a", 5)],
      [committed("a", 3), open("a", 6)],
    ],
    [0, 100, 1_500]
  );
  const waitEndsAt = start + 14_000;
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt,
  });
  expect(await guard.before([key("a", "s1")], signal)).toEqual({
    proven: false,
    hosts: [{ host: "a", status: "open_load" }],
    sessions: [],
    waitedMs: 14_000,
  });
  // The first two waits' polls end at 5.1 s and 11.6 s. The third wait sleeps the 0.9 s that
  // leaves its poll 1.5 s, so the poll ends at the end exactly.
  expect(store.calls.length).toBe(4);
  expect(clock.now()).toBe(waitEndsAt);
  expect(clock.lines).toEqual([
    "Activity waited 5 s at the cut for the load of a (batch 4) to commit (wait 1 of 3).",
    "Activity waited 7 s at the cut for the load of a (batch 5) to commit (wait 2 of 3).",
    "Activity stopped waiting at the cut for the load of a (batch 6) to commit after 2 s: the read has no time left to wait.",
  ]);
});

// Fails if a wait polls again when the time left is zero or less. With polls that take no time,
// the last poll leaves 0 ms, and a wait that then sleeps 0 ms and polls again never ends: the
// store refuses its statement past the thousandth. With polls of 0.7 s, the last poll leaves
// -0.7 s, and the clock refuses a sleep of less than 0 ms.
test("a wait ends when the time left before a poll is zero or less", async () => {
  for (const pollMs of [0, 700]) {
    const clock = waitClock();
    const start = clock.now();
    const store = timedStore(clock, [[committed("a", 3), open("a", 4)]], [0, pollMs]);
    const waitEndsAt = start + 7_000;
    const guard = cutGuard(store.read, {
      observedAt,
      depends: { messages: true },
      wait: clock.wait,
      waitEndsAt,
    });
    expect(await guard.before([key("a", "s1")], signal)).toEqual({
      proven: false,
      hosts: [{ host: "a", status: "open_load" }],
      sessions: [],
      waitedMs: 7_000,
    });
    // A poll after 5 s, and the last one after the time left that lets it end by the end.
    expect(store.calls.length).toBe(3);
    expect(clock.now()).toBe(waitEndsAt);
  }
});

// Fails if the wait goes on after its signal aborts when its sleep and its store ignore the
// signal: it would poll until the cut is 30 minutes old and answer a refusal.
test("a wait stops at its signal before each poll, though its sleep and its store ignore it", async () => {
  const clock = waitClock();
  const controller = new AbortController();
  const store = fakeStore([[committed("a", 3), open("a", 4)]]);
  const read: StoreReader = (...args) => {
    // The first poll: the reader is cancelled while it runs.
    if (store.calls.length === 1) controller.abort(new Error("refresh ended"));
    return store.read(...args);
  };
  const guard = cutGuard(read, {
    observedAt,
    depends: { messages: true },
    wait: {
      ...clock.wait,
      sleep: async (ms) => {
        clock.advance(ms);
      },
    },
  });
  await expect(guard.before([key("a", "s1")], controller.signal)).rejects.toThrow("refresh ended");
  expect(store.calls.length).toBe(2);
});

// Fails if NaN or -Infinity reaches a wait: NaN sleeps 0 ms and polls until the signal stops it.
// With committed hosts the plant answers proven where the test wants a refusal.
test("a wait end of NaN or -Infinity is refused at the guard and at a check", async () => {
  for (const end of [Number.NaN, Number.NEGATIVE_INFINITY]) {
    const clock = waitClock();
    const store = fakeStore([[committed("a", 3)]]);
    const atGuard = (() => {
      try {
        cutGuard(store.read, {
          observedAt,
          depends: { messages: true },
          wait: clock.wait,
          waitEndsAt: end,
        });
      } catch (cause) {
        return cause;
      }
    })();
    const guard = cutGuard(store.read, {
      observedAt,
      depends: { messages: true },
      wait: clock.wait,
    });
    const atCheck = await guard.before([key("a", "s1")], signal, { waitEndsAt: end }).then(
      () => undefined,
      (cause: unknown) => cause
    );
    for (const refusal of [atGuard, atCheck]) {
      expect(refusal).toBeInstanceOf(RangeError);
      expect((refusal as RangeError).message).toBe(
        "Use a wait end that is a time, or +Infinity or none for no end."
      );
    }
    expect(store.calls.length).toBe(0);
  }
});

// Fails if +Infinity is refused or read as an end: the load stays open, so a wait with no end polls
// until the cut is 30 minutes old, as one that names none does.
test("a wait end of +Infinity is no end, the same as naming none", async () => {
  const run = async (guardEnd?: number, checkEnd?: number) => {
    const clock = waitClock(observedAt + 29 * 60_000);
    const store = fakeStore([[committed("a", 3), open("a", 4)]]);
    const guard = cutGuard(store.read, {
      observedAt,
      depends: { messages: true },
      wait: clock.wait,
      ...(guardEnd === undefined ? {} : { waitEndsAt: guardEnd }),
    });
    const verdict = await guard.before(
      [key("a", "s1")],
      signal,
      checkEnd === undefined ? undefined : { waitEndsAt: checkEnd }
    );
    return { verdict, calls: store.calls.length, now: clock.now(), lines: clock.lines };
  };
  const none = await run();
  expect(none.verdict).toMatchObject({ proven: false, waitedMs: 60_000 });
  expect(none.now).toBe(observedAt + 30 * 60_000);
  const endless = Number.POSITIVE_INFINITY;
  for (const [guardEnd, checkEnd] of [
    [endless, undefined],
    [undefined, endless],
    [endless, endless],
  ])
    expect(await run(guardEnd, checkEnd)).toEqual(none);
});

// Fails if a check's own end does not end its waits, or lets them pass the guard's end.
test("a check's own end ends its waits before the guard's end, and never after it", async () => {
  const clock = waitClock();
  const store = fakeStore([[committed("a", 3), open("a", 4)]]);
  const guard = cutGuard(store.read, {
    observedAt,
    depends: { messages: true },
    wait: clock.wait,
    waitEndsAt: clock.now() + 67_000,
  });
  const earlier = clock.now() + 12_000;
  expect(await guard.before([key("a", "s1")], signal, { waitEndsAt: earlier })).toMatchObject({
    proven: false,
    waitedMs: 12_000,
  });
  expect(clock.now()).toBe(earlier);
  // A check's end past the guard's end keeps the guard's.
  const late = waitClock();
  const again = fakeStore([[committed("a", 3), open("a", 4)]]);
  const guardEnd = late.now() + 7_000;
  const lateGuard = cutGuard(again.read, {
    observedAt,
    depends: { messages: true },
    wait: late.wait,
    waitEndsAt: guardEnd,
  });
  expect(
    await lateGuard.before([key("a", "s1")], signal, { waitEndsAt: guardEnd + 60_000 })
  ).toMatchObject({ proven: false, waitedMs: 7_000 });
  expect(late.now()).toBe(guardEnd);
});

test("an aborted signal ends the wait", async () => {
  const clock = waitClock();
  const controller = new AbortController();
  const { read } = fakeStore([[committed("a", 3), open("a", 4)]]);
  const guard = cutGuard(read, {
    observedAt,
    depends: { messages: true },
    wait: {
      ...clock.wait,
      sleep: async (ms, sleepSignal) => {
        controller.abort(new Error("refresh ended"));
        await clock.wait.sleep(ms, sleepSignal);
      },
    },
  });
  await expect(guard.before([key("a", "s1")], controller.signal)).rejects.toThrow("refresh ended");
});

test("a host refused for another reason is not waited for", async () => {
  const clock = waitClock();
  const { read, calls } = fakeStore([[committed("a", 3), open("a", 4)]]);
  const guard = cutGuard(read, { observedAt, depends: { messages: true }, wait: clock.wait });
  const verdict = await guard.before([key("a", "s1"), key("never-captured", "s2")], signal);
  expect(verdict).toEqual({
    proven: false,
    hosts: [
      { host: "a", status: "open_load" },
      { host: "never-captured", status: "no_baseline" },
    ],
    sessions: [],
  });
  expect(calls.length).toBe(1);
});

test("the points read waits for an open load at its after-check and gives each point once", async () => {
  const clock = waitClock();
  const store = pointsStore([
    [committed("a", 3)],
    [committed("a", 3), open("a", 4)],
    [committed("a", 3)],
  ]);
  const points = await Array.fromAsync(
    createSources({}, store.read, { openLoadWait: clock.wait }).activity(
      pointsCut([key("a", "s1"), key("a", "s2")]),
      signal
    )
  );
  expect(points.map(({ sessionId }) => sessionId)).toEqual(["s1", "s2"]);
  expect(store.order).toEqual(["hosts", "activity", "hosts", "hosts", "sessions"]);
});

test("the session check reads each table once and a host's loads only at the batches its rows name", () => {
  for (const toolCalls of [false, true])
    for (const sessionsLatest of [false, true]) {
      const sql = cutSessionsSql({ toolCalls, sessionsLatest });
      const reads = [...sql.matchAll(/FROM ([\w.]+)/g)].map(([, relation]) => relation);
      expect(reads).toEqual([
        "transcripts.resets",
        ...(toolCalls ? ["transcripts.tool_calls"] : []),
        ...(sessionsLatest ? ["transcripts.sessions"] : []),
        "transcripts.loads",
      ]);
      expect(sql).toMatch(/FROM transcripts\.loads FINAL\s+WHERE \(host, batch\) IN \(SELECT /);
      expect(sql).not.toContain("host IN {hosts:Array(String)}");
    }
});

storeTest(
  "the session check takes a late commit before the cut as the cut's, and refuses each reset and change of a batch the cut did not commit",
  async () => {
    const at = (offset: number) =>
      `fromUnixTimestamp64Milli(toInt64(${observedAt + offset}), 'UTC')`;
    const row = (...values: (string | number)[]) =>
      `(${values.map((v) => (typeof v === "number" ? String(v) : v === "NULL" || v.startsWith("from") ? v : quote(v))).join(", ")})`;
    // box-1 committed batch 1 early and batch 2 a millisecond before the cut, after any first look;
    // batch 3 commits after the cut and batch 4 not at all. box-2 committed its batch 3 early.
    const relations = {
      "transcripts.loads": inline("host String, batch Int32, loaded_at DateTime64(3, 'UTC')", [
        row("box-1", 1, at(-600_000)),
        row("box-1", 2, at(-1)),
        row("box-1", 3, at(1)),
        row("box-2", 3, at(-600_000)),
      ]),
      "transcripts.resets": inline(
        "host String, batch Int32, session_id String, scope Nullable(String)",
        [
          row("box-1", 1, "early-reset", "NULL"),
          row("box-1", 2, "late-reset", "NULL"),
          row("box-1", 3, "after-reset", "NULL"),
          row("box-1", 3, "usage", "usage"),
          row("box-1", 4, "open-reset", "NULL"),
          row("box-2", 3, "other-host", "NULL"),
        ]
      ),
      "transcripts.tool_calls": inline(
        "host String, session_id String, batch Int32, started_at Nullable(DateTime64(3, 'UTC'))",
        [
          row("box-1", "late-call", 2, at(-10)),
          row("box-1", "after-call", 3, at(-10)),
          row("box-1", "future-call", 3, at(5)),
          row("box-1", "nostart-call", 4, "NULL"),
        ]
      ),
      "transcripts.sessions": inline("host String, session_id String, batch Int32", [
        row("box-1", "late-row", 2),
        row("box-1", "after-row", 3),
        row("box-1", "open-row", 4),
      ]),
    };
    const keys: [string, string][] = [
      ["box-1", "early-reset"],
      ["box-1", "late-reset"],
      ["box-1", "after-reset"],
      ["box-1", "usage"],
      ["box-1", "open-reset"],
      ["box-2", "other-host"],
      ["box-1", "late-call"],
      ["box-1", "after-call"],
      ["box-1", "future-call"],
      ["box-1", "nostart-call"],
      ["box-1", "late-row"],
      ["box-1", "after-row"],
      ["box-1", "open-row"],
    ];
    const refused = (await runOn(
      cutSessionsSql({ toolCalls: true, sessionsLatest: true }),
      relations,
      {
        hosts: keys.map(([host]) => host),
        sessions: keys.map(([, session]) => session),
        observedAt,
      }
    )) as SessionRow[];
    expect(
      refused.map(({ host, sessionId, reason }) => `${host} ${sessionId} ${reason}`).sort()
    ).toEqual([
      "box-1 after-call unproven_call",
      "box-1 after-reset reset",
      "box-1 after-row newer_session_row",
      "box-1 nostart-call unproven_call",
      "box-1 open-reset reset",
      "box-1 open-row newer_session_row",
    ]);
  },
  30_000
);
