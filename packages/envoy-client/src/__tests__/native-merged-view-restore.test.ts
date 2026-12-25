import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  ENVOY_MAILBOXES_STREAM,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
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
  START_MS,
  type StoredCopy,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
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
const OTHER_PAIR = "sess-activated-other-pair";
const P = scoped(OTHER_PAIR, ALPHA, BRAVO);
const WP = scoped(OTHER_PAIR, BRAVO);
const COPY_FIRST = "sess-activated-copy-first";
const PB = scoped(COPY_FIRST, ALPHA, BRAVO);
const WPB = scoped(COPY_FIRST, BRAVO);
const NO_OTHER = "sess-activated-no-other-marker";
const PW = scoped(NO_OTHER, ALPHA, BRAVO);
const WPW = scoped(NO_OTHER, BRAVO);
const OLDER_THEN_OWN = "sess-activated-older-then-own";
const PO = scoped(OLDER_THEN_OWN, ALPHA);
const OLDER_ONLY = "sess-activated-older-only";
const PS = scoped(OLDER_ONLY, ALPHA);
const MOVES = "sess-model-pair-moves";
const PM = scoped(MOVES, ALPHA, BRAVO);
const WPM = scoped(MOVES, BRAVO);
const RESTORED_MOVES = "sess-model-restored-pair-back";
const PR = scoped(RESTORED_MOVES, ALPHA, BRAVO);
const WPR = scoped(RESTORED_MOVES, BRAVO);
const REBUILD_KEPT = "sess-rebuild-pair-kept";
const PG1 = scoped(REBUILD_KEPT, ALPHA, BRAVO);
const WPG1 = scoped(REBUILD_KEPT, BRAVO);
const REBUILD_BACK = "sess-rebuild-pair-back";
const PG2 = scoped(REBUILD_BACK, ALPHA, BRAVO);
const WPG2 = scoped(REBUILD_BACK, BRAVO);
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
      R1,
      R2,
      W2,
      R2A,
      W2A,
      R3,
      W3R,
      P,
      WP,
      PB,
      WPB,
      PW,
      WPW,
      PO,
      PS,
      PM,
      WPM,
      PR,
      WPR,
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
    await storeMarker(context, true);
    return { identity, b2 };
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
    await restore(1);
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
      catchup.release("tail");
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
      catchup.release("tail");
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
    const watch = await watchPosition(harness, N5Z.user);
    try {
      catchup.hold("tail");
      const identity = await restore(0);
      const from = n.host.events().length;
      const b1 = await storeCopy(cluster, harness, W5Z.user, direct(ZERO, BRAVO, "B1"));
      const marker = await storeMarker(N5Z);
      const a2 = await storeCopy(cluster, harness, N5Z.user, direct(ZERO, ALPHA, "A2"));
      const rebuilt = await rebuildComplete(N5Z);
      expect([b1.seq < marker, marker < a2.seq, a2.seq < rebuilt]).toEqual([true, true, true]);
      await decideLive(N5Z, n, seen, [marker, a2.seq, rebuilt]);
      await until("A2 handled", () => called(n.host, ZERO, from).includes(a2.digest));
      expect(called(n.host, ZERO, from)).toEqual([b1.digest, a2.digest]);
      await until("A2's position written", () =>
        watch.writes.some(
          (write) => write.mailbox_stream_id === identity && write.read_seq >= a2.seq
        )
      );
      const atMarker = watch.writes.find(
        (write) => write.mailbox_stream_id === identity && write.read_seq === marker
      );
      expect(atMarker).toMatchObject({ mailbox_seq: marker, outcome: "accounted" });
      const a3 = await takenLive(N5Z, n, direct(ZERO, ALPHA, "A3"));
      expect(a3.previous).toBe(rebuilt);
      expect(called(n.host, ZERO, from)).toEqual([b1.digest, a2.digest, a3.digest]);
    } finally {
      watch.stop();
    }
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
      catchup.release("tail");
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
      catchup.release("tail");
      await forcedRestartHolds(N6, before, again, { identity, from, watch }, [b1]);
    } finally {
      watch.stop();
    }
  });

  test("(r1) a restart after activation, the marker since gone by its time limit and nothing else changed: the context takes a further copy of its own subject, stored once its start's tail answer and the read after it are done, from the live frame, and sends no merged read for it", async () => {
    const { started, marker } = await activatedPast(R1);
    await started.session.close();
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, marker);
    const tails = catchup.requestsOf("tail", R1.user).length;
    const reads = catchup.requestsOf("catchup", R1.user).length;
    const again = await startAgain(R1, started);
    await until(
      "the start's tail check and read",
      () =>
        catchup.requestsOf("tail", R1.user).length > tails &&
        catchup.requestsOf("catchup", R1.user).length > reads
    );
    await fence(harness, GONE_MARKER, again.controls);
    await takenLive(R1, again, direct(GONE_MARKER, ALPHA, "A2"));
  });

  test("(r2) first run: ENVOY_MAILBOXES was restored under a new identity while the session was stopped, keeping its marker below restored_through, and the rebuild stores an owed sibling copy and then its marker again above it: after the restart the host gets the sibling copy and the context activates at the marker stored again", async () => {
    const { started, a1, first } = await activatedPast(R2);
    await started.session.close();
    const { b2 } = await restoredWhileStopped(R2, W2, a1);
    const from = started.host.events().length;
    const again = await startAgain(R2, started);
    await siblingThenLive(R2, again, from, first, b2);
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
   * Case (i) for `context`, activated at its own pair and past A1: the pair moves away and back.
   * The copy B2 of `sibling`, which `context`'s view owes, is stored after a marker of another
   * pair, before it, or with no such marker (`order`), whose tail check answers the own pair; then
   * the marker of `context`'s own pair comes again. The host gets B2, `context` writes the
   * start of its view again, `registered` with its own pair, `read_seq` 0 and `mailbox_seq` kept,
   * reads its merged view, and activates at the own marker.
   */
  async function pairMovesBack(
    context: Scoped,
    sibling: Scoped,
    order: "after" | "before" | "without"
  ) {
    const { started, first } = await activatedPast(context);
    const { sid } = context.user;
    const own = (await readPosition(harness, context.user))?.position;
    const watch = await watchPosition(harness, context.user);
    try {
      const reads = catchup.requestsOf("catchup", context.user).length;
      const from = started.host.events().length;
      const storeB2 = () =>
        storeCopy(cluster, harness, sibling.user, {
          ...direct(sid, BRAVO, "B2"),
          sourceStreamId: OTHER_NOTIFICATIONS,
          sourceSeq: 37n,
        });
      let kept = first.seq;
      let b2: StoredCopy;
      if (order === "before") {
        b2 = await storeB2();
        kept = await otherPairMarker(context);
      } else if (order === "after") {
        kept = await otherPairMarker(context);
        b2 = await storeB2();
      } else {
        b2 = await storeB2();
      }
      await storeMarker(context, true);
      await until("B2 handled", () => called(started.host, sid, from).includes(b2.digest));
      expect(readForms(context).slice(reads)).toContain(true);
      expect(watch.writes.find((write) => write.outcome === "registered")).toMatchObject({
        registration_seq: own?.registration_seq,
        registration_stream: own?.registration_stream,
        read_seq: 0,
        mailbox_seq: kept,
      });
      await takenLive(context, started, direct(sid, ALPHA, "A3"));
    } finally {
      watch.stop();
    }
  }

  test("(pair i) first run: an activated context meets a registration marker of another pair above its read_seq, then an owed sibling copy and the marker of its own pair again, and the tail check answers its own pair: the context starts its view again before it handles its own marker, gets the sibling copy and activates at that marker", async () => {
    await pairMovesBack(P, WP, "after");
  });

  test("(pair i) second run: the owed sibling copy is stored before the marker of another pair: the context starts its view again at its own marker, gets the sibling copy and activates there", async () => {
    await pairMovesBack(PB, WPB, "before");
  });

  test("(pair i) third run: an owed sibling copy and then the marker of the context's own pair again, with no marker of another pair: the context starts its view again, gets the sibling copy and activates at its own marker", async () => {
    await pairMovesBack(PW, WPW, "without");
  });

  test("(pair ii) an activated context meets an older pair's marker, whose tail check answers its own pair, and then its own pair's marker again: it starts its view again and activates at its own marker", async () => {
    const { started } = await activatedPast(PO);
    const watch = await watchPosition(harness, PO.user);
    try {
      await otherPairMarker(PO);
      const again = await storeMarker(PO, true);
      await positionWhen(harness, PO.user, "the own marker passed", (p) => p.mailbox_seq >= again);
      expect(watch.writes.find((write) => write.outcome === "registered")).toMatchObject({
        read_seq: 0,
      });
      await takenLive(PO, started, direct(OLDER_THEN_OWN, ALPHA, "A2"));
    } finally {
      watch.stop();
    }
  });

  test("(pair iii) an activated context meets an older pair's marker, whose tail check answers its own pair, and no marker of its own pair comes again: it stays live and takes its next copy from the live frame", async () => {
    const { started } = await activatedPast(PS);
    const watch = await watchPosition(harness, PS.user);
    try {
      const older = await otherPairMarker(PS);
      await positionWhen(
        harness,
        PS.user,
        "the older marker passed",
        (p) => p.mailbox_seq >= older
      );
      expect(watch.writes.map((write) => write.outcome)).not.toContain("registered");
      await takenLive(PS, started, direct(OLDER_ONLY, ALPHA, "A2"));
    } finally {
      watch.stop();
    }
  });

  test("(model) the pair moves: an activated context meets an owed sibling copy and then the marker of the new pair it resolves to, and the tail check answers that pair: it writes the new pair with read_seq 0, reads its merged view, gets the sibling copy and activates at the new pair's marker", async () => {
    const { started } = await activatedPast(PM);
    const { sid, ctx } = PM.user;
    const watch = await watchPosition(harness, PM.user);
    try {
      const from = started.host.events().length;
      const pair = await catchup.rebind(sid, ctx, OTHER_NOTIFICATIONS, 40);
      const x = await storeCopy(cluster, harness, WPM.user, direct(sid, BRAVO, "X"));
      await storeMarker(PM);
      await until("X handled", () => called(started.host, sid, from).includes(x.digest));
      expect(watch.writes.find((write) => write.outcome === "registered")).toMatchObject({
        ...pair,
        read_seq: 0,
      });
      await takenLive(PM, started, direct(sid, ALPHA, "Y"));
    } finally {
      watch.stop();
    }
  });

  // The bound of the view's start again is the mailbox_seq the context keeps: above the marker
  // that the restore kept and the one fan-out's rebuild stored again, at which it activated.
  test("(model) after a mailbox restore whose rebuild stored the context's marker again, at which it activated, the pair moves and comes back: the context starts its view again above that marker, gets the owed sibling copy and activates at its own marker read again", async () => {
    const { started, a1, first } = await activatedPast(PR);
    await started.session.close();
    const { b2 } = await restoredWhileStopped(PR, WPR, a1);
    const from = started.host.events().length;
    const again = await startAgain(PR, started);
    await siblingThenLive(PR, again, from, first, b2);
    const watch = await watchPosition(harness, PR.user);
    try {
      const kept = (await readPosition(harness, PR.user))?.position.mailbox_seq;
      const later = again.host.events().length;
      await otherPairMarker(PR);
      const x = await storeCopy(cluster, harness, WPR.user, direct(RESTORED_MOVES, BRAVO, "X"));
      await storeMarker(PR, true);
      await until("X handled", () => called(again.host, RESTORED_MOVES, later).includes(x.digest));
      const viewAgain = watch.writes.find((write) => write.outcome === "registered");
      expect(viewAgain).toMatchObject({ read_seq: 0 });
      expect(viewAgain?.mailbox_seq).toBeGreaterThanOrEqual(kept ?? Number.POSITIVE_INFINITY);
      await takenLive(PR, again, direct(RESTORED_MOVES, ALPHA, "A4"));
    } finally {
      watch.stop();
    }
  });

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
});
