import { expect, test } from "bun:test";

import {
  attributeActGets,
  installScheduledReadTracker,
  type RecordedActGet,
} from "../act-read-attribution";

const STEPS = "/api/v1/issues/CORE-1/steps";
const DELAYS = [2_000, 5_000, 15_000, 45_000, 120_000, 300_000] as const;

/** Like the timing instrument's isolated page: native callbacks and microtask boundaries are
 *  delivered by the test, never by sleeping or changing the browser proof's clock. */
function isolatedPage(initialGets: readonly string[] = [STEPS]) {
  let now = 0;
  let nextHandle = 1;
  let recording = false;
  const requests: RecordedActGet[] = [];
  const callbacks = new Map<number, () => void>();
  const microtasks: (() => void)[] = [];
  const scope = {
    location: { href: "https://dispatch.example/issues/CORE-1" },
    performance: { now: () => now },
    queueMicrotask: (callback: () => void) => microtasks.push(callback),
    setTimeout: (callback: () => void) => {
      const handle = nextHandle++;
      callbacks.set(handle, callback);
      return handle;
    },
    clearTimeout: (handle: number) => callbacks.delete(handle),
    fetch: (input: RequestInfo | URL, init?: RequestInit) => {
      const address =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const url = new URL(address, "https://dispatch.example");
      // Give each synchronous call its own Resource Timing start inside its call interval.
      now += 0.25;
      if (recording && method === "GET")
        requests.push({ path: `${url.pathname}${url.search}`, startTime: now });
      now += 0.25;
      return Promise.resolve(new Response("{}"));
    },
  } as unknown as Window & typeof globalThis;
  installScheduledReadTracker(scope);
  const instrument = scope.__dispatchScheduledReads;
  if (instrument === undefined) throw new Error("The read tracker was not installed");
  const endTurn = () => {
    for (const callback of microtasks.splice(0)) callback();
  };
  const read = () => {
    void scope.fetch(STEPS);
  };
  if (initialGets.includes(STEPS)) read();
  return {
    scope,
    requests,
    read,
    endTurn,
    schedule: (delays: readonly number[] = DELAYS) =>
      delays.map((delay) => scope.setTimeout(read, delay)),
    begin: (at = 1_000) => {
      now = at;
      instrument.markActStart();
      recording = true;
    },
    fire: (handle: number, at = 2_000) => {
      const callback = callbacks.get(handle);
      if (callback === undefined) throw new Error(`Timer ${handle} is not pending`);
      callbacks.delete(handle);
      now = at;
      callback();
      endTurn();
    },
    snapshot: instrument.read,
    result: (options: { readonly allowActOpenedCatchUpGroup?: boolean } = {}) =>
      attributeActGets(requests, initialGets, instrument.read(), STEPS, options),
  };
}

test("a complete pre-act catch-up callback group proves an independent steps read", () => {
  const page = isolatedPage();
  const handles = page.schedule();
  const deadline = page.scope.setTimeout(() => {}, 30_000);
  page.endTurn();
  page.begin();
  // Clearing a request deadline is unrelated to the intact catch-up producer.
  page.scope.clearTimeout(deadline);
  page.fire(handles[0]);
  const result = page.result();
  expect(result.actCaused).toEqual([]);
  expect(result.unknown).toEqual([]);
  expect(result.independentlyScheduled).toMatchObject([
    { path: STEPS, producer: "history-catch-up" },
  ]);
});

test("Details permits an established pre-act catch-up group when steps were already read", () => {
  const page = isolatedPage([STEPS]);
  const handles = page.schedule();
  page.endTurn();
  page.begin();
  expect(page.snapshot().establishedGroupIds).toEqual([1]);
  page.fire(handles[0]);
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.actCaused).toEqual([]);
  expect(result.independentlyScheduled).toMatchObject([
    { path: STEPS, producer: "history-catch-up", groupId: 1 },
  ]);
  expect(result.actCausedRestarts).toEqual([]);
  expect(result.unknown).toEqual([]);
});

test("an unrelated old timer on the same previously read URL remains unknown", () => {
  const page = isolatedPage();
  const handle = page.scope.setTimeout(page.read, 2_000);
  page.endTurn();
  page.begin();
  page.fire(handle);
  const result = page.result();
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.unknown).toMatchObject([{ path: STEPS }]);
});

