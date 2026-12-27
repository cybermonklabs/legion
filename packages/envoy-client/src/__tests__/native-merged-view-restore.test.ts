import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  ENVOY_MAILBOXES_STREAM,
  type EnvoyNativePosition,
  formatNatsTimeStamp,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import {
  type CatchupStandIn,
  catchupStandIn,
  type Watermark,
} from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  readStream,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { REGISTRATION_STREAM_ID, registrationMarkerSource } from "../../test/native/frame-builders";
import {
  answered,
  called,
  type HostStandIn,
  hostStandIn,
  shown,
} from "../../test/native/host-stand-in";
import { takesStandInRows } from "../../test/native/row-kinds";
import {
  type CopyOptions,
  clusterHooks,
  fence,
  type ObservedMessage,
  observe,
  observedEach,
  type PositionWatch,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  type StoredCopy,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import type { RegistrationPair } from "../native/positions";
import type { AgentStreamControl, NativeSession } from "../native/session";

// A context's activation point after a restore of ENVOY_MAILBOXES, on the three-server cluster:
// the first marker of its registration pair in force stored above the restore's
// `restored_through`, and never a `rebuild_complete`; when the tail answer leaves
// `restored_through` out, its registration marker in force. The catch-up stand-in names a
// row's boundary in its tail answer for the new identity, which the library reads through the
// contracts' tail decoder. Each row names that boundary before it stores the new stream's first
// item, since the stand-in captures it with the identity when it serves the tail check; a row
// whose boundary lies past the new stream's first item has that check served once the kept items
// are stored. The stand-in stores no registration marker on its own: each row stores the markers
// fan-out would, where its case puts them. Every row replaces the stream. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-merged-view-restore.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-merged-view-restore-host");

const ALPHA = "ALPHA";
const BRAVO = "BRAVO";

interface Scoped {
  readonly user: NativeSessionUser;
  readonly token: TokenAnswer;
}

function scoped(sid: string, ...projects: string[]): Scoped {
  const token: TokenAnswer = { ...TOKEN, scope: "named", projects };
  return { user: { sid, ctx: tokenAnswerContextId(token, sid) }, token };
}

const KEPT = "sess-restore-kept";
const O1 = scoped(KEPT, ALPHA, BRAVO);
const W1 = scoped(KEPT, BRAVO);
const LATE = "sess-restore-late";
const N2 = scoped(LATE, ALPHA);
const LOST = "sess-restore-lost-marker";
const C3 = scoped(LOST, ALPHA, BRAVO);
const W3 = scoped(LOST, BRAVO);
const LATE_MARKER = "sess-restore-late-marker";
const L3B = scoped(LATE_MARKER, ALPHA, BRAVO);
const W3B = scoped(LATE_MARKER, BRAVO);
const LATE_MARKER_KEPT = "sess-restore-late-marker-kept";
const L3BK = scoped(LATE_MARKER_KEPT, ALPHA, BRAVO);
const W3BK = scoped(LATE_MARKER_KEPT, BRAVO);
const FORCED = "sess-restore-forced";
const N4 = scoped(FORCED, ALPHA);
const FORCED_KEPT = "sess-restore-forced-kept";
const N4K = scoped(FORCED_KEPT, ALPHA, BRAVO);
const W4K = scoped(FORCED_KEPT, BRAVO);
const OMITTED = "sess-restore-omitted-boundary";
const N5 = scoped(OMITTED, ALPHA, BRAVO);
const W5 = scoped(OMITTED, BRAVO);
const ZERO = "sess-restore-zero-boundary";
const N5Z = scoped(ZERO, ALPHA, BRAVO);
const W5Z = scoped(ZERO, BRAVO);
const REFUSED_TAIL = "sess-restore-refused-tail";
const N6 = scoped(REFUSED_TAIL, ALPHA, BRAVO);
const W6 = scoped(REFUSED_TAIL, BRAVO);
const QUIET_KEPT = scoped("sess-restore-quiet-kept", ALPHA);
const QUIET_EMPTY = scoped("sess-restore-quiet-empty", ALPHA);
const QUIET_MARKER = scoped("sess-restore-quiet-marker", ALPHA);
const GONE_MARKER = "sess-restart-gone-marker";
const R1 = scoped(GONE_MARKER, ALPHA);
const RESTORED_STOPPED = "sess-restart-restored";
const R2 = scoped(RESTORED_STOPPED, ALPHA, BRAVO);
const W2 = scoped(RESTORED_STOPPED, BRAVO);
const RESTORED_AGAIN = "sess-restart-restored-again";
const R2A = scoped(RESTORED_AGAIN, ALPHA, BRAVO);
const W2A = scoped(RESTORED_AGAIN, BRAVO);
const NEW_PAIR = "sess-restart-new-pair";
const R3 = scoped(NEW_PAIR, ALPHA, BRAVO);
const W3R = scoped(NEW_PAIR, BRAVO);
const REBUILD_KEPT = "sess-rebuild-pair-kept";
const PG1 = scoped(REBUILD_KEPT, ALPHA, BRAVO);
const WPG1 = scoped(REBUILD_KEPT, BRAVO);
const REBUILD_BACK = "sess-rebuild-pair-back";
const PG2 = scoped(REBUILD_BACK, ALPHA, BRAVO);
const WPG2 = scoped(REBUILD_BACK, BRAVO);

/** The context of returned pair case `name`, which reads ALPHA and BRAVO, and its sibling, which
 *  holds BRAVO alone. */
function returnedPair(name: string): readonly [Scoped, Scoped] {
  const sid = `sess-returned-${name}`;
  return [scoped(sid, ALPHA, BRAVO), scoped(sid, BRAVO)];
}

const [Q1, WQ1] = returnedPair("q1");
const [Q2, WQ2] = returnedPair("q2");
const [Q3, WQ3] = returnedPair("q3");
const [Q4, WQ4] = returnedPair("q4");
const [Q5, WQ5] = returnedPair("q5");
const [Q6, WQ6] = returnedPair("q6");
const [Q7, WQ7] = returnedPair("q7");
const [Q8, WQ8] = returnedPair("q8");
const [Q9, WQ9] = returnedPair("q9");
const [Q10, WQ10] = returnedPair("q10");
const [Q2B, WQ2B] = returnedPair("q2b");
const [Q8X, WQ8X] = returnedPair("q8x");
const [Q6C, WQ6C] = returnedPair("q6c");
const [QE2, WQE2] = returnedPair("qe2");
/** The ENVOY_NOTIFICATIONS identity of a third pair, C, of which no marker is ever stored. */
const THIRD_NOTIFICATIONS = "m3Jx7Qb2Vn9Kd4Ws";
const HOUR_MS = 60 * 60_000;
/** An ENVOY_NOTIFICATIONS identity no registration of the rows' contexts resolved under. */
const OTHER_NOTIFICATIONS = "q4Vm8sTn2LwXcPeR";
/** The ENVOY_NOTIFICATIONS identity a restore of that stream makes, which fan-out's
 *  `stream_replaced` marker in a session mailbox names. */
const RESTORED_NOTIFICATIONS = "z8Kp3wQe5RtYuIo1";
/** Another session, whose copies no merged view of the rows' sessions holds. */
const OTHER = "sess-restore-other";
const X = scoped(OTHER, ALPHA);

function direct(sid: string, project: string, label: string): CopyOptions {
  return {
    label,
    originSubject: agentSubject(project, sid),
    originProject: project,
    publicationId: randomId128(),
  };
}

describe.skipIf(!takesStandInRows)("activation after a restore or a restart", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      O1,
      W1,
      N2,
      C3,
      W3,
      L3B,
      W3B,
      L3BK,
      W3BK,
      N4,
      N4K,
      W4K,
      N5,
      W5,
      N5Z,
      W5Z,
      N6,
      W6,
      QUIET_KEPT,
      QUIET_EMPTY,
      QUIET_MARKER,
      R1,
      R2,
      W2,
      R2A,
      W2A,
      R3,
      W3R,
      ...[Q1, WQ1, Q2, WQ2, Q3, WQ3, Q4, WQ4, Q5, WQ5],
      ...[Q6, WQ6, Q7, WQ7, Q8, WQ8, Q9, WQ9, Q10, WQ10],
      ...[Q2B, WQ2B, Q6C, WQ6C, Q8X, WQ8X, QE2, WQE2],
      PG1,
      WPG1,
      PG2,
      WPG2,
      X,
    ].map((each) => each.user),
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({
        connection: await store("catchup"),
        markRegistrations: false,
      });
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

  interface Started {
    readonly clock: DrivenClock;
    readonly host: HostStandIn;
    readonly controls: AgentStreamControl[];
    readonly session: NativeSession;
  }

  /** A session of `context`, on the host and clock of `earlier` where given, as after a restart:
   *  the host's records outlive the session; through `connect` where given. */
  async function begin(
    context: Scoped,
    earlier?: Started,
    connect?: (options: ConnectionOptions) => Promise<NatsConnection>
  ): Promise<Started> {
    const clock = earlier?.clock ?? drivenClock(START_MS);
    const host =
      earlier?.host ?? hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const controls: AgentStreamControl[] = [];
    const session = await startSession({
      cluster,
      user: context.user,
      token: context.token,
      clock,
      host,
      periods,
      controls,
      ...(connect === undefined ? {} : { connect }),
    });
    sessions.push(session);
    return { clock, host, controls, session };
  }

  /** `context` started again after `before`'s session stopped, on its host and clock, through
   *  `connect` where given: catch-up answers its registration again of the same accepted set as an
   *  equal registration. */
  function startAgain(
    context: Scoped,
    before: Started,
    connect?: (options: ConnectionOptions) => Promise<NatsConnection>
  ): Promise<Started> {
    catchup.answerEqual(context.user.sid, context.user.ctx);
    return begin(context, before, connect);
  }

  /** `context`'s session once it activated at its marker and handled A1 past it, A1's position
   *  durable. */
  async function activatedPast(context: Scoped) {
    const started = await begin(context);
    const marker = await storeMarker(context);
    const a1 = direct(context.user.sid, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, context.user, a1);
    await positionWhen(harness, context.user, "A1 durable", (p) => p.mailbox_seq === first.seq);
    return { started, marker, a1, first };
  }

  /** The restore of case r2 while `context`'s session is stopped: the restore keeps its marker
   *  and A1, and the rebuild stores the copy B2 of `sibling`, which `context`'s merged view owes,
   *  and then `context`'s marker again above restored_through. */
  async function restoredWhileStopped(context: Scoped, sibling: Scoped, a1: CopyOptions) {
    const identity = await restore(2);
    const kept = await storeMarker(context);
    const restoredA1 = await storeCopy(cluster, harness, context.user, a1);
    expect([kept, restoredA1.seq]).toEqual([1, 2]);
    const sid = context.user.sid;
    const b2 = await storeCopy(cluster, harness, sibling.user, direct(sid, BRAVO, "B2"));
    const marker = await storeMarker(context, true);
    return { identity, b2, marker };
  }

  /** `started`'s host gets `b2` from its `from`th event on, besides A1 again, which it answers
   *  from its record, and `context` then takes its own copies live. */
  async function siblingThenLive(
    context: Scoped,
    started: Started,
    from: number,
    first: StoredCopy,
    b2: StoredCopy
  ) {
    const { sid } = context.user;
    await until("B2 handled", () => called(started.host, sid, from).includes(b2.digest));
    expect(called(started.host, sid, from).filter((digest) => digest !== first.digest)).toEqual([
      b2.digest,
    ]);
    await takenLive(context, started, direct(sid, ALPHA, "A3"));
  }

  /** The catch-up reads `context` sent: true for a merged-view read, false for its own
   *  mailbox's. */
  function readForms(context: Scoped): boolean[] {
    return catchup
      .requestsOf("catchup", context.user)
      .map((record) => record.request !== undefined && "read_seq" in record.request);
  }

  function rebuildComplete(context: Scoped): Promise<number> {
    return storeFanoutMarker(harness, {
      kind: "rebuild_complete",
      mailboxSubject: sessionMailboxSubject(context.user.sid, context.user.ctx),
      recoveryId: `recovery-${randomId128()}`,
    });
  }

  /** Stores the marker of `context`'s registration in force, once the registration is stored,
   *  as fan-out does when it applies it, and returns its sequence; under a retry nonce when
   *  `again`, as fan-out stores a marker it stored before again. */
  async function storeMarker(context: Scoped, again = false): Promise<number> {
    const { sid, ctx } = context.user;
    await until("the registration stored", () => catchup.registered(sid, ctx).length > 0);
    return catchup.storeRegistrationMarker(sid, ctx, again ? randomId128() : undefined);
  }

  /** Replaces ENVOY_MAILBOXES, and has the stand-in's tail answer for the new identity name
   *  `restoredThrough`, if given, before the new stream holds anything. */
  async function restore(restoredThrough?: number): Promise<string> {
    const identity = await cluster.replaceMailboxes();
    if (restoredThrough !== undefined) catchup.restoredThrough(identity, restoredThrough);
    return identity;
  }

  /**
   * Once the republish of each of the new stream's items `seqs` reached the context's live subject
   * and the stand-in holds the context's tail answer for the new identity, releases the answer:
   * every one of them is then decided by that answer. The context sends that tail check only once
   * it takes a live frame of the new identity, which can be after the fence, and a release before
   * the answer is held would leave it held.
   */
  async function decideLive(
    context: Scoped,
    started: Started,
    seen: readonly ObservedMessage[],
    seqs: readonly number[]
  ) {
    await until("the new stream's live frames", () => observedEach(seen, seqs));
    await fence(harness, context.user.sid, started.controls);
    await until("the held tail answer released", () => catchup.release("tail") > 0);
  }

  /** The context takes `options`' copy live, by its predecessor: no live frame is dropped before
   *  an activation point, and no merged read is asked. */
  async function takenLive(context: Scoped, started: Started, options: CopyOptions) {
    const reads = catchup.requestsOf("catchup", context.user).length;
    const before = started.session.counters().frames.before_activation;
    const copy: StoredCopy = await storeCopy(cluster, harness, context.user, options);
    await until("the live copy handled", () =>
      called(started.host, context.user.sid).includes(copy.digest)
    );
    expect(started.session.counters().frames.before_activation).toBe(before);
    expect(readForms(context).slice(reads)).not.toContain(true);
    return copy;
  }

  /** What a context handled under the old identity before a forced restart: A1 and A2, whose
   *  digest records its host holds, and the position it held after them. */
  interface HandledBeforeRestore {
    readonly started: Started;
    readonly a1: CopyOptions;
    readonly a2: CopyOptions;
    readonly first: StoredCopy;
    readonly second: StoredCopy;
    readonly oldPosition: number;
  }

  /**
   * `context`'s session once it registered and handled A1 and A2 under the old identity, with its
   * position and watermark durable. Copies of another session stored first raise the old stream's
   * sequences, so the old position stands above the sequence at which the new stream stores the
   * context's unhandled copy.
   */
  async function handledBeforeRestore(context: Scoped): Promise<HandledBeforeRestore> {
    const started = await begin(context);
    for (const label of ["X1", "X2", "X3", "X4", "X5", "X6"]) {
      await storeCopy(cluster, harness, X.user, direct(OTHER, ALPHA, label));
    }
    await storeMarker(context);
    const a1 = direct(context.user.sid, ALPHA, "A1");
    const a2 = direct(context.user.sid, ALPHA, "A2");
    const first = await storeCopy(cluster, harness, context.user, a1);
    const second = await storeCopy(cluster, harness, context.user, a2);
    const position = await positionWhen(
      harness,
      context.user,
      "A1 and A2 durable with a watermark",
      (p) => p.mailbox_seq === second.seq && p.accounted_at !== undefined
    );
    return { started, a1, a2, first, second, oldPosition: position.mailbox_seq };
  }

  /** The copies the owner that restarts from fan-out's checkpoint stores again in the context's
   *  mailbox: its registration marker, A1 and A2, which it had handled, and A3 and A4, which it
   *  had not; `stored` holds the sequence of each, in that order. */
  interface CopiedAgain {
    readonly marker: number;
    readonly a3: StoredCopy;
    readonly a4: StoredCopy;
    readonly stored: readonly number[];
  }

  async function copyAgain(context: Scoped, before: HandledBeforeRestore): Promise<CopiedAgain> {
    const marker = await storeMarker(context, true);
    const a1 = await storeCopy(cluster, harness, context.user, before.a1);
    const a2 = await storeCopy(cluster, harness, context.user, before.a2);
    const a3 = await storeCopy(
      cluster,
      harness,
      context.user,
      direct(context.user.sid, ALPHA, "A3")
    );
    const a4 = await storeCopy(
      cluster,
      harness,
      context.user,
      direct(context.user.sid, ALPHA, "A4")
    );
    expect(a3.seq).toBeLessThanOrEqual(before.oldPosition);
    return { marker, a3, a4, stored: [marker, a1.seq, a2.seq, a3.seq, a4.seq] };
  }

  /**
   * Case 4's outcomes for `context` from its host's `from`th event on: the stream_replaced gap
   * before any copy of the new stream; the copies `owed` through its merged view, then A1 and A2
   * answered already-applied from the host's records and A3 and A4 given, so each publication is
   * shown once; its first write under the new identity at mailbox_seq, read_seq and
   * accounted_seq 0 with no accounted_at; and a later copy of its own subject taken live.
   */
  async function forcedRestartHolds(
    context: Scoped,
    before: HandledBeforeRestore,
    again: CopiedAgain,
    run: { readonly identity: string; readonly from: number; readonly watch: PositionWatch },
    owed: readonly StoredCopy[]
  ): Promise<void> {
    const { host } = before.started;
    const { sid, ctx } = context.user;
    await until("A4 handled", () => called(host, sid, run.from).includes(again.a4.digest));
    const first = host
      .events()
      .slice(run.from)
      .find((event) => event.session === sid);
    expect(first).toMatchObject({
      item: "gap",
      key: `stream ${sessionMailboxSubject(sid, ctx)} ${run.identity} stream_replaced`,
    });
    expect(called(host, sid, run.from)).toEqual([
      ...owed.map((copy) => copy.digest),
      before.first.digest,
      before.second.digest,
      again.a3.digest,
      again.a4.digest,
    ]);
    expect(answered(host, sid, before.first.digest)).toEqual(["applied", "already-applied"]);
    expect(answered(host, sid, before.second.digest)).toEqual(["applied", "already-applied"]);
    expect(shown(host, sid)).toEqual([
      before.first.digest,
      before.second.digest,
      ...owed.map((copy) => copy.digest),
      again.a3.digest,
      again.a4.digest,
    ]);
    const replaced = run.watch.writes.filter((write) => write.mailbox_stream_id === run.identity);
    expect(replaced[0]).toMatchObject({ mailbox_seq: 0, read_seq: 0, accounted_seq: 0 });
    expect(replaced[0]?.accounted_at).toBeUndefined();
    await takenLive(context, before.started, direct(sid, ALPHA, "A5"));
    expect(activatedBefore(run.watch.writes, run.identity, again.marker)).toEqual([]);
  }

  test("(1) O's registration marker, which the restore kept below restored_through, activates nothing, and fan-out's rebuild stores it again above restored_through and then a rebuild_complete: O reads its merged view, a sibling's rebuilt copy included, handles no live copy before the stored-again marker and activates there; the new identity voids its watermark", async () => {
    const o = await begin(O1);
    await storeMarker(O1);
    const a1 = direct(KEPT, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, O1.user, a1);
    await positionWhen(
      harness,
      O1.user,
      "A1 durable with a watermark",
      (p) => p.mailbox_seq === first.seq && p.accounted_at !== undefined
    );
    const watch = await watchPosition(harness, O1.user);
    try {
      const seen = await observe(cluster, open, O1.user);
      catchup.defer("tail");
      const readsBefore = catchup.requestsOf("catchup", O1.user).length;
      // O's own start read its merged view to its first marker, and may have dropped live frames.
      const dropsBefore = o.session.counters().frames.before_activation;
      // The restore keeps O's marker and A1; the rebuild then stores W's copy of an earlier
      // source, O's marker again and the rebuild_complete above restored_through, and a new copy
      // A3 comes after.
      const identity = await restore(2);
      const kept = await storeMarker(O1);
      const restoredA1 = await storeCopy(cluster, harness, O1.user, a1);
      expect([kept, restoredA1.seq]).toEqual([1, 2]);
      const from = o.host.events().length;
      const b2 = await storeCopy(cluster, harness, W1.user, direct(KEPT, BRAVO, "B2"));
      const again = await storeMarker(O1, true);
      const rebuilt = await rebuildComplete(O1);
      const a3 = await storeCopy(cluster, harness, O1.user, direct(KEPT, ALPHA, "A3"));
      const live = [kept, restoredA1.seq, again, rebuilt, a3.seq];
      await decideLive(O1, o, seen, live);
      await until("A3 handled", () => called(o.host, KEPT, from).includes(a3.digest));
      expect(called(o.host, KEPT, from)).toEqual([first.digest, b2.digest, a3.digest]);
      expect(o.session.counters().frames.before_activation - dropsBefore).toBe(live.length);
      expect(readForms(O1).slice(readsBefore)[0]).toBe(true);
      const gaps = o.host
        .events()
        .slice(from)
        .filter((event) => event.item === "gap" && event.step === "effect");
      expect(gaps.map((event) => event.key)).toEqual([
        `stream ${sessionMailboxSubject(KEPT, O1.user.ctx)} ${identity} stream_replaced`,
      ]);
      // From its activation point on, O takes its own live copies by their predecessor.
      await takenLive(O1, o, direct(KEPT, ALPHA, "A4"));
      const replaced = watch.writes.filter((write) => write.mailbox_stream_id === identity);
      expect(replaced[0]).toMatchObject({ accounted_seq: 0 });
      expect(replaced[0]?.accounted_at).toBeUndefined();
      expect(activatedBefore(watch.writes, identity, again)).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  test("(2) N, whose registration fan-out applied after the restore, has its marker stored above restored_through and no rebuild_complete: N activates at its marker", async () => {
    const n = await begin(N2);
    const a1 = direct(LATE, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, N2.user, a1);
    await positionWhen(harness, N2.user, "A1 durable", (p) => p.mailbox_seq === first.seq);
    const seen = await observe(cluster, open, N2.user);
    catchup.hold("tail");
    const readsBefore = catchup.requestsOf("catchup", N2.user).length;
    await restore(1);
    const restoredA1 = await storeCopy(cluster, harness, N2.user, a1);
    expect(restoredA1.seq).toBe(1);
    const from = n.host.events().length;
    const marker = await storeMarker(N2);
    expect(marker).toBeGreaterThan(restoredA1.seq);
    const a2 = await storeCopy(cluster, harness, N2.user, direct(LATE, ALPHA, "A2"));
    await decideLive(N2, n, seen, [restoredA1.seq, marker, a2.seq]);
    await until("A2 handled", () => called(n.host, LATE, from).includes(a2.digest));
    expect(called(n.host, LATE, from)).toEqual([first.digest, a2.digest]);
    expect(readForms(N2).slice(readsBefore)[0]).toBe(true);
    await takenLive(N2, n, direct(LATE, ALPHA, "A3"));
  });

  test("(3) C's marker, which the snapshot lost, is stored again above restored_through after the rebuilt sibling copies of earlier sources: C reads those through its merged view and then activates at the stored-again marker", async () => {
    const c = await begin(C3);
    await storeMarker(C3);
    const b1 = direct(LOST, BRAVO, "B1");
    await storeCopy(cluster, harness, W3.user, b1);
    const a1 = direct(LOST, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, C3.user, a1);
    await positionWhen(harness, C3.user, "A1 durable", (p) => p.mailbox_seq === first.seq);
    const seen = await observe(cluster, open, C3.user);
    catchup.hold("tail");
    // The snapshot kept A1 alone; the rebuild stores W's B1 and then C's marker again.
    await restore(1);
    const restoredA1 = await storeCopy(cluster, harness, C3.user, a1);
    expect(restoredA1.seq).toBe(1);
    const from = c.host.events().length;
    const rebuiltB1 = await storeCopy(cluster, harness, W3.user, b1);
    const marker = await storeMarker(C3);
    expect(marker).toBeGreaterThan(rebuiltB1.seq);
    const a2 = await storeCopy(cluster, harness, C3.user, direct(LOST, ALPHA, "A2"));
    await decideLive(C3, c, seen, [restoredA1.seq, marker, a2.seq]);
    await until("A2 handled", () => called(c.host, LOST, from).includes(a2.digest));
    expect(called(c.host, LOST, from)).toEqual([first.digest, rebuiltB1.digest, a2.digest]);
    await takenLive(C3, c, direct(LOST, ALPHA, "A3"));
  });

  /**
   * Case 3b for `context`, whose sibling context `sibling` holds the owed copy: L registers at its
   * earlier pair and handles A1; a follow's commit answer then names L's new pair, as after a later
   * restore of ENVOY_NOTIFICATIONS, so L's position names the new pair before L reads the restored
   * mailbox. The restore keeps A1 alone; the rebuild stores, where `earlierMarker`, the marker of
   * L's earlier pair, and then a rebuild_complete; the owed sibling copy B2 and then the marker of
   * L's new pair come after it.
   */
  /** The position writes of stream `identity` among `writes` that say the context is activated
   *  before `marker`, its activation point. A second marker of its pair starts the view of a
   *  context that activated too early again, so its host gets every copy all the same. */
  function activatedBefore(
    writes: readonly EnvoyNativePosition[],
    identity: string,
    marker: number
  ): EnvoyNativePosition[] {
    return writes.filter(
      (write) =>
        write.mailbox_stream_id === identity &&
        write.activated === true &&
        write.mailbox_seq < marker
    );
  }

  async function lateMarker(context: Scoped, sibling: Scoped, earlierMarker: boolean) {
    const { sid, ctx } = context.user;
    const l = await begin(context);
    await storeMarker(context);
    const [earlier] = catchup.registered(sid, ctx);
    if (earlier === undefined) throw new Error("the earlier registration is not stored");
    const a1 = direct(sid, ALPHA, "A1");
    const first = await storeCopy(cluster, harness, context.user, a1);
    await positionWhen(harness, context.user, "A1 durable", (p) => p.mailbox_seq === first.seq);
    const pair = await catchup.rebind(sid, ctx, randomId128(), 7);
    await settled("the follow", l.session.follow([`notifications.issue.${ALPHA}.${ALPHA}-2`]));
    await positionWhen(
      harness,
      context.user,
      "the new pair, its merged view read",
      (p) =>
        p.registration_seq === pair.registration_seq &&
        p.registration_stream === pair.registration_stream &&
        p.read_seq >= first.seq
    );
    const seen = await observe(cluster, open, context.user);
    catchup.hold("tail");
    const watch = await watchPosition(harness, context.user);
    try {
      const identity = await restore(1);
      const restoredA1 = await storeCopy(cluster, harness, context.user, a1);
      expect(restoredA1.seq).toBe(1);
      const from = l.host.events().length;
      const live = [restoredA1.seq];
      if (earlierMarker) {
        live.push(
          await storeFanoutMarker(harness, {
            kind: "registration",
            mailboxSubject: sessionMailboxSubject(sid, ctx),
            ...registrationMarkerSource(
              REGISTRATION_STREAM_ID,
              BigInt(earlier.commit.registration_seq)
            ),
            nonce: randomId128(),
          })
        );
      }
      live.push(await rebuildComplete(context));
      const b2 = await storeCopy(cluster, harness, sibling.user, direct(sid, BRAVO, "B2"));
      const marker = await storeMarker(context);
      const a2 = await storeCopy(cluster, harness, context.user, direct(sid, ALPHA, "A2"));
      await decideLive(context, l, seen, [...live, marker, a2.seq]);
      await until("A2 handled", () => called(l.host, sid, from).includes(a2.digest));
      // A1 comes again with the restored mailbox, and its host answers it from its record.
      expect(called(l.host, sid, from).filter((digest) => digest !== first.digest)).toEqual([
        b2.digest,
        a2.digest,
      ]);
      await takenLive(context, l, direct(sid, ALPHA, "A3"));
      expect(activatedBefore(watch.writes, identity, marker)).toEqual([]);
    } finally {
      watch.stop();
    }
  }

  test("(3b) first run: a rebuild_complete stands above restored_through in L's mailbox, the marker of L's earlier pair before it has left by its TTL, and the owed sibling copy and then the marker of L's new pair, which L's position already names, come after it: L reads on past the rebuild_complete, gets the sibling copy and activates at the marker of its new pair", async () => {
    await lateMarker(L3B, W3B, false);
  });

  test("(3b) second run: the marker of L's earlier pair, which the rebuild stored above restored_through, still stands before the rebuild_complete: L activates at neither, gets the owed sibling copy and activates at the marker of its new pair", async () => {
    await lateMarker(L3BK, W3BK, true);
  });

  test("(4) first run: N registered above fan-out's checkpoint and handled copies under the old identity; the owner restarted from the checkpoint stores no stream_replaced and no rebuild_complete and copies again N's marker above restored_through, the copies N handled and those it did not, one at or below its old position: one tail read, the gap before any copy, a first write at 0 with no accounted_at, each unhandled copy given and each handled one answered already-applied, then live copies", async () => {
    const before = await handledBeforeRestore(N4);
    const watch = await watchPosition(harness, N4.user);
    try {
      const seen = await observe(cluster, open, N4.user);
      catchup.hold("tail");
      const tails = catchup.requestsOf("tail", N4.user).length;
      // The restore kept a copy of another session, from before fan-out's checkpoint.
      const identity = await restore(1);
      const kept = await storeCopy(cluster, harness, X.user, direct(OTHER, ALPHA, "X-kept"));
      expect(kept.seq).toBe(1);
      const from = before.started.host.events().length;
      const again = await copyAgain(N4, before);
      expect(again.marker).toBeGreaterThan(kept.seq);
      await until("N's live frames of the new stream", () => observedEach(seen, again.stored));
      await fence(harness, N4.user.sid, before.started.controls);
      expect(catchup.requestsOf("tail", N4.user).length - tails).toBe(1);
      await until("the held tail answer released", () => catchup.release("tail") > 0);
      await forcedRestartHolds(N4, before, again, { identity, from, watch }, []);
    } finally {
      watch.stop();
    }
  });

  test("(4) second run: the restore also kept N's older registration marker below restored_through, and a copy of a sibling mailbox that N's merged view owes is stored between it and the copied-again marker: N gets the sibling copy through its merged view, then activates at the copied-again marker", async () => {
    const before = await handledBeforeRestore(N4K);
    const watch = await watchPosition(harness, N4K.user);
    try {
      const seen = await observe(cluster, open, N4K.user);
      catchup.hold("tail");
      const tails = catchup.requestsOf("tail", N4K.user).length;
      const identity = await restore(1);
      const from = before.started.host.events().length;
      const keptMarker = await storeMarker(N4K);
      expect(keptMarker).toBe(1);
      const b1 = await storeCopy(cluster, harness, W4K.user, direct(FORCED_KEPT, BRAVO, "B1"));
      const again = await copyAgain(N4K, before);
      expect(again.marker).toBeGreaterThan(b1.seq);
      await until("N's live frames of the new stream", () =>
        observedEach(seen, [keptMarker, ...again.stored])
      );
      await fence(harness, N4K.user.sid, before.started.controls);
      expect(catchup.requestsOf("tail", N4K.user).length - tails).toBe(1);
      await until("the held tail answer released", () => catchup.release("tail") > 0);
      await forcedRestartHolds(N4K, before, again, { identity, from, watch }, [b1]);
    } finally {
      watch.stop();
    }
  });

  test("(5) first run: a successful tail answer for the new identity leaves restored_through out, so N has no boundary: N gets the owed sibling copy through its merged view, activates at its registration marker and takes a later copy of its own subject live by its predecessor", async () => {
    const n = await begin(N5);
    await storeMarker(N5);
    const a1 = await storeCopy(cluster, harness, N5.user, direct(OMITTED, ALPHA, "A1"));
    await positionWhen(harness, N5.user, "A1 durable", (p) => p.mailbox_seq === a1.seq);
    const seen = await observe(cluster, open, N5.user);
    catchup.hold("tail");
    // The tail answer for the new identity leaves restored_through out, as for a stream no
    // recorded restore kept a copy of: the new stream holds W's B1, which N's merged view owes,
    // and then N's marker.
    const identity = await restore();
    const from = n.host.events().length;
    const b1 = await storeCopy(cluster, harness, W5.user, direct(OMITTED, BRAVO, "B1"));
    const marker = await storeMarker(N5);
    expect(marker).toBeGreaterThan(b1.seq);
    await decideLive(N5, n, seen, [marker]);
    await until("B1 handled", () => called(n.host, OMITTED, from).includes(b1.digest));
    await positionWhen(
      harness,
      N5.user,
      "N's merged read through its marker",
      (p) => p.mailbox_stream_id === identity && p.read_seq === marker
    );
    const a2 = await takenLive(N5, n, direct(OMITTED, ALPHA, "A2"));
    expect(a2.previous).toBe(marker);
    expect(called(n.host, OMITTED, from)).toEqual([b1.digest, a2.digest]);
  });

  test("(5) second run: the tail answer for the new identity names restored_through 0, and fan-out stores the owed sibling copy, N's registration marker again, a copy of N's own subject and then a rebuild_complete: N gets the sibling copy and its own copy, activates at the re-stored marker and takes a later copy of its own subject live by its predecessor", async () => {
    const n = await begin(N5Z);
    await storeMarker(N5Z);
    const a1 = await storeCopy(cluster, harness, N5Z.user, direct(ZERO, ALPHA, "A1"));
    await positionWhen(harness, N5Z.user, "A1 durable", (p) => p.mailbox_seq === a1.seq);
    const seen = await observe(cluster, open, N5Z.user);
    catchup.hold("tail");
    const identity = await restore(0);
    const from = n.host.events().length;
    const b1 = await storeCopy(cluster, harness, W5Z.user, direct(ZERO, BRAVO, "B1"));
    const marker = await storeMarker(N5Z);
    const a2 = await storeCopy(cluster, harness, N5Z.user, direct(ZERO, ALPHA, "A2"));
    const rebuilt = await rebuildComplete(N5Z);
    expect([b1.seq < marker, marker < a2.seq, a2.seq < rebuilt]).toEqual([true, true, true]);
    // The bucket keeps the key's last write alone, so A2 stays with the host until the write at the
    // marker is read.
    n.host.holdCalls([a2.digest]);
    await decideLive(N5Z, n, seen, [marker, a2.seq, rebuilt]);
    await until("A2 with the host", () => n.host.heldCalls().includes(a2.digest));
    await positionWhen(
      harness,
      N5Z.user,
      "the marker's position",
      (p) =>
        p.mailbox_stream_id === identity &&
        p.read_seq === marker &&
        p.mailbox_seq === marker &&
        p.outcome === "accounted"
    );
    n.host.answerHeld(a2.digest);
    await positionWhen(
      harness,
      N5Z.user,
      "A2's position",
      (p) => p.mailbox_stream_id === identity && p.read_seq >= a2.seq
    );
    expect(called(n.host, ZERO, from)).toEqual([b1.digest, a2.digest]);
    const a3 = await takenLive(N5Z, n, direct(ZERO, ALPHA, "A3"));
    expect(a3.previous).toBe(rebuilt);
    expect(called(n.host, ZERO, from)).toEqual([b1.digest, a2.digest, a3.digest]);
  });

  test("(6) the first tail answer for the new identity is unavailable, as catch-up answers a failed recovery-metadata read: it establishes no identity, writes no position, activates nothing and hands the host nothing, the library asks again, and after the successful answer naming restored_through the outcomes of case 4's second run hold", async () => {
    const before = await handledBeforeRestore(N6);
    const { host } = before.started;
    const watch = await watchPosition(harness, N6.user);
    try {
      const seen = await observe(cluster, open, N6.user);
      // The refusal is held until every frame of the new stream reached the context, and the
      // successful answer after it until the refusal is shown to have changed nothing.
      catchup.refuse("tail", {
        code: "unavailable",
        retry_after_ms: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
      });
      catchup.hold("tail", 2);
      const tails = catchup.requestsOf("tail", N6.user).length;
      const reads = catchup.requestsOf("catchup", N6.user).length;
      const position = await readPosition(harness, N6.user);
      const identity = await restore(1);
      const from = host.events().length;
      const keptMarker = await storeMarker(N6);
      expect(keptMarker).toBe(1);
      const b1 = await storeCopy(cluster, harness, W6.user, direct(REFUSED_TAIL, BRAVO, "B1"));
      const again = await copyAgain(N6, before);
      await until("N's live frames of the new stream", () =>
        observedEach(seen, [keptMarker, ...again.stored])
      );
      await fence(harness, N6.user.sid, before.started.controls);
      expect(catchup.requestsOf("tail", N6.user).length - tails).toBe(1);
      await until("the held tail answer released", () => catchup.release("tail") > 0);
      const clock = before.started.clock;
      await until("the wait the refusal names", () =>
        clock.pending().some((timer) => timer.ms === CATCHUP_UNAVAILABLE_RETRY_AFTER_MS)
      );
      expect(catchup.requestsOf("tail", N6.user).length - tails).toBe(1);
      clock.advance(CATCHUP_UNAVAILABLE_RETRY_AFTER_MS);
      await until(
        "the tail check asked again",
        () => catchup.requestsOf("tail", N6.user).length - tails === 2
      );
      expect(host.events().slice(from)).toEqual([]);
      expect(readForms(N6).slice(reads)).toEqual([]);
      expect(await readPosition(harness, N6.user)).toEqual(position);
      await until("the held tail answer released", () => catchup.release("tail") > 0);
      await forcedRestartHolds(N6, before, again, { identity, from, watch }, [b1]);
    } finally {
      watch.stop();
    }
  });

  async function quietRestore(context: Scoped, tail: 40 | 0): Promise<void> {
    const { sid, ctx } = context.user;
    const { started, a1, first } = await activatedPast(context);
    await requestsAnswered(started.clock, periods);
    const before = await until("the activated position before restore", () =>
      readPosition(harness, context.user)
    );
    expect(before?.position.activated).toBe(true);
    const watch = await watchPosition(harness, context.user);
    try {
      const seen = await observe(cluster, open, context.user);
      const from = started.host.events().length;
      const reads = catchup.requestsOf("catchup", context.user).length;
      const identity = await restore(5000);
      expect(identity).not.toBe(before?.position.mailbox_stream_id);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
      try {
        if (tail === 40) {
          await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { seq: 40 });
          const kept = await storeCopy(cluster, harness, context.user, a1);
          expect(kept.seq).toBe(40);
          const filler = sessionMailboxSubject(OTHER, X.user.ctx);
          const body = new Uint8Array();
          for (let seq = 41; seq <= 5000; seq += 1) harness.publish(filler, body);
          await settled("the restore's filler published", harness.flush());
          await until("the stream leader holds the restore boundary", async () => {
            const { state } = await jsm.streams.info(ENVOY_MAILBOXES_STREAM);
            return state.last_seq === 5000;
          });
          await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { filter: filler });
        } else {
          await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { seq: 5001 });
        }
      } finally {
        await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
      }
      const restored = await jsm.streams.info(ENVOY_MAILBOXES_STREAM);
      expect(restored.state.last_seq).toBe(5000);
      expect(restored.state.messages).toBe(tail === 40 ? 1 : 0);
      expect(restored.cluster?.leader).toBeTruthy();
      const kept = await readStream(
        jsm,
        ENVOY_MAILBOXES_STREAM,
        sessionMailboxSubject(sid, ctx),
        1
      );
      expect(kept.map((item) => item.seq)).toEqual(tail === 40 ? [40] : []);
      catchup.tailSeq(sid, ctx, tail);
      const tails = catchup.requestsOf("tail", context.user).length;
      started.clock.advance(periods.heartbeatMs);
      await positionWhen(
        harness,
        context.user,
        "the quiet restore tail's new identity durably held before new mail",
        (p) => p.mailbox_stream_id === identity
      );
      await until(
        "the quiet restore's merged read asked",
        () => catchup.requestsOf("catchup", context.user).length > reads
      );
      await requestsAnswered(started.clock, periods);
      expect(catchup.requestsOf("tail", context.user).length - tails).toBe(1);
      expect(readForms(context).slice(reads)[0]).toBe(true);
      const adopted = await readPosition(harness, context.user);
      expect(adopted?.position.mailbox_stream_id).toBe(identity);
      expect(adopted?.position.activated).toBeUndefined();
      expect(seen.filter((message) => message.frame === undefined)).toEqual([]);
      await until("the identity reset observed", () =>
        watch.writes.some((write) => write.mailbox_stream_id === identity)
      );
      const reset = watch.writes.find((write) => write.mailbox_stream_id === identity);
      expect(reset).toMatchObject({ mailbox_seq: 0, read_seq: 0, accounted_seq: 0 });
      expect(reset?.accounted_at).toBeUndefined();
      expect(reset?.activated).toBeUndefined();
      if (tail === 40) {
        await until("the kept item read again without new mail", () =>
          called(started.host, sid, from).includes(first.digest)
        );
      }
      expect(called(started.host, sid, from)).toEqual(tail === 40 ? [first.digest] : []);
      expect(shown(started.host, sid)).toEqual([first.digest]);

      const beforeMarker = catchup.requestsOf("catchup", context.user).length;
      const marker = await storeMarker(context, true);
      expect(marker).toBe(5001);
      await until("the rebuilt marker republished", () => observedEach(seen, [marker]));
      const activated = await positionWhen(
        harness,
        context.user,
        "activated at the rebuilt registration marker without new mail",
        (p) =>
          p.mailbox_stream_id === identity &&
          p.activated === true &&
          p.mailbox_seq === marker &&
          p.read_seq === marker
      );
      expect(catchup.requestsOf("catchup", context.user).length).toBeGreaterThan(beforeMarker);
      expect(activated.registration_seq).toBe(before.position.registration_seq);
      expect(activated.registration_stream).toBe(before.position.registration_stream);
      await until("the rebuilt marker read from the leader", () =>
        observedEach(seen, [marker], "catchup")
      );
      expect(shown(started.host, sid)).toEqual([first.digest]);
      expect((await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).state.last_seq).toBe(5001);
    } finally {
      catchup.tailSeq(sid, ctx);
      watch.stop();
    }
  }

  test("(7, quiet restore) first run: one kept item at 40 and tail_seq 40 below restored_through 5000: the running context durably takes the new identity before new mail and activates at its rebuilt registration marker above 5000", async () => {
    await quietRestore(QUIET_KEPT, 40);
  });

  test("(7, quiet restore) second run: no kept item and tail_seq 0 below restored_through 5000: the running context durably takes the new identity before new mail and activates at its rebuilt registration marker above 5000", async () => {
    await quietRestore(QUIET_EMPTY, 0);
  });

  test("(7, quiet restore, retained marker) a no-host marker at 40 below restored_through 5000 advances read_seq alone before activation, and the rebuilt registration marker at 5001 activates without new mail", async () => {
    const context = QUIET_MARKER;
    const { sid, ctx } = context.user;
    const { started, first } = await activatedPast(context);
    await requestsAnswered(started.clock, periods);
    const before = await until("the activated position before restore", () =>
      readPosition(harness, context.user)
    );
    expect(before.position.activated).toBe(true);
    const watch = await watchPosition(harness, context.user);
    try {
      const seen = await observe(cluster, open, context.user);
      const from = started.host.events().length;
      const reads = catchup.requestsOf("catchup", context.user).length;
      const tails = catchup.requestsOf("tail", context.user).length;
      const identity = await restore(5000);
      expect(identity).not.toBe(before.position.mailbox_stream_id);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
      try {
        await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { seq: 40 });
        expect(await storeMarker(context, true)).toBe(40);
        const filler = sessionMailboxSubject(OTHER, X.user.ctx);
        const body = new Uint8Array();
        for (let seq = 41; seq <= 5000; seq += 1) harness.publish(filler, body);
        await settled("the restore's filler published", harness.flush());
        await until("the stream leader holds the restore boundary", async () => {
          return (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).state.last_seq === 5000;
        });
        await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { filter: filler });
      } finally {
        await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
      }
      const restored = await jsm.streams.info(ENVOY_MAILBOXES_STREAM);
      expect(restored.state).toMatchObject({ last_seq: 5000, messages: 1 });
      expect(restored.cluster?.leader).toBeTruthy();
      const kept = await readStream(
        jsm,
        ENVOY_MAILBOXES_STREAM,
        sessionMailboxSubject(sid, ctx),
        1
      );
      expect(kept.map((item) => item.seq)).toEqual([40]);
      started.clock.advance(periods.heartbeatMs);
      await positionWhen(
        harness,
        context.user,
        "the retained marker read before new mail",
        (p) => p.mailbox_stream_id === identity && p.read_seq === 40
      );
      await until(
        "the quiet restore's merged read asked",
        () => catchup.requestsOf("catchup", context.user).length > reads
      );
      await requestsAnswered(started.clock, periods);
      await until("the identity reset observed", () =>
        watch.writes.some((write) => write.mailbox_stream_id === identity)
      );
      const reset = watch.writes.find((write) => write.mailbox_stream_id === identity);
      expect(reset).toMatchObject({ mailbox_seq: 0, read_seq: 0, accounted_seq: 0 });
      expect(reset?.accounted_at).toBeUndefined();
      expect(reset?.activated).toBeUndefined();
      const adopted = await until("the retained marker's accounted position", () =>
        readPosition(harness, context.user)
      );
      expect(adopted.position).toMatchObject({
        mailbox_stream_id: identity,
        mailbox_seq: 0,
        read_seq: 40,
        source_stream_id: before.position.source_stream_id,
        source_seq: before.position.source_seq,
        outcome: "accounted",
      });
      expect(adopted.position.activated).toBeUndefined();
      expect(catchup.requestsOf("tail", context.user).length - tails).toBe(1);
      expect(readForms(context).slice(reads)[0]).toBe(true);
      expect(seen.filter((message) => message.frame === undefined)).toEqual([]);
      await until("the retained marker read from the leader", () =>
        observedEach(seen, [40], "catchup")
      );
      expect(
        started.host
          .events()
          .slice(from)
          .some(
            (event) =>
              event.item === "gap" &&
              event.key === `stream ${sessionMailboxSubject(sid, ctx)} ${identity} stream_replaced`
          )
      ).toBe(true);
      expect(called(started.host, sid, from)).toEqual([]);
      expect(shown(started.host, sid)).toEqual([first.digest]);
      const beforeMarker = catchup.requestsOf("catchup", context.user).length;
      const marker = await storeMarker(context, true);
      expect(marker).toBe(5001);
      await until("the rebuilt marker republished", () => observedEach(seen, [marker]));
      const activated = await positionWhen(
        harness,
        context.user,
        "activated at the rebuilt registration marker without new mail",
        (p) =>
          p.mailbox_stream_id === identity &&
          p.activated === true &&
          p.mailbox_seq === marker &&
          p.read_seq === marker
      );
      expect(activated).toMatchObject({
        registration_seq: before.position.registration_seq,
        registration_stream: before.position.registration_stream,
        source_stream_id: before.position.source_stream_id,
        source_seq: before.position.source_seq,
        outcome: "accounted",
      });
      expect(catchup.requestsOf("catchup", context.user).length).toBeGreaterThan(beforeMarker);
      await until("the rebuilt marker read from the leader", () =>
        observedEach(seen, [marker], "catchup")
      );
      expect(called(started.host, sid, from)).toEqual([]);
      expect(shown(started.host, sid)).toEqual([first.digest]);
      expect((await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).state.last_seq).toBe(5001);
    } finally {
      watch.stop();
    }
  });

  test("(r1) a restart after activation, the marker since gone by its time limit and nothing else changed: the context takes a further copy of its own subject, stored once its start's tail answer and the read after it are done, from the live frame, and sends no merged read for it", async () => {
    const { started, marker } = await activatedPast(R1);
    await requestsAnswered(started.clock, periods);
    const before = await until("the activated position before restart", () =>
      readPosition(harness, R1.user)
    );
    await started.session.close();
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, marker);
    const watch = await watchPosition(harness, R1.user);
    try {
      const tails = catchup.requestsOf("tail", R1.user).length;
      const reads = catchup.requestsOf("catchup", R1.user).length;
      const again = await startAgain(R1, started);
      await until(
        "the start's tail check and read",
        () =>
          catchup.requestsOf("tail", R1.user).length > tails &&
          catchup.requestsOf("catchup", R1.user).length > reads
      );
      await requestsAnswered(again.clock, periods);
      await fence(harness, GONE_MARKER, again.controls);
      // An equal registration on restart keeps read_seq, activated and the local watermark.
      expect(
        watch.writes.filter((write) => write.read_seq === 0 || write.activated !== true)
      ).toEqual([]);
      expect(
        watch.writes.filter((write) => write.accounted_seq < before.position.accounted_seq)
      ).toEqual([]);
      await takenLive(R1, again, direct(GONE_MARKER, ALPHA, "A2"));
    } finally {
      watch.stop();
    }
  });

  test("(r2) first run: ENVOY_MAILBOXES was restored under a new identity while the session was stopped, keeping its marker below restored_through, and the rebuild stores an owed sibling copy and then its marker again above it: after the restart the host gets the sibling copy and the context activates at the marker stored again", async () => {
    const { started, a1, first } = await activatedPast(R2);
    await started.session.close();
    const { identity, b2, marker } = await restoredWhileStopped(R2, W2, a1);
    const from = started.host.events().length;
    const reads = catchup.requestsOf("catchup", R2.user).length;
    const watch = await watchPosition(harness, R2.user);
    try {
      const again = await startAgain(R2, started);
      await siblingThenLive(R2, again, from, first, b2);
      expect(catchup.requestsOf("catchup", R2.user)[reads]?.request).toMatchObject({
        mailbox_stream_id: identity,
        read_seq: 0,
      });
      expect(activatedBefore(watch.writes, identity, marker)).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  // The gate holds every catch-up read of the second session on its own connection, so no read
  // brings it the sibling copy, and the reads end with its connection.
  test("(r2) second run: the session restarts again after its first write under the new identity and before it reads the sibling copy: after the second restart the host gets the sibling copy and the context activates at the marker stored again", async () => {
    const { started, a1, first } = await activatedPast(R2A);
    await started.session.close();
    const { identity, b2 } = await restoredWhileStopped(R2A, W2A, a1);
    const from = started.host.events().length;
    const gate = connectionGate();
    gate.hold("catchup");
    const second = await startAgain(R2A, started, gate.connect);
    await positionWhen(
      harness,
      R2A.user,
      "the first write under the new identity",
      (p) => p.mailbox_stream_id === identity
    );
    expect(called(started.host, RESTORED_AGAIN, from)).toEqual([]);
    await second.session.close();
    const third = await startAgain(R2A, second);
    await siblingThenLive(R2A, third, from, first, b2);
  });

  test("(r3) before the restart the context registered again at a new pair and wrote its position for that pair, but read neither the owed sibling copy before the new marker nor that marker: after the restart the host gets the sibling copy and the context activates at the new marker", async () => {
    const { started, first } = await activatedPast(R3);
    const { sid, ctx } = R3.user;
    const pair = await catchup.rebind(sid, ctx, randomId128(), 7);
    await settled(
      "the follow",
      started.session.follow([`notifications.issue.${ALPHA}.${ALPHA}-2`])
    );
    await positionWhen(
      harness,
      R3.user,
      "the new pair, its merged view read",
      (p) =>
        p.registration_seq === pair.registration_seq &&
        p.registration_stream === pair.registration_stream &&
        p.read_seq >= first.seq
    );
    const beforeRestart = await readPosition(harness, R3.user);
    expect(beforeRestart?.position.activated).toBeUndefined();
    await started.session.close();
    const b2 = await storeCopy(cluster, harness, W3R.user, direct(sid, BRAVO, "B2"));
    await storeMarker(R3);
    const from = started.host.events().length;
    const again = await startAgain(R3, started);
    await siblingThenLive(R3, again, from, first, b2);
  });

  /** Stores in `context`'s mailbox the registration marker of another pair, (OTHER_NOTIFICATIONS,
   *  40), as fan-out does while a context of its session resolves to that pair. */
  function otherPairMarker(context: Scoped): Promise<number> {
    return storeFanoutMarker(harness, {
      kind: "registration",
      mailboxSubject: sessionMailboxSubject(context.user.sid, context.user.ctx),
      ...registrationMarkerSource(OTHER_NOTIFICATIONS, 40n),
    });
  }

  /**
   * A restore of ENVOY_NOTIFICATIONS while `context` is activated past A1: fan-out stores its
   * `stream_replaced` marker in the context's mailbox, a copy for `sibling` that the rebuild
   * decided again lands after that marker with no twin in the context's mailbox, where `moved`
   * the marker of another pair the context resolved to meanwhile follows, and at the rebuild's end
   * fan-out stores the marker of the pair in force again, just before `rebuild_complete`. The host
   * gets the rebuilt copy, and the context activates at its own marker read again.
   */
  async function rebuiltAfterTheGap(context: Scoped, sibling: Scoped, moved: boolean) {
    const { started } = await activatedPast(context);
    const { sid, ctx } = context.user;
    const watch = await watchPosition(harness, context.user);
    try {
      const from = started.host.events().length;
      await storeFanoutMarker(harness, {
        kind: "stream_replaced",
        mailboxSubject: sessionMailboxSubject(sid, ctx),
        gapStreamId: RESTORED_NOTIFICATIONS,
        gapFirstSeq: 1n,
      });
      const late = await storeCopy(cluster, harness, sibling.user, direct(sid, BRAVO, "L"));
      if (moved) await otherPairMarker(context);
      await storeMarker(context, true);
      await rebuildComplete(context);
      await until("L handled", () => called(started.host, sid, from).includes(late.digest));
      expect(watch.writes.find((write) => write.outcome === "registered")).toMatchObject({
        read_seq: 0,
      });
      await takenLive(context, started, direct(sid, ALPHA, "A3"));
    } finally {
      watch.stop();
    }
  }

  test("(rebuild) first run: a restore of ENVOY_NOTIFICATIONS leaves the pair as it was; a sibling copy decided again lands after fan-out's gap marker, and fan-out stores the pair's marker again at the rebuild's end before rebuild_complete: the context starts its view again, gets the copy and activates at that marker", async () => {
    await rebuiltAfterTheGap(PG1, WPG1, false);
  });

  test("(rebuild) second run: the pair moves and comes back over the restore, so another pair's marker follows the late sibling copy before fan-out stores the pair's marker again at the rebuild's end: the context starts its view again, gets the copy and activates at that marker", async () => {
    await rebuiltAfterTheGap(PG2, WPG2, true);
  });

  /** A returned pair case's context once it activated at M1, the first marker of its pair A. */
  interface ActivatedAtA {
    readonly started: Started;
    readonly m1: number;
    /** A, and the first watermark A's registration answer returned. */
    readonly a: RegistrationPair;
    readonly first: Watermark;
  }

  /**
   * `context` once it handled O1, a copy of its own subject, and S1, a copy of `sibling`'s, both
   * stored before M1, through its merged view, and activated at M1, its record durable with
   * `activated` there. A's first watermark is the one `first` gives for S1, where given.
   */
  async function activatedAtA(
    context: Scoped,
    sibling: Scoped,
    first?: (s1: StoredCopy) => Watermark
  ): Promise<ActivatedAtA> {
    const { sid, ctx } = context.user;
    const o1 = await storeCopy(cluster, harness, context.user, direct(sid, ALPHA, "O1"));
    const s1 = await storeCopy(cluster, harness, sibling.user, direct(sid, BRAVO, "S1"));
    if (first !== undefined) catchup.watermark(sid, ctx, first(s1));
    const started = await begin(context);
    const m1 = await storeMarker(context);
    await positionWhen(harness, context.user, "activated at M1", (p) => {
      return p.activated === true && p.mailbox_seq === m1;
    });
    expect(called(started.host, sid)).toEqual([o1.digest, s1.digest]);
    const [registration] = catchup.registered(sid, ctx);
    if (registration === undefined) throw new Error(`${sid} holds no registration`);
    const { registration_seq, registration_stream } = registration.commit;
    const { accounted_seq, accounted_at } = registration;
    return {
      started,
      m1,
      a: { registration_seq, registration_stream },
      first: { accounted_seq, ...(accounted_at === undefined ? {} : { accounted_at }) },
    };
  }

  /** `context`'s registration resolves to B, the pair of `otherPairMarker`, with `first` as its
   *  first watermark where given. */
  function toB(context: Scoped, first?: Watermark): Promise<RegistrationPair> {
    return catchup.rebind(context.user.sid, context.user.ctx, OTHER_NOTIFICATIONS, 40, first);
  }

  /** Resolves the fixture's pair to A and explicitly supplies its initial combined watermark. */
  function backToA(context: Scoped, n: ActivatedAtA): Promise<RegistrationPair> {
    const { sid, ctx } = context.user;
    return catchup.rebind(sid, ctx, REGISTRATION_STREAM_ID, n.a.registration_seq, n.first);
  }

  /** X, a copy of `sibling`'s that has no copy on `context`'s own subject. */
  function storeX(context: Scoped, sibling: Scoped): Promise<StoredCopy> {
    return storeCopy(cluster, harness, sibling.user, direct(context.user.sid, BRAVO, "X"));
  }

  /** The indices of the writes that lowered `mailbox_seq` under the identity of the write before. */
  function lowered(writes: readonly EnvoyNativePosition[]): number[] {
    return writes.flatMap((write, index) => {
      const before = writes[index - 1];
      return before !== undefined &&
        before.mailbox_stream_id === write.mailbox_stream_id &&
        write.mailbox_seq < before.mailbox_seq
        ? [index]
        : [];
    });
  }

  /** The agent is shown X once and no message twice, no write lowers mailbox_seq, and `context`
   *  takes a further copy of its own subject from the live frame, with no merged read. */
  async function shownOnceThenLive(
    context: Scoped,
    started: Started,
    watch: PositionWatch,
    x: StoredCopy
  ): Promise<void> {
    const { sid } = context.user;
    await takenLive(context, started, direct(sid, ALPHA, "Y"));
    const seen = shown(started.host, sid);
    expect(seen.filter((digest) => digest === x.digest)).toHaveLength(1);
    expect(new Set(seen).size).toBe(seen.length);
    expect(lowered(watch.writes)).toEqual([]);
  }

  /** The index of the write that left `activated` out right after one that held it, before the
   *  write at `activation`: the view's start again. */
  function restartBefore(writes: readonly EnvoyNativePosition[], activation: number): number {
    return writes.findIndex((write, index) => {
      const before = writes[index - 1];
      return index < activation && before?.activated === true && write.activated === undefined;
    });
  }

  /**
   * The context's `nth` tail check from `from` on, which the stand-in deferred, arrives while the
   * record still holds `activated`, so no write of the view's start again went before it; then it
   * is answered.
   */
  async function answerCheck(context: Scoped, from: number, nth = 1): Promise<void> {
    await until(`tail check ${nth}`, () => {
      return catchup.requestsOf("tail", context.user).length >= from + nth;
    });
    const held = await readPosition(harness, context.user);
    expect(held?.position.activated).toBe(true);
    expect(catchup.release("tail")).toBe(1);
  }

  /** Stores `store`'s marker with the context's next tail check deferred, and answers that check
   *  once it arrived while the record still holds `activated` (`answerCheck`). */
  async function checkedAt(context: Scoped, store: () => Promise<number>): Promise<number> {
    const from = catchup.requestsOf("tail", context.user).length;
    catchup.defer("tail");
    const marker = await store();
    await answerCheck(context, from);
    return marker;
  }

  /** Where a returned pair case's context starts its view again, and `marker`, which it then
   *  activates at. */
  interface ViewAgain {
    readonly context: Scoped;
    readonly started: Started;
    readonly watch: PositionWatch;
    readonly x: StoredCopy;
    /** The pair and first watermark of the answer the view's start again follows. */
    readonly pair: RegistrationPair;
    readonly first: Watermark;
    readonly marker: number;
  }

  /**
   * The context's write that starts its view again names `pair` with `first`, `read_seq` 0, no
   * `activated` and the `mailbox_seq` of the record before it; it activates at `marker`, and the
   * outcomes of `shownOnceThenLive` hold.
   */
  async function startsAgainAt(view: ViewAgain): Promise<void> {
    const { writes } = view.watch;
    const activation = await until("the activation at the marker", () =>
      writes.find((write) => write.activated === true && write.mailbox_seq === view.marker)
    );
    const restart = restartBefore(writes, writes.indexOf(activation));
    expect(restart).toBeGreaterThan(0);
    expect(writes[restart]).toMatchObject({
      ...view.pair,
      read_seq: 0,
      accounted_seq: view.first.accounted_seq,
      accounted_at: view.first.accounted_at,
      mailbox_seq: writes[restart - 1]?.mailbox_seq,
    });
    expect(writes[restart]).not.toHaveProperty("activated");
    await shownOnceThenLive(view.context, view.started, view.watch, view.x);
  }

  test("(q1) N runs all the time: the pair moves to B, X is stored and then B's marker, whose tail check is answered once the registration is back at A, and then a second marker of A: N sends a tail check at it and writes A with A's first watermark, read_seq 0, no activated and the mailbox_seq it held before it handles it, the agent is shown X once, and N activates there", async () => {
    const n = await activatedAtA(Q1, WQ1);
    const watch = await watchPosition(harness, Q1.user);
    try {
      await toB(Q1);
      const x = await storeX(Q1, WQ1);
      catchup.defer("tail");
      const checks = catchup.requestsOf("tail", Q1.user).length;
      const other = await otherPairMarker(Q1);
      await until("B's marker's tail check", () => {
        return catchup.requestsOf("tail", Q1.user).length > checks;
      });
      await backToA(Q1, n);
      expect(catchup.release("tail")).toBe(1);
      await positionWhen(harness, Q1.user, "B's marker passed", (p) => p.mailbox_seq === other);
      const marker = await checkedAt(Q1, () => storeMarker(Q1, true));
      const [pair, first] = [n.a, n.first];
      await startsAgainAt({ context: Q1, started: n.started, watch, x, pair, first, marker });
    } finally {
      watch.stop();
    }
  });

  test("(q2) as q1 with no marker of B and no heartbeat tail check between X and the second marker of A: N sends a tail check at that marker and writes A before it handles it, the agent is shown X once, and N activates there", async () => {
    const n = await activatedAtA(Q2, WQ2);
    const watch = await watchPosition(harness, Q2.user);
    try {
      await toB(Q2);
      const x = await storeX(Q2, WQ2);
      await backToA(Q2, n);
      const marker = await checkedAt(Q2, () => storeMarker(Q2, true));
      const [pair, first] = [n.a, n.first];
      await startsAgainAt({ context: Q2, started: n.started, watch, x, pair, first, marker });
    } finally {
      watch.stop();
    }
  });

  test("(q2, B answers) a second marker of A comes while the registration has moved to B, and the tail check at it answers B: N writes B with B's first watermark, read_seq 0, no activated and the mailbox_seq it held before it handles that marker, the agent is shown X once, and N activates at B's marker once fan-out stores it", async () => {
    const n = await activatedAtA(Q2B, WQ2B);
    const watch = await watchPosition(harness, Q2B.user);
    try {
      const first: Watermark = {
        accounted_seq: n.first.accounted_seq,
        accounted_at: formatNatsTimeStamp(BigInt(Date.now()) * 1_000_000n),
      };
      const pair = await toB(Q2B, first);
      const x = await storeX(Q2B, WQ2B);
      await checkedAt(Q2B, () =>
        storeFanoutMarker(harness, {
          kind: "registration",
          mailboxSubject: sessionMailboxSubject(Q2B.user.sid, Q2B.user.ctx),
          ...registrationMarkerSource(REGISTRATION_STREAM_ID, BigInt(n.a.registration_seq)),
          nonce: randomId128(),
        })
      );
      const marker = await storeMarker(Q2B);
      await startsAgainAt({ context: Q2B, started: n.started, watch, x, pair, first, marker });
    } finally {
      watch.stop();
    }
  });

  // The view's first read brings O1 alone again, which N's host answers already-applied, and its
  // answer waits, so the session stops past O1 and before X.
  test("(q3) as q2, and the session restarts after N's registered write at the second marker of A, once N has passed its own old copy again and before it reads X: the stored record names A with read_seq below X, no activated and the mailbox_seq of M1, and after the restart the agent is shown X once and N activates at that marker", async () => {
    const n = await activatedAtA(Q3, WQ3);
    const watch = await watchPosition(harness, Q3.user);
    try {
      await toB(Q3);
      const x = await storeX(Q3, WQ3);
      await backToA(Q3, n);
      catchup.boundNextRead(1);
      catchup.hold("catchup");
      const marker = await checkedAt(Q3, () => storeMarker(Q3, true));
      const restart = await until("the view's start again", () =>
        watch.writes.find((write) => write.outcome === "registered" && write.read_seq === 0)
      );
      await until("O1 passed again", () =>
        watch.writes
          .slice(watch.writes.indexOf(restart))
          .some((write) => write.outcome === "accounted" && write.read_seq > 0)
      );
      await n.started.session.close();
      expect(catchup.release("catchup")).toBe(1);
      const stored = (await readPosition(harness, Q3.user))?.position;
      expect(stored).toMatchObject({
        ...n.a,
        mailbox_seq: n.m1,
        accounted_seq: n.first.accounted_seq,
      });
      expect(stored?.read_seq).toBeLessThan(x.seq);
      expect(stored).not.toHaveProperty("activated");
      const again = await startAgain(Q3, n.started);
      const [pair, first] = [n.a, n.first];
      await startsAgainAt({ context: Q3, started: again, watch, x, pair, first, marker });
    } finally {
      watch.stop();
    }
  });

  test("(q4) as q1, but the session stops once N has passed B's marker, its start's tail answer names a third pair C, of which no marker is ever stored, and the registration then comes back to A before the second marker of A is stored: the first write after the start that changes the record names C with C's first watermark, read_seq 0, no activated and the mailbox_seq it held, the agent is shown X once, and N activates at that marker", async () => {
    const n = await activatedAtA(Q4, WQ4);
    const { sid, ctx } = Q4.user;
    const watch = await watchPosition(harness, Q4.user);
    try {
      await toB(Q4);
      const x = await storeX(Q4, WQ4);
      catchup.defer("tail");
      let checks = catchup.requestsOf("tail", Q4.user).length;
      const other = await otherPairMarker(Q4);
      await until("B's marker's tail check", () => {
        return catchup.requestsOf("tail", Q4.user).length > checks;
      });
      await backToA(Q4, n);
      expect(catchup.release("tail")).toBe(1);
      await positionWhen(harness, Q4.user, "B's marker passed", (p) => {
        return p.mailbox_seq === other;
      });
      await requestsAnswered(n.started.clock, periods);
      await n.started.session.close();
      const stopped = await until("the stopped position observed", async () => {
        const held = await readPosition(harness, Q4.user);
        return held !== undefined && Bun.deepEquals(watch.writes.at(-1), held.position)
          ? held.position
          : undefined;
      });
      expect(stopped.mailbox_seq).toBe(other);
      const kept = watch.writes.length;
      catchup.defer("tail");
      checks = catchup.requestsOf("tail", Q4.user).length;
      const again = await startAgain(Q4, n.started);
      await until("the start's tail check", () => {
        return catchup.requestsOf("tail", Q4.user).length > checks;
      });
      const cFirst: Watermark = {
        accounted_seq: n.first.accounted_seq,
        accounted_at: formatNatsTimeStamp(BigInt(Date.now()) * 1_000_000n),
      };
      const c = await catchup.rebind(sid, ctx, THIRD_NOTIFICATIONS, 50, cFirst);
      expect(catchup.release("tail")).toBe(1);
      const changed = await until("the first write after the start that changes the record", () =>
        watch.writes.slice(kept).find((write) => !Bun.deepEquals(write, stopped))
      );
      expect(changed).toMatchObject({
        ...c,
        read_seq: 0,
        ...cFirst,
        mailbox_seq: stopped.mailbox_seq,
      });
      expect(changed).not.toHaveProperty("activated");
      await backToA(Q4, n);
      const marker = await storeMarker(Q4, true);
      await until("the activation at the second marker of A", () =>
        watch.writes.find((write) => write.activated === true && write.mailbox_seq === marker)
      );
      await shownOnceThenLive(Q4, again, watch, x);
    } finally {
      watch.stop();
    }
  });

  test("(q5) a marker of an earlier pair is stored after N's activation, its tail check answers A, and no second marker of A follows: no write starts read_seq again at 0 or drops activated, and N takes its next copy from the live frame", async () => {
    const n = await activatedAtA(Q5, WQ5);
    const watch = await watchPosition(harness, Q5.user);
    try {
      const earlier = await otherPairMarker(Q5);
      await positionWhen(harness, Q5.user, "the earlier pair's marker passed", (p) => {
        return p.mailbox_seq === earlier;
      });
      await takenLive(Q5, n.started, direct(Q5.user.sid, ALPHA, "Y"));
      const restarted = watch.writes.filter((write) => {
        return write.read_seq === 0 || write.activated !== true;
      });
      expect(restarted).toEqual([]);
      const seen = shown(n.started.host, Q5.user.sid);
      expect(new Set(seen).size).toBe(seen.length);
      expect(lowered(watch.writes)).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  test("(q6) a second marker of A is stored with nothing else changed, and later a third: N reads its view from 0 once for each of the two markers, activates at each, and takes its next copy from the live frame", async () => {
    const n = await activatedAtA(Q6, WQ6);
    const watch = await watchPosition(harness, Q6.user);
    try {
      const reads = catchup.requestsOf("catchup", Q6.user).length;
      for (const which of ["second", "third"]) {
        const marker = await storeMarker(Q6, true);
        await positionWhen(harness, Q6.user, `activated at the ${which} marker of A`, (p) => {
          return p.activated === true && p.mailbox_seq === marker;
        });
      }
      const fromZero = catchup
        .requestsOf("catchup", Q6.user)
        .slice(reads)
        .filter((record) => {
          return (
            record.request !== undefined &&
            "read_seq" in record.request &&
            record.request.read_seq === 0
          );
        });
      expect(fromZero).toHaveLength(2);
      await takenLive(Q6, n.started, direct(Q6.user.sid, ALPHA, "Y"));
      const seen = shown(n.started.host, Q6.user.sid);
      expect(new Set(seen).size).toBe(seen.length);
      expect(lowered(watch.writes)).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  test("(q6, current first watermark) repeated markers of A while activated take each tail answer's current first watermark without keeping activated or lowering mailbox_seq", async () => {
    const n = await activatedAtA(Q6C, WQ6C);
    const watch = await watchPosition(harness, Q6C.user);
    try {
      const reads = catchup.requestsOf("catchup", Q6C.user).length;
      for (const [index, which] of ["second", "third"].entries()) {
        await requestsAnswered(n.started.clock, periods);
        const before = await until("the position before the repeated marker", () =>
          readPosition(harness, Q6C.user)
        );
        const first: Watermark = {
          accounted_seq: Math.max(0, n.first.accounted_seq - index - 1),
          accounted_at: formatNatsTimeStamp(
            BigInt(Date.now() - (index + 1) * HOUR_MS) * 1_000_000n
          ),
        };
        await catchup.rebind(
          Q6C.user.sid,
          Q6C.user.ctx,
          REGISTRATION_STREAM_ID,
          n.a.registration_seq,
          first
        );
        const written = watch.writes.length;
        const marker = await checkedAt(Q6C, () => storeMarker(Q6C, true));
        const reset = await until("the current answer's first watermark installed", () =>
          watch.writes.slice(written).find((write) => write.outcome === "registered")
        );
        expect(reset).toMatchObject({
          ...n.a,
          ...first,
          read_seq: 0,
          mailbox_seq: before.position.mailbox_seq,
        });
        expect(reset).not.toHaveProperty("activated");
        await positionWhen(harness, Q6C.user, `activated at the ${which} marker of A`, (p) => {
          return p.activated === true && p.mailbox_seq === marker;
        });
      }
      const fromZero = catchup
        .requestsOf("catchup", Q6C.user)
        .slice(reads)
        .filter((record) => {
          return (
            record.request !== undefined &&
            "read_seq" in record.request &&
            record.request.read_seq === 0
          );
        });
      expect(fromZero).toHaveLength(2);
      await takenLive(Q6C, n.started, direct(Q6C.user.sid, ALPHA, "Y"));
      const seen = shown(n.started.host, Q6C.user.sid);
      expect(new Set(seen).size).toBe(seen.length);
      expect(lowered(watch.writes)).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  test("(q7) as q2, but X has left the mailbox by its time limit before N reads the second marker of A, and N's accounted_seq stands above X: the write at that marker takes A's first watermark, below X, and the host gets a retention gap that covers X", async () => {
    const old = formatNatsTimeStamp(BigInt(Date.now() - 2 * HOUR_MS) * 1_000_000n);
    const n = await activatedAtA(Q7, WQ7, (s1) => ({ accounted_seq: s1.seq, accounted_at: old }));
    const { sid, ctx } = Q7.user;
    const watch = await watchPosition(harness, Q7.user);
    try {
      await requestsAnswered(n.started.clock, periods);
      await toB(Q7);
      const x = await storeX(Q7, WQ7);
      await backToA(Q7, n);
      const afterX = await storeCopy(cluster, harness, Q7.user, direct(sid, ALPHA, "after X"));
      await positionWhen(harness, Q7.user, "the own copy after X durable", (p) => {
        return p.mailbox_seq === afterX.seq;
      });
      for (
        let elapsed = 0;
        elapsed < periods.watermarkMinIntervalMs;
        elapsed += periods.heartbeatMs
      ) {
        await requestsAnswered(n.started.clock, periods);
        n.started.clock.advance(periods.heartbeatMs);
      }
      await positionWhen(harness, Q7.user, "N's own watermark above X", (p) => {
        return p.accounted_seq > x.seq;
      });
      await requestsAnswered(n.started.clock, periods);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, x.seq);
      catchup.retentionAge(sid, ctx, HOUR_MS);
      const from = n.started.host.events().length;
      const marker = await checkedAt(Q7, () => storeMarker(Q7, true));
      const { writes } = watch;
      const activation = await until("the activation at the second marker of A", () =>
        writes.find((write) => write.activated === true && write.mailbox_seq === marker)
      );
      const restart = restartBefore(writes, writes.indexOf(activation));
      expect(writes[restart]).toMatchObject({ ...n.a, read_seq: 0, ...n.first });
      expect(n.first.accounted_seq).toBeLessThan(x.seq);
      const subject = sessionMailboxSubject(sid, ctx);
      const gaps = n.started.host
        .events()
        .slice(from)
        .filter((event) => event.item === "gap" && event.key.startsWith(`session ${subject} `))
        .map((event) => event.key.split(" "));
      expect(gaps.some((key) => key[3] === "retention" && Number(key[4]) > x.seq)).toBe(true);
      await takenLive(Q7, n.started, direct(sid, ALPHA, "Y"));
      const seen = shown(n.started.host, sid);
      expect(new Set(seen).size).toBe(seen.length);
      expect(lowered(writes)).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  test("(q8) as q2, but X and the second marker of A are stored while the session is stopped, and its start's tail answer names A: N reads that marker in its own mailbox's read, sends a tail check and writes A before it handles it, the agent is shown X once, and N activates there", async () => {
    const n = await activatedAtA(Q8, WQ8);
    const watch = await watchPosition(harness, Q8.user);
    try {
      await n.started.session.close();
      await toB(Q8);
      const x = await storeX(Q8, WQ8);
      await backToA(Q8, n);
      const marker = await storeMarker(Q8, true);
      const from = catchup.requestsOf("tail", Q8.user).length;
      catchup.defer("tail", 2);
      const again = await startAgain(Q8, n.started);
      await answerCheck(Q8, from, 1);
      await answerCheck(Q8, from, 2);
      const [pair, first] = [n.a, n.first];
      await startsAgainAt({ context: Q8, started: again, watch, x, pair, first, marker });
    } finally {
      watch.stop();
    }
  });

  test("(q8, X expired) as q8, but X has left the mailbox by its time limit before the restart and A's first watermark is older than the stand-in's retention age: no write between the view's start again and the activation raises the watermark, and the host gets a retention gap that covers X", async () => {
    const old = formatNatsTimeStamp(BigInt(Date.now() - 2 * HOUR_MS) * 1_000_000n);
    const n = await activatedAtA(Q8X, WQ8X, (s1) => ({ accounted_seq: s1.seq, accounted_at: old }));
    const { sid, ctx } = Q8X.user;
    const watch = await watchPosition(harness, Q8X.user);
    try {
      await n.started.session.close();
      await toB(Q8X);
      const x = await storeX(Q8X, WQ8X);
      await backToA(Q8X, n);
      const marker = await storeMarker(Q8X, true);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, x.seq);
      catchup.retentionAge(sid, ctx, HOUR_MS);
      const from = n.started.host.events().length;
      const again = await startAgain(Q8X, n.started);
      const { writes } = watch;
      const activation = await until("the activation at the second marker of A", () =>
        writes.find((write) => write.activated === true && write.mailbox_seq === marker)
      );
      const restart = restartBefore(writes, writes.indexOf(activation));
      expect(writes[restart]).toMatchObject({ ...n.a, read_seq: 0, ...n.first });
      const between = writes.slice(restart, writes.indexOf(activation));
      expect(between.map((write) => write.accounted_seq)).toEqual(
        between.map(() => n.first.accounted_seq)
      );
      const subject = sessionMailboxSubject(sid, ctx);
      const gaps = n.started.host
        .events()
        .slice(from)
        .filter((event) => event.item === "gap" && event.key.startsWith(`session ${subject} `))
        .map((event) => event.key.split(" "));
      expect(gaps.some((key) => key[3] === "retention" && Number(key[4]) > x.seq)).toBe(true);
      await takenLive(Q8X, again, direct(sid, ALPHA, "Y"));
      const seen = shown(n.started.host, sid);
      expect(new Set(seen).size).toBe(seen.length);
      expect(lowered(writes)).toEqual([]);
    } finally {
      watch.stop();
    }
  });

  // An own copy after X moves N's read_seq past X, so a write for B that kept read_seq would read
  // B's view from past X.
  test("(q9) the pair moves to B and stays there, X is stored and then B's marker, whose tail check is answered B: N writes B with B's first watermark, read_seq 0, no activated and the mailbox_seq it held before it handles that marker, the agent is shown X once, and N activates at B's marker", async () => {
    const n = await activatedAtA(Q9, WQ9);
    const { sid } = Q9.user;
    const watch = await watchPosition(harness, Q9.user);
    try {
      const first: Watermark = {
        accounted_seq: n.first.accounted_seq,
        accounted_at: formatNatsTimeStamp(BigInt(Date.now()) * 1_000_000n),
      };
      const pair = await toB(Q9, first);
      const x = await storeX(Q9, WQ9);
      const z = await storeCopy(cluster, harness, Q9.user, direct(sid, ALPHA, "Z"));
      await positionWhen(harness, Q9.user, "Z handled live", (p) => p.read_seq === z.seq);
      const marker = await checkedAt(Q9, () => otherPairMarker(Q9));
      await startsAgainAt({ context: Q9, started: n.started, watch, x, pair, first, marker });
    } finally {
      watch.stop();
    }
  });

  // Last, since the restore's boundary stands for every later row under the identity it made.
  test("(q10) as q2, but ENVOY_MAILBOXES was restored before N was activated, each tail answer names restored_through under N's mailbox_stream_id, and both markers of A stand above it: N writes A before it handles the second marker of A, the agent is shown X once, and N activates there", async () => {
    await restore(2);
    const n = await activatedAtA(Q10, WQ10);
    expect(n.m1).toBeGreaterThan(2);
    const watch = await watchPosition(harness, Q10.user);
    try {
      await toB(Q10);
      const x = await storeX(Q10, WQ10);
      await backToA(Q10, n);
      const marker = await checkedAt(Q10, () => storeMarker(Q10, true));
      const [pair, first] = [n.a, n.first];
      await startsAgainAt({ context: Q10, started: n.started, watch, x, pair, first, marker });
    } finally {
      watch.stop();
    }
  });

  test("(q6, e2) under a restored mailbox stream, an own copy stands before the second marker of A and a third follows, and the library restarts each time its view has read its old own copy: each round reads from 0 once, keeps its mailbox_seq floor and activates at the newest marker", async () => {
    await restore(2);
    const n = await activatedAtA(QE2, WQE2);
    expect(n.m1).toBeGreaterThan(2);
    const { sid } = QE2.user;
    const watch = await watchPosition(harness, QE2.user);
    try {
      const own = await storeCopy(cluster, harness, QE2.user, direct(sid, ALPHA, "own-before-m2"));
      await positionWhen(
        harness,
        QE2.user,
        "the own copy durable",
        (p) => p.mailbox_seq === own.seq
      );
      let current = n.started;
      let floor = own.seq;
      for (const which of ["second", "third"]) {
        const written = watch.writes.length;
        catchup.boundNextRead(1);
        catchup.hold("catchup");
        const marker = await checkedAt(QE2, () => storeMarker(QE2, true));
        const restart = await until(`the ${which} marker's view start`, () =>
          watch.writes.slice(written).find((w) => w.outcome === "registered" && w.read_seq === 0)
        );
        await until(`old own copy passed in the ${which} round`, () =>
          watch.writes
            .slice(watch.writes.indexOf(restart))
            .some((w) => w.outcome === "accounted" && w.read_seq > 0 && w.read_seq < marker)
        );
        await current.session.close();
        expect(catchup.release("catchup")).toBe(1);
        const stored = (await readPosition(harness, QE2.user))?.position;
        expect(stored).toMatchObject({ ...n.a, mailbox_seq: floor });
        expect(stored?.read_seq).toBeGreaterThan(0);
        expect(stored?.read_seq).toBeLessThan(marker);
        expect(stored).not.toHaveProperty("activated");
        current = await startAgain(QE2, current);
        await positionWhen(
          harness,
          QE2.user,
          `activated at the ${which} marker`,
          (p) => p.activated === true && p.mailbox_seq === marker
        );
        floor = marker;
      }
      await takenLive(QE2, current, direct(sid, ALPHA, "Y"));
      const seen = shown(current.host, sid);
      expect(new Set(seen).size).toBe(seen.length);
      expect(lowered(watch.writes)).toEqual([]);
    } finally {
      watch.stop();
    }
  });
});
