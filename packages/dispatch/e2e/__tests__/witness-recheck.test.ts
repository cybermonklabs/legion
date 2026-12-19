import { afterEach, expect, spyOn, test } from "bun:test";
import * as timers from "node:timers/promises";
import type { Y } from "@legion/proof-editor/sync-wire";

import * as ports from "../harness-ports";
import type { DispatchProcess } from "../harness-processes";
import type { DocWire, WireClose } from "../witness/doc-wire";
import type { RoomProbe } from "../witness/room-probe";
import { recheckEachProcess, settle } from "../witness/settle";
import type { StoredState } from "../witness/shadow";
import * as shadow from "../witness/shadow";
import * as surfaces from "../witness/surfaces";

type Driving = Parameters<typeof recheckEachProcess>[0];
const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

/** A clock advanced by each store read makes a stale quiet window fail deterministically,
 *  without a duration assertion that a loaded runner can accidentally satisfy. `otherSource` lays
 *  the harness over another source commit, the one case besides Dispatch B's own binary in which a
 *  process may serve a build without the hook. */
function rig(
  answers: Readonly<Partial<Record<DispatchProcess, number | null>>>,
  { otherSource = false }: { otherSource?: boolean } = {}
) {
  let now = 100_000;
  let reads = 0;
  const waits: number[] = [];
  const called: DispatchProcess[] = [];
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
  const hook = spyOn(surfaces, "recheckSchemaAdmission").mockImplementation(async (process) => {
    called.push(process);
    return answers[process] ?? null;
  });
  // The witness awaits the timer for its wait alone and reads no value from it.
  const recordWait = async (milliseconds?: number) => {
    waits.push(milliseconds ?? 0);
  };
  const sleep = spyOn(timers, "setTimeout").mockImplementation(
    recordWait as unknown as typeof timers.setTimeout
  );
  restores.push(
    () => clock.mockRestore(),
    () => read.mockRestore(),
    () => text.mockRestore(),
    () => hook.mockRestore(),
    () => sleep.mockRestore()
  );
  const driving = {
    artifactId: "document",
    deadline: now + 90_000,
    pages: new Map(),
    probes: new Map(),
    processes: Object.keys(answers) as DispatchProcess[],
    record: {
      commits: { harness: otherSource ? "harness" : "source", processes: {}, source: "source" },
      order: { events: [] },
    },
    retiredProbes: new Set(),
  } as unknown as Driving;
  return { called, driving, reads: () => reads, waits };
}

test("zero newly closed sockets still settle after every process's hook answered", async () => {
  const row = rig({ a: 0, b: 0 });
  await recheckEachProcess(row.driving);
  expect(row.called).toEqual(["a", "b"]);
  expect(row.waits).toEqual([]);
  expect(row.reads()).toBeGreaterThanOrEqual(3);
});

test("a closing pass cannot use quiet frames from before the hook", async () => {
  const row = rig({ a: 1 });
  await recheckEachProcess(row.driving);
  expect(row.reads()).toBeGreaterThanOrEqual(3);
});

test("a process of another build waits a ticker window and then settles the closing pass", async () => {
  const row = rig({ a: 1, b: null }, { otherSource: true });
  await recheckEachProcess(row.driving);
  expect(row.called).toEqual(["a", "b"]);
  expect(row.waits).toEqual([17_000]);
  expect(row.reads()).toBeGreaterThanOrEqual(3);
  const events = row.driving.record.order.events;
  expect(events.at(-1)?.what).toBe(
    "waited a schema-admission re-check window for processes without the hook"
  );
});

test("a process of this run's own build without the hook fails the run instead of waiting", async () => {
  const row = rig({ a: 0, b: null });
  await expect(recheckEachProcess(row.driving)).rejects.toThrow(
    "b serves this run's own build, which has POST /api/v1/artifacts/_test/schema-recheck"
  );
  expect(row.waits).toEqual([]);
  expect(row.reads()).toBe(0);
});

test("a writer refused with a code its provider does not reconnect on waits for no replacement", async () => {
  const row = rig({ a: 0 });
  const wire = {
    admissions: [{ connection: "writer#1", scope: "read-write" }],
    closes: [
      { at: Date.now(), by: "server", code: 4403, connection: "writer#1", page: "A", unsent: 0 },
    ],
    current: () => "writer#1",
    frames: [],
    navigations: [],
  } as unknown as DocWire;
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  let waited = 0;
  const admitted = spyOn(surfaces, "awaitAdmission").mockImplementation(async () => {
    waited++;
    throw new Error("no replacement comes after a 4403 refusal");
  });
  restores.push(() => admitted.mockRestore());
  await recheckEachProcess(row.driving);
  expect(waited).toBe(0);
  expect(row.reads()).toBeGreaterThanOrEqual(3);
});

