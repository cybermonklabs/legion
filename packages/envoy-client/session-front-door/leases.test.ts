import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { hostname } from "node:os";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settled, span, until } from "@legion/test-fixtures/wait";
import { natsBrokerStandIns } from "../src/__tests__/broker-stand-ins";
import { frontDoor } from "./front-door-fixture";
import {
  type FakeIndexedSessionStorage,
  type FakePostmortem,
  fakePostmortem,
  loadProvider,
  SessionLeaseLostError,
  sessionLeaseId,
  testHost,
} from "./host-fixture";

const { servers, stubBroker, podEnvironment } = natsBrokerStandIns("front-door-leases");

// Leases run on the wall clock here: each heartbeat is a signed request to a real server, and the
// stand-in judges expiry by its own clock as the database does, so no fake clock can advance either.
const EXPIRY_MS = 600;
const HEARTBEAT_MS = 200;
/** Each row's guard, for its waits and for Bun's kill: a takeover waits one lease poll (1 s) past an expiry. */
const ROW_GUARD_MS = 20_000;

type Body = Record<string, unknown>;
type Fence = { holder: string; leases: { sessionId: string; claimed: boolean }[] };
type Row = { holder: string; host: string; pid: number; heartbeatAt: number };
type Call = { op: string; body: Body; status: number; code?: string };

/**
 * A front door over an in-memory store whose lease rows behave as the release's SQL store keeps
 * them: a claim takes a missing or expired row, a heartbeat refreshes only its holder's row, a
 * claimed write needs its holder's row, and an unclaimed write is refused while another holder's
 * row is fresh. Time is the wall clock, as the database's is.
 */
