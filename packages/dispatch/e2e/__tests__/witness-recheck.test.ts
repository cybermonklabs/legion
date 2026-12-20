import { afterEach, expect, spyOn, test } from "bun:test";
import * as timers from "node:timers/promises";
import type { Y } from "@legion/proof-editor/sync-wire";

import type { DispatchProcess } from "../harness-processes";
import type { DocWire, WireClose } from "../witness/doc-wire";
import { awaitRecheck } from "../witness/recheck";
import type { RoomProbe } from "../witness/room-probe";
import { recheckEachProcess, type Settling, settle } from "../witness/settle";
import type { StoredState } from "../witness/shadow";
import * as shadow from "../witness/shadow";
import * as surfaces from "../witness/surfaces";

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

/** A clock advanced by each store read makes a stale quiet window fail deterministically,
 *  without a duration assertion that a loaded runner can accidentally satisfy. The run reads
 *  `processes`, and `otherSource` lays the harness over another source commit, so that each of
 *  them serves another build than the harness's. */
function rig({
  otherSource = false,
  processes = [],
}: {
  otherSource?: boolean;
  processes?: DispatchProcess[];
} = {}) {
  let now = 100_000;
  let reads = 0;
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const read = spyOn(shadow, "readStored").mockImplementation(async () => {
    reads++;
    now += 500;
    return { doc: { destroy: () => undefined }, head: 1, state: "unchanged" } as StoredState & {
      doc: Y.Doc;
    };
  });
  const text = spyOn(surfaces, "readText").mockResolvedValue({
    markdown: "unchanged",
    status: 200,
  });
  restores.push(
    () => clock.mockRestore(),
    () => read.mockRestore(),
    () => text.mockRestore()
  );
  const driving = {
    artifactId: "document",
    deadline: now + 90_000,
    pages: new Map(),
    probes: new Map(),
    processes,
    record: {
      commits: { harness: otherSource ? "harness" : "source", processes: {}, source: "source" },
      order: { events: [] },
    },
    retiredProbes: new Set(),
  } as unknown as Settling;
  return { driving, reads: () => reads };
}

/** A writer's wire on connection `writer#1`, admitted writable, that has sent no frame; `extra`
 *  replaces any of its logs. */
function quietWire(extra: Partial<Pick<DocWire, "closes" | "navigations">> = {}): DocWire {
  return {
    admissions: [{ connection: "writer#1", scope: "read-write" }],
    closes: [],
    current: () => "writer#1",
    frames: [],
    navigations: [],
    ...extra,
  } as unknown as DocWire;
}

// Each read of the store moves the rig's clock 500 ms, so a settle with nothing moving and no
// change ends on its second read, where the fingerprint repeats. Each of the settle's terms below
// must hold it past that.
test("a writer's close holds the settle a whole quiet window past the close", async () => {
  const row = rig();
  const close = { at: Date.now() + 1_000, by: "page", code: 1000, connection: "writer#1" };
  const wire = quietWire({ closes: [{ ...close, page: "A", unsent: 0 } as WireClose] });
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  await settle(row.driving, "the row");
  expect(row.reads()).toBeGreaterThanOrEqual(5);
});

test("a writer's navigation holds the settle a whole quiet window past it", async () => {
  const row = rig();
  const navigation = { at: Date.now() + 1_000, by: "page", url: "http://dispatch/WIT-1" };
  const wire = quietWire({ navigations: [navigation] as unknown as DocWire["navigations"] });
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  await settle(row.driving, "the row");
  expect(row.reads()).toBeGreaterThanOrEqual(5);
});

test("a room observer's close holds the settle a whole quiet window past it", async () => {
  const row = rig();
  const probe = {
    closes: [{ at: Date.now() + 1_000 }],
    frames: [],
    state: () => new Uint8Array(),
  } as unknown as RoomProbe;
  row.driving.probes.set("a", probe);
  await settle(row.driving, "the row");
  expect(row.reads()).toBeGreaterThanOrEqual(5);
});

test("a writer's admission that changes between reads keeps the settle from ending", async () => {
  const row = rig();
  row.driving.pages.set("A", { wire: quietWire() } as surfaces.DocumentPage);
  let reads = 0;
  // The first four reads each find another admission; from the fifth on it holds.
  const admission = spyOn(surfaces, "admissionOf").mockImplementation(() => {
    reads++;
    return { connection: reads <= 4 ? `writer#${reads}` : "writer#5", synced: true };
  });
  restores.push(() => admission.mockRestore());
  await settle(row.driving, "the row");
  expect(row.reads()).toBeGreaterThanOrEqual(6);
});

/** Serves each process's re-check counts: its n-th read answers the n-th `[passes, closed]` of
 *  `served`, and every later read the last. Each process names a live window of `window` ms, so
 *  the wait for a pass gets three times that. `onRead` runs before each read answers. */
