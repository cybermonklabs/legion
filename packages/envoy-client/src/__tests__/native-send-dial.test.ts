import { afterEach, describe, expect, test } from "bun:test";
import {
  agentSubject,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_PRESENCE_BUCKET,
  encodeCatchup,
  NATS_MSG_ID_HEADER,
  nativePositionKeySubject,
  presenceKeySubject,
  sessionReplyPrefix,
  sessionServiceSubject,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect as natsConnect } from "@nats-io/transport-node";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  kvStream,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  nativeClusterEnabled,
  readStream,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { hostStandIn } from "../../test/native/host-stand-in";
import {
  CATCHUP_START_MS,
  clusterHooks,
  envelopeBody,
  notificationsOn,
  PRESENCE,
  PROJECT,
  START_MS,
  sessionUser,
  startSession,
  TOKEN,
  UNANSWERED_ROLE_READS,
} from "../../test/native/session-harness";
import { natsFailureReason } from "../errors";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativeHost } from "../native/host";
import { cryptoRandomBytes, randomId128 } from "../native/ids";
import type { PreparedSend, PreparedSendResult, SenderBudget } from "../native/publish";
import { type NativeSession, startNativeSession } from "../native/session";
import { NATS_DIAL_PLAN, type NatsDialPlan } from "../nats-connection";
import { CLOSED_DIAL_REASONS, closedWith, outcomeOf } from "./driven-dial-clock";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";
import { type HeldNatsTimers, holdNatsTimers } from "./held-nats-timers";
import { connectResolving } from "./resolving-connect";

// A native session's sends and its dial: each send with its publication id, sender reservation
// and settle, the reservation's instance the settle names, the empty budget's retryable answer,
// and each request under the exact context inbox grant, on the three-server cluster with the
// catch-up stand-in; that presence puts and position writes carry no publication id; and the
// bounded dial of `nats-connection.ts`, each property proven through the native session's start,
// against the package's fake NATS servers and the cluster. Every period of the library is on a
// clock the row drives, and nats.js's own timers are held where a row reads a dial's bound. A
// session's presence writes are proven by native-session-clocks.test.ts ("the heartbeat's tail
// check and the presence put come at their own periods of the injected clock and at no other
// time", "a client with no instance id puts its presence under the missing key, and no id is
// made up for it"). Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-send-dial.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-send-host");

const SENDER = sessionUser("sess-send-sender");
const RATED = sessionUser("sess-send-rated");
const UNANSWERED = sessionUser("sess-send-unanswered");
const REUSED = sessionUser("sess-send-reused");
const GRANT = sessionUser("sess-send-grant");
const REDIAL = sessionUser("sess-send-redial");
const LATE = sessionUser("sess-send-late");
const REFUSED = sessionUser("sess-send-refused");
const LIMITED = sessionUser("sess-send-limited");
const KEYS = sessionUser("sess-send-keys");

/** One dial, with no redial. */
const ONCE: NatsDialPlan = { firstDelayMs: 0, maxDelayMs: 0, budgetMs: 0 };

/** Periods whose heartbeat and presence fall far past any move of a row's clock, so a move fires
 *  only the waits the row reads. */
function quietPeriods(): NativePeriods {
  return nativePeriods({ heartbeatMs: 24 * 60 * 60 * 1000, presenceMs: 24 * 60 * 60 * 1000 });
}

/** A recipient's direct mail subject of its own, so each row reads only its own sends. */
function recipientSubject(): string {
  return agentSubject(PROJECT, `sess-send-to-${randomId128().slice(0, 12)}`);
}

/** The send `result` prepared; the row fails when its body was refused. */
function prepared(result: PreparedSendResult): PreparedSend {
  if (result.type !== "prepared") {
    throw new Error(`the body was refused: ${JSON.stringify(result.refusal)}`);
  }
  return result.send;
}