test("a revoked writer's replacement admission must finish before the recheck settles", async () => {
  const row = rig({ a: 0 });
  const pending = Promise.withResolvers<void>();
  const entered = Promise.withResolvers<void>();
  let connection = "writer#1";
  const wire = {
    admissions: [{ connection, scope: "read-write" }],
    closes: [],
    current: () => connection,
    frames: [],
    navigations: [],
  } as unknown as DocWire;
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  const hook = spyOn(surfaces, "recheckSchemaAdmission").mockImplementation(async () => {
    // The ticker won the revoke, so the hook itself closed zero. Its close is delivered while
    // the hook request was in flight, before the provider's delayed replacement arrives.
    wire.closes.push({
      at: Date.now(),
      by: "server",
      code: 4412,
      connection,
      page: "A",
      unsent: 0,
    });
    return 0;
  });
  const admitted = spyOn(surfaces, "awaitAdmission").mockImplementation(
    async (_wire, _timeout, replaced) => {
      expect(replaced).toBe("writer#1");
      entered.resolve();
      await pending.promise;
      connection = "writer#2";
      return { connection, scope: "readonly", synced: true };
    }
  );
  restores.push(
    () => hook.mockRestore(),
    () => admitted.mockRestore()
  );
  let finished = false;
  const rechecked = recheckEachProcess(row.driving).then(() => {
    finished = true;
  });
  await entered.promise;
  expect(finished).toBe(false);
  pending.resolve();
  await rechecked;
  expect(finished).toBe(true);
});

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
// change ends on its third read: the fingerprint repeats on the second, and 1,500 ms of quiet have
// passed by the third. Each of the settle's terms below must hold it past that.
test("a writer's close after the settle's start holds it a whole quiet window past the close", async () => {
  const row = rig({});
  const close = { at: Date.now() + 1_000, by: "page", code: 1000, connection: "writer#1" };
  const wire = quietWire({ closes: [{ ...close, page: "A", unsent: 0 } as WireClose] });
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  await settle(row.driving, "the row", { since: Date.now() });
  expect(row.reads()).toBeGreaterThanOrEqual(5);
});

test("a writer's navigation after the settle's start holds it a whole quiet window past it", async () => {
  const row = rig({});
  const navigation = { at: Date.now() + 1_000, by: "page", url: "http://dispatch/WIT-1" };
  const wire = quietWire({ navigations: [navigation] as unknown as DocWire["navigations"] });
  row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
  await settle(row.driving, "the row", { since: Date.now() });
  expect(row.reads()).toBeGreaterThanOrEqual(5);
});

test("a room observer's close after the settle's start holds it a whole quiet window past it", async () => {
  const row = rig({});
  const probe = {
    closes: [{ at: Date.now() + 1_000 }],
    frames: [],
    state: () => new Uint8Array(),
  } as unknown as RoomProbe;
  row.driving.probes.set("a", probe);
  await settle(row.driving, "the row", { since: Date.now() });
  expect(row.reads()).toBeGreaterThanOrEqual(5);
});

test("a writer's admission that changes between reads keeps the settle from ending", async () => {
  const row = rig({});
  row.driving.pages.set("A", { wire: quietWire() } as surfaces.DocumentPage);
  let reads = 0;
  // The first four reads each find another admission; from the fifth on it holds.
  const admission = spyOn(surfaces, "admissionOf").mockImplementation(() => {
    reads++;
    return { connection: reads <= 4 ? `writer#${reads}` : "writer#5", synced: true };
  });
  restores.push(() => admission.mockRestore());
  await settle(row.driving, "the row", { since: Date.now() });
  expect(row.reads()).toBeGreaterThanOrEqual(6);
});

// Which closes of a writer's connection from before the hooks make the re-check's settle wait for
// the replacement connection's answer (`endedByRecheck`): the server's 4412 (the row above), its
// 1006 and its end with no code, where the page missed the close frame; never the page's own close,
// whatever its code.
for (const [what, close, waits] of [
  ["the server's 1006", { by: "server", code: 1006 }, 1],
  ["the server's end with no code", { by: "server" }, 1],
  ["the page's own close with 4412", { by: "page", code: 4412 }, 0],
] as const) {
  test(`${what} makes the re-check's settle wait for ${waits} replacement`, async () => {
    const row = rig({ a: 0 });
    const wire = quietWire();
    row.driving.pages.set("A", { wire } as surfaces.DocumentPage);
    const hook = spyOn(surfaces, "recheckSchemaAdmission").mockImplementation(async () => {
      wire.closes.push({ at: Date.now(), connection: "writer#1", page: "A", unsent: 0, ...close });
      return 0;
    });
    let waited = 0;
    const admitted = spyOn(surfaces, "awaitAdmission").mockImplementation(async () => {
      waited++;
      if (waits === 0) throw new Error(`a replacement was awaited after ${what}`);
      return { connection: "writer#2", scope: "read-write", synced: true };
    });
    restores.push(
      () => hook.mockRestore(),
      () => admitted.mockRestore()
    );
    await recheckEachProcess(row.driving);
    expect(waited).toBeGreaterThanOrEqual(waits);
    if (waits === 0) expect(waited).toBe(0);
  });
}

test("the real hook client falls back only on 404/405 and refuses failed or malformed answers", async () => {
  let status = 200;
  let body: unknown = { closed: 0 };
  const requests: string[] = [];
  const listener = Bun.serve({
    fetch(request) {
      requests.push(`${request.method} ${new URL(request.url).pathname}`);
      return Response.json(body, { status });
    },
    hostname: "127.0.0.1",
    port: 0,
  });
  const original = ports.harnessPorts();
  if (listener.port === undefined) throw new Error("the fake hook server reports no port");
  const port = { port: listener.port, variable: "DISPATCH_E2E_PORT" };
  const selected = spyOn(ports, "harnessPorts").mockReturnValue({
    ...original,
    dispatch: port,
    dispatchA: port,
    dispatchB: port,
  });
  try {
    expect(await surfaces.recheckSchemaAdmission("a")).toBe(0);
    for (status of [404, 405]) expect(await surfaces.recheckSchemaAdmission("a")).toBeNull();
    status = 500;
    body = { error: "fleet unavailable" };
    await expect(surfaces.recheckSchemaAdmission("a")).rejects.toThrow("answered 500");
    status = 200;
    body = { closed: "0" };
    await expect(surfaces.recheckSchemaAdmission("a")).rejects.toThrow("answered 200");
    expect(requests).toEqual(Array(5).fill("POST /api/v1/artifacts/_test/schema-recheck"));
  } finally {
    selected.mockRestore();
    await listener.stop(true);
  }
});
