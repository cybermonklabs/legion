import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  buildServiceFrame,
  CATCHUP_REPLAY_HEADER,
  contextId,
  decodeTokenAnswer,
  ENVOY_POSITION_PROTOCOL,
  ENVOY_POSITIONS_BUCKET,
  encodeEnvoyNativePosition,
  encodeTokenAnswer,
  envoyNativePositionKey,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import {
  type HostCrashPoint,
  type HostStandIn,
  hostStandIn,
} from "../../test/native/host-stand-in";
import {
  copyHeaders,
  readPosition,
  SOURCE_STREAM,
  type StoredCopy,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline } from "../../test/nats-server";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";

// libs-v-restore-move's cases that need no role and no send, on the three-server cluster with a
// host whose durable record is a file outside NATS and its restores. A read's accounted writes
// follow the copies it hands over, so a row that asserts a copy's own write reads it from a watch
// of the position key (`watchPosition`). Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-restore.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");

const ROLLBACK = sessionUser("sess-restore-rollback");
const LOST = sessionUser("sess-restore-lost");
const DISTINCT = sessionUser("sess-restore-distinct");
const OUTAGE = sessionUser("sess-restore-outage");
const CRASH_BEFORE = sessionUser("sess-restore-crash-before");
const CRASH_BETWEEN = sessionUser("sess-restore-crash-between");
const CRASH_AFTER = sessionUser("sess-restore-crash-after");
const RETAIN_AHEAD = sessionUser("sess-restore-retain-ahead");
const RETAIN_BEHIND = sessionUser("sess-restore-retain-behind");
const REPLAY = sessionUser("sess-restore-replay");
const PROFILE = sessionUser("sess-restore-profile");
const RESTORED = sessionUser("sess-restore-restored");
/** A second context of RESTORED's session: a token of no project. */
const SECOND_TOKEN: TokenAnswer = { ...TOKEN, projects: [] };
const RESTORED_SECOND: NativeSessionUser = {
  sid: RESTORED.sid,
  ctx: tokenAnswerContextId(SECOND_TOKEN, RESTORED.sid),
};

const CLOSE_MS = 5_000;
const START_MS = 1_800_000_000_000;
const HOUR_MS = 60 * 60 * 1000;

function effects(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "copy" && event.step === "effect")
    .map((event) => event.key);
}

function answers(host: HostStandIn, sid: string, key: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.key === key && event.step === "answered")
    .map((event) => event.outcome ?? "");
}

