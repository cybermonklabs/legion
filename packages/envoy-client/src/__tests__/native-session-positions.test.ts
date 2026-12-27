import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  buildFanoutMarkerHeader,
  type CatchupRegisterResult,
  contextId,
  decodeCatchup,
  decodeEnvoyNativePosition,
  decodeFrame,
  ENVOY_CONTEXT_HEAD_KEY_TOKEN,
  ENVOY_CONTEXT_PREFIX,
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITION_PROTOCOL,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyNativePosition,
  encodeEnvoyNativePosition,
  envoyLegacyPositionKey,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER,
  NATS_SEQUENCE_HEADER,
  nativePositionDirectGetSubject,
  nativePositionKeySubject,
  registrationStream,
  SOURCE_SEQ_HEADER,
  SOURCE_STREAM_ID_HEADER,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { JetStreamApiCodes, jetstream, jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import {
  type Msg,
  type NatsConnection,
  type Payload,
  PermissionViolationError,
  type PublishOptions,
  type SubscriptionOptions,
} from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  kvDirectGetSubject,
  kvStream,
  msgHeaders,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  publishFanout,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import {
  REGISTRATION_STREAM,
  REGISTRATION_STREAM_ID,
  registrationMarkerSource,
  republished,
} from "../../test/native/frame-builders";
import { type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  CATCHUP_START_MS,
  clusterHooks,
  copyHeaders,
  envelopeBody,
  PROJECT,
  positionWhen,
  readPosition,
  registrationEvent,
  requestsAnswered,
  SOURCE_STREAM,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes, randomId128 } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import {
  EMPTY_POSITION,
  natsPositionStore,
  PositionKeeper,
  positionDraft,
} from "../native/positions";
import { headerEntries, type NativeSession } from "../native/session";

// The native position record on the three-server cluster: the session account's grant of its
// position key (its write and its direct get, and no other key), the compare-and-set write, the
// confirmation of the position read at the start (with a direct get answered before the newest
// write), a write whose acknowledgement is lost, and the record's rules as the session writes
// it, from the registration's write on: a context that has handled no copy yet names no source
// (`source_stream_id` "" with `source_seq` 0), a stored record with either invalid source pair is
// refused at the read and never written, and a write that handles nothing is the write's outcome
// `accounted`. A read's accounted writes follow the copies it hands over, so a row that asserts a
// copy's own write reads it from a watch of the key (`watchPosition`).
// Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-positions.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const GRANT = sessionUser("sess-positions-grant");
const OTHER = sessionUser("sess-positions-other");
const KEEPER = sessionUser("sess-positions-keeper");
const CREATED = sessionUser("sess-positions-created");
const DUPLICATE = sessionUser("sess-positions-duplicate");
const AHEAD = sessionUser("sess-positions-ahead");
const REGISTER = sessionUser("sess-positions-register");
const VOIDED = sessionUser("sess-positions-voided");
const FRESH = sessionUser("sess-positions-fresh");
const RETRY = sessionUser("sess-positions-retry");
const READ_AGAIN = sessionUser("sess-positions-read-again");
const HELD = sessionUser("sess-positions-held");
const LOWER_TAIL = sessionUser("sess-positions-lower-tail");
const LOWER_TAIL_SIBLING = {
  sid: LOWER_TAIL.sid,
  ctx: contextId(LOWER_TAIL.sid, TOKEN.scope, true, [PROJECT]),
};
const CONFIRM = sessionUser("sess-positions-confirm");
const PAIRS = sessionUser("sess-positions-pairs");
const INCARNATION = sessionUser("sess-positions-incarnation");
const HEAD_PAIR = sessionUser("sess-positions-head-pair");
const OTHER_PAIR = sessionUser("sess-positions-other-pair");
const OTHER_PAIR_EARLIER = {
  sid: OTHER_PAIR.sid,
  ctx: contextId(OTHER_PAIR.sid, TOKEN.scope, true, [PROJECT]),
};
const OWN_FIRST = sessionUser("sess-positions-own-first");
const HEADERLESS = sessionUser("sess-positions-headerless");
const STALE_REGISTERED = sessionUser("sess-positions-stale-registered");
const STALE_HANDLED = sessionUser("sess-positions-stale-handled");
const LOST_LANDED = sessionUser("sess-positions-lost-landed");
const LOST_UNLANDED = sessionUser("sess-positions-lost-unlanded");
const LOST_FRESH = sessionUser("sess-positions-lost-fresh");

/** One request the keeper's context inbox sent for its position: a direct get or a write, the
 *  revision a write rests on (its `Nats-Expected-Last-Subject-Sequence`), its body, and the
 *  server's answer, whether or not the inbox still waited for it. */
interface PositionExchange {
  readonly kind: "read" | "write";
  readonly value: string;
  readonly expected: string | undefined;
  answer?: Msg;
}

/** Whether `exchange` is a write the stream refused for the revision it rested on. */
function isConflict(exchange: PositionExchange | undefined): boolean {
  const code = exchange?.answer?.json<{ error?: { err_code?: number } }>().error?.err_code;
  return (
    code === JetStreamApiCodes.StreamWrongLastSequence ||
    code === JetStreamApiCodes.StreamWrongLastSequenceUnknown
  );
}

/**
 * `connection` as `user`'s context inbox uses it. It records each position request and the
 * server's answer. A row can hold the next write before it reaches the server, then send it after
 * the inbox's wait has ended or never send it; and hold the server's answer to the next direct get,
 * so a later write can land before the keeper sees that older answer.
 */
function positionWire(connection: NatsConnection, user: NativeSessionUser) {
  const writeSubject = nativePositionKeySubject(user.sid, user.ctx);
  const readSubject = nativePositionDirectGetSubject(user.sid, user.ctx);
  const exchanges: PositionExchange[] = [];
  const pending = new Map<string, PositionExchange>();
  let holdWrite = false;
  let heldWrite: { readonly send: () => void } | undefined;
  let holdRead = false;
  let heldRead: { readonly message: Msg; readonly release: () => void } | undefined;
  const wrapped = new Proxy(connection, {
    get(target, key) {
      if (key === "publish") {
        return (subject: string, payload?: Payload, options?: PublishOptions) => {
          const kind =
            subject === writeSubject ? "write" : subject === readSubject ? "read" : undefined;
          if (kind !== undefined && options?.reply !== undefined) {
            const exchange: PositionExchange = {
              kind,
              value: typeof payload === "string" ? payload : new TextDecoder().decode(payload),
              expected:
                options.headers?.get(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER) || undefined,
            };
            exchanges.push(exchange);
            pending.set(options.reply, exchange);
            if (kind === "write" && holdWrite) {
              holdWrite = false;
              heldWrite = { send: () => target.publish(subject, payload, options) };
              return;
            }
          }
          target.publish(subject, payload, options);
        };
      }
      if (key === "subscribe") {
        return (subject: string, options?: SubscriptionOptions) => {
          const callback = options?.callback;
          if (callback === undefined) return target.subscribe(subject, options);
          return target.subscribe(subject, {
            ...options,
            callback(error, message) {
              const exchange = pending.get(message.subject);
              if (exchange !== undefined) {
                exchange.answer = message;
                pending.delete(message.subject);
              }
              if (error === null && exchange?.kind === "read" && holdRead) {
                holdRead = false;
                heldRead = { message, release: () => callback(error, message) };
                return;
              }
              callback(error, message);
            },
          });
        };
      }
      const value = Reflect.get(target, key, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  return {
    connection: wrapped,
    exchanges,
    holdNextWrite() {
      heldWrite = undefined;
      holdWrite = true;
    },
    heldWrite: () => heldWrite,
    holdNextRead() {
      heldRead = undefined;
      holdRead = true;
    },
    heldRead: () => heldRead,
  };
}

describe.skipIf(!takesStandInRows)("the native position record", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      GRANT,
      OTHER,
      KEEPER,
      CREATED,
      REGISTER,
      VOIDED,
      FRESH,
      RETRY,
      HELD,
      LOWER_TAIL,
      LOWER_TAIL_SIBLING,
      CONFIRM,
      PAIRS,
      INCARNATION,
      HEAD_PAIR,
      OWN_FIRST,
      HEADERLESS,
      STALE_REGISTERED,
      STALE_HANDLED,
      LOST_LANDED,
      LOST_UNLANDED,
      LOST_FRESH,
    ],
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  const inboxes: ContextInbox[] = [];
  let harness: NatsConnection;
  let catchupConnection: NatsConnection;
  let catchup: CatchupStandIn;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchupConnection = await store("catchup");
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    },
  });

  // A row's session can end before it reaches a knob the row set, a hold of its first read say; a
  // stand-in of the row's own ends that knob with the row instead of holding the next row's request.
  beforeEach(async () => {
    catchup = await catchupStandIn({ connection: catchupConnection });
  });

  afterEach(async () => {
    try {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      for (const inbox of inboxes.splice(0)) inbox.close();
    } finally {
      await catchup?.close();
    }
  });

  async function begin(user: NativeSessionUser, host?: HostStandIn) {
    const clock = drivenClock(START_MS);
    const stand = host ?? hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({ cluster, user, clock, host: stand, periods });
    sessions.push(session);
    return { clock, host: stand, session };
  }

  /** A session account connection of `user` and the permission refusals the server sends it. */
  async function sessionConnection(user: NativeSessionUser) {
    const connection = await cluster.connectSession(user.sid, user.ctx);
    open.push(connection);
    const refusals: PermissionViolationError[] = [];
    void (async () => {
      for await (const status of connection.status()) {
        if (status.type === "error" && status.error instanceof PermissionViolationError) {
          refusals.push(status.error);
        }
      }
    })();
    return { connection, refusals };
  }

  /** A keeper of `user`'s position on a session account connection of its own and a driven clock,
   *  and the store it writes through. */
  async function keeperOf(user: NativeSessionUser) {
    const { connection } = await sessionConnection(user);
    const clock = drivenClock(START_MS);
    const inbox = new ContextInbox({
      connection,
      session: user.sid,
      context: user.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    const store = natsPositionStore(inbox, user.sid, user.ctx, periods);
    const errors: unknown[] = [];
    const keeper = new PositionKeeper({
      store,
      mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
      clock,
      periods,
      onWriteError: (error) => errors.push(error),
    });
    return { store, keeper, errors };
  }

  /** A position record of `user`'s context as a session writes it. */
  async function recordOf(user: NativeSessionUser): Promise<EnvoyNativePosition> {
    return {
      protocol: ENVOY_POSITION_PROTOCOL,
      mailbox_stream_id: await cluster.mailboxStreamId(),
      mailbox_subject: sessionMailboxSubject(user.sid, user.ctx),
      mailbox_seq: 9,
      registration_seq: 2,
      registration_stream: REGISTRATION_STREAM,
      read_seq: 9,
      source_stream_id: SOURCE_STREAM,
      source_seq: 3,
      accounted_seq: 0,
      outcome: "handled",
      repeats: 4,
    };
  }

  async function controlledKeeper(user: NativeSessionUser) {
    const connection = await cluster.connectSession(user.sid, user.ctx, {
      servers: [cluster.urls[0] as string],
      noRandomize: true,
    });
    open.push(connection);
    const wire = positionWire(connection, user);
    const clock = drivenClock(START_MS);
    const inbox = new ContextInbox({
      connection: wire.connection,
      session: user.sid,
      context: user.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    await connection.flush();
    inboxes.push(inbox);
    const keeper = new PositionKeeper({
      store: natsPositionStore(inbox, user.sid, user.ctx, periods),
      mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
      clock,
      periods,
    });
    return { keeper, wire, clock };
  }

  async function leaderPosition(user: NativeSessionUser) {
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const message = await jsm.streams.getMessage(kvStream(ENVOY_POSITIONS_BUCKET), {
      last_by_subj: nativePositionKeySubject(user.sid, user.ctx),
    });
    if (message === null) throw new Error("the leader holds no position");
    return {
      revision: message.seq,
      position: decodeEnvoyNativePosition(new TextDecoder().decode(message.data)),
    };
  }

  /** Waits until a direct get sent on each server returns `revision` of `user`'s position. */
  async function directGetsHold(user: NativeSessionUser, revision: number) {
    for (const url of cluster.urls) {
      const connection = await cluster.connectStore("harness", {
        servers: [url],
        noRandomize: true,
      });
      try {
        const kv = await new Kvm(connection).open(ENVOY_POSITIONS_BUCKET);
        await until(`a direct get on ${url} returning revision ${revision}`, async () => {
          const entry = await kv.get(envoyNativePositionKey(user.sid, user.ctx));
          return entry?.revision === revision;
        });
      } finally {
        await connection.close();
      }
    }
  }

  // A held stale direct-get answer: the answer NATS gave for a revision the stream stored, held
  // before the library reads it until the leader has committed a newer revision. Every revision,
  // the refused compare-and-set and the confirmed position come from NATS itself.
  for (const scenario of [
    {
      user: STALE_REGISTERED,
      name: "a registration again that reset read_seq",
      newer: (older: EnvoyNativePosition): EnvoyNativePosition => ({
        ...older,
        registration_seq: older.registration_seq + 1,
        read_seq: 0,
        outcome: "registered",
        accounted_seq: 7,
        accounted_at: formatNatsTimeStamp(BigInt(START_MS) * 1_000_000n),
      }),
    },
    {
      user: STALE_HANDLED,
      name: "a newer handled copy",
      newer: (older: EnvoyNativePosition): EnvoyNativePosition => ({
        ...older,
        mailbox_seq: older.mailbox_seq + 1,
        read_seq: older.read_seq + 1,
        source_seq: older.source_seq + 1,
        repeats: 0,
      }),
    },
  ]) {
    test(`a held stale direct-get answer is not used before the leader confirms the position: ${scenario.name}`, async () => {
      const { user } = scenario;
      const older = await recordOf(user);
      const newer = scenario.newer(older);
      const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
      const firstRevision = await kv.put(
        envoyNativePositionKey(user.sid, user.ctx),
        encodeEnvoyNativePosition(older)
      );
      await directGetsHold(user, firstRevision);
      const { keeper, wire } = await controlledKeeper(user);
      wire.holdNextRead();
      const loading = keeper.load();
      const stale = await until("the held stale direct-get answer", wire.heldRead);
      expect(stale.message.headers?.get(NATS_SEQUENCE_HEADER)).toBe(String(firstRevision));
      expect(decodeEnvoyNativePosition(stale.message.string())).toEqual(older);
      expect(keeper.current()).toEqual(EMPTY_POSITION);
      const newestRevision = await kv.put(
        envoyNativePositionKey(user.sid, user.ctx),
        encodeEnvoyNativePosition(newer)
      );
      await directGetsHold(user, newestRevision);
      stale.release();
      const loaded = await settled("the leader-confirmed position", loading);
      expect(loaded).toEqual(positionDraft(newer));
      expect(keeper.current()).toEqual(positionDraft(newer));
      expect(wire.exchanges.map((exchange) => exchange.kind)).toEqual([
        "read",
        "write",
        "read",
        "write",
      ]);
      const [, refused, , confirmed] = wire.exchanges;
      expect(refused?.expected).toBe(String(firstRevision));
      expect(isConflict(refused)).toBe(true);
      expect(confirmed?.expected).toBe(String(newestRevision));
      expect(await leaderPosition(user)).toEqual({
        position: newer,
        revision: newestRevision + 1,
      });
      await settled("the next conditional write", keeper.commit({ type: "duplicate" }));
      expect(await leaderPosition(user)).toEqual({
        position: { ...newer, repeats: newer.repeats + 1 },
        revision: newestRevision + 2,
      });
    });
  }

  for (const scenario of [
    { user: LOST_LANDED, landed: true, freshRead: false, name: "landed after an older read" },
    { user: LOST_UNLANDED, landed: false, freshRead: false, name: "did not land" },
    {
      user: LOST_FRESH,
      landed: true,
      freshRead: true,
      name: "landed and the direct get returns its new revision",
    },
  ]) {
    test(`a real NATS position write whose acknowledgement is lost: ${scenario.name}; the resend rests on the first attempt's revision and only one new revision stands`, async () => {
      const { user, landed, freshRead } = scenario;
      const older = await recordOf(user);
      const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
      const stored = await kv.put(
        envoyNativePositionKey(user.sid, user.ctx),
        encodeEnvoyNativePosition(older)
      );
      await directGetsHold(user, stored);
      const { keeper, wire, clock } = await controlledKeeper(user);
      await settled("the separate start confirmation", keeper.load());
      const base = (await leaderPosition(user)).revision;
      await directGetsHold(user, base);
      const expected = { ...older, repeats: older.repeats + 1 };
      const from = wire.exchanges.length;
      wire.holdNextWrite();
      const writing = keeper.commit({ type: "duplicate" });
      const write = await until("the first write held before the server", wire.heldWrite);
      clock.advance(periods.requestTimeoutMs);
      await until("the retry armed on the driven clock", () =>
        clock.pending().some((timer) => timer.ms === periods.unavailableRetryMs)
      );
      const land = async () => {
        write.send();
        await until("the write landed after its wait ended", async () => {
          return (await leaderPosition(user)).revision === base + 1;
        });
        await until("its acknowledgement reaching no pending request", () => {
          return wire.exchanges[from]?.answer;
        });
        await directGetsHold(user, base + 1);
      };
      if (landed && freshRead) await land();
      wire.holdNextRead();
      clock.advance(periods.unavailableRetryMs);
      const read = await until("the post-loss direct get answered", wire.heldRead);
      expect(read.message.headers?.get(NATS_SEQUENCE_HEADER)).toBe(
        String(freshRead ? base + 1 : base)
      );
      expect(decodeEnvoyNativePosition(read.message.string())).toEqual(
        freshRead ? expected : older
      );
      if (landed && !freshRead) await land();
      read.release();
      await settled("the lost write settled", writing);
      expect(await leaderPosition(user)).toEqual({ position: expected, revision: base + 1 });
      const exchanges = wire.exchanges.slice(from);
      expect(exchanges.slice(0, 3).map((exchange) => exchange.kind)).toEqual([
        "write",
        "read",
        "write",
      ]);
      const attempts = exchanges.filter((exchange) => exchange.kind === "write");
      for (const attempt of attempts) {
        expect(attempt.expected).toBe(String(base));
        expect(decodeEnvoyNativePosition(attempt.value)).toEqual(expected);
      }
      expect(isConflict(attempts[1])).toBe(landed);
      await settled("the next write after the loss", keeper.commit({ type: "duplicate" }));
      expect(await leaderPosition(user)).toEqual({
        position: { ...expected, repeats: expected.repeats + 1 },
        revision: base + 2,
      });
    });
  }

  test("the position read at the start is confirmed at the leader: the record read is written again, the same value, on the revision read, before the keeper starts from it", async () => {
    const record = await recordOf(CONFIRM);
    const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
    const revision = await kv.put(
      envoyNativePositionKey(CONFIRM.sid, CONFIRM.ctx),
      encodeEnvoyNativePosition(record)
    );
    const { keeper, errors } = await keeperOf(CONFIRM);
    const start = await settled("the start's read", keeper.load());
    expect(start).toEqual(positionDraft(record));
    // One more revision of the same value, written by the keeper's compare-and-set.
    expect(await readPosition(harness, CONFIRM)).toEqual({
      position: record,
      revision: revision + 1,
    });
    // Every later write rests on the revision the confirmation holds.
    await settled("the next write", keeper.commit({ type: "duplicate" }));
    expect(await readPosition(harness, CONFIRM)).toEqual({
      position: { ...record, repeats: record.repeats + 1 },
      revision: revision + 2,
    });
    expect(errors).toEqual([]);
    keeper.close();
  });

  test("a stored record with an empty source_stream_id and a nonzero source_seq, or a nonempty one with source_seq 0, is refused at the library's read and never written: the keeper starts from 0 at its revision with no confirming write, and its first write replaces it", async () => {
    const record = await recordOf(PAIRS);
    const key = envoyNativePositionKey(PAIRS.sid, PAIRS.ctx);
    const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
    const revisionOf = async () => (await kv.get(key))?.revision;
    for (const pair of [
      { source_stream_id: "", source_seq: 3 },
      { source_stream_id: SOURCE_STREAM, source_seq: 0 },
    ]) {
      const invalid = { ...record, ...pair };
      const text = JSON.stringify(invalid);
      expect(() => decodeEnvoyNativePosition(text)).toThrow("source_stream_id is empty exactly");
      const revision = await kv.put(key, text);
      const { store, keeper, errors } = await keeperOf(PAIRS);
      // The library's direct get finds the record and refuses it: a revision and no position.
      expect(await store.read()).toEqual({ revision });
      expect(await settled("the start's read", keeper.load())).toEqual(EMPTY_POSITION);
      expect(await revisionOf()).toBe(revision);
      // The codec refuses the pair before a write of it is sent.
      await expect(store.write(invalid, revision)).rejects.toThrow(
        "source_stream_id is empty exactly"
      );
      expect(await revisionOf()).toBe(revision);
      // The keeper's first write, the registration's, replaces the record at its revision.
      keeper.apply({ type: "identity", mailboxStreamId: record.mailbox_stream_id });
      await settled(
        "the registration's write",
        keeper.commit(registrationEvent(record.mailbox_stream_id, 5))
      );
      expect(await readPosition(harness, PAIRS)).toEqual({
        position: expect.objectContaining({
          outcome: "registered",
          source_stream_id: "",
          source_seq: 0,
        }),
        revision: revision + 1,
      });
      expect(errors).toEqual([]);
      keeper.close();
    }
  });

  test("the server refuses a session user's position write to another session's key", async () => {
    const { connection, refusals } = await sessionConnection(GRANT);
    const clock = drivenClock(START_MS);
    const inbox = new ContextInbox({
      connection,
      session: GRANT.sid,
      context: GRANT.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    const record: EnvoyNativePosition = {
      protocol: ENVOY_POSITION_PROTOCOL,
      mailbox_stream_id: await cluster.mailboxStreamId(),
      mailbox_subject: sessionMailboxSubject(OTHER.sid, OTHER.ctx),
      mailbox_seq: 1,
      registration_seq: 1,
      registration_stream: REGISTRATION_STREAM,
      read_seq: 1,
      source_stream_id: SOURCE_STREAM,
      source_seq: 1,
      accounted_seq: 0,
      outcome: "handled",
      repeats: 0,
    };
    const written = natsPositionStore(inbox, OTHER.sid, OTHER.ctx, periods).write(record, 0);
    const refused = await until("the server's refusal of the write", () =>
      refusals.find((refusal) => refusal.operation === "publish")
    );
    expect(refused.subject).toBe(nativePositionKeySubject(OTHER.sid, OTHER.ctx));
    // The write gets no acknowledgement, and fails once its wait has passed.
    clock.advance(periods.requestTimeoutMs);
    await expect(written).rejects.toThrow("no acknowledgement");
    expect(await readPosition(harness, OTHER)).toBeUndefined();
  });

  test("the server refuses a session user's direct get of another context's key and of another session's key, and answers its own and its legacy key", async () => {
    const { connection, refusals } = await sessionConnection(GRANT);
    const otherContext = contextId(GRANT.sid, "session", true, []);
    const refusedSubjects = [
      nativePositionDirectGetSubject(GRANT.sid, otherContext),
      nativePositionDirectGetSubject(OTHER.sid, OTHER.ctx),
    ];
    for (const subject of refusedSubjects)
      connection.publish(subject, "", {
        reply: `${cluster.sessionOptions(GRANT.sid, GRANT.ctx).inboxPrefix}.refused`,
      });
    await until("both reads refused", () =>
      refusedSubjects.every((subject) =>
        refusals.some((refusal) => refusal.operation === "publish" && refusal.subject === subject)
      )
    );
    for (const subject of [
      nativePositionDirectGetSubject(GRANT.sid, GRANT.ctx),
      kvDirectGetSubject(ENVOY_POSITIONS_BUCKET, envoyLegacyPositionKey(GRANT.sid)),
    ]) {
      const answer = await settled(
        `the direct get ${subject}`,
        connection.request(subject, "", { timeout: 10_000 })
      );
      // No entry is held under the key: the stream answers that it found none.
      expect(answer.headers?.code).toBe(404);
    }
  });

  test("a write resting on a stale revision gets the conflict, and the write after the read again lands on the record that read returns", async () => {
    const { connection } = await sessionConnection(KEEPER);
    const clock = drivenClock(START_MS);
    const inbox = new ContextInbox({
      connection,
      session: KEEPER.sid,
      context: KEEPER.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    const errors: unknown[] = [];
    const keeper = new PositionKeeper({
      store: natsPositionStore(inbox, KEEPER.sid, KEEPER.ctx, periods),
      mailboxSubject: sessionMailboxSubject(KEEPER.sid, KEEPER.ctx),
      clock,
      periods,
      onWriteError: (error) => errors.push(error),
    });
    // The keeper reads the key empty and writes its registration, as every keeper's first write
    // is; another write then stores a record on it.
    await keeper.load();
    const identity = await cluster.mailboxStreamId();
    keeper.apply({ type: "identity", mailboxStreamId: identity });
    await settled("the registration's write", keeper.commit(registrationEvent(identity, 2)));
    const stored: EnvoyNativePosition = {
      protocol: ENVOY_POSITION_PROTOCOL,
      mailbox_stream_id: identity,
      mailbox_subject: sessionMailboxSubject(KEEPER.sid, KEEPER.ctx),
      mailbox_seq: 9,
      registration_seq: 2,
      registration_stream: REGISTRATION_STREAM,
      read_seq: 9,
      source_stream_id: SOURCE_STREAM,
      source_seq: 3,
      accounted_seq: 0,
      outcome: "handled",
      repeats: 4,
    };
    const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
    const revision = await kv.put(
      envoyNativePositionKey(KEEPER.sid, KEEPER.ctx),
      encodeEnvoyNativePosition(stored)
    );
    keeper.apply({ type: "duplicate" });
    await settled(
      "the keeper's write",
      keeper.commit({
        type: "copy",
        outcome: "handled",
        place: { mailboxStreamId: identity, seq: 5, own: true },
        source: { streamId: SOURCE_STREAM, seq: 1 },
      })
    );
    const read = await readPosition(harness, KEEPER);
    expect(read?.revision).toBe(revision + 1);
    // The record the read returned, with the keeper's events applied by the rule: no sequence
    // lowered, the repeat added.
    expect(read?.position).toEqual({ ...stored, repeats: 5 });
    expect(errors).toEqual([]);
    keeper.close();
  });

  test("a write after a direct get that read no key is a create: another writer's record stored between the read and the write makes the stream refuse it for its expected empty subject, and the keeper reads the key again and lands its write on that record", async () => {
    const { connection } = await sessionConnection(CREATED);
    const clock = drivenClock(START_MS);
    const inbox = new ContextInbox({
      connection,
      session: CREATED.sid,
      context: CREATED.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    const errors: unknown[] = [];
    const keeper = new PositionKeeper({
      store: natsPositionStore(inbox, CREATED.sid, CREATED.ctx, periods),
      mailboxSubject: sessionMailboxSubject(CREATED.sid, CREATED.ctx),
      clock,
      periods,
      onWriteError: (error) => errors.push(error),
    });
    // The keeper reads the key empty; another writer then creates it.
    await keeper.load();
    const identity = await cluster.mailboxStreamId();
    const stored: EnvoyNativePosition = {
      protocol: ENVOY_POSITION_PROTOCOL,
      mailbox_stream_id: identity,
      mailbox_subject: sessionMailboxSubject(CREATED.sid, CREATED.ctx),
      mailbox_seq: 9,
      registration_seq: 2,
      registration_stream: REGISTRATION_STREAM,
      read_seq: 9,
      source_stream_id: SOURCE_STREAM,
      source_seq: 3,
      accounted_seq: 0,
      outcome: "handled",
      repeats: 4,
    };
    const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
    const revision = await kv.put(
      envoyNativePositionKey(CREATED.sid, CREATED.ctx),
      encodeEnvoyNativePosition(stored)
    );
    // The keeper's first write, the registration's, is a create: it expects the key empty.
    keeper.apply({ type: "identity", mailboxStreamId: identity });
    await settled("the registration's write", keeper.commit(registrationEvent(identity, 2)));
    const read = await readPosition(harness, CREATED);
    expect(read?.revision).toBe(revision + 1);
    // The other writer's record stays, with the registration of its own pair applied to it: no
    // sequence lowered and no source dropped.
    expect(read?.position).toMatchObject({
      mailbox_seq: stored.mailbox_seq,
      read_seq: stored.read_seq,
      source_stream_id: SOURCE_STREAM,
      source_seq: stored.source_seq,
      registration_seq: 2,
      outcome: "registered",
    });
    expect(errors).toEqual([]);
    keeper.close();
  });

  test("a watermark the session accounted for is a write of its own, outcome accounted, that keeps the position and the source; a second within the hour writes nothing", async () => {
    const { connection } = await sessionConnection(HELD);
    const clock = drivenClock(START_MS);
    const inbox = new ContextInbox({
      connection,
      session: HELD.sid,
      context: HELD.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    const keeper = new PositionKeeper({
      store: natsPositionStore(inbox, HELD.sid, HELD.ctx, periods),
      mailboxSubject: sessionMailboxSubject(HELD.sid, HELD.ctx),
      clock,
      periods,
    });
    await keeper.load();
    const identity = await cluster.mailboxStreamId();
    keeper.apply({ type: "identity", mailboxStreamId: identity });
    await settled("the registration's write", keeper.commit(registrationEvent(identity, 1)));
    await settled(
      "the copy's write",
      keeper.commit({
        type: "copy",
        outcome: "handled",
        place: { mailboxStreamId: identity, seq: 9, own: true },
        source: { streamId: SOURCE_STREAM, seq: 1 },
      })
    );
    const handled = await until("the copy's record", () => readPosition(harness, HELD));
    expect(handled.position).toMatchObject({
      outcome: "handled",
      mailbox_seq: 9,
      accounted_seq: 0,
    });
    const at = formatNatsTimeStamp(BigInt(START_MS) * 1_000_000n);
    expect(keeper.offerWatermark(identity, 7, at)).toBe(true);
    await settled("the watermark's write", keeper.whenDurable());
    const accounted = await until("the watermark's record", () => readPosition(harness, HELD));
    expect(accounted.revision).toBe(handled.revision + 1);
    expect(accounted.position).toEqual({
      ...handled.position,
      accounted_seq: 7,
      accounted_at: at,
      outcome: "accounted",
    });
    clock.advance(periods.watermarkMinIntervalMs - 1);
    const further = formatNatsTimeStamp(BigInt(START_MS + 1) * 1_000_000n);
    expect(keeper.offerWatermark(identity, 11, further)).toBe(false);
    await settled("the keeper owing no write", keeper.whenDurable());
    expect((await readPosition(harness, HELD))?.revision).toBe(accounted.revision);
    clock.advance(1);
    const later = formatNatsTimeStamp(
      BigInt(START_MS + periods.watermarkMinIntervalMs) * 1_000_000n
    );
    expect(keeper.offerWatermark("another-mailbox-stream", 6, later)).toBe(false);
    expect(keeper.offerWatermark(identity, 6, at)).toBe(false);
    expect(keeper.offerWatermark(identity, 6, later)).toBe(true);
    await settled("the lower tail's watermark write", keeper.whenDurable());
    const refreshed = await until("the refreshed watermark", () => readPosition(harness, HELD));
    expect(refreshed.revision).toBe(accounted.revision + 1);
    expect(refreshed.position).toEqual({ ...accounted.position, accounted_at: later });
    clock.advance(periods.watermarkMinIntervalMs - 1);
    const emptyAt = formatNatsTimeStamp(
      BigInt(START_MS + 2 * periods.watermarkMinIntervalMs) * 1_000_000n
    );
    expect(keeper.offerWatermark(identity, 0, emptyAt)).toBe(false);
    await settled("the throttled lower tail owing no write", keeper.whenDurable());
    expect((await readPosition(harness, HELD))?.revision).toBe(refreshed.revision);
    clock.advance(1);
    expect(keeper.offerWatermark(identity, 0, emptyAt)).toBe(true);
    await settled("the empty tail's watermark write", keeper.whenDurable());
    const empty = await until("the empty tail's watermark", () => readPosition(harness, HELD));
    expect(empty.revision).toBe(refreshed.revision + 1);
    expect(empty.position).toEqual({ ...refreshed.position, accounted_at: emptyAt });
    keeper.close();
  });

  test("a lower tail_seq from a quiet native tail check refreshes accounted_at without extra reads across 10 heartbeats", async () => {
    const user = LOWER_TAIL;
    await catchup.close();
    let serviceNow = CATCHUP_START_MS;
    catchup = await catchupStandIn({
      connection: catchupConnection,
      now: () => serviceNow,
    });
    const heartbeatMs = periods.watermarkMinIntervalMs / 10;
    const quietPeriods = nativePeriods({ heartbeatMs, presenceMs: heartbeatMs });
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    catchup.hold("tail");
    const session = await startSession({ cluster, user, clock, host, periods: quietPeriods });
    sessions.push(session);
    await until("the initial tail check", () => catchup.requestsOf("tail", user).length === 1);
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const marker = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
      last_by_subj: sessionMailboxSubject(user.sid, user.ctx),
    });
    if (marker === null) throw new Error("the registered context has no marker");
    const elsewhere = await storeCopy(cluster, harness, LOWER_TAIL_SIBLING, {
      label: "after-own-marker",
    });
    catchup.readTailSeq(user.sid, user.ctx, elsewhere.seq);
    expect(marker.seq).toBeLessThan(elsewhere.seq);
    expect(catchup.release("tail")).toBe(1);
    await positionWhen(
      harness,
      user,
      "the merged read's durable watermark above the own mailbox",
      (position) => position.activated === true && position.accounted_seq === elsewhere.seq
    );
    await requestsAnswered(clock, quietPeriods);
    const accounted = await until("the accounted native position", () =>
      readPosition(harness, user)
    );
    const reads = catchup.requestsOf("catchup", user).length;
    const tails = catchup.requestsOf("tail", user).length;
    expect(reads).toBeGreaterThan(0);
    expect(accounted.position).toMatchObject({
      mailbox_seq: marker.seq,
      read_seq: marker.seq,
      accounted_at: formatNatsTimeStamp(BigInt(CATCHUP_START_MS) * 1_000_000n),
    });
    catchup.tailSeq(user.sid, user.ctx, marker.seq);
    for (let tick = 1; tick <= 10; tick += 1) {
      await storeCopy(cluster, harness, OTHER, { label: `unrelated-mail-${tick}` });
      serviceNow += heartbeatMs;
      clock.advance(heartbeatMs);
      await until(
        "the quiet heartbeat's tail check",
        () => catchup.requestsOf("tail", user).length === tails + tick
      );
      await requestsAnswered(clock, quietPeriods);
      expect(catchup.requestsOf("tail", user)).toHaveLength(tails + tick);
      expect(catchup.requestsOf("catchup", user)).toHaveLength(reads);
      const expectedAt = formatNatsTimeStamp(
        BigInt(tick === 10 ? serviceNow : CATCHUP_START_MS) * 1_000_000n
      );
      const current = await until("the quiet native position", async () => {
        const position = await readPosition(harness, user);
        return position?.position.accounted_at === expectedAt ? position : undefined;
      });
      expect(current.revision).toBe(accounted.revision + (tick === 10 ? 1 : 0));
      expect(current.position).toEqual({
        ...accounted.position,
        ...(tick === 10
          ? { accounted_at: formatNatsTimeStamp(BigInt(serviceNow) * 1_000_000n) }
          : {}),
      });
    }
    expect(shown(host, user.sid)).toEqual([]);
    expect(host.reports()).toEqual([]);
  });

  test("a registration in force writes `registered` with its commit answer's registration_seq and registration_stream, the register answer's first watermark, read_seq 0 and no source, before any copy", async () => {
    // The context's first read waits, so no write moves the watermark after the registration's;
    // its marker's frame still comes before the read's answer and moves read_seq, so the row reads
    // the registration's own write.
    catchup.hold("catchup");
    const watch = await watchPosition(harness, FRESH);
    try {
      const { session } = await begin(FRESH);
      const position = await until("the registration's write", () =>
        watch.writes.find((write) => write.outcome === "registered")
      );
      expect(watch.writes[0]).toBe(position);
      const answers = catchup.registered(FRESH.sid, FRESH.ctx);
      expect(answers).toHaveLength(1);
      const answer = answers[0];
      expect(position).toEqual({
        protocol: ENVOY_POSITION_PROTOCOL,
        mailbox_stream_id: answer?.mailbox_stream_id,
        mailbox_subject: sessionMailboxSubject(FRESH.sid, FRESH.ctx),
        mailbox_seq: 0,
        registration_seq: answer?.commit.registration_seq,
        registration_stream: answer?.commit.registration_stream,
        read_seq: 0,
        source_stream_id: "",
        source_seq: 0,
        accounted_seq: answer?.accounted_seq,
        accounted_at: answer?.accounted_at,
        outcome: "registered",
        repeats: 0,
      });
      expect(session.counters().positionWriteFailures).toBe(0);
    } finally {
      watch.stop();
      catchup.release("catchup");
    }
  });

  test("a registration's answer applied again, as a retried registration gets it, keeps read_seq; a new registration starts it at 0 and keeps mailbox_seq and the source", async () => {
    const { connection } = await sessionConnection(RETRY);
    const clock = drivenClock(START_MS);
    const inbox = new ContextInbox({
      connection,
      session: RETRY.sid,
      context: RETRY.ctx,
      clock,
      random: cryptoRandomBytes,
    });
    inboxes.push(inbox);
    const errors: unknown[] = [];
    const keeper = new PositionKeeper({
      store: natsPositionStore(inbox, RETRY.sid, RETRY.ctx, periods),
      mailboxSubject: sessionMailboxSubject(RETRY.sid, RETRY.ctx),
      clock,
      periods,
      onWriteError: (error) => errors.push(error),
    });
    await keeper.load();
    const identity = await cluster.mailboxStreamId();
    const registration = registrationEvent(identity, 4);
    await settled("the registration's write", keeper.commit(registration));
    await settled(
      "the copy's write",
      keeper.commit({
        type: "copy",
        outcome: "handled",
        place: { mailboxStreamId: identity, seq: 6, own: true },
        source: { streamId: SOURCE_STREAM, seq: 2 },
      })
    );
    await settled("the retried registration's write", keeper.commit(registration));
    const retried = await positionWhen(
      harness,
      RETRY,
      "the retried registration's position",
      (p) => p.outcome === "registered" && p.mailbox_seq === 6
    );
    expect(retried).toMatchObject({
      registration_seq: 4,
      read_seq: 6,
      source_stream_id: SOURCE_STREAM,
      source_seq: 2,
    });
    await settled("the new registration's write", keeper.commit(registrationEvent(identity, 5)));
    const renewed = await positionWhen(
      harness,
      RETRY,
      "the new registration's position",
      (p) => p.registration_seq === 5
    );
    expect(renewed).toMatchObject({
      outcome: "registered",
      read_seq: 0,
      mailbox_seq: 6,
      source_stream_id: SOURCE_STREAM,
      source_seq: 2,
    });
    expect(errors).toEqual([]);
    keeper.close();
  });

  test("a registration marker from another ENVOY_NOTIFICATIONS incarnation with the same sequence keeps the merged position until the own stream marker activates it", async () => {
    catchup.leaveUnmarked(INCARNATION.sid, INCARNATION.ctx);
    const { host } = await begin(INCARNATION);
    await until(
      "the first merged read sent",
      () => catchup.requestsOf("catchup", INCARNATION).length > 0
    );
    const registration = catchup.registered(INCARNATION.sid, INCARNATION.ctx)[0];
    if (registration === undefined) throw new Error("the context has no registration");
    const mailbox = sessionMailboxSubject(INCARNATION.sid, INCARNATION.ctx);
    const foreign = await storeFanoutMarker(harness, {
      kind: "registration",
      mailboxSubject: mailbox,
      ...registrationMarkerSource(
        "another-notifications-incarnation",
        BigInt(registration.commit.registration_seq)
      ),
    });
    await positionWhen(
      harness,
      INCARNATION,
      "the foreign marker passed",
      (position) => position.read_seq === foreign
    );
    const rebuilt = await storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: mailbox,
      recoveryId: `recovery-${randomId128()}`,
    });
    const merged = await positionWhen(
      harness,
      INCARNATION,
      "the later marker passed in the merged view",
      (position) => position.read_seq === rebuilt
    );
    expect(merged).toMatchObject({
      mailbox_seq: 0,
      registration_seq: registration.commit.registration_seq,
      registration_stream: registration.commit.registration_stream,
    });
    const own = await catchup.storeRegistrationMarker(INCARNATION.sid, INCARNATION.ctx);
    await positionWhen(
      harness,
      INCARNATION,
      "the own stream marker passed",
      (position) => position.read_seq === own
    );
    const afterOwn = await storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: mailbox,
      recoveryId: `recovery-${randomId128()}`,
    });
    await positionWhen(
      harness,
      INCARNATION,
      "the marker after activation moved the own mailbox position",
      (position) => position.mailbox_seq === afterOwn && position.read_seq === afterOwn
    );
    const copy = await storeCopy(cluster, harness, INCARNATION, { label: "after-activation" });
    const activated = await positionWhen(
      harness,
      INCARNATION,
      "the live copy after activation",
      (position) => position.mailbox_seq === copy.seq
    );
    expect(activated.read_seq).toBe(copy.seq);
    expect(shown(host, INCARNATION.sid)).toEqual([copy.digest]);
  });

  test("after restart the own registration marker precedes a newer foreign marker with the same source sequence: activation at the own identity already moves the mailbox position between them", async () => {
    catchup.leaveUnmarked(OWN_FIRST.sid, OWN_FIRST.ctx);
    catchup.hold("tail", 2);
    const first = await begin(OWN_FIRST);
    const answer = await until(
      "the first registration",
      () => catchup.registered(OWN_FIRST.sid, OWN_FIRST.ctx)[0]
    );
    await until(
      "the first session's tail request",
      () => catchup.requestsOf("tail", OWN_FIRST).length === 1
    );
    await first.session.close();
    const pair = {
      registration_seq: answer.commit.registration_seq,
      registration_stream: answer.commit.registration_stream,
    };
    catchup.answerFromHead(OWN_FIRST.sid, OWN_FIRST.ctx, pair);
    const own = await catchup.storeRegistrationMarker(OWN_FIRST.sid, OWN_FIRST.ctx);
    const mailbox = sessionMailboxSubject(OWN_FIRST.sid, OWN_FIRST.ctx);
    const between = await storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: mailbox,
      recoveryId: `recovery-${randomId128()}`,
    });
    // Stored on a sibling context between the own marker and the foreign one: an activation at own
    // leaves the merged view before this copy, whereas activating at foreign delivers it.
    const sibling: NativeSessionUser = {
      sid: OWN_FIRST.sid,
      ctx: contextId(OWN_FIRST.sid, "named", true, [PROJECT]),
    };
    const afterOwn = await storeCopy(cluster, harness, sibling, { label: "sibling-after-own" });
    const foreign = await storeFanoutMarker(harness, {
      kind: "registration",
      mailboxSubject: mailbox,
      ...registrationMarkerSource("newer-foreign-notifications", BigInt(pair.registration_seq)),
    });
    expect(own).toBeLessThan(between);
    expect(between).toBeLessThan(afterOwn.seq);
    expect(afterOwn.seq).toBeLessThan(foreign);
    const watch = await watchPosition(harness, OWN_FIRST);
    try {
      const { session, host } = await begin(OWN_FIRST);
      await until(
        "the restarted registration",
        () => catchup.registered(OWN_FIRST.sid, OWN_FIRST.ctx)[1]
      );
      let released = 0;
      await until("both sessions' held tail answers released", () => {
        released += catchup.release("tail");
        return released === 2;
      });
      const passed = await until("the foreign marker passed", () =>
        watch.writes.find((position) => position.read_seq === foreign)
      );
      expect(passed).toMatchObject({ ...pair, mailbox_seq: foreign });
      expect(
        watch.writes.some(
          (write) =>
            write.activated === true && write.mailbox_seq >= own && write.mailbox_seq < foreign
        )
      ).toBe(true);
      expect(shown(host, OWN_FIRST.sid)).toEqual([]);
      expect(session.counters().positionWriteFailures).toBe(0);
    } finally {
      watch.stop();
    }
  });

  test("after restart a registration marker without its source headers is refused by the decoder and activates nothing before the own identity's marker arrives", async () => {
    catchup.leaveUnmarked(HEADERLESS.sid, HEADERLESS.ctx);
    catchup.hold("tail", 2);
    const first = await begin(HEADERLESS);
    const answer = await until(
      "the first registration",
      () => catchup.registered(HEADERLESS.sid, HEADERLESS.ctx)[0]
    );
    await until(
      "the first session's tail request",
      () => catchup.requestsOf("tail", HEADERLESS).length === 1
    );
    await first.session.close();
    catchup.answerFromHead(HEADERLESS.sid, HEADERLESS.ctx, answer.commit);
    const { session, host } = await begin(HEADERLESS);
    await until(
      "the restarted registration",
      () => catchup.registered(HEADERLESS.sid, HEADERLESS.ctx)[1]
    );
    const mailbox = sessionMailboxSubject(HEADERLESS.sid, HEADERLESS.ctx);
    const stored = buildFanoutMarkerHeader({
      kind: "registration",
      mailboxSubject: mailbox,
      mailboxStreamId: await cluster.mailboxStreamId(),
      ...registrationMarkerSource(REGISTRATION_STREAM_ID, BigInt(answer.commit.registration_seq)),
      fencePartition: 0n,
      fenceSeq: 0n,
      nonce: randomId128(),
    }).filter(([name]) => name !== SOURCE_SEQ_HEADER && name !== SOURCE_STREAM_ID_HEADER);
    const malformed = await publishFanout(harness, mailbox, new Uint8Array(), stored);
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const message = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: malformed.seq });
    if (message === null) throw new Error("the headerless marker was not stored");
    const decoded = decodeFrame(
      republished(headerEntries(message.header), BigInt(message.seq), 0n, { mailbox }),
      message.data
    );
    expect(decoded).toMatchObject({ ok: false, refusal: { reason: "missing_header" } });
    await until(
      "the headerless live marker refused",
      () => session.counters().frames.missing_header > 0
    );
    const checkpoint = await storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: mailbox,
      recoveryId: `recovery-${randomId128()}`,
    });
    expect((await readPosition(harness, HEADERLESS))?.position).toMatchObject({
      mailbox_seq: 0,
      read_seq: 0,
    });
    expect(shown(host, HEADERLESS.sid)).toEqual([]);
    // The stand-in builds only valid catch-up frames; the malformed stored item is removed after
    // the real republish has exercised the library's decoder and before its merged read starts.
    await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, malformed.seq);
    let released = 0;
    await until("both sessions' held tail answers released", () => {
      released += catchup.release("tail");
      return released === 2;
    });
    await until(
      "the later live marker refused before activation",
      () => session.counters().frames.before_activation > 0
    );
    const merged = await positionWhen(
      harness,
      HEADERLESS,
      "the merged read passing the non-activating marker",
      (position) => position.read_seq === checkpoint
    );
    expect(merged.mailbox_seq).toBe(0);
    await catchup.storeRegistrationMarker(HEADERLESS.sid, HEADERLESS.ctx);
    const after = await storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: mailbox,
      recoveryId: `recovery-${randomId128()}`,
    });
    await positionWhen(
      harness,
      HEADERLESS,
      "the valid own marker activating the context",
      (position) => position.mailbox_seq === after
    );
  });

  test("a registration again after a retired challenge writes the report's `gap` and then `registered` with its answer's registration_seq and watermark and read_seq 0, keeping mailbox_seq and the source; the next handled copy moves read_seq with mailbox_seq", async () => {
    const first = await storeCopy(cluster, harness, REGISTER, { label: "first" });
    // Every write is read: a read's accounted writes follow the copies it hands over.
    const watch = await watchPosition(harness, REGISTER);
    try {
      const { clock, host, session } = await begin(REGISTER);
      const handled = await until("the first copy's write", () =>
        watch.writes.find((write) => write.mailbox_seq === first.seq)
      );
      const [registration] = catchup.registered(REGISTER.sid, REGISTER.ctx);
      expect(handled).toMatchObject({
        outcome: "handled",
        read_seq: first.seq,
        registration_seq: registration?.commit.registration_seq,
        source_stream_id: SOURCE_STREAM,
        source_seq: 1,
      });
      // The first read then passes the registration's marker, its activation point, which moves
      // read_seq and mailbox_seq, and writes its watermark: the context's position before it is
      // registered again.
      const before = await until("the first read's watermark", () =>
        watch.writes.find((write) => write.accounted_seq > (registration?.accounted_seq ?? 0))
      );
      expect(before).toMatchObject({
        outcome: "accounted",
        source_stream_id: SOURCE_STREAM,
        source_seq: 1,
        activated: true,
      });
      expect(before.read_seq).toBeGreaterThan(first.seq);
      expect(before.mailbox_seq).toBe(before.read_seq);
      // The host's authority is away, so the challenge's report waits, and no registration goes
      // before it.
      const registered = catchup.requestsOf("register", REGISTER).length;
      host.authorityUnavailable(true);
      catchup.tailState(REGISTER.sid, REGISTER.ctx, { state: "retired", retirementSeq: 3 });
      await requestsAnswered(clock, periods);
      clock.advance(periods.heartbeatMs);
      await until("the report waiting on the host", () =>
        host.events().some((event) => event.item === "gap" && event.outcome === "wait")
      );
      await requestsAnswered(clock, periods);
      expect(catchup.requestsOf("register", REGISTER)).toHaveLength(registered);
      host.authorityUnavailable(false);
      clock.advance(periods.hostRetryMs);
      const gapped = await until("the gap's write", () =>
        watch.writes.find((write) => write.outcome === "gap")
      );
      expect(gapped).toEqual({ ...before, outcome: "gap", repeats: gapped.repeats });
      const again = await until("the registration's write", () =>
        watch.writes.find(
          (write) =>
            write.outcome === "registered" && write.registration_seq !== before.registration_seq
        )
      );
      expect(catchup.requestsOf("register", REGISTER)).toHaveLength(registered + 1);
      const answer = catchup.registered(REGISTER.sid, REGISTER.ctx)[1];
      // Every field of the record before it but the registration's own and `activated`, which a
      // write that names another pair leaves out; a frame read twice may have raised `repeats`
      // meanwhile.
      const { activated: _activated, ...kept } = before;
      expect(again).toEqual({
        ...kept,
        registration_seq: answer?.commit.registration_seq,
        read_seq: 0,
        accounted_seq: answer?.accounted_seq,
        accounted_at: answer?.accounted_at,
        outcome: "registered",
        repeats: again.repeats,
      });
      expect(again.registration_seq).toBeGreaterThan(before.registration_seq);
      const second = await storeCopy(cluster, harness, REGISTER, { label: "second" });
      const after = await until("the second copy's write", () =>
        watch.writes.find((write) => write.mailbox_seq === second.seq)
      );
      expect(after).toMatchObject({
        outcome: "handled",
        read_seq: second.seq,
        registration_seq: again.registration_seq,
      });
      expect(shown(host, REGISTER.sid)).toEqual([first.digest, second.digest]);
      expect(session.counters().positionWriteFailures).toBe(0);
    } finally {
      watch.stop();
    }
  });

  /**
   * `user`'s context activated at its registration's marker and then suspended once no request
   * waits; then its position record is deleted and ENVOY_NOTIFICATIONS restored under a new
   * identity. The context's next start sends a new change id, which finds no registration record.
   */
  async function activatedThenRestored(user: NativeSessionUser) {
    const mailbox = sessionMailboxSubject(user.sid, user.ctx);
    const first = await begin(user);
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    await until("the registration's marker", async () => {
      const last = await jsm.streams
        .getMessage(ENVOY_MAILBOXES_STREAM, { last_by_subj: mailbox })
        .catch(() => null);
      return last?.seq;
    });
    const rebuilt = await storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: mailbox,
      recoveryId: `recovery-${randomId128()}`,
    });
    await positionWhen(
      harness,
      user,
      "the marker after activation moved the own mailbox position",
      (position) => position.mailbox_seq === rebuilt
    );
    // A write still on its way would land after the deletion and give the restart a position.
    await requestsAnswered(first.clock, periods);
    await first.session.close();
    const answer = catchup.registered(user.sid, user.ctx)[0];
    if (answer === undefined) throw new Error("the context has no registration");
    const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
    await kv.delete(envoyNativePositionKey(user.sid, user.ctx));
    const restored = await cluster.replaceNotifications();
    const { registration_seq, registration_stream } = answer.commit;
    return { mailbox, rebuilt, head: { registration_seq, registration_stream }, restored };
  }

  test("after the registration's record expires, ENVOY_NOTIFICATIONS is restored under a new identity and the position is lost, the registration again of the same accepted set is answered with the accepted head's registration_seq and registration_stream, which the library writes and activates at", async () => {
    const { rebuilt, head, restored } = await activatedThenRestored(HEAD_PAIR);
    expect(registrationStream(restored)).not.toBe(head.registration_stream);
    catchup.answerFromHead(HEAD_PAIR.sid, HEAD_PAIR.ctx, head);
    const watch = await watchPosition(harness, HEAD_PAIR);
    try {
      const { session } = await begin(HEAD_PAIR);
      const registered = await until("the registration again's write", () =>
        watch.writes.find((write) => write.outcome === "registered")
      );
      expect(catchup.registered(HEAD_PAIR.sid, HEAD_PAIR.ctx)[1]?.commit).toMatchObject(head);
      expect(registered).toMatchObject({
        ...head,
        mailbox_seq: 0,
        read_seq: 0,
        source_stream_id: "",
        source_seq: 0,
      });
      // The kept marker of the head's registration activates the context again: the marker after
      // it moves the own mailbox position.
      const activated = await positionWhen(
        harness,
        HEAD_PAIR,
        "the marker after the kept one, activated",
        (position) => position.mailbox_seq === rebuilt
      );
      expect(activated).toMatchObject({ ...head, read_seq: rebuilt });
      expect(session.counters().positionWriteFailures).toBe(0);
    } finally {
      watch.stop();
    }
  });

  // Last: it replaces the stream every row above stores in.
  test("a new mailbox_stream_id voids mailbox_seq, read_seq and the watermark, and the new stream is read from its first copy", async () => {
    // Another session's copy comes first, so the old copy stands above the new stream's first place.
    await storeCopy(cluster, harness, OTHER, { label: "another session's" });
    const old = await storeCopy(cluster, harness, VOIDED, { label: "old" });
    const { host } = await begin(VOIDED);
    // The registration's marker, stored after the old copy, activates the context and moves
    // mailbox_seq past it.
    const before = await positionWhen(
      harness,
      VOIDED,
      "the activation's position and watermark",
      (p) => p.mailbox_seq > old.seq && p.accounted_at !== undefined
    );
    const watch = await watchPosition(harness, VOIDED);
    try {
      const replaced = await cluster.replaceMailboxes();
      const fresh = await storeCopy(cluster, harness, VOIDED, { label: "new" });
      expect(fresh.seq).toBeLessThan(old.seq);
      const after = await until("the new stream's first copy's write", () =>
        watch.writes.find(
          (write) => write.mailbox_stream_id === replaced && write.mailbox_seq === fresh.seq
        )
      );
      expect(after).toMatchObject({ read_seq: fresh.seq, accounted_seq: 0, outcome: "handled" });
      expect(after.accounted_at).toBeUndefined();
      expect(after.registration_seq).toBe(before.registration_seq);
      expect(shown(host, VOIDED.sid)).toEqual([old.digest, fresh.digest]);
    } finally {
      watch.stop();
    }
  });
});

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the native position record, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [DUPLICATE, AHEAD, READ_AGAIN, OTHER_PAIR, OTHER_PAIR_EARLIER],
      catchup: service,
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    async function begin(user: NativeSessionUser, host?: HostStandIn, token = TOKEN) {
      const clock = drivenClock(START_MS);
      const stand = host ?? hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const session = await startSession({ cluster, user, clock, host: stand, periods, token });
      sessions.push(session);
      return { clock, host: stand, session };
    }

    /** The results of the registrations the service committed or answered as in force for
     *  `user`'s context, in the order it answered them: a challenge is none. */
    function registrationsOf(user: NativeSessionUser): CatchupRegisterResult[] {
      return service.requestsOf("register", user).flatMap((request) => {
        if (request.answer === undefined) return [];
        try {
          return [decodeCatchup("CatchupRegisterResult", request.answer)];
        } catch {
          return [];
        }
      });
    }

    async function activatedThenRestored(user: NativeSessionUser) {
      const mailbox = sessionMailboxSubject(user.sid, user.ctx);
      service.leaveUnmarked(OTHER_PAIR_EARLIER);
      const earlierContext = await begin(OTHER_PAIR_EARLIER, undefined, {
        ...TOKEN,
        read_only: true,
      });
      // Its first watermark is ENVOY_MAILBOXES' tail when it registers, below every copy and
      // marker the row stores after it.
      await positionWhen(
        harness,
        OTHER_PAIR_EARLIER,
        "the earlier context's watermark",
        (position) => position.accounted_at !== undefined
      );
      await requestsAnswered(earlierContext.clock, periods);
      await earlierContext.session.close();
      const first = await begin(user);
      const [marker] = await until("the registration's marker", () => {
        const markers = service.markersOf(user);
        return markers.length > 0 && markers;
      });
      if (marker === undefined) throw new Error("the context has no registration marker");
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const stored = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: marker });
      const sourceStreamId = stored?.header.get(SOURCE_STREAM_ID_HEADER);
      if (sourceStreamId === undefined) throw new Error("the registration marker has no source");
      const beforeRestore = await storeFanoutMarker(harness, {
        kind: "rebuild_complete",
        mailboxSubject: mailbox,
        recoveryId: `recovery-${randomId128()}`,
      });
      await positionWhen(
        harness,
        user,
        "the marker after activation moved the own mailbox position",
        (position) => position.mailbox_seq === beforeRestore
      );
      for (
        let elapsed = 0;
        elapsed < periods.watermarkMinIntervalMs;
        elapsed += periods.heartbeatMs
      ) {
        await requestsAnswered(first.clock, periods);
        first.clock.advance(periods.heartbeatMs);
      }
      const retained = await positionWhen(
        harness,
        user,
        "the first registration's higher durable watermark",
        (position) => position.accounted_seq >= beforeRestore && position.accounted_at !== undefined
      );
      await requestsAnswered(first.clock, periods);
      await first.session.close();
      const answer = registrationsOf(user)[0];
      if (answer === undefined) throw new Error("the context has no registration");
      expect(retained.accounted_seq).toBeGreaterThan(answer.accounted_seq);
      const restored = await cluster.replaceNotifications();
      // The earlier marker must be above the retained mailbox floor so its identity, not the
      // floor, prevents activation.
      const earlier = await storeFanoutMarker(harness, {
        kind: "registration",
        mailboxSubject: mailbox,
        nonce: randomId128(),
        ...registrationMarkerSource(sourceStreamId, BigInt(answer.commit.registration_seq)),
      });
      const rebuilt = await storeFanoutMarker(harness, {
        kind: "rebuild_complete",
        mailboxSubject: mailbox,
        recoveryId: `recovery-${randomId128()}`,
      });
      expect(earlier).toBeGreaterThan(retained.mailbox_seq);
      const { registration_seq, registration_stream } = answer.commit;
      return {
        mailbox,
        rebuilt,
        head: { registration_seq, registration_stream },
        restored,
        retained,
      };
    }

    /**
     * Stores sends in the restored ENVOY_NOTIFICATIONS until its last sequence is `seq` - 1, once
     * its source has brought back every head the context records hold now and has nothing left to
     * bring: the head the next registration of a context writes then lands at `seq`.
     */
    async function notificationsUpTo(seq: number): Promise<void> {
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const headKeys = `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${ENVOY_CONTEXT_HEAD_KEY_TOKEN}.`;
      const records = await jsm.streams.info(kvStream(ENVOY_CONTEXT_RECORDS_BUCKET), {
        subjects_filter: `${headKeys}>`,
      });
      const heads = Object.keys(records.state.subjects ?? {}).map(
        (key) => `${ENVOY_CONTEXT_PREFIX}${key.slice(headKeys.length)}`
      );
      await until("the restored stream's source caught up", async () => {
        const restored = await jsm.streams.info(NOTIFICATIONS_STREAM, {
          subjects_filter: `${ENVOY_CONTEXT_PREFIX}>`,
        });
        const held = restored.state.subjects ?? {};
        return (
          heads.every((subject) => (held[subject] ?? 0) > 0) &&
          (restored.sources ?? []).every((source) => source.lag === 0)
        );
      });
      const subject = agentSubject(PROJECT, "sess-positions-filler");
      let { last_seq: last } = (await jsm.streams.info(NOTIFICATIONS_STREAM)).state;
      if (last >= seq)
        throw new Error(`the restored stream holds ${last} messages, past ${seq - 1}`);
      for (; last < seq - 1; last += 1) {
        await jetstream(harness).publish(subject, envelopeBody(subject, "sess-positions-filler"));
      }
    }

    // The decided rule: a duplicate behind the position raises repeats and keeps the position and
    // the last outcome, here the outcome of the handled copy it repeats.
    test("a duplicate behind the position raises repeats durably with no later mail, and moves neither the position nor its outcome", async () => {
      const watch = await watchPosition(harness, DUPLICATE);
      try {
        const { clock, host, session } = await begin(DUPLICATE);
        // The context activates at its registration's marker, which the rig stores once the service
        // commits the registration, and writes what its reads accounted for; the copy then comes
        // live, so its handled write is the position's last before the duplicate.
        const [marker] = await until("the registration's marker", () => {
          const stored = service.markersOf(DUPLICATE);
          return stored.length > 0 && stored;
        });
        await positionWhen(harness, DUPLICATE, "the context activated", (position) => {
          return position.mailbox_seq >= (marker ?? 0);
        });
        await requestsAnswered(clock, periods);
        const copy = await storeCopy(cluster, harness, DUPLICATE, { label: "once" });
        await until("the copy handled", () => shown(host, DUPLICATE.sid).length === 1);
        const first = await until("the copy's write", () =>
          watch.writes.find((write) => write.mailbox_seq === copy.seq)
        );
        expect(first).toMatchObject({ outcome: "handled", repeats: 0 });
        // The stored copy's republish again, as a server sends it a second time.
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        const message = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: copy.seq });
        const clockBefore = clock.now();
        const wallBefore = performance.now();
        harness.publish(sessionLiveSubject(DUPLICATE.sid, DUPLICATE.ctx), copy.envelope, {
          headers: msgHeaders(
            republished(headerEntries(message?.header), BigInt(copy.seq), BigInt(copy.previous), {
              mailbox: sessionMailboxSubject(DUPLICATE.sid, DUPLICATE.ctx),
            })
          ),
        });
        // No clock moves and no other mail comes: the write is durable within one second.
        const after = await until("the repeat counted", () =>
          watch.writes.find((write) => write.repeats === 1)
        );
        const durable = await readPosition(harness, DUPLICATE);
        expect(performance.now() - wallBefore).toBeLessThan(1000);
        expect(clock.now() - clockBefore).toBe(0);
        expect(watch.writes.indexOf(after)).toBe(watch.writes.indexOf(first) + 1);
        expect(after).toEqual({ ...first, repeats: 1 });
        expect(durable?.position).toEqual({ ...first, repeats: 1 });
        expect(session.counters().frames.repeat).toBe(1);
        expect(session.counters().positionWriteFailures).toBe(0);
        expect(shown(host, DUPLICATE.sid)).toHaveLength(1);
      } finally {
        watch.stop();
      }
    });

    test("a copy the host answers already-applied advances the position past it as repeat and raises repeats, with no second effect", async () => {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const publicationId = randomId128();
      const { digest } = await copyHeaders(cluster, AHEAD, { label: "known", publicationId });
      // The host's record already holds the publication, as after a crash before the receipt.
      expect(
        await host.handle({
          session: AHEAD.sid,
          publicationDigest: digest,
          origin: { subject: agentSubject(PROJECT, AHEAD.sid), project: PROJECT },
          envelope: new Uint8Array(),
          mailbox: {
            subject: sessionMailboxSubject(AHEAD.sid, AHEAD.ctx),
            sequence: 1n,
            mailboxStreamId: "x",
          },
          storedAtNs: 0n,
          replay: false,
        })
      ).toBe("applied");
      const copy = await storeCopy(cluster, harness, AHEAD, { label: "known", publicationId });
      // The read's accounted writes follow the copy's: the row reads the copy's own write.
      let alreadyAppliedAt: { readonly clockMs: number; readonly wallMs: number } | undefined;
      const observedHost: HostStandIn = {
        ...host,
        async handle(item) {
          const outcome = await host.handle(item);
          if (outcome === "already-applied" && alreadyAppliedAt === undefined) {
            alreadyAppliedAt = { clockMs: clock.now(), wallMs: performance.now() };
          }
          return outcome;
        },
      };
      const watch = await watchPosition(harness, AHEAD);
      try {
        const session = await startSession({
          cluster,
          user: AHEAD,
          clock,
          host: observedHost,
          periods,
        });
        sessions.push(session);
        const position = await until("the repeat's write", () =>
          watch.writes.find((write) => write.mailbox_seq === copy.seq)
        );
        const durable = await readPosition(harness, AHEAD);
        expect(alreadyAppliedAt).toBeDefined();
        expect(performance.now() - (alreadyAppliedAt?.wallMs ?? 0)).toBeLessThan(1000);
        expect(clock.now() - (alreadyAppliedAt?.clockMs ?? 0)).toBe(0);
        expect(position).toMatchObject({ outcome: "repeat", repeats: 1, read_seq: copy.seq });
        expect(durable?.position.mailbox_seq).toBeGreaterThanOrEqual(copy.seq);
        expect(durable?.position.repeats).toBeGreaterThanOrEqual(1);
        expect(shown(host, AHEAD.sid)).toEqual([digest]);
        expect(session.counters().positionWriteFailures).toBe(0);
      } finally {
        watch.stop();
      }
    });

    test("a start whose position read no stream answers reads it again after the unavailable interval of the injected clock, counts the failure, and completes once the read is answered", async () => {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      await cluster.removePositions();
      let removed = true;
      try {
        const starting = startSession({ cluster, user: READ_AGAIN, clock, host, periods });
        // The read gets no responder, and its next one waits on the injected clock.
        await until("the read's retry armed on the injected clock", () =>
          clock.pending().some((timer) => timer.ms === periods.unavailableRetryMs)
        );
        await cluster.createPositions();
        removed = false;
        // The registration's write, which the first read's marker follows with a write that moves
        // read_seq.
        const watch = await watchPosition(harness, READ_AGAIN);
        try {
          clock.advance(periods.unavailableRetryMs);
          const session = await settled("the start", starting);
          sessions.push(session);
          expect(session.counters().positionReadFailures).toBe(1);
          const position = await until("the registration's write", () =>
            watch.writes.find((write) => write.outcome === "registered")
          );
          expect(position).toMatchObject({ mailbox_seq: 0, read_seq: 0 });
        } finally {
          watch.stop();
        }
      } finally {
        if (removed) await cluster.createPositions();
      }
    });

    test("a registration again answered with another pair, the same registration_seq under the restored identity's registration_stream, is the pair the library keeps: the earlier pair's marker activates nothing, and the context activates only once the answered pair's marker arrives", async () => {
      const { mailbox, rebuilt, head, restored, retained } =
        await activatedThenRestored(OTHER_PAIR);
      const other = {
        registration_seq: head.registration_seq,
        registration_stream: registrationStream(restored),
      };
      expect(other.registration_stream).not.toBe(head.registration_stream);
      // The restore kept the context's record. The registration again of the accepted set writes
      // its head again, which lands in the restored stream at the earlier registration_seq once
      // that stream holds the sequences below it; the service answers it with that pair.
      await notificationsUpTo(head.registration_seq);
      // The row stores the answered pair's marker itself, after the merged read passed the earlier
      // pair's.
      service.leaveUnmarked(OTHER_PAIR);
      const watch = await watchPosition(harness, OTHER_PAIR);
      try {
        const { session } = await begin(OTHER_PAIR);
        const registered = await until("the registration again's write", () =>
          watch.writes.find(
            (write) =>
              write.outcome === "registered" &&
              write.registration_stream === other.registration_stream
          )
        );
        const again = await until(
          "the registration again's answer",
          () => registrationsOf(OTHER_PAIR)[1]
        );
        expect(again.commit).toMatchObject(other);
        expect(again.mailbox_stream_id).toBe(retained.mailbox_stream_id);
        expect(retained.accounted_seq).toBeGreaterThan(again.accounted_seq);
        expect(retained.accounted_at).not.toBe(again.accounted_at);
        expect(registered).toMatchObject({
          ...other,
          mailbox_stream_id: retained.mailbox_stream_id,
          mailbox_seq: retained.mailbox_seq,
          read_seq: 0,
        });
        expect(retained.activated).toBe(true);
        expect(registered.activated).toBeUndefined();
        expect(registered.accounted_seq).toBe(again.accounted_seq);
        expect(registered.accounted_at).toBe(again.accounted_at);
        // Activation at the earlier pair's marker would move mailbox_seq with the marker after it.
        const merged = await positionWhen(
          harness,
          OTHER_PAIR,
          "the merged read past the earlier pair's markers",
          (position) => position.read_seq >= rebuilt
        );
        expect(merged).toMatchObject({ ...other, mailbox_seq: retained.mailbox_seq });
        const own = await storeFanoutMarker(harness, {
          kind: "registration",
          mailboxSubject: mailbox,
          ...registrationMarkerSource(restored, BigInt(other.registration_seq)),
        });
        const after = await storeFanoutMarker(harness, {
          kind: "rebuild_complete",
          mailboxSubject: mailbox,
          recoveryId: `recovery-${randomId128()}`,
        });
        expect(own).toBeLessThan(after);
        const activated = await positionWhen(
          harness,
          OTHER_PAIR,
          "the marker after the answered pair's, activated",
          (position) => position.mailbox_seq === after
        );
        expect(activated).toMatchObject({ ...other, read_seq: after });
        expect(session.counters().positionWriteFailures).toBe(0);
      } finally {
        watch.stop();
      }
    });
  }
);