test("the six delays with different callbacks do not identify the catch-up producer", () => {
  const page = isolatedPage();
  const handles = DELAYS.map((delay) => page.scope.setTimeout(() => page.read(), delay));
  page.endTurn();
  page.begin();
  page.fire(handles[0]);
  expect(page.snapshot().establishedGroupIds).toEqual([]);
  expect(page.result().unknown).toHaveLength(1);
});

test("a callback group split across scheduling turns is not established", () => {
  const page = isolatedPage();
  const first = page.scope.setTimeout(page.read, DELAYS[0]);
  page.endTurn();
  page.schedule(DELAYS.slice(1));
  page.endTurn();
  page.begin();
  page.fire(first);
  expect(page.snapshot().groups).toHaveLength(2);
  expect(page.snapshot().establishedGroupIds).toEqual([]);
  expect(page.result().unknown).toHaveLength(1);
});

test.each([
  ["missing timer", DELAYS.slice(0, -1)],
  ["extra timer", [...DELAYS, 400_000]],
  ["wrong delay", [2_000, 5_001, ...DELAYS.slice(2)]],
] as const)("a group with a %s is not the exact catch-up producer", (_name, delays) => {
  const page = isolatedPage();
  const handles = page.schedule(delays);
  page.endTurn();
  page.begin();
  page.fire(handles[0]);
  expect(page.snapshot().establishedGroupIds).toEqual([]);
  expect(page.result().unknown).toHaveLength(1);
});

test("a group cleared before Reply is not established", () => {
  const page = isolatedPage();
  const handles = page.schedule();
  page.endTurn();
  page.scope.clearTimeout(handles[1]);
  page.begin();
  page.fire(handles[0]);
  expect(page.snapshot().establishedGroupIds).toEqual([]);
  expect(page.result().unknown).toHaveLength(1);
});

test("a group cleared after Reply but before its fetch is unknown", () => {
  const page = isolatedPage();
  const handles = page.schedule();
  page.endTurn();
  page.begin();
  page.scope.clearTimeout(handles[1]);
  page.fire(handles[0]);
  expect(page.snapshot().establishedGroupIds).toHaveLength(1);
  expect(page.result().independentlyScheduled).toEqual([]);
  expect(page.result().unknown).toHaveLength(1);
});

test("closing the group after its fetch does not erase already-recorded independence", () => {
  const page = isolatedPage();
  const handles = page.schedule();
  page.endTurn();
  page.begin();
  page.fire(handles[0]);
  // A phone Reply may close Details and clear the remaining catch-up timers afterwards.
  page.scope.clearTimeout(handles[1]);
  expect(page.result().independentlyScheduled).toHaveLength(1);
  expect(page.result().unknown).toEqual([]);
});

test("a post-act restart of the same endpoint fails despite an established old group", () => {
  const page = isolatedPage();
  page.schedule();
  page.endTurn();
  page.begin();
  const restarted = page.schedule();
  page.endTurn();
  page.fire(restarted[0], 3_000);
  const result = page.result();
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.actCaused).toMatchObject([{ path: STEPS }]);
  expect(result.actCausedRestarts).toHaveLength(1);
  expect(result.unknown).toEqual([]);
});

test("a coalesced post-act restart fails even before it sends a new GET", () => {
  const page = isolatedPage();
  page.schedule();
  page.endTurn();
  page.begin();
  page.schedule();
  page.endTurn();
  const result = page.result();
  expect(result.actCaused).toEqual([]);
  expect(result.actCausedRestarts).toHaveLength(1);
});

test("a direct same-endpoint read is retained beside an independent timer read", () => {
  const page = isolatedPage();
  const handles = page.schedule();
  page.endTurn();
  page.begin();
  page.fire(handles[0]);
  page.read();
  const result = page.result();
  expect(result.independentlyScheduled).toHaveLength(1);
  expect(result.actCaused).toMatchObject([{ path: STEPS, timerId: null }]);
  expect(result.unknown).toEqual([]);
  expect(page.snapshot().fetches.filter((entry) => entry.duringAct)).toHaveLength(2);
});

test("a network GET without a matching fetch producer remains unknown", () => {
  const page = isolatedPage();
  page.schedule();
  page.endTurn();
  page.begin();
  // An XHR or any other untracked transport has no matching synchronous producer record.
  expect(
    attributeActGets([{ path: STEPS, startTime: 2_000 }], [STEPS], page.snapshot(), STEPS).unknown
  ).toHaveLength(1);
});

