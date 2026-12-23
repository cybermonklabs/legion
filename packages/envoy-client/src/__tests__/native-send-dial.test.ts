import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  decodeCatchup,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_PRESENCE_BUCKET,
  encodeCatchup,
  NATS_MSG_ID_HEADER,
  nativePositionKeySubject,
  presenceKeySubject,
  sessionLiveSubject,
  sessionReplyPrefix,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import {
  DiscardPolicy,
  jetstreamManager,
  type StreamState,
  type StreamUpdateConfig,
} from "@nats-io/jetstream";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect as natsConnect } from "@nats-io/transport-node";
import {
  type CatchupService,
  catchupRigMissing,
  catchupService,
  type ProfileReading,
} from "../../test/native/catchup-service";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  kvStream,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  readStream,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { hostStandIn } from "../../test/native/host-stand-in";
import { otherDescribe, takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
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
} from "../../test/native/session-harness";
import { natsFailureReason, natsRefusal } from "../errors";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativeHost } from "../native/host";
import { cryptoRandomBytes, randomId128 } from "../native/ids";
import type {
  NativeStoreLimit,
  PreparedSend,
  PreparedSendResult,
  SenderBudget,
} from "../native/publish";
import { type NativeSession, startNativeSession } from "../native/session";
import { NATS_DIAL_PLAN, NATS_DIAL_TIMEOUT_MS, type NatsDialPlan } from "../nats-connection";
import { CLOSED_DIAL_REASONS, closedWith, type Outcome, outcomeOf } from "./driven-dial-clock";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";
import { type HeldNatsTimers, holdNatsTimers } from "./held-nats-timers";
import { connectResolving } from "./resolving-connect";

// A native session's sends and its dial: each send with its publication id, sender reservation
// and settle, the reservation's instance the settle names, the refusal of a send to a stream at
// one of its limits, and each request under the exact context inbox grant, on the three-server
// cluster with the catch-up service (test/native/catchup-service.ts), which counts each sender at
// the rate the file starts it with; the empty budget's retryable answer on the catch-up stand-in,
// in a cluster of its own; that presence puts and position writes carry no publication id; and the
// bounded dial of `nats-connection.ts`, each property proven through the native session's start.
// A dial that ends in a fault (an address that never answers, a lookup that never answers, an
// early close, a spent budget) runs against the package's fake NATS servers; a dial that ends
// connected reaches a server of the cluster in the same dial, and each NATS error a row names is
// one a server of the cluster sent. Every period of the library is on a clock the row drives, and
// nats.js's own timers are held where a row reads a dial's bound. A session's presence writes are
// proven by native-session-clocks.test.ts ("the heartbeat's tail check and the presence put come
// at their own periods of the injected clock and at no other time", "a client with no instance id
// puts its presence under the missing key, and no id is made up for it"). Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-send-dial.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-send-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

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
const NAMED = sessionUser("sess-send-named");
const ADDRESSES = sessionUser("sess-send-addresses");
const RESOLVED = sessionUser("sess-send-resolved");
const CLOSED_FIRST = sessionUser("sess-send-closed-first");
const RETRIED = sessionUser("sess-send-retried");
const FULL_BYTES = sessionUser("sess-send-full-bytes");
const FULL_MESSAGES = sessionUser("sess-send-full-messages");
const FULL_SUBJECT = sessionUser("sess-send-full-subject");

/** A limit of ENVOY_NOTIFICATIONS that a full-store row puts the stream at, with discard new. */
interface FullStore {
  /** The limit the refusal names. */
  readonly limit: NativeStoreLimit;
  readonly user: NativeSessionUser;
  /** The update, with discard new, that puts the stream at the limit as it stands in `state`, once
   *  the row's subject holds `held` messages, the most any subject holds. */
  atLimit(state: StreamState, held: number): Partial<StreamUpdateConfig>;
}

// A per-subject limit below a subject's count drops that subject's oldest messages at the update,
// whatever the discard policy, so the row fills its own subject to the most any subject holds
// rather than lower the limit under another subject's count.
const FULL_STORES: readonly FullStore[] = [
  { limit: "bytes", user: FULL_BYTES, atLimit: (state) => ({ max_bytes: state.bytes }) },
  { limit: "messages", user: FULL_MESSAGES, atLimit: (state) => ({ max_msgs: state.messages }) },
  {
    limit: "messages_per_subject",
    user: FULL_SUBJECT,
    atLimit: (_state, held) => ({ max_msgs_per_subject: held, discard_new_per_subject: true }),
  },
];

