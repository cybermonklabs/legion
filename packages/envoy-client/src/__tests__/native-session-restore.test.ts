import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  CATCHUP_REPLAY_HEADER,
  contextId,
  decodeTokenAnswer,
  ENVOY_POSITIONS_BUCKET,
  encodeEnvoyNativePosition,
  encodeTokenAnswer,
  envoyNativePositionKey,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { Kvm } from "@nats-io/kv";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { catchupFrame } from "../../test/native/frame-builders";
import { answered, type HostCrashPoint, hostStandIn, shown } from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyEnvelope,
  copyHeaders,
  type Minter,
  positionWhen,
  readPosition,
  requestsAnswered,
  SOURCE_STREAM,
  START_MS,
  type StoredCopy,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";

// The native session's restores and returns, with no role and no send, on the three-server
// cluster with the catch-up service and a host whose durable record is a file outside NATS and its
// restores: a rolled-back, lost or restored position re-reads what the host handled and the host's
// record answers it already-applied, and a copy the record does not hold is applied, whatever its
// source sequence next to the one the position holds; the host's outages and crashes lose no
// message; the record keeps an entry 72 hours plus the clock margin from its handling, not its
// store; a replay moves no position. A read's accounted writes follow the copies it hands over, so
// a row that asserts a copy's own write reads it from a watch of the position key
// (`watchPosition`). Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-restore.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const ROLLBACK = sessionUser("sess-restore-rollback");
const LOST = sessionUser("sess-restore-lost");
const DISTINCT = sessionUser("sess-restore-distinct");
const OUTAGE = sessionUser("sess-restore-outage");
const CRASH_BEFORE = sessionUser("sess-restore-crash-before");
const CRASH_BETWEEN = sessionUser("sess-restore-crash-between");
const CRASH_AFTER = sessionUser("sess-restore-crash-after");
const RETAIN_AHEAD = sessionUser("sess-restore-retain-ahead");
const RETAIN_BEHIND = sessionUser("sess-restore-retain-behind");
const LATE_HANDLED = sessionUser("sess-restore-late-handled");
const REPLAY = sessionUser("sess-restore-replay");
const REPLAY_EARLY = sessionUser("sess-restore-replay-early");
const PROFILE = sessionUser("sess-restore-profile");
const RESTORED = sessionUser("sess-restore-restored");
/** A second context of RESTORED's session, of OPS alone: the scope predicate keeps the copies of
 *  each context, all of OPS here and of PROJECT there, out of the other's merged view. */
const SECOND_PROJECT = "OPS";
const SECOND_TOKEN: TokenAnswer = { ...TOKEN, projects: [SECOND_PROJECT] };
const RESTORED_SECOND: NativeSessionUser = {
  sid: RESTORED.sid,
  ctx: tokenAnswerContextId(SECOND_TOKEN, RESTORED.sid),
};
/** The identity a restored source stream names: another than SOURCE_STREAM, whose sequences it
 *  numbers again from its snapshot. */
const RESTORED_SOURCE = "t".repeat(32);