function rechecks(
  served: Readonly<Partial<Record<DispatchProcess, readonly (readonly [number, number])[]>>>,
  {
    onRead,
    window = 200,
  }: { onRead?: (process: DispatchProcess, read: number) => void; window?: number } = {}
) {
  const reads: Partial<Record<DispatchProcess, number>> = {};
  const spy = spyOn(surfaces, "schemaRechecks").mockImplementation(async (process) => {
    const read = (reads[process] ?? 0) + 1;
    reads[process] = read;
    onRead?.(process, read);
    const answers = served[process] ?? [];
    const [passes, closed] = answers[Math.min(read, answers.length) - 1] ?? [0, 0];
    return { closed, live_window_ms: window, passes };
  });
  restores.push(() => spy.mockRestore());
}

/** Counts each replacement `awaitRecheck` waits for, with the connection it replaces. */
function admissions() {
  const replaced: (string | undefined)[] = [];
  const spy = spyOn(surfaces, "awaitAdmission").mockImplementation(
    async (_wire, _timeout, before) => {
      replaced.push(before);
      return { connection: "writer#2", scope: "read-write", synced: true };
    }
  );
  restores.push(() => spy.mockRestore());
  return replaced;
}

test("a process whose re-check count never rises fails the wait at three live windows", async () => {
  rechecks(
    {
      a: [[4, 0]],
      b: [
        [7, 0],
        [8, 0],
      ],
    },
    { window: 20 }
  );
  const replaced = admissions();
  await expect(
    awaitRecheck({ others: [], processes: ["a", "b"], remaining: (cap) => cap, writers: [] })
  ).rejects.toThrow(
    "a schema-admission re-check ran on every process within 3 live windows of 20 ms"
  );
  expect(replaced).toEqual([]);
});

test("the wait ends once every process counted a pass, and a pass that closed nothing waits for no replacement", async () => {
  rechecks({
    a: [
      [1, 0],
      [1, 0],
      [2, 0],
    ],
    b: [
      [5, 0],
      [6, 0],
    ],
  });
  const replaced = admissions();
  const run = await awaitRecheck({
    others: [],
    processes: ["a", "b"],
    remaining: (cap) => cap,
    writers: [quietWire()],
  });
  expect(run.before.a?.passes).toBe(1);
  expect(run.before.b?.passes).toBe(5);
  expect(run.after.a?.passes).toBe(2);
  expect(run.after.b?.passes).toBe(6);
  expect(replaced).toEqual([]);
});

// Which closes of a writer's connection from before the wait count as the re-check's, and make the
// wait take the replacement connection's answer: the server's 4412, and its 1006 or its end with no
// code where the page missed the close frame. The page has opened its replacement already, so the
// wait takes that one's answer, not the closed connection's.
for (const [what, close] of [
  ["the server's 4412", { by: "server", code: 4412 }],
  ["the server's 1006", { by: "server", code: 1006 }],
  ["the server's end with no code", { by: "server" }],
] as const) {
  test(`${what} on a writer's connection counts as the re-check's close and waits for its replacement`, async () => {
    let connection = "writer#1";
    const wire = quietWire();
    Object.assign(wire, { current: () => connection });
    rechecks(
      {
        a: [
          [1, 0],
          [2, 1],
        ],
      },
      {
        onRead: (_process, read) => {
          if (read !== 2) return;
          wire.closes.push({
            at: Date.now(),
            connection,
            page: "A",
            unsent: 0,
            ...close,
          } as WireClose);
          connection = "writer#2";
        },
      }
    );
    const replaced = admissions();
    await awaitRecheck({
      others: [],
      processes: ["a"],
      remaining: (cap) => cap,
      writers: [wire],
    });
    expect(replaced).toEqual(["writer#1"]);
  });
}

test("the page's own close with 4412 is not the re-check's: it counts as no closed socket and waits for no replacement", async () => {
  const wire = quietWire();
  rechecks(
    {
      a: [
        [1, 0],
        [2, 1],
      ],
    },
    {
      onRead: (_process, read) => {
        if (read !== 2) return;
        wire.closes.push({
          at: Date.now(),
          by: "page",
          code: 4412,
          connection: "writer#1",
          page: "A",
          unsent: 0,
        });
      },
    }
  );
  const replaced = admissions();
  await expect(
    awaitRecheck({
      others: [],
      processes: ["a"],
      remaining: (cap) => Math.min(cap, 600),
      writers: [wire],
    })
  ).rejects.toThrow("every one of the 1 sockets the re-check closed received its close");
  expect(replaced).toEqual([]);
});

test("a server close with another code is not the re-check's: only the re-check's writer waits for a replacement", async () => {
  let a = "writerA#1";
  const b = "writerB#1";
  const wireA = quietWire();
  Object.assign(wireA, { current: () => a });
  const wireB = quietWire();
  Object.assign(wireB, { current: () => b });
  rechecks(
    {
      a: [
        [1, 0],
        [2, 1],
      ],
    },
    {
      onRead: (_process, read) => {
        if (read !== 2) return;
        for (const [wire, connection, code, page] of [
          [wireA, a, 4412, "A"],
          [wireB, b, 4403, "B"],
        ] as const) {
          wire.closes.push({ at: Date.now(), by: "server", code, connection, page, unsent: 0 });
        }
        a = "writerA#2";
      },
    }
  );
  const replaced = admissions();
  await awaitRecheck({
    others: [],
    processes: ["a"],
    remaining: (cap) => cap,
    writers: [wireA, wireB],
  });
  expect(replaced).toEqual(["writerA#1"]);
});