describe.skipIf(!nativeClusterEnabled)("the native session's restore and return cases", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      ROLLBACK,
      LOST,
      DISTINCT,
      OUTAGE,
      CRASH_BEFORE,
      CRASH_BETWEEN,
      CRASH_AFTER,
      RETAIN_AHEAD,
      RETAIN_BEHIND,
      REPLAY,
      PROFILE,
      RESTORED,
      RESTORED_SECOND,
    ],
  });
  const periods = nativePeriods();
  const open: NatsConnection[] = [];
  const sessions: NativeSession[] = [];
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
  });

  afterAll(async () => {
    const deadline = natsHookDeadline(STOP_HOOK_MS);
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await catchup?.close().catch(() => {});
    await Promise.all(open.map((connection) => connection.close().catch(() => {})));
    await cluster.stop(deadline);
  }, STOP_HOOK_MS);

  async function begin(
    user: NativeSessionUser,
    host: NativeHost,
    options: {
      readonly clock?: DrivenClock;
      readonly periods?: NativePeriods;
      readonly token?: TokenAnswer;
    } = {}
  ) {
    const clock = options.clock ?? drivenClock(START_MS);
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods: options.periods ?? periods,
      ...(options.token === undefined ? {} : { token: options.token }),
    });
    sessions.push(session);
    return { clock, session };
  }

  async function positionAt(user: NativeSessionUser, seq: number) {
    return until(`the position at ${seq}`, async () => {
      const read = await readPosition(harness, user);
      return read?.position.mailbox_seq === seq ? read.position : undefined;
    });
  }

  async function bucket() {
    return new Kvm(jetstream(harness)).open(ENVOY_POSITIONS_BUCKET);
  }

  test("a position rolled back below copies the host handled re-reads them, each answered already-applied and advanced as repeat, with no second effect", async () => {
    const host = hostStandIn({ directory: hostDirectory() });
    const copies: StoredCopy[] = [];
    for (const label of ["one", "two", "three"])
      copies.push(await storeCopy(cluster, harness, ROLLBACK, { label }));
    const first = await begin(ROLLBACK, host);
    const handled = await positionAt(ROLLBACK, copies[2]?.seq ?? 0);
    await first.session.close();
    // The position bucket comes back older than what the host handled.
    await (await bucket()).put(
      envoyNativePositionKey(ROLLBACK.sid, ROLLBACK.ctx),
      encodeEnvoyNativePosition({
        ...handled,
        mailbox_seq: copies[0]?.seq ?? 0,
        read_seq: copies[0]?.seq ?? 0,
      })
    );
    // The read's accounted writes follow the repeats: the row reads the repeat's own write.
    const watch = await watchPosition(harness, ROLLBACK);
    try {
      await begin(ROLLBACK, host);
      const after = await until("the repeats written", () =>
        watch.writes.find(
          (write) => write.mailbox_seq === copies[2]?.seq && write.outcome === "repeat"
        )
      );
      expect(after.repeats).toBeGreaterThanOrEqual(2);
      expect(effects(host, ROLLBACK.sid)).toEqual(copies.map((copy) => copy.digest));
    } finally {
      watch.stop();
    }
  });

  test("a lost position re-reads the mailbox from its first copy, and the host's record answers already-applied for each", async () => {
    const host = hostStandIn({ directory: hostDirectory() });
    const copies: StoredCopy[] = [];
    for (const label of ["one", "two"])
      copies.push(await storeCopy(cluster, harness, LOST, { label }));
    const first = await begin(LOST, host);
    await positionAt(LOST, copies[1]?.seq ?? 0);
    await first.session.close();
    await (await bucket()).delete(envoyNativePositionKey(LOST.sid, LOST.ctx));
    const watch = await watchPosition(harness, LOST);
    try {
      await begin(LOST, host);
      await until("the repeats written", () =>
        watch.writes.find(
          (write) => write.outcome === "repeat" && write.mailbox_seq === copies[1]?.seq
        )
      );
      expect(effects(host, LOST.sid)).toEqual(copies.map((copy) => copy.digest));
      for (const copy of copies)
        expect(answers(host, LOST.sid, copy.digest)).toEqual(["applied", "already-applied"]);
    } finally {
      watch.stop();
    }
  });

  test("distinct publications of one event are each delivered", async () => {
    const host = hostStandIn({ directory: hostDirectory() });
    const envelope = new TextEncoder().encode('{"event":"one event"}');
    const a = await storeCopy(cluster, harness, DISTINCT, { label: "a", envelope });
    const b = await storeCopy(cluster, harness, DISTINCT, { label: "b", envelope });
    await begin(DISTINCT, host);
    await until("both handled", () => effects(host, DISTINCT.sid).length === 2);
    expect(effects(host, DISTINCT.sid)).toEqual([a.digest, b.digest]);
    expect(a.digest).not.toBe(b.digest);
  });

  test("while the authority is away, and while the initialized record is lost, handling and the position wait, asking again at the injected interval; handling goes on once the authority answers", async () => {
    const host = hostStandIn({ directory: hostDirectory() });
    const first = await storeCopy(cluster, harness, OUTAGE, { label: "first" });
    const { clock } = await begin(OUTAGE, host);
    await positionAt(OUTAGE, first.seq);
    host.authorityUnavailable(true);
    const waiting = await storeCopy(cluster, harness, OUTAGE, { label: "waiting" });
    await until("the host asked", () => answers(host, OUTAGE.sid, waiting.digest).length === 1);
    expect(answers(host, OUTAGE.sid, waiting.digest)).toEqual(["wait"]);
    clock.advance(periods.hostRetryMs - 1);
    expect(answers(host, OUTAGE.sid, waiting.digest)).toHaveLength(1);
    clock.advance(1);
    await until(
      "the host asked again",
      () => answers(host, OUTAGE.sid, waiting.digest).length === 2
    );
    expect((await readPosition(harness, OUTAGE))?.position.mailbox_seq).toBe(first.seq);
    host.authorityUnavailable(false);
    clock.advance(periods.hostRetryMs);
    await positionAt(OUTAGE, waiting.seq);
    expect(answers(host, OUTAGE.sid, waiting.digest)).toEqual(["wait", "wait", "applied"]);
    // A lost initialized-session record whose marker stays answers wait, for good.
    host.loseRecord(OUTAGE.sid);
    const lost = await storeCopy(cluster, harness, OUTAGE, { label: "after the loss" });
    await until("the host asked", () => answers(host, OUTAGE.sid, lost.digest).length === 1);
    clock.advance(periods.hostRetryMs);
    await until("the host asked again", () => answers(host, OUTAGE.sid, lost.digest).length === 2);
    expect(answers(host, OUTAGE.sid, lost.digest)).toEqual(["wait", "wait"]);
    expect((await readPosition(harness, OUTAGE))?.position.mailbox_seq).toBe(waiting.seq);
    expect(effects(host, OUTAGE.sid)).toEqual([first.digest, waiting.digest]);
  });

  test("a host crash before its effect, between effect and record, and after its record loses no message; only the middle one shows it twice", async () => {
    const cases: [NativeSessionUser, HostCrashPoint, number][] = [
      [CRASH_BEFORE, "before-effect", 1],
      [CRASH_BETWEEN, "after-effect-before-record", 2],
      [CRASH_AFTER, "after-record-before-receipt", 1],
    ];
    for (const [user, point, shown] of cases) {
      const directory = hostDirectory();
      const crashing = hostStandIn({ directory });
      // The session's record already exists, as for a session that handled mail before: a crash
      // on a session's very first copy leaves its marker with no record, which answers wait.
      expect(
        await crashing.handle({
          session: user.sid,
          publicationDigest: "0".repeat(64),
          origin: { subject: `notifications.agent.INFRA.${user.sid}`, project: "INFRA" },
          envelope: new Uint8Array(),
          mailbox: {
            subject: sessionMailboxSubject(user.sid, user.ctx),
            sequence: 1n,
            mailboxStreamId: "x",
          },
          replay: false,
        })
      ).toBe("applied");
      crashing.crashAt(point);
      const copy = await storeCopy(cluster, harness, user, { label: point });
      const { session } = await begin(user, crashing);
      expect(await settled("the crashed session's end", session.ended)).toMatchObject({
        reason: "failed",
      });
      // The client starts again with a host on the same durable record.
      const again = hostStandIn({ directory });
      const watch = await watchPosition(harness, user);
      try {
        await begin(user, again);
        const position = await until(`the write at ${copy.seq}`, () =>
          watch.writes.find((write) => write.mailbox_seq === copy.seq)
        );
        expect(position.outcome).toBe(
          point === "after-record-before-receipt" ? "repeat" : "handled"
        );
      } finally {
        watch.stop();
      }
      expect(effects(again, user.sid).filter((key) => key === copy.digest)).toEqual(
        Array<string>(shown).fill(copy.digest)
      );
    }
  });

  test("the host record answers already-applied for a retry 72 hours plus the clock margin after handling, by a host clock ahead of NATS's or behind it, and keeps its first entry past any count", async () => {
    // No heartbeat or presence within the hours the clock moves.
    const slow = nativePeriods({ heartbeatMs: 100 * HOUR_MS, presenceMs: 100 * HOUR_MS });
    for (const [user, skewMs] of [
      [RETAIN_AHEAD, 5 * 60 * 1000],
      [RETAIN_BEHIND, -5 * 60 * 1000],
    ] as const) {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({
        directory: hostDirectory(),
        now: () => clock.now() + skewMs,
        clockMarginMs: Math.abs(skewMs),
      });
      const publicationId = randomId128();
      const first = await storeCopy(cluster, harness, user, { label: "first", publicationId });
      const many = [];
      for (let i = 0; i < 40; i += 1)
        many.push(await storeCopy(cluster, harness, user, { label: `count ${i}` }));
      await begin(user, host, { clock, periods: slow });
      await positionAt(user, many[many.length - 1]?.seq ?? 0);
      // The oldest age at which the record must still hold the entry.
      clock.advance(host.retentionMs);
      const retry = await storeCopy(cluster, harness, user, {
        label: "retry",
        publicationId,
        nonce: randomId128(),
      });
      const position = await positionAt(user, retry.seq);
      expect(position.outcome).toBe("repeat");
      expect(answers(host, user.sid, first.digest)).toEqual(["applied", "already-applied"]);
      expect(effects(host, user.sid).filter((key) => key === first.digest)).toHaveLength(1);
      expect(host.retentionMs).toBe(72 * HOUR_MS + Math.abs(skewMs));
    }
  });

  test("a replay frame reaches the host as a replay and moves no position", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const seen: NativeCopy[] = [];
    const host: NativeHost = {
      handle: (copy) => {
        seen.push(copy);
        return stand.handle(copy);
      },
      reportGap: (gap) => stand.reportGap(gap),
      follows: () => stand.follows(),
    };
    const copy = await storeCopy(cluster, harness, REPLAY, { label: "handled" });
    await begin(REPLAY, host);
    const before = await positionAt(REPLAY, copy.seq);
    const replayed = await copyHeaders(cluster, REPLAY, { label: "replayed" });
    const frame = buildServiceFrame({
      kind: "catchup",
      stored: {
        subject: sessionMailboxSubject(REPLAY.sid, REPLAY.ctx),
        sequence: BigInt(copy.seq + 1_000),
        storedAtNs: 1_800_000_000_000_000_000n,
        headers: replayed.headers,
      },
      readStreamId: await cluster.mailboxStreamId(),
      requestId: randomId128(),
      lastSequence: BigInt(copy.seq),
    });
    if (!frame.ok) throw new Error(JSON.stringify(frame.refusal));
    harness.publish(
      sessionLiveSubject(REPLAY.sid, REPLAY.ctx),
      new TextEncoder().encode('{"label":"replayed"}'),
      {
        headers: msgHeaders([...frame.value, [CATCHUP_REPLAY_HEADER, "operator-1"]]),
      }
    );
    await until("the replay handled", () => seen.length === 2);
    expect(seen[1]).toMatchObject({ replay: true, publicationDigest: replayed.digest });
    // A later copy's position names it, and nothing moved for the replay in between.
    const later = await storeCopy(cluster, harness, REPLAY, { label: "later" });
    const after = await positionAt(REPLAY, later.seq);
    expect(after.repeats).toBe(before.repeats);
    expect(effects(stand, REPLAY.sid)).toEqual([copy.digest, replayed.digest, later.digest]);
  });

  test("the session exposes the admission profile its token answer decodes to, as data", async () => {
    const decoded = decodeTokenAnswer(encodeTokenAnswer(TOKEN));
    if (decoded === undefined) throw new Error("the token answer did not decode");
    const { session } = await begin(PROFILE, hostStandIn({ directory: hostDirectory() }), {
      token: decoded,
    });
    expect(session.admissionProfile).toEqual({ profile: "native", version: "1" });
    expect(session.context).toBe(PROFILE.ctx);
    expect(session.context).toBe(
      contextId(PROFILE.sid, decoded.scope, decoded.read_only, decoded.projects)
    );
  });

  // Last: it replaces the stream every row above stores in.
  test("a restore that loses a handled copy brings its retry at a reused sequence of the new stream; restored, retried and new copies all pass the host's record, and a second context of the session gets the same answers", async () => {
    const host = hostStandIn({ directory: hostDirectory() });
    const kept = randomId128();
    const retried = randomId128();
    await storeCopy(cluster, harness, RESTORED, { label: "kept", publicationId: kept });
    // Mail of another context after the snapshot, so the lost copy sits above the sequences the
    // restored stream reuses, whatever ran before this row.
    for (const label of ["after snapshot 1", "after snapshot 2"]) {
      await storeCopy(cluster, harness, RESTORED_SECOND, { label });
    }
    const p = await storeCopy(cluster, harness, RESTORED, {
      label: "retried",
      publicationId: retried,
    });
    const first = await begin(RESTORED, host);
    await positionAt(RESTORED, p.seq);
    await first.session.close();
    // The restore: a new stream identity, the snapshot's copies again, and the retry of the
    // publication the snapshot lost, at a sequence the old stream used.
    const replaced = await cluster.replaceMailboxes();
    const restored = await storeCopy(cluster, harness, RESTORED, {
      label: "kept",
      publicationId: kept,
    });
    const retry = await storeCopy(cluster, harness, RESTORED, {
      label: "retried",
      publicationId: retried,
    });
    const fresh = await storeCopy(cluster, harness, RESTORED, { label: "new" });
    expect(retry.seq).toBeLessThan(p.seq);
    const watch = await watchPosition(harness, RESTORED);
    try {
      await begin(RESTORED, host);
      const position = await until("the new stream's write", () =>
        watch.writes.find(
          (write) => write.mailbox_stream_id === replaced && write.mailbox_seq === fresh.seq
        )
      );
      expect(position).toMatchObject({ outcome: "handled", source_stream_id: SOURCE_STREAM });
      expect(position.repeats).toBeGreaterThanOrEqual(2);
    } finally {
      watch.stop();
    }
    expect(effects(host, RESTORED.sid)).toEqual([restored.digest, retry.digest, fresh.digest]);
    expect(answers(host, RESTORED.sid, retry.digest)).toEqual(["applied", "already-applied"]);
    // A second context of the session: its copy of the same publication is the same message.
    const again = await storeCopy(cluster, harness, RESTORED_SECOND, {
      label: "retried",
      publicationId: retried,
    });
    await begin(RESTORED_SECOND, host, { token: SECOND_TOKEN });
    await positionAt(RESTORED_SECOND, again.seq);
    expect(answers(host, RESTORED.sid, retry.digest)).toEqual([
      "applied",
      "already-applied",
      "already-applied",
    ]);
    expect(ENVOY_POSITION_PROTOCOL).toBe(1);
  });
});