/** One dial, with no redial. */
const ONCE: NatsDialPlan = { firstDelayMs: 0, maxDelayMs: 0, budgetMs: 0 };

/** The service's sender rate: a burst no row's sends empty, which refills within a second, the
 *  refill time a reservation's entry lives (`refillTime` in packages/envoy/internal/senderbudget). */
const SENDER_RATE = { perMinute: 6_000, burst: 100 } as const;

/** The history the service reads of a session created native (`catchuptest.CreatedNative`), which
 *  it reads of every session no row set another for. */
const CREATED_NATIVE: ProfileReading = {
  Head: "verified-head-of-the-test-chain",
  Baseline: { Name: "native", Version: "1" },
};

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

/** A wait armed on a row's clock, and whether its disarm ran. */
interface ArmedWait {
  readonly ms: number;
  disarmed: boolean;
}

/** `driven`, recording each wait armed on it, in the order they were armed. */
function recordingClock(driven: DrivenClock): {
  readonly clock: DrivenClock;
  readonly armed: readonly ArmedWait[];
} {
  const armed: ArmedWait[] = [];
  return {
    armed,
    clock: {
      ...driven,
      setTimer: (ms, fire) => {
        const wait: ArmedWait = { ms, disarmed: false };
        armed.push(wait);
        const disarm = driven.setTimer(ms, fire);
        return () => {
          wait.disarmed = true;
          disarm();
        };
      },
    },
  };
}

/**
 * A listener at `host`:`port` that closes each connection it takes before it sends anything: a
 * dead address of a name whose live address is a server of the cluster on the same port, which
 * a name's addresses share. It holds the address for the row, so no other program answers there.
 */
function deadAddress(host: string, port: number): { connections(): number; stop(): void } {
  let connections = 0;
  const listener = Bun.listen({
    hostname: host,
    port,
    socket: {
      open(socket) {
        connections += 1;
        socket.end();
      },
      data() {},
    },
  });
  return { connections: () => connections, stop: () => listener.stop(true) };
}

/** Whether `answer`, a register request's answer, commits the registration: a challenge or a
 *  refusal does not. */
function committed(answer: string | undefined): boolean {
  try {
    decodeCatchup("CatchupRegisterResult", answer ?? "");
    return true;
  } catch {
    return false;
  }
}

/**
 * The reservation of `publicationId` as the service served `user`'s sends of it: each reserve and
 * settle the sender sent for it, with the instance each reserve answered and whether a settle gave
 * the charge back; undefined while a request of `user`'s waits for its answer.
 */