function leaseStore() {
  const broker = stubBroker(3600);
  const rows = new Map<string, Row>();
  const files = new Map<string, string>();
  const calls: Call[] = [];
  /** Holders whose heartbeats fail as a store outage would, so their leases lapse. */
  const unreachable = new Set<string>();
  /** Sessions another principal owns: their claims answer 404. */
  const othersSessions = new Set<string>();
  let failClaims = 0;
  const fresh = (row: Row) =>
    Date.now() - row.heartbeatAt < EXPIRY_MS && row.heartbeatAt <= Date.now() + EXPIRY_MS;
  const answer = (call: Call, response: Response) => {
    call.status = response.status;
    calls.push(call);
    return response;
  };
  const refuse = (call: Call, status: number, code: string, extra: Body = {}) => {
    call.code = code;
    return answer(call, Response.json({ code, message: code, ...extra }, { status }));
  };
  const fenceRefusal = (body: Body, paths: string[]): string | undefined => {
    const fence = body.fence as Fence | undefined;
    const leases =
      fence?.leases ??
      paths.flatMap((path) => {
        const sessionId = sessionLeaseId(path);
        return sessionId ? [{ sessionId, claimed: false }] : [];
      });
    for (const { sessionId, claimed } of leases) {
      const row = rows.get(sessionId);
      if (
        claimed ? row?.holder !== fence?.holder : row && row.holder !== fence?.holder && fresh(row)
      )
        return sessionId;
    }
    return undefined;
  };
  const door = frontDoor(broker, servers, async (request) => {
    const op = new URL(request.url).pathname.slice("/v1/".length);
    const body = (await request.json()) as Body;
    const call: Call = { op, body, status: 0 };
    const sessionId = body.sessionId as string;
    const holder = body.holder as string;
    switch (op) {
      case "index":
        return answer(call, Response.json({ entries: [] }));
      case "slices": {
        const content = files.get(body.path as string);
        if (content === undefined) return answer(call, Response.json({ found: false }));
        const bytes = Buffer.from(content);
        return answer(
          call,
          Response.json({
            found: true,
            size: bytes.length,
            head: bytes.subarray(0, body.prefixBytes as number).toString("base64"),
            tail: "",
          })
        );
      }
      case "claim": {
        if (failClaims > 0) {
          failClaims--;
          return refuse(call, 503, "STORE_UNAVAILABLE");
        }
        if (othersSessions.has(sessionId)) return refuse(call, 404, "ENOENT");
        const row = rows.get(sessionId);
        if (row && row.holder !== holder && fresh(row)) {
          return refuse(call, 409, "LEASE_HELD", {
            host: row.host,
            pid: row.pid,
            heartbeatAt: row.heartbeatAt,
          });
        }
        const now = Date.now();
        rows.set(sessionId, {
          holder,
          host: body.host as string,
          pid: body.pid as number,
          heartbeatAt: now,
        });
        return answer(call, Response.json({ acquiredAt: now, heartbeatAt: now }));
      }
      case "heartbeat": {
        if (unreachable.has(holder)) return refuse(call, 503, "STORE_UNAVAILABLE");
        const row = rows.get(sessionId);
        if (row?.holder !== holder) return refuse(call, 409, "LEASE_LOST", { sessionId });
        row.heartbeatAt = Date.now();
        return answer(call, Response.json({ heartbeatAt: row.heartbeatAt }));
      }
      case "release":
        if (rows.get(sessionId)?.holder === holder) rows.delete(sessionId);
        return answer(call, Response.json({}));
      case "lease": {
        const row = rows.get(sessionId);
        return answer(
          call,
          Response.json(
            row
              ? {
                  held: true,
                  host: row.host,
                  pid: row.pid,
                  heartbeatAt: row.heartbeatAt,
                  mine: true,
                  stale: !fresh(row),
                }
              : { held: false }
          )
        );
      }
      case "write":
      case "append":
      case "move": {
        const paths =
          op === "move" ? [body.src as string, body.dst as string] : [body.path as string];
        const refused = fenceRefusal(body, paths);
        if (refused) return refuse(call, 409, "LEASE_LOST", { sessionId: refused });
        if (op === "write") files.set(body.path as string, body.content as string);
        if (op === "append") {
          const path = body.path as string;
          files.set(path, (files.get(path) ?? "") + (body.lines as string[]).join(""));
        }
        if (op === "move") {
          files.set(body.dst as string, files.get(body.src as string) ?? "");
          files.delete(body.src as string);
        }
        return answer(call, Response.json({}));
      }
      default:
        throw new Error(`unexpected operation ${op}`);
    }
  });

  async function storage(postmortem: FakePostmortem = fakePostmortem()) {
    const createStorage = await loadProvider();
    const host = testHost(
      { ...podEnvironment(broker.url), OMP_SESSION_FRONT_DOOR_URL: door.url },
      postmortem
    );
    return createStorage(host, { lease: { expiryMs: EXPIRY_MS, heartbeatMs: HEARTBEAT_MS } });
  }

  return {
    rows,
    files,
    calls,
    unreachable,
    othersSessions,
    failNextClaim() {
      failClaims++;
    },
    storage,
    of(op: string, holder?: string) {
      return calls.filter(
        (call) => call.op === op && (holder === undefined || call.body.holder === holder)
      );
    },
    writesOf(op: string, holder: string) {
      return calls.filter(
        (call) => call.op === op && (call.body.fence as Fence | undefined)?.holder === holder
      );
    },
  };
}

function claims(storage: FakeIndexedSessionStorage) {
  const {
    claimSession,
    acquireSessionClaim,
    sessionClaimLost,
    sessionClaimHolder,
    retargetWriterClaim,
    releaseHeldClaims,
  } = storage;
  if (
    !claimSession ||
    !acquireSessionClaim ||
    !sessionClaimLost ||
    !sessionClaimHolder ||
    !retargetWriterClaim ||
    !releaseHeldClaims
  ) {
    throw new Error("the provider's storage does not claim sessions");
  }
  return {
    claimSession,
    acquireSessionClaim,
    sessionClaimLost,
    sessionClaimHolder,
    retargetWriterClaim,
    releaseHeldClaims,
  };
}

