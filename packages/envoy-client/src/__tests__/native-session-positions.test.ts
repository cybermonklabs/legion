import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  contextId,
  decodeEnvoyNativePosition,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITION_PROTOCOL,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyNativePosition,
  encodeEnvoyNativePosition,
  envoyLegacyPositionKey,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import { type NatsConnection, PermissionViolationError } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  kvDirectGetSubject,
  kvSubject,
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  nativeHeaders,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import {
  copyHeaders,
  PROJECT,
  readPosition,
  republishedHeaders,
  requestsAnswered,
  SOURCE_STREAM,
  sessionUser,
  startSession,
  storeCopy,
} from "../../test/native/session-harness";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline } from "../../test/nats-server";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes, randomId128 } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import { natsPositionStore, PositionKeeper } from "../native/positions";
import type { NativeSession } from "../native/session";

// The native position record on the three-server cluster: the session account's grant of its
// position key (its write and its direct get, and no other key), the compare-and-set write, and
// the record's rules as the session writes it, from the registration's write on: a context that
// has handled no copy yet names no source (`source_stream_id` "" with `source_seq` 0).
// Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-positions.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");

const GRANT = sessionUser("sess-positions-grant");
const OTHER = sessionUser("sess-positions-other");
const KEEPER = sessionUser("sess-positions-keeper");
const DUPLICATE = sessionUser("sess-positions-duplicate");
const AHEAD = sessionUser("sess-positions-ahead");
const REGISTER = sessionUser("sess-positions-register");
const VOIDED = sessionUser("sess-positions-voided");
const FRESH = sessionUser("sess-positions-fresh");
const RETRY = sessionUser("sess-positions-retry");
const READ_AGAIN = sessionUser("sess-positions-read-again");
const HELD = sessionUser("sess-positions-held");

const CLOSE_MS = 5_000;
const START_MS = 1_800_000_000_000;

function shown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "copy" && event.step === "effect")
    .map((event) => event.key);
}

