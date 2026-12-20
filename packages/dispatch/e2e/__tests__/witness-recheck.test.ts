import { afterEach, expect, spyOn, test } from "bun:test";
import * as timers from "node:timers/promises";
import type { Y } from "@legion/proof-editor/sync-wire";

import * as ports from "../harness-ports";
import type { DispatchProcess } from "../harness-processes";
import type { DocWire, WireClose, WireFrame } from "../witness/doc-wire";
import { awaitRecheck, recheckEachProcess } from "../witness/recheck";
import type { RoomProbe } from "../witness/room-probe";
import { type Settling, settle } from "../witness/settle";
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
 *  them serves another build than the harness's. `onRead` runs at each store read, numbered from
 *  1, once the clock has moved. */
function rig({
  onRead,
  otherSource = false,
  processes = [],
}: {
  onRead?: (read: number) => void;
  otherSource?: boolean;
  processes?: DispatchProcess[];
} = {}) {
  let now = 100_000;
  let reads = 0;
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const read = spyOn(shadow, "readStored").mockImplementation(async () => {
    reads++;
    now += 500;
    onRead?.(reads);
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
 *  `served`, and every later read the last; a process `served` names as null serves none, as a
 *  previous release answers 404. Each process names a live window of `window` ms, so the wait for a
 *  pass gets three times that. `onRead` runs before each read answers. */
function rechecks(
  served: Readonly<Partial<Record<DispatchProcess, readonly (readonly [number, number])[] | null>>>,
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
    const answers = served[process];
    if (answers === null) return null;
    const [passes, closed] = answers?.[Math.min(read, answers.length) - 1] ?? [0, 0];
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
 *  does, with no such route (404). */
function uncounted() {
  const asked: DispatchProcess[] = [];
  const spy = spyOn(surfaces, "schemaRechecks").mockImplementation(async (process) => {
    asked.push(process);
    return null;
  });
  restores.push(() => spy.mockRestore());
  return asked;
}

test("a process of another build is asked for its re-check counts, and one that serves none gets a live window and 2 s, then the run settles", async () => {
  const row = rig({ otherSource: true, processes: ["a", "b"] });
  const asked = uncounted();
  const waits = windows();
  await recheckEachProcess(row.driving, []);
  expect(asked).toEqual(["a", "b"]);
  expect(waits).toEqual([17_000]);
  expect(row.reads()).toBeGreaterThanOrEqual(2);
  expect(row.driving.record.order.events.at(-1)).toMatchObject({
    detail: { processes: ["a", "b"] },
    what: "waited a schema-admission re-check window for processes of another build that serve no count",
  });
});

test("a process of another build that serves its re-check counts is waited on by them, with no window", async () => {
  const row = rig({ otherSource: true, processes: ["a", "b"] });
  // Each process's first read answers the question whether it serves a count at all.
  rechecks({
    a: [
      [1, 0],
      [1, 0],
      [2, 0],
    ],
    b: [
      [5, 0],
      [5, 0],
      [6, 0],
    ],
  });
  const waits = windows();
  await recheckEachProcess(row.driving, []);
  expect(waits).toEqual([]);
  expect(row.reads()).toBe(0);
  expect(row.driving.record.order.events.at(-1)).toMatchObject({
    detail: { after: { a: { passes: 2 }, b: { passes: 6 } }, before: { a: { passes: 1 } } },
    what: "a schema-admission re-check ran on every process that serves its count",
  });
});

// The control of the first row above: the same processes and 404s, each serving this run's build.
test("a process of this run's own build that serves no re-check counts fails the run instead of waiting a window", async () => {
  const row = rig({ processes: ["a", "b"] });
  const asked = uncounted();
  const waits = windows();
  await expect(recheckEachProcess(row.driving, [])).rejects.toThrow(
    "a serves this run's own build, which serves GET /api/v1/artifacts/_test/schema-rechecks, and answered it 404 or 405"
  );
  expect(asked).toEqual(["a"]);
  expect(waits).toEqual([]);
  expect(row.reads()).toBe(0);
});

/** One re-check pass on page A's writer: it closes the writer's connection with `closeCode`, 4412
 *  where it names none, at the settle's `closeAt`-th store read after another build's window, or as
 *  that window starts where `closeAt` is 0, which only the first pass may name, since reads count
 *  from 1; the page opens its next connection at read `reopenAt`, which the server admits and
 *  sends the room's state at read `answerAt`, or, with `refusedWith`, refuses there with that
 *  close. */
interface Pass {
  readonly answerAt: number;
  readonly closeAt: number;
  readonly closeCode?: number;
  readonly refusedWith?: number;
  readonly reopenAt: number;
}

/** Page A's writer on `writer#1`, which each of `passes` in turn ends and the page replaces, the
 *  first pass's replacement `writer#2`, the next's `writer#3`. Answers the rig of a run whose one
 *  process serves no re-check count. */
function reconnectingWriter(...passes: readonly Pass[]) {
  let connection = "writer#1";
  const wire = quietWire();
  Object.assign(wire, { current: () => connection });
  const close = (closed: string, code = 4412) =>
    wire.closes.push({
      at: Date.now(),
      by: "server",
      code,
      connection: closed,
      page: "A",
      unsent: 0,
    });
  const answer = (answered: string) => {
    const at = Date.now();
    wire.admissions.push({
      at,
      connection: answered,
      page: "A",
      phase: "after-merge",
      scope: "read-write",
    });
    wire.frames.push({
      at,
      connection: answered,
      direction: "in",
      frame: { kind: "sync", step: "step2" },
    } as unknown as WireFrame);
  };
  const row = rig({
    onRead: (read) => {
      for (const [index, pass] of passes.entries()) {
        if (read === pass.closeAt) close(`writer#${index + 1}`, pass.closeCode);
        if (read === pass.reopenAt) connection = `writer#${index + 2}`;
        if (read !== pass.answerAt) continue;
        if (pass.refusedWith === undefined) answer(`writer#${index + 2}`);
        else close(`writer#${index + 2}`, pass.refusedWith);
      }
    },
    otherSource: true,
    processes: ["a"],
  });
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  uncounted();
  windows(passes[0]?.closeAt === 0 ? () => close("writer#1", passes[0].closeCode) : undefined);
  return row;
}

// Without its replacement's answer, either close below leaves the settle quiet by the third read
// after it: the page's current connection stays the closed one, whose admission no longer changes.
test("a writer whose connection a re-check ended in another build's window holds the settle after it until its replacement is answered", async () => {
  const row = reconnectingWriter({ answerAt: 6, closeAt: 0, reopenAt: 2 });
  await recheckEachProcess(row.driving, []);
  expect(row.reads()).toBeGreaterThan(6);
});

test("a writer whose connection a re-check ends during the settle after another build's window holds that settle until its replacement is answered", async () => {
  const row = reconnectingWriter({ answerAt: 9, closeAt: 2, reopenAt: 4 });
  await recheckEachProcess(row.driving, []);
  expect(row.reads()).toBeGreaterThan(9);
});

// Without the re-read of the writer's connection, the closed `writer#2` reads as answered, and the
// settle is quiet by the third read after its close, before the page opens `writer#3`.
test("a writer whose replacement a later re-check pass ends during the settle holds that settle until the next replacement is answered", async () => {
  const row = reconnectingWriter(
    { answerAt: 3, closeAt: 0, reopenAt: 2 },
    { answerAt: 16, closeAt: 5, reopenAt: 10 }
  );
  await recheckEachProcess(row.driving, []);
  expect(row.reads()).toBeGreaterThan(16);
});

test("a writer whose replacement a later pass ends with a 1006, the end a page too slow for the 4412 frame reads, holds that settle until the next replacement is answered", async () => {
  const row = reconnectingWriter(
    { answerAt: 3, closeAt: 0, reopenAt: 2 },
    { answerAt: 16, closeAt: 5, closeCode: 1006, reopenAt: 10 }
  );
  await recheckEachProcess(row.driving, []);
  expect(row.reads()).toBeGreaterThan(16);
});

// A refusal is the server's answer to the replacement: the page opens no next connection, so a
// settle that waited for one would run to the run's deadline.
test("a writer whose replacement the server refuses with 4403 lets the settle end a quiet window after the refusal", async () => {
  const row = reconnectingWriter({ answerAt: 4, closeAt: 0, refusedWith: 4403, reopenAt: 2 });
  await recheckEachProcess(row.driving, []);
  expect(row.reads()).toBeGreaterThan(4);
  expect(row.reads()).toBeLessThan(12);
});

test("a run of one process that serves its re-check counts and one of another build that serves none waits on the first's count and gives the second a live window", async () => {
  // The harness laid over another source puts both processes on another build, as Dispatch B's
  // previous release is: `binaryB` is read once, from the environment, when its module loads.
  const row = rig({ otherSource: true, processes: ["a", "b"] });
  rechecks({
    a: [
      [1, 0],
      [1, 0],
      [2, 0],
    ],
    b: null,
  });
  const waits = windows();
  await recheckEachProcess(row.driving, []);
  expect(waits).toEqual([17_000]);
  expect(row.reads()).toBeGreaterThanOrEqual(2);
  expect(row.driving.record.order.events.map(({ what }) => what)).toEqual([
    "a schema-admission re-check ran on every process that serves its count",
    "waited a schema-admission re-check window for processes of another build that serve no count",
  ]);
  expect(row.driving.record.order.events).toMatchObject([
    { detail: { after: { a: { passes: 2 } }, before: { a: { passes: 1 } } } },
    { detail: { processes: ["b"] } },
  ]);
});

test("a process of another build that serves a re-check count which never rises fails the wait, with no live window in its place", async () => {
  const row = rig({ otherSource: true, processes: ["a"] });
  rechecks({ a: [[4, 0]] }, { window: 20 });
  const waits = windows();
  await expect(recheckEachProcess(row.driving, [])).rejects.toThrow(
    "a schema-admission re-check ran on every process within 3 live windows of 20 ms"
  );
  expect(waits).toEqual([]);
  expect(row.reads()).toBe(0);
});

/** Serves the process-local hooks on a listener of its own, answering each request `answer` and
 *  recording it, with every Dispatch port of the harness pointed at it. */
function hookServer(answer: () => { status: number; body: unknown }) {
  const requests: string[] = [];
  const listener = Bun.serve({
    fetch(request) {
      requests.push(`${request.method} ${new URL(request.url).pathname}`);
      const { body, status } = answer();
      return Response.json(body, { status });
    },
    hostname: "127.0.0.1",
    port: 0,
  });
  if (listener.port === undefined) throw new Error("the fake hook server reports no port");
  const original = ports.harnessPorts();
  const port = { port: listener.port, variable: "DISPATCH_E2E_PORT" };
  const selected = spyOn(ports, "harnessPorts").mockReturnValue({
    ...original,
    dispatch: port,
    dispatchA: port,
    dispatchB: port,
  });
  restores.push(
    () => selected.mockRestore(),
    () => void listener.stop(true)
  );
  return requests;
}

test("schemaRechecks answers a process's counts, and null where the process serves none: a route that answers 404, or 405", async () => {
  let answer = { body: { closed: 1, live_window_ms: 3_000, passes: 4 } as unknown, status: 200 };
  const requests = hookServer(() => answer);
  expect(await surfaces.schemaRechecks("a")).toEqual({
    closed: 1,
    live_window_ms: 3_000,
    passes: 4,
  });
  for (const status of [404, 405]) {
    answer = { body: { error: "not found" }, status };
    expect(await surfaces.schemaRechecks("a"), String(status)).toBeNull();
  }
  expect(requests).toEqual(Array(3).fill("GET /api/v1/artifacts/_test/schema-rechecks"));
});

test("schemaRechecks refuses any other answer: a 500, or a 200 whose counts are not numbers", async () => {
  let answer = { body: { error: "fleet unavailable" } as unknown, status: 500 };
  hookServer(() => answer);
  await expect(surfaces.schemaRechecks("a")).rejects.toThrow(
    "process a answered its schema re-check counts 500"
  );
  answer = { body: { closed: 0, live_window_ms: 3_000, passes: "4" }, status: 200 };
  await expect(surfaces.schemaRechecks("a")).rejects.toThrow(
    "process a answered its schema re-check counts 200"
  );
});