describe.skipIf(!nativeClusterEnabled)("a native session's sends", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [SENDER, RATED, UNANSWERED, REUSED, GRANT, REDIAL, LATE, REFUSED, LIMITED, KEYS],
  });
  const sessions: NativeSession[] = [];
  const fakes: FakeNatsServer[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  /** The catch-up stand-in's own clock, which neither a session nor a host reads: a row moves it
   *  past a sender budget's wait or refill time. */
  let catchupNow = CATCHUP_START_MS;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup"), now: () => catchupNow });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(async () => {
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    for (const server of fakes.splice(0)) server.stop();
  });

  /** A session of `user` on a driven clock, registered, closed by the teardown. */
  async function begin(
    user: NativeSessionUser,
    options: {
      readonly senderBudget?: SenderBudget;
      readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
    } = {}
  ): Promise<{ readonly clock: DrivenClock; readonly session: NativeSession }> {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods: quietPeriods(),
      ...options,
    });
    sessions.push(session);
    await until(
      "the context's registration",
      () => catchup.requestsOf("register", user).length > 0
    );
    return { clock, session };
  }

  test("a send stores once under its publication id, the Nats-Msg-Id of the message, and a publish again after a lost acknowledgement keeps the id: the stream answers the resend as a duplicate", async () => {
    const { clock, session } = await begin(SENDER);
    const subject = recipientSubject();
    const send = prepared(session.prepareSend(subject, envelopeBody(subject, SENDER.sid)));
    expect<string>(send.publicationId).toMatch(/^[0-9a-f]{32}$/);
    // An unrated send publishes before publish() returns, so the clock's move here ends the wait
    // for its acknowledgement before the acknowledgement can arrive.
    const first = send.publish();
    clock.advance(quietPeriods().requestTimeoutMs);
    expect(await settled("the first publish", first)).toEqual({
      type: "unacknowledged",
      budget: { type: "uncounted" },
    });
    const stored = await until("the first publish's message", async () => {
      const messages = await notificationsOn(harness, subject);
      return messages.length > 0 && messages;
    });
    expect(stored.map((message) => message.msgId)).toEqual([send.publicationId]);
    const again = await settled("the publish again", send.publish());
    expect(again).toEqual({
      type: "duplicate",
      stream: NOTIFICATIONS_STREAM,
      seq: stored[0]?.seq,
      resend: true,
      budget: { type: "uncounted" },
    });
    expect(await notificationsOn(harness, subject)).toEqual(stored);
    // With no rate set, an agent's send that names a sender reserves nothing.
    expect(catchup.requestsOf("reserve", SENDER)).toEqual([]);
    expect(catchup.requestsOf("settle", SENDER)).toEqual([]);
  });

  test("with a rate set, an agent's send that names a sender reserves under its publication id and source before it publishes, and settles `stored` from the acknowledgement, naming the instance its reservation answered; a send of another source or with no sender reserves nothing", async () => {
    const { session } = await begin(RATED, { senderBudget: "rated" });
    const subject = recipientSubject();
    const send = prepared(session.prepareSend(subject, envelopeBody(subject, RATED.sid)));
    catchup.hold("reserve");
    const publishing = send.publish();
    await until("the reservation", () => catchup.requestsOf("reserve", RATED).length === 1);
    // The reservation's answer is held: nothing is published until it comes.
    expect(await notificationsOn(harness, subject)).toEqual([]);
    expect(catchup.release("reserve")).toBe(1);
    const outcome = await settled("the counted publish", publishing);
    const [stored] = await notificationsOn(harness, subject);
    expect(outcome).toEqual({
      type: "stored",
      stream: NOTIFICATIONS_STREAM,
      seq: stored?.seq,
      budget: { type: "settled", outcome: "stored", refunded: false },
    });
    expect(stored?.msgId).toBe(send.publicationId);
    const [reserve] = catchup.requestsOf("reserve", RATED).map((record) => record.request);
    expect(reserve).toEqual({
      request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
      publication_id: send.publicationId,
      source: "agent",
    });
    expect(reserve?.request_id).not.toBe(send.publicationId);
    // The counted reservation's answer named the instance the stand-in drew, and the settle names
    // it.
    const instance = catchup.reservations(RATED.sid)[0]?.instances[0];
    expect(instance).toMatch(/^[0-9a-f]{32}$/);
    expect(catchup.requestsOf("settle", RATED).map((record) => record.request)).toEqual([
      {
        request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
        publication_id: send.publicationId,
        instance,
        outcome: "stored",
      },
    ]);
    expect(catchup.reservations(RATED.sid)).toEqual([
      {
        sid: RATED.sid,
        publicationId: send.publicationId,
        source: "agent",
        reserves: 1,
        instances: [instance],
        settles: [{ outcome: "stored", instance }],
        refunded: false,
      },
    ]);

    for (const fields of [{ source: "dispatch" as const }, { sender: undefined }]) {
      const other = prepared(
        session.prepareSend(subject, envelopeBody(subject, RATED.sid, fields))
      );
      expect(await settled("an uncounted publish", other.publish())).toMatchObject({
        type: "stored",
        budget: { type: "uncounted" },
      });
    }
    expect(catchup.requestsOf("reserve", RATED)).toHaveLength(1);
    expect(catchup.requestsOf("settle", RATED)).toHaveLength(1);
    expect(await notificationsOn(harness, subject)).toHaveLength(3);
  });

  test("a reservation that gets no answer answers unavailable with a retry after one second and publishes nothing, a reservation refused unavailable answers its retry_after_ms and publishes nothing, and a later publish goes under the same publication id", async () => {
    const { clock, session } = await begin(UNANSWERED, { senderBudget: "rated" });
    const subject = recipientSubject();
    const send = prepared(session.prepareSend(subject, envelopeBody(subject, UNANSWERED.sid)));
    catchup.dropAnswer("reserve");
    const unanswered = send.publish();
    await until("the reservation", () => catchup.requestsOf("reserve", UNANSWERED).length === 1);
    clock.advance(quietPeriods().reservationWaitMs);
    expect(await settled("the unanswered reservation's publish", unanswered)).toEqual({
      type: "unavailable",
      retryAfterMs: 1_000,
    });
    expect(await notificationsOn(harness, subject)).toEqual([]);

    catchup.refuse("reserve", { code: "unavailable", retry_after_ms: 2_500 });
    expect(await settled("the refused reservation's publish", send.publish())).toEqual({
      type: "unavailable",
      retryAfterMs: 2_500,
    });
    expect(await notificationsOn(harness, subject)).toEqual([]);

    expect(await settled("the publish after the refusals", send.publish())).toMatchObject({
      type: "stored",
      budget: { type: "settled", outcome: "stored" },
    });
    const reserves = catchup.requestsOf("reserve", UNANSWERED).map((record) => record.request);
    expect(reserves).toEqual(
      [1, 2, 3].map(() => ({
        request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
        publication_id: send.publicationId,
        source: "agent",
      }))
    );
    expect(new Set(reserves.map((request) => request?.request_id)).size).toBe(3);
    expect((await notificationsOn(harness, subject)).map((message) => message.msgId)).toEqual([
      send.publicationId,
    ]);
    expect(catchup.requestsOf("settle", UNANSWERED)).toHaveLength(1);
  });

  // A rate of two messages, one each second, refills in two seconds: within them a publish again
  // reuses its reservation and that reservation's instance, and after them it is charged again
  // under a new one. The library names in each settle the instance its own reservation answered.
  test("a duplicate send reuses its reservation within one refill time: a publish again of a stored send reserves under the same publication id, the service answers the same instance, and the resend's duplicate answer settles `uncertain` naming it; after the refill time the reservation is charged again under a new instance, which the next settle names", async () => {
    const { session } = await begin(REUSED, { senderBudget: "rated" });
    catchup.senderRate(REUSED.sid, { burst: 2, messageMs: 1_000 });
    const subject = recipientSubject();
    const send = prepared(session.prepareSend(subject, envelopeBody(subject, REUSED.sid)));
    const first = await settled("the first publish", send.publish());
    if (first.type !== "stored") throw new Error(`the first publish was ${first.type}`);
    const resent = {
      type: "duplicate",
      stream: NOTIFICATIONS_STREAM,
      seq: first.seq,
      resend: true,
      budget: { type: "settled", outcome: "uncertain", refunded: false },
    } as const;
    expect(await settled("the publish again", send.publish())).toEqual(resent);
    catchupNow += 2_000;
    expect(await settled("the publish after the refill time", send.publish())).toEqual(resent);

    const [instance, charged] = catchup.reservations(REUSED.sid)[0]?.instances ?? [];
    expect([instance, charged]).toEqual([
      expect.stringMatching(/^[0-9a-f]{32}$/),
      expect.stringMatching(/^[0-9a-f]{32}$/),
    ]);
    expect(charged).not.toBe(instance);
    expect(catchup.reservations(REUSED.sid)).toEqual([
      {
        sid: REUSED.sid,
        publicationId: send.publicationId,
        source: "agent",
        reserves: 3,
        instances: [instance, charged],
        settles: [
          { outcome: "stored", instance },
          { outcome: "uncertain", instance },
          { outcome: "uncertain", instance: charged },
        ],
        refunded: false,
      },
    ]);
    expect(await notificationsOn(harness, subject)).toHaveLength(1);
  });

  // The stand-in's budget of one message, refilled each 2.5 seconds of its clock: the first send
  // takes it, and a second one second later finds it empty.
  test("an empty budget: with a rate set, the stand-in answers a reservation unavailable with the reason sender_rate_limited and the wait, and the publish answers that retryable outcome with that reason and wait, publishes nothing and keeps the publication id; the send after the wait reserves again under the same id and is stored", async () => {
    const { session } = await begin(LIMITED, { senderBudget: "rated" });
    catchup.senderRate(LIMITED.sid, { burst: 1, messageMs: 2_500 });
    const subject = recipientSubject();
    const taker = prepared(session.prepareSend(subject, envelopeBody(subject, LIMITED.sid)));
    expect(await settled("the send that empties the budget", taker.publish())).toMatchObject({
      type: "stored",
      budget: { type: "settled", outcome: "stored" },
    });
    const send = prepared(session.prepareSend(subject, envelopeBody(subject, LIMITED.sid)));
    const publicationId = send.publicationId;

    catchupNow += 1_000;
    expect(await settled("the publish on the empty budget", send.publish())).toEqual({
      type: "unavailable",
      retryAfterMs: 1_500,
      reason: "sender_rate_limited",
    });
    expect((await notificationsOn(harness, subject)).map((message) => message.msgId)).toEqual([
      taker.publicationId,
    ]);

    catchupNow += 1_500;
    const after = await settled("the publish after the wait", send.publish());
    const stored = await notificationsOn(harness, subject);
    expect(after).toEqual({
      type: "stored",
      stream: NOTIFICATIONS_STREAM,
      seq: stored[1]?.seq,
      budget: { type: "settled", outcome: "stored", refunded: false },
    });
    expect(stored.map((message) => message.msgId)).toEqual([taker.publicationId, publicationId]);
    const reserves = catchup
      .requestsOf("reserve", LIMITED)
      .map((record) => record.request)
      .slice(1);
    expect(reserves).toEqual(
      [1, 2].map(() => ({
        request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
        publication_id: publicationId,
        source: "agent",
      }))
    );
    expect(new Set(reserves.map((request) => request?.request_id)).size).toBe(2);
    // The refused reservation recorded nothing: the one after the wait made the reservation, and
    // its settle names that reservation's instance.
    const instance = catchup.reservations(LIMITED.sid)[1]?.instances[0];
    expect(catchup.reservations(LIMITED.sid)[1]).toEqual({
      sid: LIMITED.sid,
      publicationId,
      source: "agent",
      reserves: 1,
      instances: [expect.stringMatching(/^[0-9a-f]{32}$/)],
      settles: [{ outcome: "stored", instance }],
      refunded: false,
    });
  });

  // A send's message carries its publication id as its Nats-Msg-Id, which the read below finds;
  // no message the session wrote to its presence key or its position key carries one.
  test("presence puts and position writes carry no publication id: no message on the session's presence key or its position key holds a Nats-Msg-Id, while its send's message does", async () => {
    const { session } = await begin(KEYS);
    const subject = recipientSubject();
    const send = prepared(session.prepareSend(subject, envelopeBody(subject, KEYS.sid)));
    expect(await settled("the send", send.publish())).toMatchObject({ type: "stored" });
    expect((await notificationsOn(harness, subject)).map((message) => message.msgId)).toEqual([
      send.publicationId,
    ]);

    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const keys = [
      [ENVOY_PRESENCE_BUCKET, presenceKeySubject(KEYS.sid, PRESENCE.clientInstanceId ?? "")],
      [ENVOY_POSITIONS_BUCKET, nativePositionKeySubject(KEYS.sid, KEYS.ctx)],
    ] as const;
    const writes = await until("a presence put and a position write", async () => {
      const read = await Promise.all(
        keys.map(([bucket, key]) => readStream(jsm, kvStream(bucket), key, 1))
      );
      return read.every((items) => items.length > 0) && read.flat();
    });
    expect(
      writes.map((item) => ({ subject: item.subject, msgId: item.header.get(NATS_MSG_ID_HEADER) }))
    ).toEqual(writes.map((item) => ({ subject: item.subject, msgId: "" })));
  });

  // The service import gives each request a reply subject of its own on the way in, so the
  // replies are read where the library publishes them, on its own connection.
  test("every request of a session goes under its context inbox, the inbox prefix it dials with, and the server refuses a request whose answer would come on a default _INBOX", async () => {
    const dialed: ConnectionOptions[] = [];
    const published: { readonly subject: string; readonly reply: string | undefined }[] = [];
    const { session } = await begin(GRANT, {
      connect: async (options) => {
        dialed.push(options);
        const connection = await natsConnect(options);
        const publish = connection.publish.bind(connection);
        connection.publish = (subject, payload, publishOptions) => {
          published.push({ subject, reply: publishOptions?.reply });
          publish(subject, payload, publishOptions);
        };
        return connection;
      },
    });
    const inbox = sessionReplyPrefix(GRANT.sid, GRANT.ctx);
    expect(dialed.map((options) => options.inboxPrefix)).toEqual([inbox]);
    await until("the context's first read", () => catchup.requestsOf("catchup", GRANT).length > 0);
    const subject = recipientSubject();
    const send = prepared(session.prepareSend(subject, envelopeBody(subject, GRANT.sid)));
    expect(await settled("a send", send.publish())).toMatchObject({ type: "stored" });
    const verbs = ["register", "tail", "catchup"].map((verb) =>
      sessionServiceSubject(verb, GRANT.sid, GRANT.ctx)
    );
    for (const each of [...verbs, subject]) {
      expect(published.map((message) => message.subject)).toContain(each);
    }
    for (const message of published) {
      expect({ ...message, under: message.reply?.startsWith(`${inbox}.`) }).toEqual({
        ...message,
        under: true,
      });
    }

    // The same user with nats.js's default inbox prefix: its request's own subscription is
    // refused, so no answer can reach it.
    const defaulted = await cluster.connectSession(GRANT.sid, GRANT.ctx, {
      inboxPrefix: "_INBOX",
    });
    open.push(defaulted);
    const asked = await settled(
      "a request with a default inbox",
      outcomeOf(
        defaulted.request(
          sessionServiceSubject("tail", GRANT.sid, GRANT.ctx),
          encodeCatchup("CatchupTailRequest", { request_id: randomId128() }),
          { timeout: timeLeft() }
        )
      )
    );
    // nats.js fails the request with its RequestError, whose cause is the server's refusal of the
    // reply subscription (`natsFailureReason` reads such a cause).
    expect(asked.error).toMatchObject({
      name: "RequestError",
      cause: {
        name: "PermissionViolationError",
        operation: "subscription",
        subject: expect.stringMatching(/^_INBOX\./),
      },
    });
  });

  test("the dial at a session's start: a dial the server closes is dialed again after the plan's first wait on the injected clock, and the session then registers", async () => {
    const closing = startFakeNats(() => "close");
    fakes.push(closing);
    let dials = 0;
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const starting = startSession({
      cluster,
      user: REDIAL,
      clock,
      host,
      periods: quietPeriods(),
      connect: (options) => {
        dials += 1;
        return natsConnect(dials === 1 ? { ...options, servers: [closing.url] } : options);
      },
    });
    await until("the wait after the closed dial", () =>
      clock.pending().some((timer) => timer.ms === NATS_DIAL_PLAN.firstDelayMs)
    );
    expect(closing.connections()).toBe(1);
    clock.advance(NATS_DIAL_PLAN.firstDelayMs);
    sessions.push(await settled("the start", starting));
    await until("the registration", () => catchup.requestsOf("register", REDIAL).length > 0);
    expect(dials).toBe(2);
  });

  test("the dial at a session's start: a connection that opens after the bound fails the start at the bound with the library's own error, and is closed", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    let late: NatsConnection | undefined;
    const gate = Promise.withResolvers<void>();
    const starting = outcomeOf(
      startSession({
        cluster,
        user: LATE,
        clock,
        host,
        periods: quietPeriods(),
        dialPlan: ONCE,
        connect: async (options) => {
          const connection = await natsConnect(options);
          late = connection;
          await gate.promise;
          return connection;
        },
      })
    );
    const opened = await until("the connection the gate holds", () => late);
    const [bound] = clock.pending();
    expect(bound?.ms).toBe(10_000);
    clock.advance(10_000);
    const started = await settled("the start past its bound", starting);
    expect(started.error?.message).toBe("the NATS dial did not complete within 10000 ms");
    expect(opened.isClosed()).toBe(false);
    gate.resolve();
    await until("the late connection's close", () => opened.isClosed());
  });

  test("the dial at a session's start: the server's refusal of its credential fails the start at once under nats.js's own error name, with no dial again", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    let dials = 0;
    const started = await settled(
      "the refused start",
      outcomeOf(
        startSession({
          cluster,
          user: REFUSED,
          clock,
          host,
          periods: quietPeriods(),
          connect: (options) => {
            dials += 1;
            return natsConnect({ ...options, pass: randomId128() });
          },
        })
      )
    );
    expect(started.error?.name).toBe("AuthorizationError");
    expect(natsFailureReason(started.error)).toBe("Authorization Violation");
    expect(dials).toBe(1);
    expect(clock.pending()).toEqual([]);
  });
});