/** Records each wait of the re-check's window, in milliseconds, and runs `during` as each starts:
 *  the witness awaits the timer for its wait alone and reads no value from it. */
function windows(during?: () => void) {
  const waits: number[] = [];
  const recordWait = async (milliseconds?: number) => {
    waits.push(milliseconds ?? 0);
    during?.();
  };
  const spy = spyOn(timers, "setTimeout").mockImplementation(
    recordWait as unknown as typeof timers.setTimeout
  );
  restores.push(() => spy.mockRestore());
  return waits;
}

/** Records each process asked for its re-check counts, each answering as a previous release
 *  does, with no such route. */
function uncounted() {
  const asked: DispatchProcess[] = [];
  const spy = spyOn(surfaces, "schemaRechecks").mockImplementation(async (process) => {
    asked.push(process);
    throw new Error(`process ${process} answered its schema re-check counts 404 null`);
  });
  restores.push(() => spy.mockRestore());
  return asked;
}

test("a process of another build is not asked for its re-check counts: its ticker gets a live window and 2 s, then the run settles", async () => {
  const row = rig({ otherSource: true, processes: ["a", "b"] });
  const asked = uncounted();
  const waits = windows();
  await recheckEachProcess(row.driving, []);
  expect(asked).toEqual([]);
  expect(waits).toEqual([17_000]);
  expect(row.reads()).toBeGreaterThanOrEqual(2);
  expect(row.driving.record.order.events.at(-1)).toMatchObject({
    detail: { processes: ["a", "b"] },
    what: "waited a schema-admission re-check window for processes of another build",
  });
});

// The control of the row above: the same processes and counts, each serving this run's own build.
test("a process of this run's own build is asked for its re-check counts, and one that serves none fails the run instead of waiting a window", async () => {
  const row = rig({ processes: ["a", "b"] });
  const asked = uncounted();
  const waits = windows();
  await expect(recheckEachProcess(row.driving, [])).rejects.toThrow(
    "process a answered its schema re-check counts 404"
  );
  expect(asked).toEqual(["a"]);
  expect(waits).toEqual([]);
  expect(row.reads()).toBe(0);
});

// Which closes of a writer's connection from before another build's window make the settle after
// it wait for the replacement connection's answer (`endedByRecheck`): the server's 4412, and its
// 1006 or its end with no code, where the page missed the close frame; never the page's own close,
// whatever its code, nor a server's close with a code its provider does not reconnect on.
for (const [what, close, waits] of [
  ["the server's 4412", { by: "server", code: 4412 }, true],
  ["the server's 1006", { by: "server", code: 1006 }, true],
  ["the server's end with no code", { by: "server" }, true],
  ["the page's own close with 4412", { by: "page", code: 4412 }, false],
  ["the server's 4403", { by: "server", code: 4403 }, false],
] as const) {
  test(`${what} in another build's window ${waits ? "makes" : "does not make"} the settle after it wait for the writer's replacement`, async () => {
    const row = rig({ otherSource: true, processes: ["a"] });
    const wire = quietWire();
    row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
    windows(() => {
      wire.closes.push({
        at: Date.now(),
        connection: "writer#1",
        page: "A",
        unsent: 0,
        ...close,
      } as WireClose);
    });
    const replaced = admissions();
    await recheckEachProcess(row.driving, []);
    expect([...new Set(replaced)]).toEqual(waits ? ["writer#1"] : []);
  });
}

test("a writer whose connection a re-check ended in another build's window has its replacement answered before the re-check ends", async () => {
  const row = rig({ otherSource: true, processes: ["a"] });
  const wire = quietWire();
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  windows(() => {
    wire.closes.push({
      at: Date.now(),
      by: "server",
      code: 4412,
      connection: "writer#1",
      page: "A",
      unsent: 0,
    });
  });
  const pending = Promise.withResolvers<void>();
  const entered = Promise.withResolvers<void>();
  const admitted = spyOn(surfaces, "awaitAdmission").mockImplementation(
    async (_wire, _timeout, replaced) => {
      expect(replaced).toBe("writer#1");
      entered.resolve();
      await pending.promise;
      return { connection: "writer#2", scope: "readonly", synced: true };
    }
  );
  restores.push(() => admitted.mockRestore());
  let finished = false;
  const rechecked = recheckEachProcess(row.driving, []).then(() => {
    finished = true;
  });
  await entered.promise;
  expect(finished).toBe(false);
  pending.resolve();
  await rechecked;
  expect(finished).toBe(true);
});