function session(dir = "/sessions") {
  const id = randomUUID();
  return {
    id,
    file: `${dir}/2026-12-20T10-00-00-000Z_${id}.jsonl`,
    header: `${JSON.stringify({ type: "session", id })}\n`,
  };
}

describe("front-door session leases", () => {
  test(
    "a stale writer is refused after another holder takes over, and the new holder writes",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const a = await store.storage();
      const b = await store.storage();
      const { id, file, header } = session();
      let lostA = 0;
      const releaseA = await claims(a).acquireSessionClaim(id, file, {
        writer: true,
        onLost: () => lostA++,
      });
      expect(releaseA).toBeInstanceOf(Function);
      const holderA = store.rows.get(id)?.holder ?? "";
      expect(holderA).toMatch(/^[0-9a-f]{32}$/);
      await a.writeFull(file, header, 1);
      expect(store.writesOf("write", holderA).map((call) => call.body.fence)).toEqual([
        { holder: holderA, leases: [{ sessionId: id, claimed: true }] },
      ]);

      // A's heartbeats stop reaching the store; B waits for A's lease to expire and takes it over.
      store.unreachable.add(holderA);
      const waits: unknown[] = [];
      const releaseB = await claims(b).acquireSessionClaim(id, file, {
        writer: true,
        waitMs: 5000,
        onWait: (holder) => waits.push(holder),
      });
      expect(releaseB).toBeInstanceOf(Function);
      const holderB = store.rows.get(id)?.holder;
      expect(holderB).not.toBe(holderA);
      expect(waits).toEqual([{ host: hostname(), pid: process.pid }]);

      const refused = await a
        .appendBatch(file, ['{"from":"a"}\n'], 2)
        .catch((error: unknown) => error);
      expect(refused).toBeInstanceOf(SessionLeaseLostError);
      expect(refused).toMatchObject({ path: file, sessionId: id });
      expect(
        store
          .writesOf("append", holderA)
          .map(({ body, status, code }) => ({ fence: body.fence, status, code }))
      ).toEqual([
        {
          fence: { holder: holderA, leases: [{ sessionId: id, claimed: true }] },
          status: 409,
          code: "LEASE_LOST",
        },
      ]);
      expect(claims(a).sessionClaimLost(id)).toBe(true);
      await until("A's onLost to hear the loss", () => lostA === 1);

      await b.appendBatch(file, ['{"from":"b"}\n'], 3);
      expect(store.files.get(file)).toBe(`${header}{"from":"b"}\n`);
      releaseA?.();
      releaseB?.();
    },
    ROW_GUARD_MS
  );

  test(
    "a live lease held elsewhere refuses the claim, and an unclaimed write to its session",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const b = await store.storage();
      const a = await store.storage();
      const { id, file, header } = session();
      const releaseB = await claims(b).acquireSessionClaim(id, file, { writer: true });
      expect(releaseB).toBeInstanceOf(Function);
      await b.writeFull(file, header, 1);

      expect(await claims(a).acquireSessionClaim(id, file)).toBeNull();
      expect(store.of("lease")).toEqual([]);

      const waits: unknown[] = [];
      const started = performance.now();
      expect(
        await claims(a).acquireSessionClaim(id, file, {
          waitMs: 1500,
          onWait: (holder) => waits.push(holder),
        })
      ).toBeNull();
      expect(performance.now() - started).toBeGreaterThanOrEqual(1400);
      expect(waits).toEqual([{ host: hostname(), pid: process.pid }]);
      expect(await claims(a).sessionClaimHolder(id)).toEqual({
        host: hostname(),
        pid: process.pid,
      });

      // The optimistic claim answers at once and hears later that another holder has the session.
      const lost = Promise.withResolvers<void>();
      const release = claims(a).claimSession(id, file, { onLost: () => lost.resolve() });
      expect(release).toBeInstanceOf(Function);
      await settled("A's onLost to hear that B holds the session", lost.promise);
      expect(claims(a).sessionClaimLost(id)).toBe(true);
      const sent = store.calls.length;
      const refused = await a.writeFull(file, "lost\n", 4).catch((error: unknown) => error);
      expect(refused).toBeInstanceOf(SessionLeaseLostError);
      expect(store.calls.slice(sent).filter((call) => call.op === "write")).toEqual([]);
      release?.();

      // A store that claims nothing still fences its write against the live lease of the session.
      const c = await store.storage();
      const unclaimed = await c.writeFull(file, "unclaimed\n", 5).catch((error: unknown) => error);
      expect(unclaimed).toBeInstanceOf(SessionLeaseLostError);
      expect(unclaimed).toMatchObject({ path: file, sessionId: id });
      const [fenced] = store.of("write").filter((call) => call.body.content === "unclaimed\n");
      expect(fenced?.body.fence).toMatchObject({ leases: [{ sessionId: id, claimed: false }] });
      expect(store.files.get(file)).toBe(header);
      releaseB?.();
    },
    ROW_GUARD_MS
  );

  test(
    "heartbeats keep the lease, and a release hands it over at once",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const a = await store.storage();
      const b = await store.storage();
      const { id, file, header } = session();
      const release = await claims(a).acquireSessionClaim(id, file, { writer: true });
      const claimedAt = performance.now();
      const holderA = store.rows.get(id)?.holder ?? "";
      const answered = () => store.of("heartbeat", holderA).filter((call) => call.status === 200);
      await until("six answered heartbeats from A", () => answered().length >= 6);
      // Without its heartbeats A's lease would have expired by now.
      expect(performance.now() - claimedAt).toBeGreaterThan(EXPIRY_MS);
      expect(store.of("heartbeat", holderA)).toHaveLength(answered().length);
      expect(store.rows.get(id)?.holder).toBe(holderA);
      expect(await claims(b).acquireSessionClaim(id, file)).toBeNull();
      await a.writeFull(file, header, 1);

      release?.();
      await until(
        "A's release to reach the store",
        () => store.of("release", holderA).length === 1
      );
      expect(a.confirmed).toContain(file);
      expect(store.rows.has(id)).toBe(false);
      const beats = store.of("heartbeat", holderA).length;
      await span(
        3 * HEARTBEAT_MS,
        "a heartbeat that does not come raises no event: three intervals of the stopped timer pass without one"
      );
      expect(store.of("heartbeat", holderA)).toHaveLength(beats);
      expect(await claims(b).acquireSessionClaim(id, file)).toBeInstanceOf(Function);
    },
    ROW_GUARD_MS
  );

  test(
    "a heartbeat that finds the lease taken marks the claim lost before any write",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const a = await store.storage();
      const { id, file } = session();
      const lost = Promise.withResolvers<void>();
      await claims(a).acquireSessionClaim(id, file, { writer: true, onLost: () => lost.resolve() });
      store.rows.set(id, { holder: "another", host: "elsewhere", pid: 7, heartbeatAt: Date.now() });
      await settled("A's onLost to hear the heartbeat find the lease taken", lost.promise);
      expect(claims(a).sessionClaimLost(id)).toBe(true);
      const refused = await a.writeFull(file, "x\n", 1).catch((error: unknown) => error);
      expect(refused).toBeInstanceOf(SessionLeaseLostError);
      expect(store.of("write")).toEqual([]);
    },
    ROW_GUARD_MS
  );

  test(
    "a move carries the claim to its destination and fences both sessions it spans",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const a = await store.storage();
      const { id, file: src, header } = session();
      const dst = `/moved/2026-12-20T10-00-00-000Z_${id}.jsonl`;
      const other = session("/other");
      const release = await claims(a).acquireSessionClaim(id, src, { writer: true });
      const holder = store.rows.get(id)?.holder ?? "";
      await a.writeFull(src, header, 1);
      await a.move(src, dst, 2);
      expect(a.backend.claimsPath?.(src)).toBe(false);
      expect(a.backend.claimsPath?.(dst)).toBe(true);
      expect(a.evicted).toContain(src);
      claims(a).retargetWriterClaim(id, dst);
      await a.appendBatch(dst, ['{"moved":true}\n'], 3);
      await a.move(dst, other.file, 4);
      expect(store.writesOf("move", holder).map((call) => call.body.fence)).toEqual([
        { holder, leases: [{ sessionId: id, claimed: true }] },
        {
          holder,
          leases: [
            { sessionId: id, claimed: true },
            { sessionId: other.id, claimed: false },
          ],
        },
      ]);
      expect(store.writesOf("append", holder).map((call) => call.body.fence)).toEqual([
        { holder, leases: [{ sessionId: id, claimed: true }] },
      ]);

      // One writer per session in a store; a handover at the writer's own file shares its slot.
      expect(claims(a).claimSession(id, other.file, { writer: true })).toBeNull();
      claims(a).retargetWriterClaim(id, other.file);
      const handover = claims(a).claimSession(id, other.file, { writer: true, handover: true });
      expect(handover).toBeInstanceOf(Function);
      handover?.();
      release?.();
    },
    ROW_GUARD_MS
  );

  test(
    "an exit and an exclusive stop give back every claim the store holds",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const postmortem = fakePostmortem();
      const a = await store.storage(postmortem);
      const first = session();
      const second = session();
      await claims(a).acquireSessionClaim(first.id, first.file, { writer: true });
      await claims(a).acquireSessionClaim(second.id, second.file);
      expect(
        postmortem.registrations.map(({ options, cancelled }) => ({ options, cancelled }))
      ).toEqual([
        { options: { exitOnly: true, afterOthers: true, deadlineMs: 2250 }, cancelled: false },
      ]);
      await postmortem.registrations[0]?.callback();
      expect(store.rows.has(first.id)).toBe(false);
      expect(store.rows.has(second.id)).toBe(false);
      expect(postmortem.registrations[0]?.cancelled).toBe(true);

      const b = await store.storage();
      const third = session();
      await claims(b).acquireSessionClaim(third.id, third.file, { writer: true });
      await claims(b).releaseHeldClaims();
      expect(store.rows.has(third.id)).toBe(false);
    },
    ROW_GUARD_MS
  );

  test(
    "a claim refuses at once a path holding another session and a session another principal owns",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const a = await store.storage();
      const { id, file } = session();
      store.files.set(file, `${JSON.stringify({ type: "session", id: randomUUID() })}\n`);
      let started = performance.now();
      expect(await claims(a).acquireSessionClaim(id, file, { waitMs: 3000 })).toBeNull();
      expect(performance.now() - started).toBeLessThan(1000);
      expect(store.of("claim")).toEqual([]);

      const owned = session();
      store.othersSessions.add(owned.id);
      started = performance.now();
      expect(
        await claims(a).acquireSessionClaim(owned.id, owned.file, { waitMs: 3000 })
      ).toBeNull();
      expect(performance.now() - started).toBeLessThan(1000);
      expect(store.of("claim").map((call) => call.code)).toEqual(["ENOENT"]);
      expect(store.of("lease")).toEqual([]);
    },
    ROW_GUARD_MS
  );

  test(
    "a claim the store could not answer counts as held, and the first write claims again",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      const store = leaseStore();
      const a = await store.storage();
      const { id, file, header } = session();
      store.failNextClaim();
      const release = await claims(a).acquireSessionClaim(id, file, { writer: true });
      expect(release).toBeInstanceOf(Function);
      expect(store.rows.has(id)).toBe(false);
      await a.writeFull(file, header, 1);
      expect(store.of("claim").map((call) => call.status)).toEqual([503, 200]);
      const holder = store.rows.get(id)?.holder ?? "";
      expect(store.writesOf("write", holder).map((call) => call.body.fence)).toEqual([
        { holder, leases: [{ sessionId: id, claimed: true }] },
      ]);
      release?.();
    },
    ROW_GUARD_MS
  );
});
