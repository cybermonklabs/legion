import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  buildServiceFrame,
  decodeCatchup,
  decodeFrame,
  encodeCatchup,
  NATS_MSG_ID_HEADER,
  sourcePublicationId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { headers, type NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { IDENTITY_I, OWN_MAILBOX, sessionCopyHeaders } from "../../test/native/frame-builders";
import { hostStandIn } from "../../test/native/host-stand-in";
import { otherTest, takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  envelopeBody,
  notificationsOn,
  PROJECT,
  START_MS,
  sessionUser,
  startSession,
} from "../../test/native/session-harness";
import { CatchupClient } from "../native/catchup-client";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes, type RandomBytes, type RandomId128, randomId128 } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import type { NativeSession } from "../native/session";

otherTest("an id is the 16 bytes its source gave, as 32 lowercase hexadecimal characters", () => {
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

otherTest("the default source draws a new id each time", () => {
  const ids = new Set(Array.from({ length: 64 }, () => randomId128()));
  expect(ids.size).toBe(64);
  for (const id of ids) expect(id).toMatch(/^[0-9a-f]{32}$/);
});

otherTest(
  "the contracts take an id as a catch-up request id, a publication id and a frame's request",
  () => {
    const id = randomId128();
    const tail = encodeCatchup("CatchupTailRequest", { request_id: id });
    expect(decodeCatchup("CatchupTailRequest", tail).request_id).toBe(id);
    // Fan-out and catch-up read a copy's publication id from its Nats-Msg-Id this way.
    expect(sourcePublicationId(id, IDENTITY_I, 1n)).toEqual({
      publicationId: { kind: "msg_id", text: id },
      msgIdRefused: false,
    });
    const frame = buildServiceFrame({
      kind: "catchup",
      stored: {
        subject: OWN_MAILBOX,
        sequence: 2n,
        storedAtNs: 1n,
        headers: sessionCopyHeaders(2n),
      },
      readStreamId: IDENTITY_I,
      requestId: id,
      lastSequence: 1n,
    });
    expect(frame.ok).toBe(true);
    const decoded = frame.ok ? decodeFrame(frame.value, new Uint8Array()) : undefined;
    expect(decoded?.ok && decoded.value.catchup_request_id).toBe(id);
  }
);

// Ids no session can take, on the three-server cluster with the catch-up service
// (test/native/catchup-service.ts): a test session takes first the ids a predicting library would
// give session A, and A's sends and catch-up requests are still stored and served under their own.
// The service stores each catch-up read on its work queue under the authenticated session and
// context of its subject with its request id, which the rig's observer of the queue reads. Run it
// alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-ids.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-ids-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

/** Session A, whose ids the test session takes first. */
const A_SEND = sessionUser("sess-ids-a-send");
const A_CATCHUP = sessionUser("sess-ids-a-catchup");
const A_DRAWS = sessionUser("sess-ids-a-draws");
/** A session that sends while the service has no sender rate. */
const UNRATED = sessionUser("sess-ids-unrated");
/** The test session. */
const TAKER = sessionUser("sess-ids-taker");

/** How many of A's coming draws the test session takes: more than A draws from its start to its
 *  first catch-up read, so that read's id is among them. */
const TAKEN = 32;

/**
 * The publication id a library that derives it would give session `sid`'s context `ctx` for its
 * `count`-th send: 128 bits of SHA-256 over the session id, the context and the counter, written
 * as the random ids are, so a send could publish it as its Nats-Msg-Id.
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

(takesServiceRows ? catchupGate.describe : describe.skip)("ids no session can take", () => {
  const service = catchupService(clusterDirectory);
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [A_SEND, A_CATCHUP, A_DRAWS, UNRATED, TAKER],
    catchup: service,
  });
  const sessions: NativeSession[] = [];
  const inboxes: ContextInbox[] = [];
  let harness: NatsConnection;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    },
  });

  afterEach(async () => {
    for (const inbox of inboxes.splice(0)) inbox.close();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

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
    expect(ack.json()).toMatchObject({ stream: NOTIFICATIONS_STREAM });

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

  test("with no sender rate set, each send asks catch-up for its charge, also after one was answered uncounted: the service takes no token, writes nothing and answers uncounted, and the send is stored on that answer", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({ cluster, user: UNRATED, clock, host });
    sessions.push(session);
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const budgets = async () => (await jsm.streams.info("KV_envoy_sender_budget")).state.last_seq;
    const before = await budgets();
    const subject = agentSubject(PROJECT, "sess-ids-unrated-recipient");
    for (const sent of [1, 2]) {
      const result = session.prepareSend(subject, envelopeBody(subject, UNRATED.sid));
      if (result.type !== "prepared") throw new Error("the body was refused");
      expect(await settled("the send", result.send.publish())).toMatchObject({
        type: "stored",
        counted: false,
      });
      const answer = await until("the charge's answer", () => {
        return service.requestsOf("charge", UNRATED)[sent - 1]?.answer;
      });
      expect(decodeCatchup("CatchupChargeAnswer", answer)).toMatchObject({
        result: { counted: false },
      });
      expect(service.requestsOf("charge", UNRATED)).toHaveLength(sent);
    }
    expect(await budgets()).toBe(before);
    expect(await notificationsOn(harness, subject)).toHaveLength(2);
  });

  test("A's catch-up request and the test session's request with the same request id, sent first through the test session's own endpoint, are both served, each stored under its own authenticated session and context", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const source = readAhead();
    const periods = nativePeriods({ heartbeatMs: 60_000, presenceMs: 24 * 60 * 60 * 1000 });
    const { plan } = await service.layout();
    const queueOf = (user: NativeSessionUser) =>
      plan.queue_subjects.replace("*.*", `${user.sid}.${user.ctx}`);

    // The test session's context is registered first, by a session of its own that reads once and
    // closes, so the service serves the test session's reads with a result.
    const registering = await startSession({
      cluster,
      user: TAKER,
      clock,
      host: hostStandIn({ directory: hostDirectory(), now: () => clock.now() }),
      periods,
    });
    sessions.push(registering);
    await until("the test session's context registered and read", () =>
      service.requestsOf("catchup", TAKER).some((read) => read.answer !== undefined)
    );
    await registering.close();

    // The test session takes A's coming ids first, each a catch-up read of its own context, which
    // the service stores on the work queue as it stores A's.
    const ids = source.upcoming(TAKEN);
    const taker = await takerClient();
    const mailboxStreamId = await cluster.mailboxStreamId();
    for (const id of ids) {
      const outcome = await until("the test session's request served", async () => {
        // The test session names an id of its choosing, which the library's own API never lets
        // a caller do: only this cast makes one.
        const sent = await taker.send("catchup", id as RandomId128, {
          mailbox_stream_id: mailboxStreamId,
          read_seq: 0,
        });
        // The context's one queue subject refuses a store while the read before it is not yet
        // acknowledged, which the service answers unavailable.
        const refused =
          sent.type === "answer" &&
          "refusal" in sent.value &&
          sent.value.refusal.code === "unavailable";
        return !refused && sent;
      });
      expect(outcome).toMatchObject({ type: "answer", value: { result: expect.any(Object) } });
    }

    const session = await startSession({
      cluster,
      user: A_CATCHUP,
      clock,
      host,
      periods,
      random: source.random,
    });
    sessions.push(session);
    const read = await until("A's first read answered", () => {
      const [first] = service.requestsOf("catchup", A_CATCHUP);
      return first?.answer !== undefined && first;
    });
    const id = read.requestId ?? "";
    expect(ids).toContain(id);
    // An endpoint that stored a request under its request id alone would find A's store a
    // duplicate of the test session's and answer A's read unavailable, which loses it.
    expect(decodeCatchup("CatchupCatchupAnswer", read.answer ?? "")).toMatchObject({
      request_id: id,
      result: expect.any(Object),
    });
    expect(service.queued.filter((store) => store.requestId === id)).toEqual([
      {
        subject: queueOf(TAKER),
        msgId: `${TAKER.sid}.${TAKER.ctx}.${id}`,
        sid: TAKER.sid,
        ctx: TAKER.ctx,
        requestId: id,
      },
      {
        subject: queueOf(A_CATCHUP),
        msgId: `${A_CATCHUP.sid}.${A_CATCHUP.ctx}.${id}`,
        sid: A_CATCHUP.sid,
        ctx: A_CATCHUP.ctx,
        requestId: id,
      },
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
