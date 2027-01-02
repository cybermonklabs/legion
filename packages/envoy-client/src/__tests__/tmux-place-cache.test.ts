import { describe, expect, test } from "bun:test";
import { consumerDelivery } from "../../test/subscribe-answer";
import { DEFAULT_HEARTBEAT_MS, DEFAULT_TMUX_PLACE_CACHE_MS } from "../envoy-settings";
import type { TmuxPlace, TmuxPlaceReading } from "../tmux-place";
import { createTmuxPlaceCache } from "../tmux-place-cache";
import { createEnvoyClient } from "../transport";

const PLACE: TmuxPlace = {
  socket: "/tmp/tmux-1000/default",
  server_pid: "4242",
  session_name: "legion",
  window_id: "@7",
  window_index: 3,
  window_name: "worker",
  pane_id: "%3",
  pane_index: 1,
  layout: "b2f1,208x52,0,0,5",
  zoomed: false,
};

const MOVED: TmuxPlace = { ...PLACE, window_id: "@9", window_index: 5, window_name: "moved" };

const LIFETIME_MS = DEFAULT_TMUX_PLACE_CACHE_MS;

const ROUTE_ROSTER_MS = 5_000;
const PAGE_POLL_MS = 15_000;
const WORST_CASE_DRAWING_MS = DEFAULT_HEARTBEAT_MS + ROUTE_ROSTER_MS + PAGE_POLL_MS + LIFETIME_MS;
const DRAWING_STALE_AFTER_MS = 3 * 60_000;

function slowReader() {
  const answers: {
    resolve: (reading: TmuxPlaceReading) => void;
    reject: (error: Error) => void;
  }[] = [];
  return {
    answers,
    read: (): Promise<TmuxPlaceReading> => {
      const pending = Promise.withResolvers<TmuxPlaceReading>();
      answers.push(pending);
      return pending.promise;
    },
  };
}

async function settle(): Promise<void> {
  for (let turn = 0; turn < 5; turn++) await Promise.resolve();
}

function fakeClock() {
  let nowMs = 0;
  const timers: { everyMs: number; dueAt: number; run: () => void; stopped: boolean }[] = [];
  return {
    timers,
    now: (): number => nowMs,
    every: (everyMs: number, run: () => void): (() => void) => {
      const timer = { everyMs, dueAt: nowMs + everyMs, run, stopped: false };
      timers.push(timer);
      return () => {
        timer.stopped = true;
      };
    },
    live: () => timers.filter((timer) => !timer.stopped),
    advanceTo: async (toMs: number): Promise<void> => {
      for (;;) {
        const due = timers
          .filter((timer) => !timer.stopped && timer.dueAt < toMs)
          .sort((one, other) => one.dueAt - other.dueAt)[0];
        if (due === undefined) break;
        nowMs = due.dueAt;
        due.dueAt += due.everyMs;
        due.run();
        await settle();
      }
      nowMs = toMs;
    },
  };
}

function stampedReader(clock: { now: () => number }) {
  const startedAt: number[] = [];
  return {
    startedAt,
    read: async (): Promise<TmuxPlaceReading> => {
      const at = clock.now();
      startedAt.push(at);
      return { kind: "place", place: { ...PLACE, window_name: `read-at-${at}` } };
    },
  };
}

function ageOf(place: TmuxPlace | undefined, atMs: number): number | undefined {
  if (place === undefined) return undefined;
  return atMs - Number(place.window_name.replace("read-at-", ""));
}