describe.skipIf(!nativeClusterEnabled)("the native position record", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      GRANT,
      OTHER,
      KEEPER,
      DUPLICATE,
      AHEAD,
      REGISTER,
      VOIDED,
      FRESH,
      RETRY,
      READ_AGAIN,
      HELD,
    ],
  });
  const periods = nativePeriods();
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
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    for (const inbox of inboxes.splice(0)) inbox.close();
  });

  afterAll(async () => {
    const deadline = natsHookDeadline(STOP_HOOK_MS);
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await catchup?.close().catch(() => {});
    await Promise.all(open.map((connection) => connection.close().catch(() => {})));
    await cluster.stop(deadline);
  }, STOP_HOOK_MS);

  async function begin(user: NativeSessionUser, host?: HostStandIn) {
    const clock = drivenClock(START_MS);
    const stand = host ?? hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({ cluster, user, clock, host: stand, periods });
    sessions.push(session);
    return { clock, host: stand, session };
  }

  function requests(verb: string, user: NativeSessionUser) {
    return catchup.requests.filter(
      (record) => record.verb === verb && record.sid === user.sid && record.ctx === user.ctx
    );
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

  /** The position the store account holds for `user`, once `ready` holds of it. */
  function positionWhen(
    user: NativeSessionUser,
    what: string,
    ready: (p: EnvoyNativePosition) => boolean
  ) {
    return until(what, async () => {
      const read = await readPosition(harness, user);
      return read !== undefined && ready(read.position) ? read.position : undefined;
    });
  }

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
    expect(refused.subject).toBe(
      kvSubject(ENVOY_POSITIONS_BUCKET, envoyNativePositionKey(OTHER.sid, OTHER.ctx))
    );
    // The write gets no acknowledgement, and fails once its wait has passed.
    clock.advance(periods.requestTimeoutMs);
    await expect(written).rejects.toThrow("no acknowledgement");
    expect(await readPosition(harness, OTHER)).toBeUndefined();
  });

  test("the server refuses a session user's direct get of another context's key and of another session's key, and answers its own and its legacy key", async () => {
    const { connection, refusals } = await sessionConnection(GRANT);
    const otherContext = contextId(GRANT.sid, "session", true, []);
    const refusedSubjects = [
      kvDirectGetSubject(ENVOY_POSITIONS_BUCKET, envoyNativePositionKey(GRANT.sid, otherContext)),
      kvDirectGetSubject(ENVOY_POSITIONS_BUCKET, envoyNativePositionKey(OTHER.sid, OTHER.ctx)),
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
    for (const key of [
      envoyNativePositionKey(GRANT.sid, GRANT.ctx),
      envoyLegacyPositionKey(GRANT.sid),
    ]) {
      const answer = await settled(
        `the direct get of ${key}`,
        connection.request(kvDirectGetSubject(ENVOY_POSITIONS_BUCKET, key), "", { timeout: 10_000 })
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
    // The keeper reads the key empty; another write then stores a record on it.
    await keeper.load();
    const identity = await cluster.mailboxStreamId();
    const stored: EnvoyNativePosition = {
      protocol: ENVOY_POSITION_PROTOCOL,
      mailbox_stream_id: identity,
      mailbox_subject: sessionMailboxSubject(KEEPER.sid, KEEPER.ctx),
      mailbox_seq: 9,
      registration_seq: 2,
      read_seq: 9,
      source_stream_id: SOURCE_STREAM,
      source_seq: 3,
      accounted_seq: 0,
      outcome: "handled",
      repeats: 4,
    };
    const kv = await new Kvm(jetstream(harness)).open(ENVOY_POSITIONS_BUCKET);
    const revision = await kv.put(
      envoyNativePositionKey(KEEPER.sid, KEEPER.ctx),
      encodeEnvoyNativePosition(stored)
    );
    keeper.apply({ type: "identity", mailboxStreamId: identity });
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

  test("a duplicate behind the position raises repeats durably with no later mail, and moves neither the position nor its outcome", async () => {
    const copy = await storeCopy(cluster, harness, DUPLICATE, { label: "once" });
    const { host, session } = await begin(DUPLICATE);
    await until("the copy handled", () => shown(host, DUPLICATE.sid).length === 1);
    const first = await positionWhen(
      DUPLICATE,
      "the copy's position",
      (p) => p.mailbox_seq === copy.seq
    );
    expect(first).toMatchObject({ outcome: "handled", repeats: 0 });
    // The stored copy's republish again, as a server sends it a second time.
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const message = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: copy.seq });
    harness.publish(sessionLiveSubject(DUPLICATE.sid, DUPLICATE.ctx), copy.envelope, {
      headers: msgHeaders(
        republishedHeaders(nativeHeaders(message?.header), {
          mailbox: sessionMailboxSubject(DUPLICATE.sid, DUPLICATE.ctx),
          seq: BigInt(copy.seq),
          last: BigInt(copy.previous),
        })
      ),
    });
    // No clock moves and no other mail comes: the write is made at once.
    const after = await positionWhen(DUPLICATE, "the repeat counted", (p) => p.repeats === 1);
    // The position and its outcome do not move. The read's watermark, which no write carries
    // alone, may ride on the duplicate's write.
    const { accounted_seq: _a, accounted_at: _b, ...kept } = first;
    expect(after).toMatchObject({ ...kept, outcome: "handled", repeats: 1 });
    expect(session.counters().frames.repeat).toBe(1);
    expect(session.counters().positionWriteFailures).toBe(0);
    expect(shown(host, DUPLICATE.sid)).toHaveLength(1);
  });

  test("a watermark the session accounted for is written by no write of its own: it rides on the next write that has an outcome, with that write's outcome", async () => {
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
    await settled(
      "the registration's write",
      keeper.commit({
        type: "registration",
        mailboxStreamId: identity,
        registrationSeq: 1,
        accountedSeq: 0,
      })
    );
    const registered = await readPosition(harness, HELD);
    expect(registered?.position).toMatchObject({ outcome: "registered", accounted_seq: 0 });
    const at = formatNatsTimeStamp(BigInt(START_MS) * 1_000_000n);
    expect(keeper.offerWatermark(identity, 7, at)).toBe(true);
    // Nothing is owed: the watermark waits in the draft, and the key keeps its revision.
    await settled("the keeper owing no write", keeper.whenDurable());
    expect(keeper.current()).toMatchObject({ accounted_seq: 7, accounted_at: at });
    expect((await readPosition(harness, HELD))?.revision).toBe(registered?.revision);
    // The next write that has an outcome carries it, under its own outcome.
    await settled(
      "the copy's write",
      keeper.commit({
        type: "copy",
        outcome: "handled",
        place: { mailboxStreamId: identity, seq: 9, own: true },
        source: { streamId: SOURCE_STREAM, seq: 1 },
      })
    );
    const handled = await readPosition(harness, HELD);
    expect(handled?.revision).toBe((registered?.revision ?? 0) + 1);
    expect(handled?.position).toMatchObject({
      outcome: "handled",
      mailbox_seq: 9,
      accounted_seq: 7,
      accounted_at: at,
    });
    keeper.close();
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
        origin: { subject: `notifications.agent.${PROJECT}.${AHEAD.sid}`, project: PROJECT },
        envelope: new Uint8Array(),
        mailbox: {
          subject: sessionMailboxSubject(AHEAD.sid, AHEAD.ctx),
          sequence: 1n,
          mailboxStreamId: "x",
        },
        replay: false,
      })
    ).toBe("applied");
    const copy = await storeCopy(cluster, harness, AHEAD, { label: "known", publicationId });
    const { session } = await begin(AHEAD, host);
    const position = await positionWhen(
      AHEAD,
      "the repeat's position",
      (p) => p.mailbox_seq === copy.seq
    );
    expect(position).toMatchObject({ outcome: "repeat", repeats: 1, read_seq: copy.seq });
    expect(shown(host, AHEAD.sid)).toEqual([digest]);
    expect(session.counters().positionWriteFailures).toBe(0);
  });

  test("a registration in force writes `registered` with the register answer's registration_seq and watermark, read_seq 0 and no source, before any copy", async () => {
    // The context's first read waits, so the registration's write is the one the key holds.
    catchup.hold("catchup");
    try {
      const { session } = await begin(FRESH);
      const position = await positionWhen(
        FRESH,
        "the registration's position",
        (p) => p.outcome === "registered"
      );
      const answers = catchup.registered(FRESH.sid, FRESH.ctx);
      expect(answers).toHaveLength(1);
      const answer = answers[0];
      expect(position).toEqual({
        protocol: ENVOY_POSITION_PROTOCOL,
        mailbox_stream_id: answer?.mailbox_stream_id,
        mailbox_subject: sessionMailboxSubject(FRESH.sid, FRESH.ctx),
        mailbox_seq: 0,
        registration_seq: answer?.registration_seq,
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
    const registration = {
      type: "registration",
      mailboxStreamId: identity,
      registrationSeq: 4,
      accountedSeq: 0,
    } as const;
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
    await settled(
      "the new registration's write",
      keeper.commit({ ...registration, registrationSeq: 5 })
    );
    const renewed = await positionWhen(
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

  test("a registration again after retired writes `registered` with its answer's registration_seq and watermark and read_seq 0, keeping mailbox_seq and the source; the next handled copy moves read_seq with mailbox_seq", async () => {
    const first = await storeCopy(cluster, harness, REGISTER, { label: "first" });
    const { clock, host, session } = await begin(REGISTER);
    const before = await positionWhen(
      REGISTER,
      "the first copy's position",
      (p) => p.mailbox_seq === first.seq
    );
    expect(before).toMatchObject({
      outcome: "handled",
      read_seq: first.seq,
      registration_seq: catchup.registered(REGISTER.sid, REGISTER.ctx)[0]?.registration_seq,
      source_stream_id: SOURCE_STREAM,
      source_seq: 1,
    });
    // The host's authority is away, so the retirement's gap waits and the registration's write is
    // the one the key holds.
    host.authorityUnavailable(true);
    catchup.tailState(REGISTER.sid, REGISTER.ctx, { state: "retired", retirementSeq: 3 });
    await requestsAnswered(clock, periods);
    clock.advance(periods.heartbeatMs);
    await until("the context registered again", () => requests("register", REGISTER).length === 2);
    const again = await positionWhen(
      REGISTER,
      "the registration's position",
      (p) => p.outcome === "registered"
    );
    const answer = catchup.registered(REGISTER.sid, REGISTER.ctx)[1];
    // Every field of the record before it but the registration's own; a frame read twice may have
    // raised `repeats` meanwhile.
    expect(again).toEqual({
      ...before,
      registration_seq: answer?.registration_seq,
      read_seq: 0,
      accounted_seq: answer?.accounted_seq,
      accounted_at: answer?.accounted_at,
      outcome: "registered",
      repeats: again.repeats,
    });
    expect(again.registration_seq).toBeGreaterThan(before.registration_seq);
    // From the registration again the context reads its merged view from read_seq 0, so the copy
    // it handled comes back, answered already-applied, right behind the gap: every write is read.
    const kv = await new Kvm(jetstream(harness)).open(ENVOY_POSITIONS_BUCKET);
    const watch = await kv.watch({ key: envoyNativePositionKey(REGISTER.sid, REGISTER.ctx) });
    const writes: EnvoyNativePosition[] = [];
    void (async () => {
      for await (const entry of watch) {
        if (entry.operation === "PUT") writes.push(decodeEnvoyNativePosition(entry.string()));
      }
    })();
    try {
      host.authorityUnavailable(false);
      clock.advance(periods.hostRetryMs);
      const gapped = await until("the gap's write", () =>
        writes.find((write) => write.outcome === "gap")
      );
      expect(gapped).toMatchObject({
        registration_seq: again.registration_seq,
        read_seq: 0,
        mailbox_seq: first.seq,
      });
    } finally {
      watch.stop();
    }
    const second = await storeCopy(cluster, harness, REGISTER, { label: "second" });
    const after = await positionWhen(
      REGISTER,
      "the second copy's position",
      (p) => p.mailbox_seq === second.seq
    );
    expect(after).toMatchObject({
      outcome: "handled",
      read_seq: second.seq,
      registration_seq: again.registration_seq,
    });
    expect(shown(host, REGISTER.sid)).toEqual([first.digest, second.digest]);
    expect(session.counters().positionWriteFailures).toBe(0);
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
      clock.advance(periods.unavailableRetryMs);
      const session = await settled("the start", starting);
      sessions.push(session);
      expect(session.counters().positionReadFailures).toBe(1);
      const position = await positionWhen(
        READ_AGAIN,
        "the registration's position",
        (p) => p.outcome === "registered"
      );
      expect(position).toMatchObject({ mailbox_seq: 0, read_seq: 0 });
    } finally {
      if (removed) await cluster.createPositions();
    }
  });

  // Last: it replaces the stream every row above stores in.
  test("a new mailbox_stream_id voids mailbox_seq, read_seq and the watermark, and the new stream is read from its first copy", async () => {
    const old = await storeCopy(cluster, harness, VOIDED, { label: "old" });
    const { host } = await begin(VOIDED);
    const before = await positionWhen(
      VOIDED,
      "the old copy's position and watermark",
      (p) => p.mailbox_seq === old.seq && p.accounted_at !== undefined
    );
    const replaced = await cluster.replaceMailboxes();
    const fresh = await storeCopy(cluster, harness, VOIDED, { label: "new" });
    expect(fresh.seq).toBeLessThan(old.seq);
    const after = await positionWhen(
      VOIDED,
      "the new stream's position",
      (p) => p.mailbox_stream_id === replaced && p.mailbox_seq === fresh.seq
    );
    expect(after).toMatchObject({ read_seq: fresh.seq, accounted_seq: 0, outcome: "handled" });
    expect(after.accounted_at).toBeUndefined();
    expect(after.registration_seq).toBe(before.registration_seq);
    expect(shown(host, VOIDED.sid)).toEqual([old.digest, fresh.digest]);
  });
});
