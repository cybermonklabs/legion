import { afterEach, expect, test } from "bun:test";
import { readFileSync, statSync } from "node:fs";
import { hostname } from "node:os";
import { span, until } from "@legion/test-fixtures/wait";
import { FrontDoorClient } from "./client";
import { frontDoorScope } from "./front-door-fixture";
import {
  type FakeIndexedSessionStorage,
  fakePostmortem,
  loadProvider,
  SessionLeaseLostError,
  sessionLeaseId,
  testHost,
} from "./host-fixture";

const made: FakeIndexedSessionStorage[] = [];
afterEach(async () => {
  await Promise.all(made.splice(0).map((storage) => storage.releaseHeldClaims?.()));
});
const fixture = frontDoorScope("store-leases");
const ID = "one-actor";
const ROOT = `/sessions/2026-01-01T00-00-00-000Z_${ID}`;
const PATH = `${ROOT}.jsonl`;
const HEADER = `${JSON.stringify({ type: "session", id: ID })}\n`;
const expiryMs = 800;
const heartbeatMs = 200;

type Body = Record<string, unknown>;
type Call = { op: string; body: Body };
type Row = { holder: string; last: number; host: string; pid: number };

function leaseStore() {
  const rows = new Map<string, string>();
  const assigned = new Set<string>();
  const calls: Call[] = [];
  const filesByHolder: string[] = [];
  const heartbeatFailures = new Set<string>();
  const silent = new Set<string>();
  let lease: Row | undefined;
  let releaseGate: Promise<void> | undefined;
  let claimFailure = false;
  let abortedRelease = false;
  const result = (code: string, status: number) =>
    Response.json({ code, sessionId: ID }, { status });
  const door = fixture.serve(async (request) => {
    const op = new URL(request.url).pathname.slice(4);
    const body = (await request.json()) as Body;
    calls.push({ op, body });
    const { holder, sessionId } = body;
    const path = body.path as string;
    const match = lease?.holder === holder;
    const live = !!lease && Date.now() - lease.last < expiryMs;
    const foreign = [
      body.path,
      body.dir,
      body.src,
      body.dst,
      ...((body.paths ?? []) as string[]),
    ].some((path) => typeof path === "string" && sessionLeaseId(path) !== ID);
    if (sessionId !== undefined && sessionId !== ID) return result("SESSION_FORBIDDEN", 403);
    if (foreign) return result("PATH_FORBIDDEN", 403);
    const text = rows.get(path);
    if (op === "slices")
      return text === undefined
        ? result("NOT_FOUND", 404)
        : Response.json({
            found: true,
            size: Buffer.byteLength(text),
            head: Buffer.from(text).subarray(0, Number(body.prefixBytes)).toString("base64"),
          });
    if (op === "claim") {
      if (claimFailure) {
        claimFailure = false;
        return result("STORE_UNAVAILABLE", 503);
      }
      if (live && !match) return result("LEASE_HELD", 409);
      expect(typeof body.clientTimeMs).toBe("number");
      expect(
        filesByHolder.some((file) => {
          try {
            return (
              readFileSync(file, "utf8").trim() === holder &&
              (statSync(file).mode & 0o777) === 0o600
            );
          } catch {
            return false;
          }
        })
      ).toBe(true);
      lease = {
        holder: holder as string,
        host: body.host as string,
        pid: body.pid as number,
        last: Date.now(),
      };
      return Response.json({ heartbeatAt: lease.last, acquiredAt: lease.last });
    }
    if (op === "lease")
      return Response.json({
        held: live,
        mine: live && match,
        host: live ? lease?.host : "",
        pid: live ? lease?.pid : 0,
      });
    if (op === "heartbeat") {
      expect(typeof body.clientTimeMs).toBe("number");
      if (silent.has(holder as string)) return new Promise<Response>(() => {});
      if (heartbeatFailures.has(holder as string)) return result("STORE_UNAVAILABLE", 503);
      if (!live || !match || !lease) return result("LEASE_LOST", 409);
      lease.last = Date.now();
      return Response.json({ heartbeatAt: lease.last });
    }
    if (op === "release") {
      await releaseGate;
      if (request.signal.aborted) abortedRelease = true;
      else if (lease?.holder === holder) lease = undefined;
      return Response.json({});
    }
    if (!live || !match) return result("LEASE_LOST", 409);
    switch (op) {
      case "reserve":
        assigned.add(path);
        break;
      case "write":
      case "append":
        if (!assigned.has(path)) return result("NOT_FOUND", 404);
        rows.set(path, `${op === "write" ? "" : (text ?? "")}${body.content}`);
        break;
      case "move":
        if (!assigned.has(body.dst as string)) return result("NOT_FOUND", 404);
        rows.set(body.dst as string, rows.get(body.src as string) ?? "");
        rows.delete(body.src as string);
        break;
      case "remove":
        for (const key of rows.keys())
          if (
            (body.paths as string[]).includes(key) ||
            (typeof body.dir === "string" && key.startsWith(body.dir))
          )
            rows.delete(key);
        break;
      default:
        throw new Error(`Unexpected operation: ${op}`);
    }
    return Response.json({});
  });
  return {
    calls,
    rows,
    heartbeatFailures,
    silent,
    abortedRelease: () => abortedRelease,
    lease: () => lease,
    takeOver() {
      lease = { holder: "2".repeat(32), last: Date.now(), host: "other", pid: 2 };
    },
    failClaim() {
      claimFailure = true;
    },
    pauseRelease(gate: Promise<void>) {
      releaseGate = gate;
    },
    async staleRelease(holder: string) {
      const client = FrontDoorClient.fromEnv(door.environment(ID), door.ca);
      await client.json("release", { sessionId: ID, holder });
    },
    async storage(postmortem = fakePostmortem()) {
      const env = door.environment(ID);
      filesByHolder.push(env.OMP_SESSION_HOLDER_FILE);
      const create = await loadProvider();
      const storage = await create(testHost(env, postmortem), {
        ca: door.ca,
        lease: { expiryMs, heartbeatMs },
      });
      made.push(storage);
      return storage;
    },
  };
}