const HOUR_MS = 60 * 60 * 1000;
const CLOCK_MARGIN_MS = 5 * 60 * 1000;

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the native session's restore and return cases",
  () => {
    const service = catchupService(clusterDirectory);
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
        LATE_HANDLED,
        REPLAY,
        REPLAY_EARLY,
        PROFILE,
        RESTORED,
        RESTORED_SECOND,
      ],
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

    async function begin(
      user: NativeSessionUser,
      host: NativeHost,
      options: {
        readonly clock?: DrivenClock;
        readonly periods?: NativePeriods;
        readonly token?: TokenAnswer;
        readonly connect?: ConnectionGate["connect"];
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
        ...(options.connect === undefined ? {} : { connect: options.connect }),
      });
      sessions.push(session);
      return { clock, session };
    }

    /** The position the store account holds for `user`, once its mailbox_seq is `seq`. */
    function positionAt(user: NativeSessionUser, seq: number) {
      return positionWhen(harness, user, `the position at ${seq}`, (p) => p.mailbox_seq === seq);
    }

    /** The position once its mailbox_seq is at least `seq`: copies stored before a session's start
     *  lie below its registration marker, whose activation moves mailbox_seq past them. */
    function positionPast(user: NativeSessionUser, seq: number) {
      return positionWhen(harness, user, `the position past ${seq}`, (p) => p.mailbox_seq >= seq);
    }

    async function bucket() {
      return new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
    }

    test("a position rolled back below copies the host handled re-reads them, each answered already-applied and advanced as repeat, with no second effect, though their source sequences are below the one the position holds", async () => {
      const host = hostStandIn({ directory: hostDirectory() });
      const one = await storeCopy(cluster, harness, ROLLBACK, { label: "one", sourceSeq: 1n });
      const two = await storeCopy(cluster, harness, ROLLBACK, { label: "two", sourceSeq: 2n });
      const three = await storeCopy(cluster, harness, ROLLBACK, { label: "three", sourceSeq: 3n });
      const first = await begin(ROLLBACK, host);
      const handled = await positionPast(ROLLBACK, three.seq);
      await first.session.close();
      expect(handled).toMatchObject({ source_stream_id: SOURCE_STREAM, source_seq: 3 });
      // The position bucket comes back older than what the host handled, with the source it held.
      await (await bucket()).put(
        envoyNativePositionKey(ROLLBACK.sid, ROLLBACK.ctx),
        encodeEnvoyNativePosition({ ...handled, mailbox_seq: one.seq, read_seq: one.seq })
      );
      // The read's accounted writes follow the repeats: the row reads each repeat's own write.
      const clock = drivenClock(START_MS);
      let answeredAt: number | undefined;
      const observedHost: NativeHost = {
        ...host,
        async handle(item) {
          const outcome = await host.handle(item);
          if (outcome === "already-applied") answeredAt = clock.now();
          return outcome;
        },
      };
      const watch = await watchPosition(harness, ROLLBACK);
      try {
        await begin(ROLLBACK, observedHost, { clock });
        const last = await until("the last re-read copy's write", () =>
          watch.writes.find((write) => write.mailbox_seq === three.seq)
        );
        expect(answeredAt).toBeDefined();
        expect(clock.now()).toBe(answeredAt as number);
        expect(last.outcome).toBe("repeat");
        expect(last.repeats).toBeGreaterThanOrEqual(2);
        expect(watch.writes.find((write) => write.mailbox_seq === two.seq)?.outcome).toBe("repeat");
      } finally {
        watch.stop();
      }
      expect(shown(host, ROLLBACK.sid)).toEqual([one.digest, two.digest, three.digest]);
      // The copy at the rolled-back position is behind it, and is not read again.
      expect(answered(host, ROLLBACK.sid, one.digest)).toEqual(["applied"]);
      for (const copy of [two, three]) {
        expect(answered(host, ROLLBACK.sid, copy.digest)).toEqual(["applied", "already-applied"]);
      }
    });

    test("a lost position re-reads the mailbox from its first copy: the host's record answers already-applied for each copy it handled, and a retained copy it never handled, from a source sequence below theirs, is applied", async () => {
      const host = hostStandIn({ directory: hostDirectory() });
      const copies: StoredCopy[] = [];
      for (const [label, sourceSeq] of [
        ["one", 2n],
        ["two", 3n],
      ] as const) {
        copies.push(await storeCopy(cluster, harness, LOST, { label, sourceSeq }));
      }
      const first = await begin(LOST, host);
      await positionPast(LOST, copies[1]?.seq ?? 0);
      await first.session.close();
      await (await bucket()).delete(envoyNativePositionKey(LOST.sid, LOST.ctx));
      const retained = await storeCopy(cluster, harness, LOST, {
        label: "retained",
        sourceSeq: 1n,
      });
      const watch = await watchPosition(harness, LOST);
      try {
        await begin(LOST, host);
        const position = await until("the retained copy's write", () =>
          watch.writes.find((write) => write.mailbox_seq === retained.seq)
        );
        // The context had handled a source above the retained copy's when it reached it.
        expect(position).toMatchObject({
          outcome: "handled",
          source_stream_id: SOURCE_STREAM,
          source_seq: 3,
        });
        for (const copy of copies) {
          expect(watch.writes.find((write) => write.mailbox_seq === copy.seq)?.outcome).toBe(
            "repeat"
          );
        }
      } finally {
        watch.stop();
      }
      expect(shown(host, LOST.sid)).toEqual([...copies, retained].map((copy) => copy.digest));
      for (const copy of copies) {
        expect(answered(host, LOST.sid, copy.digest)).toEqual(["applied", "already-applied"]);
      }
      expect(answered(host, LOST.sid, retained.digest)).toEqual(["applied"]);
    });

    test("distinct publications of one event are each delivered", async () => {
      const host = hostStandIn({ directory: hostDirectory() });
      const envelope = copyEnvelope(agentSubject("INFRA", DISTINCT.sid), "one event");
      const a = await storeCopy(cluster, harness, DISTINCT, { label: "a", envelope });
      const b = await storeCopy(cluster, harness, DISTINCT, { label: "b", envelope });
      await begin(DISTINCT, host);
      await until("both handled", () => shown(host, DISTINCT.sid).length === 2);
      expect(shown(host, DISTINCT.sid)).toEqual([a.digest, b.digest]);
    });

    test("while the authority is away, and while the initialized record is lost, handling and the position wait, asking again at the injected interval; handling goes on once the authority answers", async () => {
      const host = hostStandIn({ directory: hostDirectory() });
      const first = await storeCopy(cluster, harness, OUTAGE, { label: "first" });
      const { clock } = await begin(OUTAGE, host);
      await positionPast(OUTAGE, first.seq);
      host.authorityUnavailable(true);
      const waiting = await storeCopy(cluster, harness, OUTAGE, { label: "waiting" });
      await until("the host asked", () => answered(host, OUTAGE.sid, waiting.digest).length === 1);
      expect(answered(host, OUTAGE.sid, waiting.digest)).toEqual(["wait"]);
      clock.advance(periods.hostRetryMs - 1);
      expect(answered(host, OUTAGE.sid, waiting.digest)).toHaveLength(1);
      clock.advance(1);
      await until(
        "the host asked again",
        () => answered(host, OUTAGE.sid, waiting.digest).length === 2
      );
      // A marker stored before the waiting copy can still move the position; the copy cannot.
      expect((await readPosition(harness, OUTAGE))?.position.mailbox_seq).toBeLessThan(waiting.seq);
      host.authorityUnavailable(false);
      clock.advance(periods.hostRetryMs);
      await positionAt(OUTAGE, waiting.seq);
      expect(answered(host, OUTAGE.sid, waiting.digest)).toEqual(["wait", "wait", "applied"]);
      // A lost initialized-session record whose marker stays answers wait, for good.
      host.loseRecord(OUTAGE.sid);
      const lost = await storeCopy(cluster, harness, OUTAGE, { label: "after the loss" });
      await until("the host asked", () => answered(host, OUTAGE.sid, lost.digest).length === 1);
      clock.advance(periods.hostRetryMs);
      await until(
        "the host asked again",
        () => answered(host, OUTAGE.sid, lost.digest).length === 2
      );
      expect(answered(host, OUTAGE.sid, lost.digest)).toEqual(["wait", "wait"]);
      expect((await readPosition(harness, OUTAGE))?.position.mailbox_seq).toBe(waiting.seq);
      expect(shown(host, OUTAGE.sid)).toEqual([first.digest, waiting.digest]);
    });

    test("a host crash before its effect, between effect and record, and after its record loses no message; only the middle one shows it twice", async () => {
      const cases: [NativeSessionUser, HostCrashPoint, number][] = [
        [CRASH_BEFORE, "before-effect", 1],
        [CRASH_BETWEEN, "after-effect-before-record", 2],
        [CRASH_AFTER, "after-record-before-receipt", 1],
      ];
      for (const [user, point, times] of cases) {
        const directory = hostDirectory();
        const crashing = hostStandIn({ directory });
        // The session's record already exists, as for a session that handled mail before: a crash
        // on a session's very first copy leaves its marker with no record, which answers wait.
        expect(
          await crashing.handle({
            session: user.sid,
            publicationDigest: "0".repeat(64),
            origin: { subject: agentSubject("INFRA", user.sid), project: "INFRA" },
            envelope: new Uint8Array(),
            mailbox: {
              subject: sessionMailboxSubject(user.sid, user.ctx),
              sequence: 1n,
              mailboxStreamId: "x",
            },
            storedAtNs: 0n,
            replay: false,
          })
        ).toBe("applied");
        const { clock, session } = await begin(user, crashing);
        // The service's registration of a new context goes through its challenge, whose gap report
        // reaches the host first, and a crash at a gap report is one the library asks again; so the
        // crash is armed once the first read wrote its watermark, for a copy stored after it.
        await until("the registration's marker", () => service.markersOf(user).length > 0);
        await positionWhen(harness, user, "the first read's watermark", (p) => !!p.accounted_at);
        await requestsAnswered(clock, periods);
        crashing.crashAt(point);
        const copy = await storeCopy(cluster, harness, user, { label: point });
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
        expect(shown(again, user.sid).filter((key) => key === copy.digest)).toEqual(
          Array<string>(times).fill(copy.digest)
        );
      }
    });

    test("a copy stored at hour 0 and handled at hour 70 stays recorded when a rolled-back read and a newly stored retry reach the host at hour 80", async () => {
      const directory = hostDirectory();
      const clock = drivenClock(START_MS);
      const publicationId = randomId128();
      const copy = await storeCopy(cluster, harness, LATE_HANDLED, {
        label: "late",
        publicationId,
      });
      clock.advance(70 * HOUR_MS);
      const handling = hostStandIn({ directory, now: () => clock.now() });
      const firstWatch = await watchPosition(harness, LATE_HANDLED);
      const rolledBack = await (async () => {
        try {
          const first = await begin(LATE_HANDLED, handling, { clock });
          await positionPast(LATE_HANDLED, copy.seq);
          const registered = await until("the first registration's durable position", () =>
            firstWatch.writes.find((write) => write.outcome === "registered")
          );
          await first.session.close();
          return registered;
        } finally {
          firstWatch.stop();
        }
      })();
      expect(rolledBack.mailbox_seq).toBe(0);
      expect(rolledBack.read_seq).toBe(0);
      expect(rolledBack.activated).toBeUndefined();
      expect(rolledBack.source_stream_id).toBe("");
      expect(rolledBack.source_seq).toBe(0);
      expect(handling.record().sessions[LATE_HANDLED.sid]?.copies[copy.digest]).toBe(
        START_MS + 70 * HOUR_MS
      );
      clock.advance(10 * HOUR_MS);
      await (await bucket()).put(
        envoyNativePositionKey(LATE_HANDLED.sid, LATE_HANDLED.ctx),
        encodeEnvoyNativePosition(rolledBack)
      );
      const retry = await storeCopy(cluster, harness, LATE_HANDLED, {
        label: "late",
        publicationId,
        nonce: randomId128(),
      });
      expect(retry.digest).toBe(copy.digest);
      expect(retry.seq).toBeGreaterThan(copy.seq);
      const host = hostStandIn({ directory, now: () => clock.now() });
      const watch = await watchPosition(harness, LATE_HANDLED);
      try {
        await begin(LATE_HANDLED, host, { clock });
        for (const seq of [copy.seq, retry.seq]) {
          const position = await until(`the hour-80 write at ${seq}`, () =>
            watch.writes.find((write) => write.mailbox_seq === seq)
          );
          expect(position.outcome).toBe("repeat");
          expect(position.source_stream_id).toBe(SOURCE_STREAM);
          expect(position.source_seq).toBe(1);
        }
      } finally {
        watch.stop();
      }
      expect(answered(host, LATE_HANDLED.sid, copy.digest)).toEqual([
        "applied",
        "already-applied",
        "already-applied",
      ]);
      expect(shown(host, LATE_HANDLED.sid)).toEqual([copy.digest]);
      expect(host.record().sessions[LATE_HANDLED.sid]?.copies[copy.digest]).toBe(
        START_MS + 70 * HOUR_MS
      );
    });

    for (const [user, sign, skewMs] of [
      [RETAIN_AHEAD, "ahead of", CLOCK_MARGIN_MS],
      [RETAIN_BEHIND, "behind", -CLOCK_MARGIN_MS],
    ] as const) {
      test(`a retry 72 hours after handling is answered already-applied by a host restarted on a clock the declared margin ${sign} the clock the handling was recorded on, and the entry outlasts 40 newer ones`, async () => {
        const directory = hostDirectory();
        const clock = drivenClock(START_MS);
        const publicationId = randomId128();
        const copy = await storeCopy(cluster, harness, user, { label: "first", publicationId });
        const many = [];
        for (let i = 0; i < 40; i += 1)
          many.push(await storeCopy(cluster, harness, user, { label: `count ${i}` }));
        const handling = hostStandIn({
          directory,
          now: () => clock.now(),
          clockMarginMs: CLOCK_MARGIN_MS,
        });
        const first = await begin(user, handling, { clock });
        await positionPast(user, many[many.length - 1]?.seq ?? 0);
        await first.session.close();
        clock.advance(72 * HOUR_MS);
        // A skew the stamping clock shares cancels out of an entry's age, so the record is read
        // again by a host whose clock is off the one that stamped it: ahead, the entry reads
        // 72 hours and the margin old; behind, 72 hours less the margin.
        const host = hostStandIn({
          directory,
          now: () => clock.now() + skewMs,
          clockMarginMs: CLOCK_MARGIN_MS,
        });
        const retry = await storeCopy(cluster, harness, user, {
          label: "retry",
          publicationId,
          nonce: randomId128(),
        });
        const watch = await watchPosition(harness, user);
        try {
          await begin(user, host, { clock });
          const position = await until("the retry's write", () =>
            watch.writes.find((write) => write.mailbox_seq === retry.seq)
          );
          expect(position.outcome).toBe("repeat");
        } finally {
          watch.stop();
        }
        expect(answered(host, user.sid, copy.digest)).toEqual(["applied", "already-applied"]);
        expect(shown(host, user.sid).filter((key) => key === copy.digest)).toHaveLength(1);
      });
    }

    test("a replay frame reaches the host as a replay and moves no position", async () => {
      const stand = hostStandIn({ directory: hostDirectory() });
      const seen: NativeCopy[] = [];
      const host: NativeHost & Minter = {
        handle: (copy) => {
          seen.push(copy);
          return stand.handle(copy);
        },
        reportGap: (gap) => stand.reportGap(gap),
        follows: () => stand.follows(),
        waitsForNewerReader: (copy) => stand.waitsForNewerReader(copy),
        claimRoles: (context) => stand.claimRoles(context),
        savedSourcePlace: (session, ctx, place) => stand.savedSourcePlace(session, ctx, place),
        withheldCopies: (session, ctx, count) => stand.withheldCopies(session, ctx, count),
        contextIsNew: (session, ctx, seen) => stand.contextIsNew(session, ctx, seen),
        mint: (session) => stand.mint(session),
      };
      const copy = await storeCopy(cluster, harness, REPLAY, { label: "handled" });
      await begin(REPLAY, host);
      await positionPast(REPLAY, copy.seq);
      const replayed = await copyHeaders(cluster, REPLAY, { label: "replayed" });
      const replaySeq = copy.seq + 1_000;
      const frame = catchupFrame(replayed.headers, BigInt(replaySeq), BigInt(copy.seq), {
        mailbox: sessionMailboxSubject(REPLAY.sid, REPLAY.ctx),
        identity: await cluster.mailboxStreamId(),
        requestId: randomId128(),
      });
      const watch = await watchPosition(harness, REPLAY);
      try {
        harness.publish(
          sessionLiveSubject(REPLAY.sid, REPLAY.ctx),
          copyEnvelope(agentSubject("INFRA", REPLAY.sid), "replayed"),
          { headers: msgHeaders([...frame, [CATCHUP_REPLAY_HEADER, "operator-1"]]) }
        );
        // The service can send a copy again (after an `unavailable` answer, say), so the row looks
        // for the replay among the host's calls rather than counting them.
        const replay = await until("the replay handled", () => seen.find((each) => each.replay));
        expect(replay).toMatchObject({ publicationDigest: replayed.digest });
        const later = await storeCopy(cluster, harness, REPLAY, { label: "later" });
        await until("the later copy's write", () =>
          watch.writes.find((write) => write.mailbox_seq === later.seq)
        );
        // Nothing moved for the replay: no write names its frame's sequence.
        expect(
          watch.writes.filter(
            (write) => write.mailbox_seq === replaySeq || write.read_seq === replaySeq
          )
        ).toEqual([]);
        expect(shown(stand, REPLAY.sid)).toEqual([copy.digest, replayed.digest, later.digest]);
      } finally {
        watch.stop();
      }
    });

    test("a replay frame that comes before the registration's answer, on a start with no saved position, holds nothing up: the host is told that there is no saved source place, then gets the replay and the later copy, whose position is written", async () => {
      const { sid, ctx } = REPLAY_EARLY;
      const host = hostStandIn({ directory: hostDirectory() });
      const gate = connectionGate();
      // The registration is committed, and its answer does not reach the session yet.
      gate.holdAnswer("register", {
        which: (body) => new TextDecoder().decode(body).includes('"acknowledges"'),
      });
      const { session } = await begin(REPLAY_EARLY, host, { connect: gate.connect });
      await until("the registration's held answer", () => gate.heldAnswers("register") === 1);
      const replayed = await copyHeaders(cluster, REPLAY_EARLY, { label: "replayed" });
      const frame = catchupFrame(replayed.headers, 1_000n, 0n, {
        mailbox: sessionMailboxSubject(sid, ctx),
        identity: await cluster.mailboxStreamId(),
        requestId: randomId128(),
      });
      harness.publish(
        sessionLiveSubject(sid, ctx),
        copyEnvelope(agentSubject("INFRA", sid), "replayed"),
        { headers: msgHeaders([...frame, [CATCHUP_REPLAY_HEADER, "operator-1"]]) }
      );
      const taken = session.counters().frames.not_a_frame;
      harness.publish(sessionLiveSubject(sid, ctx), new Uint8Array());
      await until(
        "the session took the replay frame",
        () => session.counters().frames.not_a_frame > taken
      );
      expect(shown(host, sid)).toEqual([]);
      gate.releaseAnswers("register");
      await until("the replay handled", () => shown(host, sid).includes(replayed.digest));
      const later = await storeCopy(cluster, harness, REPLAY_EARLY, { label: "later" });
      await positionPast(REPLAY_EARLY, later.seq);
      expect(shown(host, sid)).toEqual([replayed.digest, later.digest]);
      const [told, ...calls] = host
        .events()
        .filter(({ item, step }) => item === "source" || (item === "copy" && step === "called"));
      expect(told).toMatchObject({ item: "source", key: ctx });
      expect(told).not.toHaveProperty("source");
      expect(calls.map(({ key }) => key)).toEqual([replayed.digest, later.digest]);
    });

    test("the session exposes the admission profile and version its token answer decodes to, a pair other than the default, as data", async () => {
      const decoded = decodeTokenAnswer(
        encodeTokenAnswer({
          ...TOKEN,
          admission_profile: "restore-test-profile",
          admission_profile_version: "23",
        })
      );
      if (decoded === undefined) throw new Error("the token answer did not decode");
      const { session } = await begin(PROFILE, hostStandIn({ directory: hostDirectory() }), {
        token: decoded,
      });
      expect(session.admissionProfile).toEqual({ profile: "restore-test-profile", version: "23" });
      expect(session.context).toBe(PROFILE.ctx);
      expect(session.context).toBe(
        contextId(PROFILE.sid, decoded.scope, decoded.read_only, decoded.projects)
      );
    });

    // Last: it replaces the stream every row above stores in.
    test("a restore that loses a handled copy brings its retry at a reused sequence of the new stream, and the retry and a new copy from a restored source stream at source sequences below the one the position holds; restored, retried and new copies all pass the host's record, and a second context of the session gets the same answers", async () => {
      const host = hostStandIn({ directory: hostDirectory() });
      const kept = randomId128();
      const retried = randomId128();
      await storeCopy(cluster, harness, RESTORED, {
        label: "kept",
        publicationId: kept,
        sourceSeq: 10n,
      });
      // Mail of another context after the snapshot, so the lost copy sits above the sequences the
      // restored stream reuses, whatever ran before this row.
      for (const label of ["after snapshot 1", "after snapshot 2"]) {
        await storeCopy(cluster, harness, RESTORED_SECOND, {
          label,
          originProject: SECOND_PROJECT,
        });
      }
      const p = await storeCopy(cluster, harness, RESTORED, {
        label: "retried",
        publicationId: retried,
        sourceSeq: 20n,
      });
      const first = await begin(RESTORED, host);
      const handled = await positionPast(RESTORED, p.seq);
      await requestsAnswered(first.clock, periods);
      await first.session.close();
      expect(handled).toMatchObject({ source_stream_id: SOURCE_STREAM, source_seq: 20 });
      // The restore: a new stream identity, the snapshot's copies again, and the retry of the
      // publication the snapshot lost, at a sequence the old stream used. The source stream was
      // restored from a snapshot through 10 as well: its new identity numbers the retry and the new
      // copy from 11 again, below the 20 the position holds.
      const replaced = await cluster.replaceMailboxes();
      const restored = await storeCopy(cluster, harness, RESTORED, {
        label: "kept",
        publicationId: kept,
        sourceSeq: 10n,
      });
      const retry = await storeCopy(cluster, harness, RESTORED, {
        label: "retried",
        publicationId: retried,
        sourceStreamId: RESTORED_SOURCE,
        sourceSeq: 11n,
      });
      const fresh = await storeCopy(cluster, harness, RESTORED, {
        label: "new",
        sourceStreamId: RESTORED_SOURCE,
        sourceSeq: 12n,
      });
      expect(retry.seq).toBeLessThan(p.seq);
      const watch = await watchPosition(harness, RESTORED);
      try {
        await begin(RESTORED, host);
        const position = await until("the new stream's write", () =>
          watch.writes.find(
            (write) => write.mailbox_stream_id === replaced && write.mailbox_seq === fresh.seq
          )
        );
        expect(position).toMatchObject({
          outcome: "handled",
          source_stream_id: RESTORED_SOURCE,
          source_seq: 12,
        });
        expect(position.repeats).toBeGreaterThanOrEqual(2);
      } finally {
        watch.stop();
      }
      expect(shown(host, RESTORED.sid)).toEqual([restored.digest, retry.digest, fresh.digest]);
      expect(answered(host, RESTORED.sid, restored.digest)).toEqual(["applied", "already-applied"]);
      expect(answered(host, RESTORED.sid, retry.digest)).toEqual(["applied", "already-applied"]);
      // A second context of the session: its copy of the same publication is the same message.
      const again = await storeCopy(cluster, harness, RESTORED_SECOND, {
        label: "retried",
        publicationId: retried,
        sourceStreamId: RESTORED_SOURCE,
        sourceSeq: 11n,
        originProject: SECOND_PROJECT,
      });
      await begin(RESTORED_SECOND, host, { token: SECOND_TOKEN });
      await positionPast(RESTORED_SECOND, again.seq);
      expect(answered(host, RESTORED.sid, retry.digest)).toEqual([
        "applied",
        "already-applied",
        "already-applied",
      ]);
    });
  }
);
