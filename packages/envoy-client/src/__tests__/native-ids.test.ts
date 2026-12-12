import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  agentSubject,
  buildServiceFrame,
  decodeCatchup,
  decodeFrame,
  encodeCatchup,
  NATS_MSG_ID_HEADER,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { headers, type NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { IDENTITY_I, OWN_MAILBOX, sessionCopyHeaders } from "../../test/native/frame-builders";
import { hostStandIn } from "../../test/native/host-stand-in";
import {
  envelopeBody,
  notificationsOn,
  PROJECT,
  sessionUser,
  startSession,
} from "../../test/native/session-harness";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline } from "../../test/nats-server";
import { CatchupClient } from "../native/catchup-client";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes, type RandomBytes, type RandomId128, randomId128 } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import type { NativeSession } from "../native/session";

test("an id is the 16 bytes its source gave, as 32 lowercase hexadecimal characters", () => {
  const asked: number[] = [];
  const id = randomId128((into) => {
    asked.push(into.length);
    into.set([
      0x00, 0x01, 0x0a, 0x7f, 0x80, 0xab, 0xcd, 0xef, 0xf0, 0x10, 0x20, 0x30, 0x40, 0x50, 0x60,
      0xff,
    ]);
  });
  expect(asked).toEqual([16]);
  expect<string>(id).toBe("00010a7f80abcdeff0102030405060ff");
});

test("the default source draws a new id each time", () => {
  const ids = new Set(Array.from({ length: 64 }, () => randomId128()));
  expect(ids.size).toBe(64);
  for (const id of ids) expect(id).toMatch(/^[0-9a-f]{32}$/);
});

test("the contracts take an id as a catch-up request id, a publication id and a frame's request", () => {
  const id = randomId128();
  const tail = encodeCatchup("CatchupTailRequest", { request_id: id });
  expect(decodeCatchup("CatchupTailRequest", tail).request_id).toBe(id);
  const reserve = encodeCatchup("CatchupReserveRequest", {
    request_id: randomId128(),
    publication_id: id,
    source: "agent",
  });
  expect(decodeCatchup("CatchupReserveRequest", reserve).publication_id).toBe(id);
  const frame = buildServiceFrame({
    kind: "catchup",
    stored: { subject: OWN_MAILBOX, sequence: 2n, storedAtNs: 1n, headers: sessionCopyHeaders(2n) },
    readStreamId: IDENTITY_I,
    requestId: id,
    lastSequence: 1n,
  });
  expect(frame.ok).toBe(true);
  const decoded = frame.ok ? decodeFrame(frame.value) : undefined;
  expect(decoded?.ok && decoded.value.catchup_request_id).toBe(id);
});

// libs-v-ids-ts on the three-server cluster with the catch-up stand-in: a test session takes
// first the ids a predicting library would give session A, and A's sends and catch-up requests
// are still stored and served under their own. No case publishes a catch-up request into a
// stream: the stand-in keeps each request it serves in memory, under the key the catch-up service
// stores it under. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-ids.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-ids-host");

/** Session A, whose ids the test session takes first. */
const A_SEND = sessionUser("sess-ids-a-send");
const A_CATCHUP = sessionUser("sess-ids-a-catchup");
const A_DRAWS = sessionUser("sess-ids-a-draws");
/** The test session. */
const TAKER = sessionUser("sess-ids-taker");

const CLOSE_MS = 5_000;
const START_MS = 1_800_000_000_000;

/** How many of A's coming draws the test session takes: more than A draws between the take and
 *  the catch-up request the row reads, so that request's id is among them. */
const TAKEN = 32;

/**
 * The publication id a library that derives it would give session `sid`'s context `ctx` for its
 * `count`-th send: 128 bits of SHA-256 over the session id, the context and the counter, written
 * as the random ids are, so a reservation could carry it.
 */
function derivedPublicationId(sid: string, ctx: string, count: number): string {
  return new Bun.CryptoHasher("sha256").update(`${sid}.${ctx}.${count}`).digest("hex").slice(0, 32);
}

/** The platform's random source, read ahead: `upcoming(n)` names, as ids, the next `n` draws it
 *  will give its caller, none of which the caller chose. */
function readAhead(): { readonly random: RandomBytes; upcoming(count: number): string[] } {
  const ahead: Uint8Array[] = [];
  const fill = (count: number) => {
    while (ahead.length < count) ahead.push(crypto.getRandomValues(new Uint8Array(16)));
  };
  return {
    random: (into) => {
      fill(1);
      const next = ahead.shift() as Uint8Array;
      if (into.length !== next.length) throw new RangeError(`a draw of ${into.length} bytes`);
      into.set(next);
    },
    upcoming: (count) => {
      fill(count);
      return ahead.slice(0, count).map((bytes) => randomId128((into) => into.set(bytes)));
    },
  };
}