function claim(
  storage: FakeIndexedSessionStorage,
  path = PATH,
  opts: { onLost?: () => void; waitMs?: number } = {}
) {
  if (!storage.acquireSessionClaim) throw new Error("No lease support.");
  return storage.acquireSessionClaim(ID, path, { writer: true, ...opts });
}

test("only the live holder writes, and a stale release cannot delete the new holder", async () => {
  const f = leaseStore();
  const a = await f.storage();
  const b = await f.storage();
  const releaseA = await claim(a);
  expect(releaseA).toBeInstanceOf(Function);
  await a.writeFull(PATH, HEADER, 1);
  const first = f.lease()?.holder;
  expect(first).toMatch(/^[0-9a-f]{32}$/);
  expect(await claim(b)).toBeNull();
  await expect(b.writeFull(PATH, "not mine", 2)).rejects.toBeInstanceOf(SessionLeaseLostError);
  releaseA?.();
  await a.drain();
  const releaseB = await claim(b);
  expect(releaseB).toBeInstanceOf(Function);
  expect(f.lease()?.holder).not.toBe(first);
  if (!first) throw new Error("The fixture did not return a holder.");
  const replacement = f.lease()?.holder;
  await f.staleRelease(first);
  expect(f.lease()?.holder).toBe(replacement);
  await expect(a.append(PATH, "stale\n", 3, Buffer.byteLength(HEADER))).rejects.toBeInstanceOf(
    SessionLeaseLostError
  );
  await b.append(PATH, "current\n", 4, Buffer.byteLength(HEADER));
  expect(f.rows.get(PATH)).toBe(`${HEADER}current\n`);
});

test("each heartbeat extends the held lease and the holder lookup identifies its process", async () => {
  const f = leaseStore();
  const a = await f.storage();
  const b = await f.storage();
  await claim(a);
  const initial = f.lease()?.last ?? 0;
  await until("a lease heartbeat", () => (f.lease()?.last ?? 0) > initial);
  expect(await b.sessionClaimHolder?.(ID)).toEqual({ host: hostname(), pid: process.pid });
  expect(await claim(b)).toBeNull();
  expect(f.calls.find(({ op }) => op === "lease")?.body.holder).not.toBe(f.lease()?.holder);
});

test("a lost heartbeat notifies the waiting writer and prevents a later append", async () => {
  const f = leaseStore();
  const a = await f.storage();
  const lost = Promise.withResolvers<void>();
  await claim(a, PATH, { onLost: lost.resolve });
  await a.writeFull(PATH, HEADER, 1);
  const holder = f.lease()?.holder ?? "";
  f.heartbeatFailures.add(holder);
  await span(expiryMs, "failed heartbeats must lapse before this write");
  const pending = a
    .append(PATH, "stale\n", 2, Buffer.byteLength(HEADER))
    .catch((error: unknown) => error);
  f.takeOver();
  f.heartbeatFailures.delete(holder);
  await lost.promise;
  expect(await pending).toBeInstanceOf(SessionLeaseLostError);
  expect(f.calls.filter(({ op }) => op === "append")).toEqual([]);
  expect(f.rows.get(PATH)).toBe(HEADER);
});

test("a hung heartbeat does not prevent the next heartbeat", async () => {
  const f = leaseStore();
  const a = await f.storage();
  await claim(a);
  f.silent.add(f.lease()?.holder ?? "");
  await until(
    "a second heartbeat despite the first not answering",
    () => f.calls.filter(({ op }) => op === "heartbeat").length >= 2
  );
});