/** A host the dial rows never reach: each of their starts fails before the context registers. */
const UNREACHED_HOST: NativeHost = {
  handle: async () => "applied",
  reportGap: async () => "applied",
  follows: async () => [],
  waitsForNewerReader: () => {},
};

describe("the bounded dial at a native session's start", () => {
  const servers: FakeNatsServer[] = [];
  /** nats.js's own timers, while a row holds them (`./held-nats-timers`). */
  let nats: HeldNatsTimers | undefined;

  afterEach(() => {
    nats?.release();
    nats = undefined;
    for (const server of servers.splice(0)) server.stop();
  });

  function fake(behaviour: (n: number) => FakeNatsBehaviour): FakeNatsServer {
    const server = startFakeNats(behaviour);
    servers.push(server);
    return server;
  }

  /** Starts a session of TOKEN's context against `connection`, on `clock`. */
  function start(
    clock: DrivenClock,
    connection: ConnectionOptions,
    options: {
      readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
      readonly dialPlan?: NatsDialPlan;
    }
  ): Promise<NativeSession> {
    return startNativeSession({
      session: "sess-send-dial",
      tokenAnswer: TOKEN,
      connection,
      ...options,
      host: UNREACHED_HOST,
      clock,
      periods: nativePeriods(),
      random: cryptoRandomBytes,
      liveBuffer: { frames: 64, bytes: 1 << 20 },
      presence: PRESENCE,
      onAgentStreamControl: () => {},
      roleReads: UNANSWERED_ROLE_READS,
      senderBudget: "unrated",
    });
  }

  // nats.js's own timers are held, so nothing but the start's one bound can end a dial of a name
  // whose two addresses never answer: the bound, armed once for the whole dial, ends it while
  // nats.js still waits on the first address.
  test("one bound across a name's addresses: a name whose two addresses never answer fails the start at the dial's one bound", async () => {
    const server = fake(() => "silent");
    nats = holdNatsTimers();
    const clock = drivenClock(START_MS);
    const port = new URL(server.url).port;
    const starting = outcomeOf(
      start(
        clock,
        { servers: [`nats://two-addresses.test:${port}`], timeout: 1_000 },
        {
          connect: connectResolving(async () => ["127.0.0.1", "127.0.0.1"]),
          dialPlan: ONCE,
        }
      )
    );
    await until(
      "the first address's connection under the dial's bound",
      () => server.connections() === 1 && clock.pending().length > 0
    );
    expect(clock.pending()).toEqual([{ dueAt: START_MS + 1_000, ms: 1_000 }]);
    clock.advance(1_000);
    const started = await settled("the start once its bound ran out", starting);
    expect(started.error?.message).toBe("the NATS dial did not complete within 1000 ms");
    expect(server.connections()).toBe(1);
  });

  test("one bound across DNS: a name whose lookup never answers fails the start at the dial's one bound", async () => {
    const server = fake(() => "silent");
    const clock = drivenClock(START_MS);
    let lookups = 0;
    const starting = outcomeOf(
      start(
        clock,
        { servers: [`nats://no-answer.test:${new URL(server.url).port}`], timeout: 1_000 },
        {
          connect: connectResolving(() => {
            lookups += 1;
            return Promise.withResolvers<string[]>().promise;
          }),
          dialPlan: ONCE,
        }
      )
    );
    await until("the lookup under the dial's bound", () => lookups === 1 && clock.pending());
    expect(clock.pending()).toEqual([{ dueAt: START_MS + 1_000, ms: 1_000 }]);
    clock.advance(1_000);
    const started = await settled("the start whose lookup never answers", starting);
    expect(started.error?.message).toBe("the NATS dial did not complete within 1000 ms");
    expect(server.connections()).toBe(0);
  });

  // nats.js's own timers are held and the row moves no clock, so neither nats.js's handshake
  // timer nor the dial's bound can end the dial: only the server's close does.
  test("early close: a server that sends INFO and closes fails the start at once, before the dial's bound or any handshake timer runs out, with the close's own error", async () => {
    const server = fake(() => "close");
    nats = holdNatsTimers();
    const clock = drivenClock(START_MS);
    const started = await settled(
      "the closed start",
      outcomeOf(start(clock, { servers: [server.url] }, { dialPlan: ONCE }))
    );
    expect(CLOSED_DIAL_REASONS).toContain(closedWith(started.error));
    expect(server.connections()).toBe(1);
    expect(clock.now()).toBe(START_MS);
    expect(clock.pending()).toEqual([]);
  });

  test("NATS error names: a server's authentication timeout fails the start under nats.js's AuthorizationError, in the server's own words", async () => {
    const server = fake(() => "refuse");
    nats = holdNatsTimers();
    const clock = drivenClock(START_MS);
    const started = await settled(
      "the refused start",
      outcomeOf(start(clock, { servers: [server.url] }, { dialPlan: ONCE }))
    );
    expect(started.error?.name).toBe("AuthorizationError");
    expect(started.error?.message).toBe("Authentication Timeout");
    expect(natsFailureReason(started.error)).toBe("Authentication Timeout");
  });

  // Each armed wait of the clock is read as it is armed: the dials' bounds, each the budget left
  // and at most the timeout, and the waits between them, each twice the one before, up to the cap.
  test("pass-budget retries: a server that closes every dial is dialed again after 250, 500 and 1000 ms while the budget allows, and the start then fails with the last dial's own error", async () => {
    const server = fake(() => "close");
    const driven = drivenClock(START_MS);
    const armed: number[] = [];
    const clock: DrivenClock = {
      ...driven,
      setTimer: (ms, fire) => {
        armed.push(ms);
        return driven.setTimer(ms, fire);
      },
    };
    const plan: NatsDialPlan = { firstDelayMs: 250, maxDelayMs: 1_000, budgetMs: 3_000 };
    const starting = outcomeOf(start(clock, { servers: [server.url] }, { dialPlan: plan }));
    for (const wait of [250, 500, 1_000]) {
      await until(`the wait of ${wait} ms`, () =>
        clock.pending().some((timer) => timer.ms === wait)
      );
      clock.advance(wait);
    }
    const started = await settled("the start once the budget is spent", starting);
    expect(CLOSED_DIAL_REASONS).toContain(closedWith(started.error));
    expect(server.connections()).toBe(4);
    expect(armed).toEqual([10_000, 250, 2_750, 500, 2_250, 1_000, 1_250]);
    expect(clock.pending()).toEqual([]);
  });
});