test("an established callback cannot excuse a different endpoint", () => {
  const page = isolatedPage();
  const other = "/api/v1/issues/CORE-1/handoffs/bodies?ids=one";
  const readOther = () => {
    void page.scope.fetch(other);
  };
  const handles = DELAYS.map((delay) => page.scope.setTimeout(readOther, delay));
  page.endTurn();
  page.begin();
  page.fire(handles[0]);
  const result = attributeActGets(page.requests, [STEPS, other], page.snapshot(), STEPS);
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.unknown).toMatchObject([{ path: other }]);
});

test("a group still being scheduled at the act boundary is not established", () => {
  const page = isolatedPage();
  const handles = page.schedule();
  page.begin();
  page.endTurn();
  page.fire(handles[0]);
  expect(page.snapshot().establishedGroupIds).toEqual([]);
  expect(page.result().unknown).toHaveLength(1);
});

test("Details keeps its initial steps read act-caused and attributes its mounted catch-up group", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const handles = page.schedule();
  page.endTurn();
  page.fire(handles[0], 3_000);
  page.fire(handles[1], 6_000);
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.actCaused).toMatchObject([{ path: STEPS, timerId: null }]);
  expect(result.independentlyScheduled).toMatchObject([
    { path: STEPS, producer: "history-catch-up", groupId: 1 },
    { path: STEPS, producer: "history-catch-up", groupId: 1 },
  ]);
  expect(result.actCausedRestarts).toEqual([]);
  expect(result.unknown).toEqual([]);
});

test("Details rejects a second catch-up group restart even when its first group was permitted", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const first = page.schedule();
  page.endTurn();
  page.fire(first[0], 3_000);
  const restarted = page.schedule();
  page.endTurn();
  page.fire(restarted[0], 5_000);
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.independentlyScheduled).toHaveLength(1);
  expect(result.actCausedRestarts).toMatchObject([{ id: 2 }]);
  expect(result.unknown).toMatchObject([{ path: STEPS }]);
});

test("Details rejects a coalesced second group before it sends a steps read", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  page.schedule();
  page.endTurn();
  page.schedule();
  page.endTurn();
  expect(page.result({ allowActOpenedCatchUpGroup: true }).actCausedRestarts).toHaveLength(1);
});

test("Details rejects an extra non-timer steps read beside its verified catch-up", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const handles = page.schedule();
  page.endTurn();
  page.fire(handles[0], 3_000);
  page.read();
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.actCaused).toHaveLength(1);
  expect(result.independentlyScheduled).toHaveLength(1);
  expect(result.unknown).toMatchObject([
    { path: STEPS, reason: "an extra steps read has no catch-up timer provenance" },
  ]);
});

test.each([
  ["missing timer", DELAYS.slice(0, -1)],
  ["extra timer", [...DELAYS, 400_000]],
  ["wrong delay", [2_000, 5_001, ...DELAYS.slice(2)]],
] as const)("Details rejects a mounted catch-up group with a %s", (_name, delays) => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const handles = page.schedule(delays);
  page.endTurn();
  page.fire(handles[0], 3_000);
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.actCaused).toHaveLength(1);
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.unknown).toMatchObject([{ path: STEPS }]);
});

test("Details requires its initial act-caused steps read before allowing a timer read", () => {
  const page = isolatedPage([]);
  page.begin();
  const handles = page.schedule();
  page.endTurn();
  page.fire(handles[0], 3_000);
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.actCaused).toEqual([]);
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.unknown).toHaveLength(1);
});

test("Details rejects a mounted catch-up group cleared before its fetch", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const handles = page.schedule();
  page.endTurn();
  page.scope.clearTimeout(handles[1]);
  page.fire(handles[0], 3_000);
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.unknown).toHaveLength(1);
});

test("Reply's default mode still rejects a group first mounted after the act", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const handles = page.schedule();
  page.endTurn();
  page.fire(handles[0], 3_000);
  const result = page.result();
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.actCausedRestarts).toHaveLength(1);
  expect(result.actCaused).toHaveLength(2);
});

test("Details accepts one complete mounted group before its first timer fires", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  page.schedule();
  page.endTurn();
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.actCaused).toHaveLength(1);
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.actCausedRestarts).toEqual([]);
  expect(result.unknown).toEqual([]);
});