test("a release held past its deadline cannot erase a subsequent claim", async () => {
  const f = leaseStore();
  const a = await f.storage();
  const first = await claim(a);
  const gate = Promise.withResolvers<void>();
  f.pauseRelease(gate.promise);
  try {
    first?.();
    await until("first release to reach the store", () =>
      f.calls.some(({ op }) => op === "release")
    );
    await a.drain();
    const second = await claim(a);
    expect(second).toBeInstanceOf(Function);
    gate.resolve();
    await until("release request cancellation", f.abortedRelease);
    await a.writeFull(PATH, HEADER, 1);
    expect(f.rows.get(PATH)).toBe(HEADER);
  } finally {
    gate.resolve();
  }
});

test("the provider releases after queued writes settle and its drain waits for the server", async () => {
  const f = leaseStore();
  const a = await f.storage();
  const first = await claim(a);
  const pending = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  a.writesQueued = pending.promise;
  f.pauseRelease(release.promise);
  try {
    first?.();
    await until("writer confirmation to begin", () => a.confirmed.includes(PATH));
    expect(f.calls.some(({ op }) => op === "release")).toBe(false);
    let drained = false;
    const drain = a.drain().then(() => {
      drained = true;
    });
    pending.resolve();
    await until("release to reach the store", () => f.calls.some(({ op }) => op === "release"));
    expect(drained).toBe(false);
    release.resolve();
    await drain;
    expect(f.lease()).toBeUndefined();
  } finally {
    pending.resolve();
    release.resolve();
  }
});

test("a temporarily unavailable claim is retried before the first write", async () => {
  const f = leaseStore();
  const a = await f.storage();
  f.failClaim();
  expect(await claim(a)).toBeInstanceOf(Function);
  expect(f.lease()).toBeUndefined();
  await a.writeFull(PATH, HEADER, 1);
  expect(f.calls.filter(({ op }) => op === "claim")).toHaveLength(2);
  expect(f.rows.get(PATH)).toBe(HEADER);
});

test("a claim refuses a conflicting root header and a foreign session without waiting", async () => {
  const f = leaseStore();
  const a = await f.storage();
  f.rows.set(PATH, '{"type":"session","id":"elsewhere"}\n');
  expect(await claim(a, PATH, { waitMs: 3000 })).toBeNull();
  expect(f.calls.filter(({ op }) => op === "claim")).toEqual([]);
  f.rows.delete(PATH);
  const foreign = "/sessions/2026-01-01T00-00-00-000Z_elsewhere.jsonl";
  expect(await a.acquireSessionClaim?.("elsewhere", foreign, { waitMs: 3000 })).toBeNull();
  expect(f.calls.filter(({ op }) => op === "claim")).toEqual([]);
  expect(f.calls.filter(({ op }) => op === "lease")).toEqual([]);
});

test("moving within the session carries its claim, while a foreign move and removal change no rows", async () => {
  const f = leaseStore();
  const a = await f.storage();
  const moved = `${ROOT}/agent.jsonl`;
  const foreign = "/sessions/2026-01-01T00-00-00-000Z_foreign.jsonl";
  const release = await claim(a);
  await a.writeFull(PATH, HEADER, 1);
  await a.move(PATH, PATH, 2);
  await expect(a.move(moved, moved, 2)).rejects.toMatchObject({ code: "ENOENT", path: moved });
  await a.move(PATH, moved, 2);
  expect(a.backend.claimsPath?.(PATH)).toBe(false);
  expect(a.backend.claimsPath?.(moved)).toBe(true);
  expect(a.evicted).toContain(PATH);
  await expect(a.move(moved, foreign, 3)).rejects.toMatchObject({ code: "PATH_FORBIDDEN" });
  await expect(a.remove([moved, foreign], `${ROOT}/`)).rejects.toMatchObject({
    code: "PATH_FORBIDDEN",
  });
  expect(f.rows.get(moved)).toBe(HEADER);
  expect(a.claimSession?.(ID, moved, { writer: true })).toBeNull();
  a.retargetWriterClaim?.(ID, moved);
  const next = a.claimSession?.(ID, moved, { writer: true, handover: true });
  expect(next).toBeInstanceOf(Function);
  await a.remove([moved], `${ROOT}/`);
  expect(f.rows.size).toBe(0);
  next?.();
  release?.();
});

test("exit cleanup and explicit stop release the shared session after its final reference", async () => {
  const f = leaseStore();
  const cleanup = fakePostmortem();
  const a = await f.storage(cleanup);
  await claim(a);
  const nested = `${ROOT}/nested.jsonl`;
  const release = await a.acquireSessionClaim?.("nested", nested);
  expect(release).toBeInstanceOf(Function);
  expect(f.calls.filter(({ op }) => op === "claim")).toHaveLength(1);
  expect(f.lease()).toBeDefined();
  await cleanup.registrations[0]?.callback();
  expect(f.lease()).toBeUndefined();
  const b = await f.storage();
  await claim(b);
  await b.releaseHeldClaims?.();
  expect(f.lease()).toBeUndefined();
});
