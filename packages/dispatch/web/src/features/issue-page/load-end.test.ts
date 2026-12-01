import { expect, test } from "bun:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { watchLoadEnd } from "./load-end";

const START = "block-editor-start";

function onLoad(run: (fixture: ReturnType<typeof pendingLoad>) => Promise<void>, longTasks = true) {
  return onFakeClock(async () => {
    const fixture = pendingLoad(longTasks);
    try {
      await run(fixture);
    } finally {
      fixture.load.destroy();
      fixture.client.clear();
    }
  });
}

function pendingLoad(longTasks: boolean) {
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: Infinity, retry: false } },
  });
  // How many times the wait has read whether a query fetches (`QueryClient.isFetching`).
  let reads = 0;
  const isFetching = client.isFetching.bind(client);
  client.isFetching = (...args: Parameters<QueryClient["isFetching"]>) => {
    reads += 1;
    return isFetching(...args);
  };
  let drawn = false;
  let fontStatus: FontFaceSetLoadStatus = "loading";
  const listeners = new Set<() => void>();
  const observers = new Map<string, (end: number) => void>();
  const starts: string[] = [];
  const marks: string[] = [];
  const at = Date.now();
  // How far the page's clock reads behind the timers' (`clockBehind`).
  let behind = 0;
  const now = () => Date.now() - at - behind;
  const changed = () => {
    for (const listener of listeners) listener();
  };
  const load = watchLoadEnd({
    queryClient: client,
    ready: () => drawn && fontStatus === "loaded",
    subscribeReady(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    now,
    observe(type: "longtask" | "resource", report: (end: number) => void) {
      if (type === "longtask" && !longTasks) return;
      observers.set(type, report);
      return () => observers.delete(type);
    },
    mark: (name: string) => marks.push(name),
    start: () => starts.push("started"),
  });
  return {
    load,
    client,
    starts,
    marks,
    observers,
    rowsDrawn() {
      drawn = true;
      changed();
    },
    fontsLoaded() {
      fontStatus = "loaded";
      changed();
    },
    clockBehind(ms: number) {
      behind = ms;
    },
    entry(type: "longtask" | "resource", end = now()) {
      observers.get(type)?.(end);
    },
    fetch() {
      const deferred = Promise.withResolvers<number>();
      const fetch = client.fetchQuery({ queryKey: ["one"], queryFn: () => deferred.promise });
      return async () => {
        deferred.resolve(1);
        await fetch;
      };
    },
    reads: () => reads,
    /** `count` observers of one query, each subscribed, as a view's rows hold them; answers how
     *  to drop them all, in one task, as the rows going off the page drop them. */
    rowObservers(count: number) {
      const drops = Array.from({ length: count }, () =>
        new QueryObserver(client, { enabled: false, queryKey: ["row"] }).subscribe(() => {})
      );
      return () => {
        for (const drop of drops) drop();
      };
    },
    /** Writes `count` queries' answers in one task, each one a query the cache adds and then
     *  updates (`setQueryData`), as a read's answer fans out into the queries of its records. */
    writeAnswers(count: number) {
      for (let at = 0; at < count; at += 1) client.setQueryData(["answer", at], at);
    },
  };
}

function neverStarted(load: ReturnType<typeof pendingLoad>) {
  expect(load.starts).toEqual([]);
  expect(load.marks).toEqual([]);
}
function startedOnce(load: ReturnType<typeof pendingLoad>) {
  expect(load.starts).toEqual(["started"]);
  expect(load.marks).toEqual([START]);
}

test("the last query cannot start the quiet second before the last rows and fonts", () =>
  onLoad(async (f) => {
    const answer = f.fetch();
    await answer();
    await tick(2_000);
    neverStarted(f);
    f.rowsDrawn();
    await tick(2_000);
    neverStarted(f);
    f.fontsLoaded();
    await tick(1_497);
    neverStarted(f);
    await tick(10);
    startedOnce(f);
  }));

test("with fonts and queries ready, the last slice starts the quiet second", () =>
  onLoad(async (f) => {
    f.fontsLoaded();
    await tick(2_000);
    neverStarted(f);
    f.rowsDrawn();
    await tick(1_500);
    startedOnce(f);
  }));