describe.skipIf(!nativeClusterEnabled)("ids no session can take", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [A_SEND, A_CATCHUP, A_DRAWS, TAKER],
  });
  const open: NatsConnection[] = [];
  const sessions: NativeSession[] = [];
  const inboxes: ContextInbox[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  const STOP_HOOK_MS = CLOSE_MS + NATS_STOP_HOOK_MS;

  beforeAll(async () => {
    const deadline = natsHookDeadline(NATS_START_HOOK_MS);
    await cluster.start(deadline);
    const store = async (user: "harness" | "catchup") => {
      const connection = await cluster.connectStore(user, {
        timeout: Math.max(1, deadline - performance.now()),
      });
      open.push(connection);
      return connection;
    };
    harness = await store("harness");
    catchup = await catchupStandIn({ connection: await store("catchup") });
  }, NATS_START_HOOK_MS);

  afterEach(async () => {
    for (const inbox of inboxes.splice(0)) inbox.close();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  afterAll(async () => {
    const deadline = natsHookDeadline(STOP_HOOK_MS);
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await catchup?.close().catch(() => {});
    await Promise.all(open.map((connection) => connection.close().catch(() => {})));
    await cluster.stop(deadline);
  }, STOP_HOOK_MS);

  /** The test session's own catch-up client, on its own context inbox and connection. */
  async function takerClient(): Promise<CatchupClient> {
    const connection = await cluster.connectSession(TAKER.sid, TAKER.ctx);
    open.push(connection);
    const inbox = new ContextInbox({
      connection,
      session: TAKER.sid,
      context: TAKER.ctx,
      clock: drivenClock(START_MS),
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    await connection.flush();
    return new CatchupClient({
      inbox,
      session: TAKER.sid,
      context: TAKER.ctx,
      periods: nativePeriods(),
      random: cryptoRandomBytes,
    });
  }

  test("A's send stores under its own publication id although the test session first published under the id a derived-id library would give it, and its publish again stores nothing more", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const subject = agentSubject(PROJECT, "sess-ids-recipient");
    const taker = await cluster.connectSession(TAKER.sid, TAKER.ctx);
    open.push(taker);
    const taken = derivedPublicationId(A_SEND.sid, A_SEND.ctx, 1);
    const block = headers();
    block.set(NATS_MSG_ID_HEADER, taken);
    const ack = await taker.request(subject, envelopeBody(subject, TAKER.sid), {
      headers: block,
      timeout: timeLeft(),
    });
    expect(ack.json()).toMatchObject({ stream: "ENVOY_NOTIFICATIONS" });

    const session = await startSession({ cluster, user: A_SEND, clock, host });
    sessions.push(session);
    const result = session.prepareSend(subject, envelopeBody(subject, A_SEND.sid));
    if (result.type !== "prepared") throw new Error("A's body was refused");
    const { send } = result;
    expect(send.publicationId).not.toBe(taken);
    const outcome = await settled("A's send", send.publish());
    expect(outcome).toMatchObject({ type: "stored" });
    expect(await settled("A's publish again", send.publish())).toMatchObject({
      type: "duplicate",
      resend: true,
    });
    expect((await notificationsOn(harness, subject)).map((message) => message.msgId)).toEqual([
      taken,
      send.publicationId,
    ]);
  });

  test("A's catch-up request and the test session's request with the same request id, sent first through the test session's own endpoint, are both served, each kept under its own authenticated session and context", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const source = readAhead();
    const periods = nativePeriods({ heartbeatMs: 60_000, presenceMs: 24 * 60 * 60 * 1000 });
    const session = await startSession({
      cluster,
      user: A_CATCHUP,
      clock,
      host,
      periods,
      random: source.random,
    });
    sessions.push(session);
    const ofA = (verb: string) =>
      catchup.requests.filter(
        (record) =>
          record.verb === verb && record.sid === A_CATCHUP.sid && record.ctx === A_CATCHUP.ctx
      );
    await until("A's first read", () => ofA("catchup").length > 0);
    const tails = ofA("tail").length;

    // The test session takes A's coming ids first, each a tail request of its own context.
    const ids = source.upcoming(TAKEN);
    const taker = await takerClient();
    for (const id of ids) {
      // The test session names an id of its choosing, which the library's own API never lets
      // a caller do: only this cast makes one.
      const outcome = await settled(
        "the test session's request",
        taker.send("tail", id as RandomId128, {})
      );
      expect(outcome).toMatchObject({ type: "answer", value: { result: expect.any(Object) } });
    }

    clock.advance(periods.heartbeatMs);
    const [heartbeat] = await until("A's heartbeat tail check", () => {
      const next = ofA("tail").slice(tails);
      return next.length > 0 && next;
    });
    const id = heartbeat?.request?.request_id ?? "";
    expect(ids).toContain(id);
    expect(heartbeat?.duplicateOf).toBeUndefined();
    expect(catchup.stored.filter((request) => request.requestId === id)).toEqual([
      { verb: "tail", sid: TAKER.sid, ctx: TAKER.ctx, requestId: id },
      { verb: "tail", sid: A_CATCHUP.sid, ctx: A_CATCHUP.ctx, requestId: id },
    ]);
  });

  test("10,000 publication ids and 10,000 catch-up request ids drawn from the default random source hold no repeat", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({
      cluster,
      user: A_DRAWS,
      clock,
      host,
      random: cryptoRandomBytes,
    });
    sessions.push(session);
    const subject = agentSubject(PROJECT, "sess-ids-recipient");
    const body = envelopeBody(subject, A_DRAWS.sid);
    const client = await takerClient();
    const drawn = new Set<string>();
    for (let index = 0; index < 10_000; index += 1) {
      const result = session.prepareSend(subject, body);
      if (result.type !== "prepared") throw new Error("the body was refused");
      drawn.add(result.send.publicationId);
      drawn.add(client.newRequestId());
    }
    expect(drawn.size).toBe(20_000);
    expect([...drawn].filter((id) => !/^[0-9a-f]{32}$/.test(id))).toEqual([]);
  });
});