describe("createTmuxPlaceCache", () => {
  test("answers at once and starts the reading the next ask is answered from", async () => {
    const reader = slowReader();
    let clock = 1_000;
    const cache = createTmuxPlaceCache({
      read: reader.read,
      lifetimeMs: () => LIFETIME_MS,
      now: () => clock,
    });

    expect(cache.place()).toBeUndefined();
    expect(reader.answers).toHaveLength(1);
    reader.answers[0]?.resolve({ kind: "place", place: PLACE });
    await settle();

    expect(cache.place()).toEqual(PLACE);
    clock += LIFETIME_MS - 1;
    expect(cache.place()).toEqual(PLACE);
    expect(reader.answers).toHaveLength(1);
    clock += 1;
    expect(cache.place()).toEqual(PLACE);
    expect(reader.answers).toHaveLength(2);
    reader.answers[1]?.resolve({ kind: "place", place: MOVED });
    await settle();

    expect(cache.place()).toEqual(MOVED);
  });

  test("one reading serves every ask that arrives while it is away", async () => {
    const reader = slowReader();
    const cache = createTmuxPlaceCache({
      read: reader.read,
      lifetimeMs: () => LIFETIME_MS,
      now: () => 1_000,
    });

    cache.place();
    cache.place();

    expect(reader.answers).toHaveLength(1);
  });

  test("a refused reading clears the place it held", async () => {
    const reader = slowReader();
    let clock = 1_000;
    const cache = createTmuxPlaceCache({
      read: reader.read,
      lifetimeMs: () => LIFETIME_MS,
      now: () => clock,
    });
    cache.place();
    reader.answers[0]?.resolve({ kind: "place", place: PLACE });
    await settle();

    clock += LIFETIME_MS;
    cache.place();
    reader.answers[1]?.resolve({ kind: "refused" });
    await settle();

    expect(cache.place()).toBeUndefined();
  });

  test("a timed-out reading keeps the place it held, and costs one call per lifetime", async () => {
    const reader = slowReader();
    let clock = 1_000;
    const cache = createTmuxPlaceCache({
      read: reader.read,
      lifetimeMs: () => LIFETIME_MS,
      now: () => clock,
    });
    cache.place();
    reader.answers[0]?.resolve({ kind: "place", place: PLACE });
    await settle();

    clock += LIFETIME_MS;
    cache.place();
    reader.answers[1]?.resolve({ kind: "timedOut" });
    await settle();

    expect(cache.place()).toEqual(PLACE);
    expect(reader.answers).toHaveLength(2);
  });

  test("a reading that throws reaches the failure hook alone", async () => {
    const reader = slowReader();
    let clock = 1_000;
    const failures: unknown[] = [];
    const cache = createTmuxPlaceCache({
      read: reader.read,
      lifetimeMs: () => LIFETIME_MS,
      now: () => clock,
      onFailure: (error) => failures.push(error),
    });
    cache.place();
    reader.answers[0]?.resolve({ kind: "place", place: PLACE });
    await settle();

    clock += LIFETIME_MS;
    cache.place();
    reader.answers[1]?.reject(new Error("the tmux reader broke"));
    await settle();

    expect(cache.place()).toEqual(PLACE);
    expect(failures.map((error) => (error as Error).message)).toEqual(["the tmux reader broke"]);
    expect(reader.answers).toHaveLength(2);
  });

  test("a slow reading delays no registration and writes nothing once the session has gone", async () => {
    const reader = slowReader();
    let clock = 1_000;
    const cache = createTmuxPlaceCache({
      read: reader.read,
      lifetimeMs: () => LIFETIME_MS,
      now: () => clock,
    });
    const wire: string[] = [];
    const bodies: Record<string, unknown>[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (input, init) => {
        const url = new URL(input.toString());
        wire.push(`${init?.method ?? "GET"} ${url.pathname}`);
        if (url.pathname !== "/v1/interests/subscribe") return Response.json({});
        const body = JSON.parse(init?.body?.toString() ?? "{}") as Record<string, unknown>;
        bodies.push(body);
        return Response.json({
          session_id: body["session_id"],
          machine_id: "host-a",
          dir: body["dir"],
          topics: body["topics"],
          delivery: consumerDelivery(body["session_id"] as string),
        });
      },
    });
    const register = async (): Promise<void> => {
      const place = cache.place();
      await client.subscribe({
        sessionID: "ses_slow",
        directory: "/work",
        topics: ["notifications.agent.ses_slow"],
        port: 0,
        title: "Envoy QA",
        driving: false,
        delivery: { consumer: true, epoch: "epoch-1" },
        plugin: { name: "@sjawhar/pi-envoy", version: "11.0.0" },
        transcriptSources: { kind: "none" },
        ...(place === undefined ? {} : { place }),
      });
    };
    const first = register();
    expect(reader.answers).toHaveLength(1);
    expect(wire).toEqual(["POST /v1/interests/subscribe"]);
    expect(bodies[0]?.["tmux_place"]).toBeUndefined();
    await first;

    reader.answers[0]?.resolve({ kind: "place", place: PLACE });
    await settle();
    await register();
    expect(bodies.at(-1)?.["tmux_place"]).toEqual(PLACE);

    clock += LIFETIME_MS;
    const last = register();
    expect(reader.answers).toHaveLength(2);
    expect(bodies.at(-1)?.["tmux_place"]).toEqual(PLACE);

    cache.shutDown();
    await client.unregisterSession({ sessionID: "ses_slow" });
    reader.answers[1]?.resolve({ kind: "place", place: MOVED });
    await settle();
    await last;

    expect(cache.place()).toEqual(PLACE);
    expect(reader.answers).toHaveLength(2);
    expect(wire).toEqual([
      "POST /v1/interests/subscribe",
      "POST /v1/interests/subscribe",
      "POST /v1/interests/subscribe",
      "DELETE /v1/sessions/ses_slow",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("refreshes itself between heartbeats, so a drawing stays inside the stale bound", async () => {
    const clock = fakeClock();
    const reader = stampedReader(clock);
    const cache = createTmuxPlaceCache({
      read: reader.read,
      lifetimeMs: () => LIFETIME_MS,
      now: clock.now,
      every: clock.every,
    });

    const asks = [0, DEFAULT_HEARTBEAT_MS, 2 * DEFAULT_HEARTBEAT_MS, 3 * DEFAULT_HEARTBEAT_MS];
    const carriedAgesMs: (number | undefined)[] = [];
    for (const at of asks) {
      await clock.advanceTo(at);
      carriedAgesMs.push(ageOf(cache.place(), at));
      await settle();
    }

    const oldestCarriedMs = Math.max(...carriedAgesMs.map((age) => age ?? 0));
    const worstCaseMs = DEFAULT_HEARTBEAT_MS + ROUTE_ROSTER_MS + PAGE_POLL_MS + oldestCarriedMs;
    expect({ carriedAgesMs, worstCaseMs }).toEqual({
      carriedAgesMs: [undefined, LIFETIME_MS, LIFETIME_MS, LIFETIME_MS],
      worstCaseMs: WORST_CASE_DRAWING_MS,
    });
    expect(WORST_CASE_DRAWING_MS).toBeLessThan(DRAWING_STALE_AFTER_MS);

    expect(clock.timers).toHaveLength(1);
    expect(clock.timers[0]?.everyMs).toBe(LIFETIME_MS);
    expect(cache.place()).toEqual({ ...PLACE, window_name: `read-at-${3 * DEFAULT_HEARTBEAT_MS}` });

    const readingsAtShutdown = reader.startedAt.length;
    cache.shutDown();
    expect(clock.live()).toEqual([]);
    await clock.advanceTo(3 * DEFAULT_HEARTBEAT_MS + 10 * LIFETIME_MS);

    expect(reader.startedAt).toHaveLength(readingsAtShutdown);
    expect(ageOf(cache.place(), clock.now())).toBeGreaterThan(DRAWING_STALE_AFTER_MS);
  });
});