test("with queries and rows ready, the fonts start the quiet second", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    await tick(2_000);
    neverStarted(f);
    f.fontsLoaded();
    await tick(1_500);
    startedOnce(f);
  }));

test("a long task or resource ending restarts the quiet second from its end", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    await tick(900);
    f.entry("longtask");
    await tick(900);
    neverStarted(f);
    f.entry("resource");
    await tick(1_497);
    neverStarted(f);
    await tick(10);
    startedOnce(f);
  }));

test("a new query stops the quiet second until its answer", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    await tick(900);
    const answer = f.fetch();
    await settle();
    await tick(2_000);
    neverStarted(f);
    await answer();
    await tick(1_497);
    neverStarted(f);
    await tick(10);
    startedOnce(f);
  }));

test("the mark is set only after the additional 500 ms", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    await tick(1_000);
    neverStarted(f);
    await tick(495);
    neverStarted(f);
    await tick(10);
    startedOnce(f);
  }));

test("an early Enter or click starts the work before the query or fonts", () =>
  onLoad(async (f) => {
    const answer = f.fetch();
    f.load.startNow();
    startedOnce(f);
    f.rowsDrawn();
    f.fontsLoaded();
    await answer();
    await tick(2_000);
    startedOnce(f);
  }));

test("without longtask observation, resources and queries still hold the quiet second", () =>
  onLoad(async (f) => {
    expect(f.observers.has("longtask")).toBe(false);
    f.rowsDrawn();
    f.fontsLoaded();
    await tick(900);
    f.entry("resource");
    await tick(1_497);
    neverStarted(f);
    await tick(10);
    startedOnce(f);
  }, false));

test("once the work starts, neither another act nor a later load end starts it again", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    await tick(1_500);
    startedOnce(f);
    f.entry("longtask");
    f.load.startNow();
    await tick(2_000);
    startedOnce(f);
  }));

// A browser's timer can run a fraction of a millisecond before `performance.now()` reads its due
// time; the wait then goes on to the end it counts, rather than stopping for good.
test("a timer that runs before the page's clock reads the end waits on and still starts", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    f.clockBehind(1);
    await tick(1_500);
    await tick(10);
    startedOnce(f);
  }));

// The cache tells its listeners of each change of a query, and many come in one task: a read's
// answer fans out into the queries of its records. The wait reads whether a query fetches once
// for that task, not once for each change.
test("many changes of the queries in one task have the queries read once, not once each", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    const answer = f.fetch();
    await settle();
    const before = f.reads();
    f.writeAnswers(200);
    await settle();
    expect(f.reads() - before).toBe(1);
    await answer();
    await tick(1_497);
    neverStarted(f);
    await tick(10);
    startedOnce(f);
  }));

// A view's rows going off the page drop thousands of the queries' observers in one task (1,942 in
// the leave of a press on Spec at 390 px), and the cache tells its listeners of each one
// (`observerRemoved`). No observer added or dropped changes whether a query fetches, so none runs
// the wait's check; a fetch that starts or ends still runs it.
test("the observers rows add and drop run no check, and a fetch that starts or ends still does", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    const dropAll = f.rowObservers(1_942);
    await settle();
    const before = f.reads();
    dropAll();
    await settle();
    expect(f.reads() - before).toBe(0);
    const answer = f.fetch();
    await settle();
    expect(f.reads() - before).toBe(1);
    await answer();
    await settle();
    expect(f.reads() - before).toBe(2);
  }));

// The quiet second starts at the last answer, read in the task that brings it, however many
// changes the cache tells of in that task: the work starts 1.5 s after that answer to the
// millisecond, as it did while each change was read as it came.
test("the quiet second starts at the last answer to the millisecond, with rows' changes in its task", () =>
  onLoad(async (f) => {
    f.rowsDrawn();
    f.fontsLoaded();
    const answer = f.fetch();
    const dropAll = f.rowObservers(200);
    await settle();
    await tick(900);
    await answer();
    dropAll();
    await tick(1_498);
    neverStarted(f);
    await tick(0);
    startedOnce(f);
  }));