test("Details rejects a partial mounted catch-up group even before any timer fires", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  page.schedule(DELAYS.slice(0, -1));
  page.endTurn();
  const result = page.result({ allowActOpenedCatchUpGroup: true });
  expect(result.actCaused).toHaveLength(1);
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.unknown).toEqual([
    { path: STEPS, reason: "Details registered no complete act-opened history catch-up group" },
  ]);
});

test("Details classifies its pending timer occurrence without borrowing the initial answer", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const initial = page.requests[0];
  if (initial === undefined) throw new Error("The initial steps GET was not recorded");
  const handles = page.schedule();
  page.endTurn();
  page.fire(handles[0], 3_000);
  const result = attributeActGets([initial], [], page.snapshot(), STEPS, {
    allowActOpenedCatchUpGroup: true,
  });
  expect(result.actCaused).toMatchObject([{ path: STEPS, timerId: null }]);
  expect(result.independentlyScheduled).toMatchObject([
    { path: STEPS, timerId: 1, producer: "history-catch-up", groupId: 1 },
  ]);
  expect(result.matchedGets).toMatchObject([{ recorded: initial, fetch: { timerId: null } }]);
  expect(result.unmatched).toMatchObject([{ at: 3_000, path: STEPS, timerId: 1 }]);
  expect(result.unknown).toEqual([]);
});

test("a pending caused occurrence keeps its classification without a recorded answer", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const result = attributeActGets([], [], page.snapshot(), STEPS);
  expect(result.actCaused).toMatchObject([{ path: STEPS, timerId: null }]);
  expect(result.independentlyScheduled).toEqual([]);
  expect(result.matchedGets).toEqual([]);
  expect(result.unmatched).toEqual(result.actCaused);
  expect(result.unknown).toEqual([]);
});

test("reversed completion delivery joins the actual synchronous fetch occurrences", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const handles = page.schedule();
  page.endTurn();
  page.fire(handles[0], 3_000);
  const result = attributeActGets([...page.requests].reverse(), [], page.snapshot(), STEPS, {
    allowActOpenedCatchUpGroup: true,
  });
  expect(result.matchedGets.map(({ fetch }) => fetch.timerId)).toEqual([1, null]);
  expect(result.unmatched).toEqual([]);
  expect(result.unknown).toEqual([]);
});

test("a shared clock boundary is ambiguous rather than a guessed same-URL occurrence", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  page.read();
  const snapshot = page.snapshot();
  const first = snapshot.fetches[0];
  if (first === undefined || first.returnedAt === null)
    throw new Error("The first synchronous fetch call did not return");
  const result = attributeActGets(
    [{ path: STEPS, startTime: first.returnedAt }],
    [],
    snapshot,
    STEPS
  );
  expect(result.matchedGets).toEqual([]);
  expect(result.unmatched).toHaveLength(2);
  expect(result.unknown).toEqual([
    { path: STEPS, reason: "ambiguous window.fetch call intervals for this network GET" },
  ]);
});

test("duplicate native entries cannot both claim one fetch occurrence", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const first = page.requests[0];
  if (first === undefined) throw new Error("The steps GET was not recorded");
  const result = attributeActGets([first, { ...first }], [], page.snapshot(), STEPS);
  expect(result.matchedGets).toEqual([]);
  expect(result.unmatched).toHaveLength(1);
  expect(result.unknown).toEqual([
    {
      path: STEPS,
      reason: "multiple recorded network GETs match one window.fetch occurrence",
    },
    {
      path: STEPS,
      reason: "multiple recorded network GETs match one window.fetch occurrence",
    },
  ]);
});

test("a same-URL native start outside the call interval cannot claim a nearby fetch", () => {
  const page = isolatedPage([]);
  page.begin();
  page.read();
  const snapshot = page.snapshot();
  const fetch = snapshot.fetches[0];
  if (fetch === undefined || fetch.returnedAt === null)
    throw new Error("The synchronous fetch call did not return");
  const result = attributeActGets(
    [{ path: STEPS, startTime: fetch.returnedAt + 1 }],
    [],
    snapshot,
    STEPS
  );
  expect(result.actCaused).toEqual([fetch]);
  expect(result.matchedGets).toEqual([]);
  expect(result.unmatched).toEqual([fetch]);
  expect(result.unknown).toEqual([
    { path: STEPS, reason: "no matching window.fetch call interval during the act window" },
  ]);
});
