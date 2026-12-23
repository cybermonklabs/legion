import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject, issueReloadHints } from "@legion/contracts";
import {
  type CatchupRegisterRequest,
  type EnvoyNativePosition,
  registrationStream,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn, changeOf } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { REGISTRATION_STREAM_ID, registrationMarkerSource } from "../../test/native/frame-builders";
import { answered, type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  clusterHooks,
  PROJECT,
  positionWhen,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";

// R6 on the three-server cluster with the catch-up stand-in: a registration marker of the
// context's own mailbox that names another pair than its position makes the library ask catch-up
// with a tail check, which commits nothing; on `registered` with another pair it writes
// `registered` with that pair, the answer's first watermark and read_seq 0 and reads its merged
// view again from 0, a sibling context's copies among it, activating only at a marker stored
// above the mailbox_seq it kept; a marker of its own pair, a rebuilt one included, changes
// nothing, and a marker a restore kept at or below restored_through activates nothing; on a
// challenge it reports before it registers again; and an equal registration answered with the
// registration in force's change id keeps read_seq and the position. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 src/__tests__/native-pair-change.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-pair-change-host");

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat or presence put falls inside a row's moves of the clock unless it means one. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

/** ENVOY_NOTIFICATIONS identities a restore of it gives the resolver. */
const NEW_STREAM_ID = "q8Xe3rTyUi0oPaSd";

const SEED = "notifications.dispatch.issue.QA.*.comment.created";

/** A context's token of the named scope, whose merged view holds the copies of its session's other
 *  contexts that the scope permits, which TOKEN's session scope permits none of; and the token of
 *  such another context. */
const NAMED: TokenAnswer = { ...TOKEN, scope: "named", projects: [PROJECT, "QA"] };
const SIBLING: TokenAnswer = { ...TOKEN, scope: "named", projects: ["QA"] };

/** Session `sid`'s context under `token`. */
function contextOf(token: TokenAnswer, sid: string): NativeSessionUser {
  return { sid, ctx: tokenAnswerContextId(token, sid) };
}

const CHANGED = contextOf(NAMED, "sess-pair-changed");
const CHANGED_SIBLING = contextOf(SIBLING, CHANGED.sid);
const REBUILT = sessionUser("sess-pair-rebuilt");
const BACK = sessionUser("sess-pair-back");
const BACK_RESTART = sessionUser("sess-pair-back-restart");
const UNKNOWN = sessionUser("sess-pair-unknown");
const UNKNOWN_RESTART = sessionUser("sess-pair-unknown-restart");
const HISTORIES = (
  [
    ["lost", '{"v":2,"lost":"kept"}'],
    ["kept-by-restore", '{"v":2,"lost":"restored","n":7}'],
    ["collected", '{"v":2,"create":true,"collect":{"keys":2}}'],
    ["unresolvable", '{"v":2,"registered":"dangling"}'],
  ] as const
).map(([name, head]) => ({ name, head, user: sessionUser(`sess-pair-history-${name}`) }));
const EQUAL = sessionUser("sess-pair-equal");
const RETRIED = sessionUser("sess-pair-retried");
const LATE = sessionUser("sess-pair-late-marker");
const KEPT = contextOf(NAMED, "sess-pair-kept-marker");
const KEPT_SIBLING = contextOf(SIBLING, KEPT.sid);

describe.skipIf(!nativeClusterEnabled)("a registration marker that names a new pair", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      CHANGED,
      REBUILT,
      BACK,
      BACK_RESTART,
      UNKNOWN,
      UNKNOWN_RESTART,
      ...HISTORIES.map(({ user }) => user),
      EQUAL,
      RETRIED,
      LATE,
      KEPT,
    ],
  });
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(async () => {
    catchup.release();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** `user`'s session under `token` on a driven clock with a host following SEED on `directory`,
   *  once its context passed its activation point and its first read was answered. */
  async function active(
    user: NativeSessionUser,
    directory: string = hostDirectory(),
    token: TokenAnswer = TOKEN
  ): Promise<{
    readonly clock: DrivenClock;
    readonly host: HostStandIn;
    readonly session: NativeSession;
    readonly position: EnvoyNativePosition;
  }> {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory, now: () => clock.now(), follows: [SEED] });
    const session = await startSession({ cluster, user, clock, host, periods, token });
    sessions.push(session);
    const position = await positionWhen(
      harness,
      user,
      "the context activated",
      (p) => p.read_seq > 0
    );
    await requestsAnswered(clock, periods);
    return { clock, host, session, position };
  }

  test("(1) a marker naming another pair is answered by a tail check: the library writes registered with the tail's pair, its first watermark and read_seq 0, keeping mailbox_seq, reads its merged view again from 0, its host gets a sibling context's copy at new37 through that read, and it activates at that marker", async () => {
    const { sid, ctx } = CHANGED;
    const { host, position } = await active(CHANGED, hostDirectory(), NAMED);
    const old = await storeCopy(cluster, harness, CHANGED, { label: "under the old pair" });
    const handled = await positionWhen(
      harness,
      CHANGED,
      "the old pair's copy handled",
      (p) => p.mailbox_seq === old.seq
    );
    const tails = catchup.requestsOf("tail", CHANGED).length;
    const reads = catchup.requestsOf("catchup", CHANGED).length;
    const first = { accounted_seq: 3, accounted_at: "2027-01-15T08:00:00.123Z" };
    const watch = await watchPosition(harness, CHANGED);
    try {
      // A sibling context's copy of source 37 of the new identity, followed by the context and
      // stored before fan-out appends the marker at new40: only a merged read under new40, whose
      // cut is 40, holds it, since the sibling's live subject is not the context's.
      const sibling = await storeCopy(cluster, harness, CHANGED_SIBLING, {
        label: "a sibling's copy at new37",
        originSubject: "notifications.dispatch.issue.QA.QA-7.comment.created",
        originProject: "QA",
        sourceStreamId: NEW_STREAM_ID,
        sourceSeq: 37n,
      });
      const pair = await catchup.rebind(sid, ctx, NEW_STREAM_ID, 40, first);
      expect(pair.registration_stream).not.toBe(position.registration_stream);
      const marker = await catchup.storeRegistrationMarker(sid, ctx);
      await positionWhen(harness, CHANGED, "the marker passed", (p) => p.mailbox_seq >= marker);
      expect(shown(host, sid)).toEqual([old.digest, sibling.digest]);
      const registered = await until("the new pair's registered write", () =>
        watch.writes.find((write) => write.outcome === "registered")
      );
      expect(catchup.requestsOf("tail", CHANGED)).toHaveLength(tails + 1);
      expect(registered).toEqual({
        ...handled,
        ...pair,
        read_seq: 0,
        ...first,
        outcome: "registered",
        repeats: registered.repeats,
      });
      // The merged view is read again from 0, up to the marker, the activation point; the old copy,
      // at or below the mailbox_seq the registration kept, is not handed over again.
      const read = await until(
        "the merged read from 0",
        () =>
          catchup
            .requestsOf("catchup", CHANGED)
            .slice(reads)
            .find((record) => record.request !== undefined && "read_seq" in record.request)?.request
      );
      expect(read).toMatchObject({ read_seq: 0 });
      await positionWhen(harness, CHANGED, "the marker activates", (p) => p.read_seq === marker);
      expect(answered(host, sid, old.digest)).toEqual(["applied"]);
      const later = await storeCopy(cluster, harness, CHANGED, { label: "under the new pair" });
      const after = await positionWhen(
        harness,
        CHANGED,
        "the new pair's copy handled",
        (p) => p.mailbox_seq === later.seq
      );
      expect(after).toMatchObject({ ...pair, read_seq: later.seq, outcome: "handled" });
      expect(shown(host, sid)).toEqual([old.digest, sibling.digest, later.digest]);
      // Every registered write is of the new pair: the library kept no write of the old one.
      for (const write of watch.writes.filter((each) => each.outcome === "registered")) {
        expect(write).toMatchObject({ ...pair, read_seq: 0 });
      }
    } finally {
      watch.stop();
    }
  });

  test("a marker of the library's own pair, its marker stored again as fan-out rebuilds it, asks nothing and changes no pair", async () => {
    const { sid, ctx } = REBUILT;
    const { position } = await active(REBUILT);
    const tails = catchup.requestsOf("tail", REBUILT).length;
    const watch = await watchPosition(harness, REBUILT);
    try {
      const marker = await catchup.storeRegistrationMarker(sid, ctx, randomId128());
      const passed = await positionWhen(
        harness,
        REBUILT,
        "the rebuilt marker passed",
        (p) => p.mailbox_seq === marker
      );
      expect(passed).toMatchObject({
        registration_seq: position.registration_seq,
        registration_stream: position.registration_stream,
        outcome: "accounted",
      });
      expect(catchup.requestsOf("tail", REBUILT)).toHaveLength(tails);
      expect(watch.writes.filter((write) => write.outcome === "registered")).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  for (const [user, restart] of [
    [BACK, false],
    [BACK_RESTART, true],
  ] as const) {
    test(`(4) a pair from old to new and back: the tail check answers the old pair again, read_seq starts again at 0, and the context activates at the new marker of the old pair, not at the first one its merged view meets first${restart ? ", also after a restart" : ""}`, async () => {
      const { sid, ctx } = user;
      const directory = hostDirectory();
      const { position } = await active(user, directory);
      const firstMarker = position.read_seq;
      const old = { seq: position.registration_seq };
      // The pair moves to new40, which the library takes at its marker.
      const pair = await catchup.rebind(sid, ctx, NEW_STREAM_ID, 40);
      const newMarker = await catchup.storeRegistrationMarker(sid, ctx);
      await positionWhen(
        harness,
        user,
        "new40's marker activates",
        (p) => p.registration_seq === 40 && p.read_seq === newMarker
      );
      // ENVOY_NOTIFICATIONS comes back under its first identity: the resolver gives old35 again,
      // and fan-out stores a marker of it under an id of its own.
      const back = await catchup.rebind(sid, ctx, REGISTRATION_STREAM_ID, old.seq);
      expect(back.registration_stream).toBe(position.registration_stream);
      expect(back.registration_stream).not.toBe(pair.registration_stream);
      if (restart) {
        for (const session of sessions.splice(0)) await session.close();
        catchup.answerEqual(sid, ctx);
      }
      const watch = await watchPosition(harness, user);
      try {
        const again = await catchup.storeRegistrationMarker(sid, ctx, randomId128());
        expect(again).toBeGreaterThan(newMarker);
        if (restart) await active(user, directory);
        const activated = await positionWhen(
          harness,
          user,
          "the new old35 marker activates",
          (p) => p.registration_seq === old.seq && p.read_seq >= again
        );
        expect(activated.registration_stream).toBe(position.registration_stream);
        // The first old35 marker, at or below the mailbox_seq the registration kept, activated
        // nothing: no write of the old pair rests on it.
        expect(
          watch.writes.filter(
            (write) => write.registration_seq === old.seq && write.read_seq === firstMarker
          )
        ).toEqual([]);
        expect(firstMarker).toBeLessThan(newMarker);
      } finally {
        watch.stop();
      }
    });
  }

  for (const [user, restart] of [
    [UNKNOWN, false],
    [UNKNOWN_RESTART, true],
  ] as const) {
    test(`(7) a marker naming another pair while the registration resolves unknown: the tail check's challenge is reported context_unknown, and only after the host's success does the registration go with acknowledges under a new change id; the library then holds that registration's pair and watermark${restart ? ", also when it restarted before it read the marker" : ""}`, async () => {
      const { sid, ctx } = user;
      const directory = hostDirectory();
      const run = await active(user, directory);
      const registrations = catchup.requestsOf("register", user).length;
      await catchup.rebind(sid, ctx, NEW_STREAM_ID, 41);
      catchup.tailState(sid, ctx, { state: "unknown" });
      const watch = await watchPosition(harness, user);
      try {
        let host = run.host;
        if (restart) {
          for (const session of sessions.splice(0)) await session.close();
          await catchup.storeRegistrationMarker(sid, ctx);
          const clock = drivenClock(START_MS);
          host = hostStandIn({ directory, now: () => clock.now(), follows: [SEED] });
          sessions.push(await startSession({ cluster, user, clock, host, periods }));
        } else {
          await catchup.storeRegistrationMarker(sid, ctx);
        }
        await until("registered again", () => catchup.registered(sid, ctx).length === 2);
        const sent = catchup.requestsOf("register", user).slice(registrations);
        const acknowledging = sent.at(-1);
        expect(acknowledging?.request).toMatchObject({
          topics: [SEED],
          acknowledges: { reason: "unknown" },
        });
        expect(changeOf(acknowledging)).not.toBe(changeOf(catchup.requestsOf("register", user)[0]));
        const recorded = host
          .events()
          .findIndex((event) => event.item === "gap" && event.step === "recorded");
        expect(recorded).toBeGreaterThanOrEqual(0);
        expect(host.reports()).toEqual([
          expect.objectContaining({ mailbox: "context", kind: "context_unknown", ctx }),
        ]);
        const answer = catchup.registered(sid, ctx)[1];
        const registered = await until("the new registration's write", () =>
          watch.writes.find(
            (write) =>
              write.outcome === "registered" &&
              write.registration_seq === answer?.commit.registration_seq
          )
        );
        expect(registered).toMatchObject({
          registration_stream: answer?.commit.registration_stream,
          read_seq: 0,
          accounted_seq: answer?.accounted_seq,
        });
        expect(registered.accounted_at).toBe(answer?.accounted_at);
      } finally {
        watch.stop();
      }
    });
  }

  test("(8) a tail check answering an unknown challenge in each unknown history is reported context_unknown with the follows the host holds before the registration again, which goes with acknowledges under a new change id", async () => {
    for (const { head, user } of HISTORIES) {
      const { sid, ctx } = user;
      const run = await active(user);
      const registrations = catchup.requestsOf("register", user).length;
      catchup.tailState(sid, ctx, { state: "unknown", head });
      run.clock.advance(periods.heartbeatMs);
      await until("registered again", () => catchup.registered(sid, ctx).length === 2);
      const [first, again] = catchup.requestsOf("register", user).slice(registrations - 1);
      const binding = (again?.request as CatchupRegisterRequest | undefined)?.acknowledges;
      expect(binding).toMatchObject({ reason: "unknown" });
      expect(again?.request).toMatchObject({ topics: [SEED] });
      expect(changeOf(again)).not.toBe(changeOf(first));
      expect(run.host.reports()).toEqual([
        expect.objectContaining({
          mailbox: "context",
          kind: "context_unknown",
          ctx,
          reload: issueReloadHints([SEED]),
        }),
      ]);
    }
  });

  test("an equal registration answered with the registration in force's change id and seq equal to registration_seq keeps read_seq and the position: the restarted library writes no registration and its next copy is taken", async () => {
    const { sid, ctx } = EQUAL;
    const directory = hostDirectory();
    await active(EQUAL, directory);
    const old = await storeCopy(cluster, harness, EQUAL, { label: "before the restart" });
    const before = await positionWhen(
      harness,
      EQUAL,
      "the copy handled",
      (p) => p.mailbox_seq === old.seq
    );
    for (const session of sessions.splice(0)) await session.close();
    catchup.answerEqual(sid, ctx);
    const registrations = catchup.registered(sid, ctx);
    const watch = await watchPosition(harness, EQUAL);
    try {
      const { host } = await active(EQUAL, directory);
      // The answer is the registration in force's own: its change id and its pair.
      const answer = await until("the equal registration answered", () =>
        catchup.registered(sid, ctx).at(registrations.length)
      );
      const inForce = registrations.at(-1)?.commit;
      expect(answer.commit).toMatchObject({
        change: inForce?.change,
        registration_seq: inForce?.registration_seq,
        registration_stream: inForce?.registration_stream,
      });
      const later = await storeCopy(cluster, harness, EQUAL, { label: "after the restart" });
      await positionWhen(
        harness,
        EQUAL,
        "the later copy handled",
        (p) => p.mailbox_seq === later.seq
      );
      expect(watch.writes.filter((write) => write.outcome === "registered")).toEqual([]);
      expect(watch.writes.every((write) => write.read_seq >= before.read_seq)).toBe(true);
      expect(shown(host, sid)).toEqual([old.digest, later.digest]);
    } finally {
      watch.stop();
    }
  });

  test("a registration again whose resolved pair changed starts read_seq again at 0 and takes the first watermark its answer carries, not the one the position held", async () => {
    const { sid, ctx } = RETRIED;
    const directory = hostDirectory();
    await active(RETRIED, directory);
    const copy = await storeCopy(cluster, harness, RETRIED, { label: "under the first pair" });
    const before = await positionWhen(
      harness,
      RETRIED,
      "the copy handled",
      (p) => p.mailbox_seq === copy.seq
    );
    expect(before.accounted_seq).toBeLessThan(copy.seq);
    for (const session of sessions.splice(0)) await session.close();
    const other = {
      registration_seq: before.registration_seq,
      registration_stream: registrationStream(NEW_STREAM_ID),
    };
    catchup.answerFromHead(sid, ctx, other);
    const watch = await watchPosition(harness, RETRIED);
    try {
      await active(RETRIED, directory);
      const registered = await until("the registration's write", () =>
        watch.writes.find((write) => write.outcome === "registered")
      );
      // The answer captured the stream's tail after the copy as its first watermark.
      expect(registered).toMatchObject({ ...other, read_seq: 0, mailbox_seq: before.mailbox_seq });
      expect(registered.accounted_seq).toBeGreaterThanOrEqual(copy.seq);
      expect(registered.accounted_at).not.toBe(before.accounted_at);
    } finally {
      watch.stop();
    }
  });

  /** Moves `clock` by a heartbeat once the heartbeat is armed on it. */
  async function heartbeat(clock: DrivenClock): Promise<void> {
    await requestsAnswered(clock, periods);
    await until("the heartbeat armed", () =>
      clock.pending().some((timer) => timer.ms === periods.heartbeatMs)
    );
    clock.advance(periods.heartbeatMs);
  }

  /** Stores on `user`'s mailbox the marker of `user`'s registration of `pair`, as fan-out stores
   *  it, and returns its sequence. */
  function storePairMarker(user: NativeSessionUser, registrationSeq: number): Promise<number> {
    return storeFanoutMarker(harness, {
      kind: "registration",
      mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
      ...registrationMarkerSource(REGISTRATION_STREAM_ID, BigInt(registrationSeq)),
    });
  }

  // The last two rows replace the stream every row above them stores in.
  test("(3) R1 retired for absence before the library read its marker: the library registers R2 and keeps its mailbox_seq floor, and R1's marker read afterwards is answered by a tail check naming R2, which changes nothing; after a later restore that keeps R1's marker at or below restored_through, the rebuilt marker names R2, and neither marker changes the position or the activation point", async () => {
    const { sid, ctx } = LATE;
    catchup.leaveUnmarked(sid, ctx);
    const clock = drivenClock(START_MS);
    const host = hostStandIn({
      directory: hostDirectory(),
      now: () => clock.now(),
      follows: [SEED],
    });
    sessions.push(await startSession({ cluster, user: LATE, clock, host, periods }));
    await until("R1 registered", () => catchup.registered(sid, ctx).length === 1);
    const r1 = catchup.registered(sid, ctx)[0]?.commit;
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 3 });
    await heartbeat(clock);
    await until("R2 registered", () => catchup.registered(sid, ctx).length === 2);
    const r2 = catchup.registered(sid, ctx)[1]?.commit;
    const active = await positionWhen(
      harness,
      LATE,
      "R2's marker activates",
      (p) => p.registration_seq === r2?.registration_seq && p.read_seq > 0
    );
    await requestsAnswered(clock, periods);
    const tails = catchup.requestsOf("tail", LATE).length;
    const watch = await watchPosition(harness, LATE);
    try {
      const marker = await storePairMarker(LATE, r1?.registration_seq ?? 0);
      expect(marker).toBeGreaterThan(active.mailbox_seq);
      const passed = await positionWhen(
        harness,
        LATE,
        "R1's marker passed",
        (p) => p.mailbox_seq === marker
      );
      expect(passed).toMatchObject({
        registration_seq: r2?.registration_seq,
        registration_stream: r2?.registration_stream,
        outcome: "accounted",
      });
      expect(catchup.requestsOf("tail", LATE)).toHaveLength(tails + 1);
      expect(watch.writes.filter((write) => write.outcome === "registered")).toEqual([]);
      // A later restore of ENVOY_MAILBOXES keeps R1's marker at or below restored_through, and
      // fan-out rebuilds R2's marker above it.
      const identity = await cluster.replaceMailboxes();
      const kept = await storePairMarker(LATE, r1?.registration_seq ?? 0);
      catchup.restoredThrough(identity, kept);
      await until("the restored stream read past R1's kept marker", () =>
        watch.writes.some((write) => write.mailbox_stream_id === identity && write.read_seq >= kept)
      );
      // R1's kept marker activated nothing: the context still reads its merged view, so no write
      // under the new identity moved mailbox_seq.
      const restored = watch.writes.filter((write) => write.mailbox_stream_id === identity);
      expect(restored.map((write) => write.mailbox_seq)).toEqual(restored.map(() => 0));
      const rebuilt = await catchup.storeRegistrationMarker(sid, ctx, randomId128());
      expect(rebuilt).toBeGreaterThan(kept);
      const activated = await positionWhen(
        harness,
        LATE,
        "R2's rebuilt marker activates",
        (p) => p.mailbox_stream_id === identity && p.mailbox_seq >= rebuilt
      );
      expect(activated).toMatchObject({
        registration_seq: r2?.registration_seq,
        registration_stream: r2?.registration_stream,
        mailbox_seq: rebuilt,
        read_seq: rebuilt,
      });
      expect(watch.writes.filter((write) => write.outcome === "registered")).toEqual([]);
      expect(
        watch.writes.filter((write) => write.registration_seq !== r2?.registration_seq)
      ).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  test("(2) after R2, a restore of ENVOY_MAILBOXES keeps R1's marker at or below restored_through: the library's tail check on it answers R2's pair, no position of R1 is written, its host gets a sibling context's rebuilt copies through its merged view, and the context activates at R2's marker stored above restored_through", async () => {
    const { sid, ctx } = KEPT;
    const run = await active(KEPT, hostDirectory(), NAMED);
    const r1 = catchup.registered(sid, ctx)[0]?.commit;
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 3 });
    await heartbeat(run.clock);
    await until("R2 registered", () => catchup.registered(sid, ctx).length === 2);
    const r2 = catchup.registered(sid, ctx)[1]?.commit;
    await positionWhen(
      harness,
      KEPT,
      "R2's marker activates",
      (p) => p.registration_seq === r2?.registration_seq && p.read_seq > 0
    );
    await requestsAnswered(run.clock, periods);
    const watch = await watchPosition(harness, KEPT);
    try {
      const identity = await cluster.replaceMailboxes();
      const kept = await storePairMarker(KEPT, r1?.registration_seq ?? 0);
      catchup.restoredThrough(identity, kept);
      // A sibling context's copies that the rebuild stores above restored_through, before R2's
      // rebuilt marker: direct mail to the session, which only the merged view up to that marker
      // reads, since the sibling's live subject is not the context's.
      const rebuiltCopies = [
        await storeCopy(cluster, harness, KEPT_SIBLING, {
          label: "rebuilt sibling copy 1",
          originSubject: agentSubject(PROJECT, sid),
        }),
        await storeCopy(cluster, harness, KEPT_SIBLING, {
          label: "rebuilt sibling copy 2",
          originSubject: agentSubject(PROJECT, sid),
        }),
      ];
      await until("the restored stream read", () =>
        watch.writes.some((write) => write.mailbox_stream_id === identity && write.read_seq >= kept)
      );
      const rebuilt = await catchup.storeRegistrationMarker(sid, ctx, randomId128());
      expect(rebuilt).toBeGreaterThan(kept);
      const activated = await positionWhen(
        harness,
        KEPT,
        "R2's rebuilt marker activates",
        (p) => p.mailbox_stream_id === identity && p.read_seq >= rebuilt
      );
      expect(activated).toMatchObject({
        registration_seq: r2?.registration_seq,
        registration_stream: r2?.registration_stream,
      });
      expect(shown(run.host, sid)).toEqual(rebuiltCopies.map((copy) => copy.digest));
      expect(
        watch.writes.filter((write) => write.registration_seq === r1?.registration_seq)
      ).toEqual([]);
      const later = await storeCopy(cluster, harness, KEPT, { label: "after the restore" });
      await positionWhen(
        harness,
        KEPT,
        "a live copy after activation",
        (p) => p.mailbox_seq === later.seq
      );
      expect(shown(run.host, sid)).toEqual([
        ...rebuiltCopies.map((copy) => copy.digest),
        later.digest,
      ]);
    } finally {
      watch.stop();
    }
  });
});