function reservationOf(service: CatchupService, user: NativeSessionUser, publicationId: string) {
  const requests = [...service.requestsOf("reserve", user), ...service.requestsOf("settle", user)];
  if (requests.some((request) => request.answer === undefined)) return;
  const reserved = service.requestsOf("reserve", user).flatMap((request) => {
    const body = decodeCatchup("CatchupReserveRequest", JSON.stringify(request.body));
    const answer = decodeCatchup("CatchupReserveAnswer", request.answer ?? "");
    return body.publication_id === publicationId ? [{ body, answer }] : [];
  });
  const settles = service.requestsOf("settle", user).flatMap((request) => {
    const body = decodeCatchup("CatchupSettleRequest", JSON.stringify(request.body));
    const answer = decodeCatchup("CatchupSettleAnswer", request.answer ?? "");
    return body.publication_id === publicationId ? [{ body, answer }] : [];
  });
  return {
    sid: user.sid,
    publicationId,
    source: reserved[0]?.body.source,
    reserves: reserved.length,
    instances: reserved.map(({ answer }) =>
      "result" in answer ? answer.result.instance : undefined
    ),
    settles: settles.map(({ body }) => ({ outcome: body.outcome, instance: body.instance })),
    refunded: settles.some(({ answer }) => "result" in answer && answer.result.refunded),
  };
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a native session's sends, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory, { senderRate: SENDER_RATE });
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [
        SENDER,
        RATED,
        UNANSWERED,
        REUSED,
        GRANT,
        REDIAL,
        LATE,
        REFUSED,
        KEYS,
        NAMED,
        ADDRESSES,
        RESOLVED,
        CLOSED_FIRST,
        RETRIED,
        FULL_BYTES,
        FULL_MESSAGES,
        FULL_SUBJECT,
      ],
      catchup: service,
    });
    const sessions: NativeSession[] = [];
    const fakes: { stop(): void }[] = [];
    /** nats.js's own timers, while a row holds them (`./held-nats-timers`). */
    let nats: HeldNatsTimers | undefined;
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
      nats?.release();
      nats = undefined;
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      for (const server of fakes.splice(0)) server.stop();
    });

    /** The session a start answered, closed by the teardown; a start that failed fails the row with
     *  its own error. */
    function sessionOf(outcome: Outcome<NativeSession>): NativeSession {
      if (outcome.error !== undefined) throw outcome.error;
      sessions.push(outcome.value);
      return outcome.value;
    }

    /** Whether the service committed a registration of `user`'s context. */
    function registered(user: NativeSessionUser): boolean {
      return service.requestsOf("register", user).some((request) => committed(request.answer));
    }

    /** A session of `user` on a driven clock, registered, closed by the teardown. */
    async function begin(
      user: NativeSessionUser,
      options: {
        readonly senderBudget?: SenderBudget;
        readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
        readonly servers?: readonly string[];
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
      await until("the context's registration", () => registered(user));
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
      expect(service.requestsOf("reserve", SENDER)).toEqual([]);
      expect(service.requestsOf("settle", SENDER)).toEqual([]);
    });

    test("with a rate set, an agent's send that names a sender reserves under its publication id and source before it publishes, and settles `stored` from the acknowledgement, naming the instance its reservation answered; a send of another source or with no sender reserves nothing", async () => {
      const gate = connectionGate();
      const { session } = await begin(RATED, { senderBudget: "rated", connect: gate.connect });
      const subject = recipientSubject();
      const send = prepared(session.prepareSend(subject, envelopeBody(subject, RATED.sid)));
      gate.holdAnswer("reserve");
      const publishing = send.publish();
      await until("the reservation answered", () => gate.heldAnswers("reserve") === 1);
      // The reservation's answer is held on its way: nothing is published until it comes.
      expect(await notificationsOn(harness, subject)).toEqual([]);
      expect(gate.releaseAnswers("reserve")).toBe(1);
      const outcome = await settled("the counted publish", publishing);
      const [stored] = await notificationsOn(harness, subject);
      expect(outcome).toEqual({
        type: "stored",
        stream: NOTIFICATIONS_STREAM,
        seq: stored?.seq,
        budget: { type: "settled", outcome: "stored", refunded: false },
      });
      expect(stored?.msgId).toBe(send.publicationId);
      const [reserve] = service.requestsOf("reserve", RATED).map((record) => record.body);
      expect(reserve).toEqual({
        request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
        publication_id: send.publicationId,
        source: "agent",
      });
      // The counted reservation's answer named the instance the service drew, and the settle names
      // it.
      const reservation = await until("the settle answered", () =>
        reservationOf(service, RATED, send.publicationId)
      );
      const [instance] = reservation.instances;
      expect(instance).toMatch(/^[0-9a-f]{32}$/);
      expect(service.requestsOf("settle", RATED).map((record) => record.body)).toEqual([
        {
          request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
          publication_id: send.publicationId,
          instance,
          outcome: "stored",
        },
      ]);
      expect<unknown>(reservation).toEqual({
        sid: RATED.sid,
        publicationId: send.publicationId,
        source: "agent",
        reserves: 1,
        instances: [instance],
        settles: [{ outcome: "stored", instance }],
        refunded: false,
      });
      expect(service.requestsOf("reserve", RATED)[0]?.requestId).not.toBe(send.publicationId);

      for (const fields of [{ source: "dispatch" as const }, { sender: undefined }]) {
        const other = prepared(
          session.prepareSend(subject, envelopeBody(subject, RATED.sid, fields))
        );
        expect(await settled("an uncounted publish", other.publish())).toMatchObject({
          type: "stored",
          budget: { type: "uncounted" },
        });
      }
      expect(service.requestsOf("reserve", RATED)).toHaveLength(1);
      expect(service.requestsOf("settle", RATED)).toHaveLength(1);
      expect(await notificationsOn(harness, subject)).toHaveLength(3);
    });

    // The service answers its reservation, which the gate loses on its way; then the service cannot
    // read the sender's history, and answers the reservation unavailable with its retry.
    test("a reservation that gets no answer answers unavailable with a retry after one second and publishes nothing, a reservation refused unavailable answers its retry_after_ms and publishes nothing, and a later publish goes under the same publication id", async () => {
      const gate = connectionGate();
      const { clock, session } = await begin(UNANSWERED, {
        senderBudget: "rated",
        connect: gate.connect,
      });
      const subject = recipientSubject();
      const send = prepared(session.prepareSend(subject, envelopeBody(subject, UNANSWERED.sid)));
      gate.dropAnswer("reserve");
      const unanswered = send.publish();
      await until("the reservation's answer lost", () => gate.droppedAnswers("reserve") === 1);
      clock.advance(quietPeriods().reservationWaitMs);
      expect(await settled("the unanswered reservation's publish", unanswered)).toEqual({
        type: "unavailable",
        retryAfterMs: 1_000,
      });
      expect(await notificationsOn(harness, subject)).toEqual([]);

      await service.histories.fail(UNANSWERED.sid, "the sender's history cannot be read");
      const refused = await settled("the refused reservation's publish", send.publish());
      // The observer reads the service's answer on a route of its own, which can come after the
      // session's.
      const observed = await until(
        "the refused reservation's answer observed",
        () => service.requestsOf("reserve", UNANSWERED)[1]?.answer
      );
      const answer = decodeCatchup("CatchupReserveAnswer", observed);
      if (!("refusal" in answer)) throw new Error("the service did not refuse the reservation");
      expect(answer.refusal).toMatchObject({
        code: "unavailable",
        retry_after_ms: expect.any(Number),
      });
      expect<unknown>(refused).toEqual({
        type: "unavailable",
        retryAfterMs: answer.refusal.retry_after_ms,
      });
      expect(await notificationsOn(harness, subject)).toEqual([]);

      await service.histories.set(UNANSWERED.sid, CREATED_NATIVE);
      expect(await settled("the publish after the refusals", send.publish())).toMatchObject({
        type: "stored",
        budget: { type: "settled", outcome: "stored" },
      });
      const reserves = service.requestsOf("reserve", UNANSWERED).map((record) => record.body);
      expect(reserves).toEqual(
        [1, 2, 3].map(() => ({
          request_id: expect.stringMatching(/^[0-9a-f]{32}$/),
          publication_id: send.publicationId,
          source: "agent",
        }))
      );
      expect(
        new Set(service.requestsOf("reserve", UNANSWERED).map((record) => record.requestId)).size
      ).toBe(3);
      expect((await notificationsOn(harness, subject)).map((message) => message.msgId)).toEqual([
        send.publicationId,
      ]);
      await until("the settle sent", () => service.requestsOf("settle", UNANSWERED).length > 0);
      expect(service.requestsOf("settle", UNANSWERED)).toHaveLength(1);
    });

    // The service's budget lives on its own clock, which no row drives: within its refill time a
    // publish again reuses its reservation and that reservation's instance, and once that time has
    // passed the service charges the reservation again under a new one, which the row waits for by
    // publishing again until the service answers it. The library names in each settle the instance
    // its own reservation answered.
    test("a duplicate send reuses its reservation within one refill time: a publish again of a stored send reserves under the same publication id, the service answers the same instance, and the resend's duplicate answer settles `uncertain` naming it; after the refill time the reservation is charged again under a new instance, which the next settle names", async () => {
      const { session } = await begin(REUSED, { senderBudget: "rated" });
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
      /** The reservation once the service has answered every reserve the publishes sent and the
       *  settle each of them led to. */
      const reservation = () =>
        until("each publish's reserve and settle answered", () => {
          const read = reservationOf(service, REUSED, send.publicationId);
          return read?.settles.length === read?.reserves && read;
        });
      expect(await settled("the publish again", send.publish())).toEqual(resent);
      const [instance] = (await reservation()).instances;
      expect(instance).toMatch(/^[0-9a-f]{32}$/);
      expect((await reservation()).instances).toEqual([instance, instance]);

      const charged = await until("a publish again charged under a new instance", async () => {
        expect(await settled("a publish again", send.publish())).toEqual(resent);
        return (await reservation()).instances.find((each) => each !== instance);
      });
      expect(charged).toMatch(/^[0-9a-f]{32}$/);
      const { reserves, ...read } = await reservation();
      const reused = reserves - 1;
      expect<unknown>({ reserves, ...read }).toEqual({
        sid: REUSED.sid,
        publicationId: send.publicationId,
        source: "agent",
        reserves,
        instances: [...Array.from({ length: reused }, () => instance), charged],
        settles: [
          { outcome: "stored", instance },
          ...Array.from({ length: reused - 1 }, () => ({ outcome: "uncertain", instance })),
          { outcome: "uncertain", instance: charged },
        ],
        refunded: false,
      });
      expect(await notificationsOn(harness, subject)).toHaveLength(1);
    });

    // A settle refused gives the charge back, and the publish again reserves again: each settle names
    // the instance its own reservation answered.
    for (const { limit, user, atLimit } of FULL_STORES) {
      test(`a full store: a send to ENVOY_NOTIFICATIONS at its ${limit} limit with discard new is refused to its caller as store_full naming that limit, its reservation settled refused and given back, and the library neither retries it nor drops anything: the earlier sends stay stored, and once the stream has room a publish again of the same send is stored under its publication id`, async () => {
        const { session } = await begin(user, { senderBudget: "rated" });
        const subject = recipientSubject();
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        const before = await jsm.streams.info(NOTIFICATIONS_STREAM, { subjects_filter: ">" });
        const held = Math.max(1, ...Object.values(before.state.subjects ?? {}));
        const earlier: string[] = [];
        for (let index = 0; index < held; index += 1) {
          const send = prepared(session.prepareSend(subject, envelopeBody(subject, user.sid)));
          expect(await settled(`earlier send ${index}`, send.publish())).toMatchObject({
            type: "stored",
          });
          earlier.push(send.publicationId);
        }
        const send = prepared(session.prepareSend(subject, envelopeBody(subject, user.sid)));
        const { config, state } = await jsm.streams.info(NOTIFICATIONS_STREAM);
        await jsm.streams.update(NOTIFICATIONS_STREAM, {
          discard: DiscardPolicy.New,
          ...atLimit(state, held),
        });
        try {
          expect(await settled("the publish to the full store", send.publish())).toEqual({
            type: "refused",
            refusal: { reason: "store_full", limit },
            budget: { type: "settled", outcome: "refused", refunded: true },
          });
          expect((await notificationsOn(harness, subject)).map((message) => message.msgId)).toEqual(
            earlier
          );
          const refusedReservation = await until("the refused settle answered", () => {
            const read = reservationOf(service, user, send.publicationId);
            return read?.settles.length === 1 && read;
          });
          expect<unknown>(refusedReservation).toEqual({
            sid: user.sid,
            publicationId: send.publicationId,
            source: "agent",
            reserves: 1,
            instances: [expect.stringMatching(/^[0-9a-f]{32}$/)],
            settles: [{ outcome: "refused", instance: refusedReservation.instances[0] }],
            refunded: true,
          });
        } finally {
          // The stream's own configuration gives it room again, which the rows after this one need.
          // nats.js lays an update over the stream's present configuration, and the server's answer
          // leaves out a discard_new_per_subject that is false.
          await jsm.streams.update(NOTIFICATIONS_STREAM, {
            ...config,
            discard_new_per_subject: config.discard_new_per_subject ?? false,
          });
        }

        const again = await settled("the publish again once the store has room", send.publish());
        const stored = await notificationsOn(harness, subject);
        expect(again).toEqual({
          type: "stored",
          stream: NOTIFICATIONS_STREAM,
          seq: stored[held]?.seq,
          budget: { type: "settled", outcome: "stored", refunded: false },
        });
        expect(stored.map((message) => message.msgId)).toEqual([...earlier, send.publicationId]);
        const reservation = await until("the stored settle answered", () => {
          const read = reservationOf(service, user, send.publicationId);
          return read?.settles.length === 2 && read;
        });
        const [refusedInstance, instance] = reservation.instances;
        expect<unknown>(reservation).toEqual({
          sid: user.sid,
          publicationId: send.publicationId,
          source: "agent",
          reserves: 2,
          instances: [refusedInstance, expect.stringMatching(/^[0-9a-f]{32}$/)],
          settles: [
            { outcome: "refused", instance: refusedInstance },
            { outcome: "stored", instance },
          ],
          refunded: true,
        });
      });
    }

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
        writes.map((item) => ({
          subject: item.subject,
          msgId: item.header.get(NATS_MSG_ID_HEADER),
        }))
      ).toEqual(writes.map((item) => ({ subject: item.subject, msgId: "" })));
    });

    // The library builds the reply subject of each request of its own from the context inbox
    // (`ContextInbox`), so the inbox prefix its dial sets shows in a request made through nats.js's
    // own request API on the session's connection, whose answer comes under that prefix: the row
    // sends one, and the grant refuses it unless the prefix is the context inbox. The service import
    // gives each request a reply subject of its own on the way in, so the replies are read where the
    // session publishes them, on its own connection.
    test("every request of a session goes under its context inbox and is answered there: a request through nats.js's own request API on the session's connection is answered under the inbox, every reply subject the session sends is under it, and the server refuses a request whose answer would come on a default _INBOX", async () => {
      let dialed: NatsConnection | undefined;
      const published: { readonly subject: string; readonly reply: string | undefined }[] = [];
      const { session } = await begin(GRANT, {
        connect: async (options) => {
          const connection = await natsConnect(options);
          const publish = connection.publish.bind(connection);
          connection.publish = (subject, payload, publishOptions) => {
            published.push({ subject, reply: publishOptions?.reply });
            publish(subject, payload, publishOptions);
          };
          dialed = connection;
          return connection;
        },
      });
      const inbox = sessionReplyPrefix(GRANT.sid, GRANT.ctx);
      /** A tail check sent through nats.js's request API on `connection`, and what came of it. */
      const askTail = (connection: NatsConnection) => {
        const request_id = randomId128();
        return settled(
          "a tail check through nats.js's request API",
          outcomeOf(
            connection
              .request(
                sessionServiceSubject("tail", GRANT.sid, GRANT.ctx),
                encodeCatchup("CatchupTailRequest", { request_id }),
                { timeout: timeLeft() }
              )
              .then((answer) => ({
                request_id,
                subject: answer.subject,
                answer: decodeCatchup("CatchupTailAnswer", answer.string()),
              }))
          )
        );
      };

      await until("the context's first read answered", () =>
        service.requestsOf("catchup", GRANT).some((read) => read.answer !== undefined)
      );
      const answered = await askTail(await until("the session's connection", () => dialed));
      expect(answered.error).toBeUndefined();
      expect(answered.value?.subject.startsWith(`${inbox}.`)).toBe(true);
      expect(answered.value?.answer).toMatchObject({
        request_id: answered.value?.request_id,
        result: { mailbox_stream_id: expect.any(String) },
      });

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
      const refused = await askTail(defaulted);
      // nats.js fails the request with its RequestError, whose cause is the server's refusal of the
      // reply subscription (`natsFailureReason` reads such a cause).
      expect(refused.error).toMatchObject({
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
      await until("the registration", () => registered(REDIAL));
      expect(dials).toBe(2);
    });

    // The name's first address takes the connection and closes it, and its second is a server of
    // the cluster on the same port, which nats.js dials next within the same dial.
    test("one bound across a name's addresses, ending connected: a name whose first address is dead and whose second is a server of the cluster reaches that server in the same dial, under one bound armed for the whole dial and disarmed once it connects, and the session registers", async () => {
      const port = Number(new URL(cluster.urls[0] as string).port);
      const dead = deadAddress("127.0.0.2", port);
      fakes.push(dead);
      const { clock, armed } = recordingClock(drivenClock(START_MS));
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const lookups: string[] = [];
      const resolving = connectResolving(async (name) => {
        lookups.push(name);
        return ["127.0.0.2", "127.0.0.1"];
      });
      let dialArmed: number[] = [];
      sessionOf(
        await settled(
          "the start",
          outcomeOf(
            startSession({
              cluster,
              user: ADDRESSES,
              clock,
              host,
              periods: quietPeriods(),
              servers: [`nats://two-addresses.test:${port}`],
              dialPlan: ONCE,
              connect: async (options) => {
                const connection = await resolving(options);
                dialArmed = armed.map((wait) => wait.ms);
                return connection;
              },
            })
          )
        )
      );
      await until("the registration", () => registered(ADDRESSES));
      expect(lookups).toEqual(["two-addresses.test"]);
      expect(dead.connections()).toBe(1);
      expect(dialArmed).toEqual([NATS_DIAL_TIMEOUT_MS]);
      expect(armed[0]).toEqual({ ms: NATS_DIAL_TIMEOUT_MS, disarmed: true });
    });

    test("one bound across DNS, ending connected: a name whose lookup answers late with a server of the cluster reaches that server in the same dial, under one bound armed before the lookup and disarmed once the dial connects, and the session registers", async () => {
      const port = new URL(cluster.urls[0] as string).port;
      const { clock, armed } = recordingClock(drivenClock(START_MS));
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const lookup = Promise.withResolvers<string[]>();
      let lookups = 0;
      const starting = outcomeOf(
        startSession({
          cluster,
          user: RESOLVED,
          clock,
          host,
          periods: quietPeriods(),
          servers: [`nats://late-answer.test:${port}`],
          dialPlan: ONCE,
          connect: connectResolving(() => {
            lookups += 1;
            return lookup.promise;
          }),
        })
      );
      await until("the lookup under the dial's bound", () => lookups === 1 && clock.pending());
      expect(clock.pending()).toEqual([
        { dueAt: START_MS + NATS_DIAL_TIMEOUT_MS, ms: NATS_DIAL_TIMEOUT_MS },
      ]);
      lookup.resolve(["127.0.0.1"]);
      sessionOf(await settled("the start once the lookup answered", starting));
      await until("the registration", () => registered(RESOLVED));
      expect(lookups).toBe(1);
      expect(armed[0]).toEqual({ ms: NATS_DIAL_TIMEOUT_MS, disarmed: true });
    });

    // nats.js's own timers are held until the dial connects and the row moves no clock, so neither
    // a handshake timer nor the dial's bound can move the dial past the first server: only that
    // server's close does.
    test("early close, ending connected: a server that sends INFO and closes, named before a server of the cluster, gives way to it at once in the same dial, before the dial's bound or any handshake timer runs out, and the session registers", async () => {
      const closing = startFakeNats(() => "close");
      fakes.push(closing);
      const { clock, armed } = recordingClock(drivenClock(START_MS));
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      let dialArmed: number[] = [];
      nats = holdNatsTimers();
      sessionOf(
        await settled(
          "the start",
          outcomeOf(
            startSession({
              cluster,
              user: CLOSED_FIRST,
              clock,
              host,
              periods: quietPeriods(),
              servers: [closing.url, cluster.urls[0] as string],
              dialPlan: ONCE,
              connect: async (options) => {
                const connection = await natsConnect(options);
                nats?.release();
                dialArmed = armed.map((wait) => wait.ms);
                return connection;
              },
            })
          )
        )
      );
      await until("the registration", () => registered(CLOSED_FIRST));
      expect(closing.connections()).toBe(1);
      expect(clock.now()).toBe(START_MS);
      expect(dialArmed).toEqual([NATS_DIAL_TIMEOUT_MS]);
      expect(armed[0]).toEqual({ ms: NATS_DIAL_TIMEOUT_MS, disarmed: true });
    });

    // Each armed wait of the clock is read as it is armed: the dials' bounds, each the budget left
    // and at most the timeout, and the waits between them, each twice the one before, up to the cap.
    test("pass-budget retries, ending connected: a server that closes the first three dials is dialed again after 250, 500 and 1000 ms of the injected clock, each later dial bounded by the budget left, and the fourth dial, within the budget, reaches a server of the cluster and the session registers", async () => {
      const closing = startFakeNats(() => "close");
      fakes.push(closing);
      const { clock, armed } = recordingClock(drivenClock(START_MS));
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      let dials = 0;
      let dialArmed: number[] = [];
      let ended: Outcome<NativeSession> | undefined;
      const starting = outcomeOf(
        startSession({
          cluster,
          user: RETRIED,
          clock,
          host,
          periods: quietPeriods(),
          dialPlan: { firstDelayMs: 250, maxDelayMs: 1_000, budgetMs: 10_000 },
          connect: async (options) => {
            dials += 1;
            if (dials < 4) return natsConnect({ ...options, servers: [closing.url] });
            const connection = await natsConnect(options);
            dialArmed = armed.map((wait) => wait.ms);
            return connection;
          },
        })
      ).then((outcome) => {
        ended = outcome;
        return outcome;
      });
      for (const wait of [250, 500, 1_000]) {
        await until(`the wait of ${wait} ms`, () => {
          if (ended?.error !== undefined) throw ended.error;
          return clock.pending().some((timer) => timer.ms === wait);
        });
        clock.advance(wait);
      }
      sessionOf(await settled("the start on the fourth dial", starting));
      await until("the registration", () => registered(RETRIED));
      expect(dials).toBe(4);
      expect(closing.connections()).toBe(3);
      expect(dialArmed).toEqual([10_000, 250, 9_750, 500, 9_250, 1_000, 8_250]);
      expect(armed[6]).toEqual({ ms: 8_250, disarmed: true });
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

    // The first dial meets a fake server's close, which a redial cures; the second meets servers of
    // the cluster that refuse its credential, which no redial does: the start fails with their
    // refusal, the last dial's own error.
    test("NATS error names: each refusal a server of the cluster sends keeps nats.js's own error name and is named in nats-server's own words: the refusal of a credential at a start's last dial fails the start under AuthorizationError, and the refusal of a subscription outside a session context's grant comes under PermissionViolationError", async () => {
      const closing = startFakeNats(() => "close");
      fakes.push(closing);
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      let dials = 0;
      const starting = outcomeOf(
        startSession({
          cluster,
          user: NAMED,
          clock,
          host,
          periods: quietPeriods(),
          connect: (options) => {
            dials += 1;
            return natsConnect(
              dials === 1
                ? { ...options, servers: [closing.url] }
                : { ...options, pass: randomId128() }
            );
          },
        })
      );
      await until("the wait after the closed dial", () =>
        clock.pending().some((timer) => timer.ms === NATS_DIAL_PLAN.firstDelayMs)
      );
      clock.advance(NATS_DIAL_PLAN.firstDelayMs);
      const refusedStart = await settled("the start the servers refused", starting);
      expect(dials).toBe(2);
      expect(refusedStart.error?.name).toBe("AuthorizationError");
      expect(natsRefusal(refusedStart.error)).toBe("Authorization Violation");
      expect(natsFailureReason(refusedStart.error)).toBe("Authorization Violation");

      const connection = await cluster.connectSession(NAMED.sid, NAMED.ctx);
      open.push(connection);
      const outside = sessionLiveSubject(SENDER.sid, SENDER.ctx);
      const refusal = Promise.withResolvers<Error>();
      connection.subscribe(outside, {
        callback: (error) => {
          if (error !== null) refusal.resolve(error);
        },
      });
      const refused = await settled("the server's refusal of the subscription", refusal.promise);
      expect(refused).toMatchObject({
        name: "PermissionViolationError",
        operation: "subscription",
        subject: outside,
      });
      expect(natsFailureReason(refused)).toBe(
        "the server refused a permission (its text is withheld)"
      );
    });
  }
);

// The empty-budget case is the one case of the send checks that runs on the catch-up stand-in,
// whose clock a row moves past the budget's wait, in a cluster of its own.
describe.skipIf(!takesStandInRows)("a native session's empty sender budget", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [LIMITED] });
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  /** The catch-up stand-in's own clock, which neither a session nor a host reads: the row moves it
   *  past the sender budget's wait. */
  let catchupNow = CATCHUP_START_MS;

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup"), now: () => catchupNow });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await catchup?.close().catch(() => {});
    },
  });

  // The stand-in's budget of one message, refilled each 2.5 seconds of its clock: the first send
  // takes it, and a second one second later finds it empty.
  test("an empty budget: with a rate set, the stand-in answers a reservation unavailable with the reason sender_rate_limited and the wait, and the publish answers that retryable outcome with that reason and wait, publishes nothing and keeps the publication id; the send after the wait reserves again under the same id and is stored", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({
      cluster,
      user: LIMITED,
      clock,
      host,
      periods: quietPeriods(),
      senderBudget: "rated",
    });
    sessions.push(session);
    await until(
      "the context's registration",
      () => catchup.requestsOf("register", LIMITED).length > 0
    );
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
});

/** A host the dial rows never reach: each of their starts fails before the context registers. */
const UNREACHED_HOST: NativeHost = {
  handle: async () => "applied",
  reportGap: async () => "applied",
  follows: async () => [],
  waitsForNewerReader: () => {},
  withheldCopies: () => {},
  contextIsNew: async () => "known",
};

otherDescribe("the bounded dial at a native session's start", () => {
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
      rolePage: { frames: 48, bytes: 3 << 18, reserve: { frames: 16, bytes: 1 << 18 } },
      presence: PRESENCE,
      onAgentStreamControl: () => {},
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

  // Each armed wait of the clock is read as it is armed: the dials' bounds, each the budget left
  // and at most the timeout, and the waits between them, each twice the one before, up to the cap.
  test("pass-budget retries: a server that closes every dial is dialed again after 250, 500 and 1000 ms while the budget allows, and the start then fails with the last dial's own error", async () => {
    const server = fake(() => "close");
    const { clock, armed } = recordingClock(drivenClock(START_MS));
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
    expect(armed.map((wait) => wait.ms)).toEqual([10_000, 250, 2_750, 500, 2_250, 1_000, 1_250]);
    expect(clock.pending()).toEqual([]);
  });
});
