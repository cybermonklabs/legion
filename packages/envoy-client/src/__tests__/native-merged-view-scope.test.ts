import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { agentSubject, legacyAgentSubject } from "@legion/contracts";
import {
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  decodeEnvoyContextRefusal,
  ENVOY_MAILBOXES_STREAM,
  formatNatsTimeStamp,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { type CatchupStandIn, catchupStandIn, changeOf } from "../../test/native/catchup-stand-in";
import { failHistoryRead } from "../../test/native/catchup-states";
import {
  mailboxesState,
  msgHeaders,
  type NativeCluster,
  type NativeSessionUser,
  nativeCluster,
  type StoreUser,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { republished } from "../../test/native/frame-builders";
import { answered, called, type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  CATCHUP_START_MS,
  type CopyOptions,
  clusterHooks,
  envelopeBody,
  fence,
  observe,
  observedEach,
  positionWhen,
  requestsAnswered,
  SOURCE_STREAM,
  START_MS,
  type StoredCopy,
  sessionOptions,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { rowDrivesRetries } from "../../test/native/unavailable-retries";
import { pauseQueue } from "../../test/native/work-queue";
import { createConsumerDelivery } from "../consumer-delivery";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import { changeNativeScope, returnToLegacy } from "../native/scope";
import { type AgentStreamControl, headerEntries, type NativeSession } from "../native/session";

// A change of scope's merged view on the three-server cluster. Two native moves of a change of
// scope run on the catch-up service (test/native/catchup-service.ts), in a cluster of their own,
// where the rig stores each registration's marker as fan-out applies it. The rest run with a
// catch-up stand-in that applies the merged view's floors and filter and stores each
// registration's marker as fan-out applies it: the move whose registration answer is held after
// its commit, which the service does not give; the return to the legacy path; the watermark and
// answer-side retention gap cases a change of scope reads; and the writes that handle nothing
// (outcome `accounted`): the watermark, a merged read's tail past the copies its view excludes,
// and a marker that carries nothing for the host. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-merged-view-scope.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-merged-view-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });
const onService = takesServiceRows ? catchupGate.describe : describe.skip;

const ALPHA = "ALPHA";
const BRAVO = "BRAVO";
const CHARLIE = "CHARLIE";

/** A context of session `sid` whose token is scoped to `projects`, and that token. */
interface Scoped {
  readonly user: NativeSessionUser;
  readonly token: TokenAnswer;
}

function scoped(sid: string, ...projects: string[]): Scoped {
  const token: TokenAnswer = { ...TOKEN, scope: "named", projects };
  return { user: { sid, ctx: tokenAnswerContextId(token, sid) }, token };
}

const WIDEN = "sess-merged-widen";
const W1 = scoped(WIDEN, ALPHA, BRAVO);
const O1 = scoped(WIDEN, ALPHA);
const N1 = scoped(WIDEN, ALPHA, BRAVO, CHARLIE);
const CUT = "sess-merged-cut";
const O2 = scoped(CUT, ALPHA);
const N2 = scoped(CUT, ALPHA, BRAVO);
const BACKLOG = "sess-merged-backlog";
const O3 = scoped(BACKLOG, ALPHA);
const N3 = scoped(BACKLOG, ALPHA, BRAVO);
const LEGACY = "sess-merged-legacy";
const L1 = scoped(LEGACY, ALPHA);
const L2 = scoped(LEGACY, ALPHA, BRAVO);
const BUDGET = "sess-merged-budget";
const X5 = scoped(BUDGET, BRAVO);
const O5 = scoped(BUDGET, ALPHA);
const N5 = scoped(BUDGET, ALPHA, BRAVO);
const MARK = "sess-merged-mark";
const O6 = scoped(MARK, ALPHA);
const N6 = scoped(MARK, ALPHA, BRAVO);
const FIRST = "sess-merged-first";
const O7 = scoped(FIRST, ALPHA);
const N7 = scoped(FIRST, ALPHA, BRAVO);
const GAP = "sess-merged-gap";
const O8 = scoped(GAP, ALPHA);
const N8 = scoped(GAP, ALPHA, BRAVO);
const EXCLUDE = "sess-merged-exclude";
const X9 = scoped(EXCLUDE, ALPHA, BRAVO);
const N9 = scoped(EXCLUDE, ALPHA);
const FRAME_GAP = "sess-merged-frame-gap";
const X10 = scoped(FRAME_GAP, BRAVO);
const N10 = scoped(FRAME_GAP, ALPHA, BRAVO);
const LOST_GAP = "sess-merged-lost-gap";
const X11 = scoped(LOST_GAP, BRAVO);
const N11 = scoped(LOST_GAP, ALPHA, BRAVO);
const LATER_LOSS = "sess-merged-later-loss";
const X12 = scoped(LATER_LOSS, BRAVO);
const N12 = scoped(LATER_LOSS, ALPHA, BRAVO);

const HOUR_MS = 60 * 60 * 1000;
const periods = nativePeriods();

/** Direct mail to session `sid` under `project`, of source sequence `source`. */
function direct(sid: string, project: string, label: string, source: bigint): CopyOptions {
  return {
    label,
    originSubject: agentSubject(project, sid),
    originProject: project,
    sourceSeq: source,
    publicationId: randomId128(),
  };
}

/** One context's clock, host and agent-stream controls. */
interface Run {
  readonly clock: DrivenClock;
  readonly host: HostStandIn;
  readonly controls: AgentStreamControl[];
}

/** A run on a clock of its own, with `host`, or a host of its own on `directory` (a new one
 *  unless given), whose durable record every host made on that directory shares. */
function run(options: { readonly host?: HostStandIn; readonly directory?: string } = {}): Run {
  const clock = drivenClock(START_MS);
  const directory = options.directory ?? hostDirectory();
  return {
    clock,
    host: options.host ?? hostStandIn({ directory, now: () => clock.now() }),
    controls: [],
  };
}

/**
 * Registers `cluster`'s start and stop in the describe that calls it, gives `options.ready` the
 * harness connection it opens, closes each row's sessions after the row and then runs
 * `options.afterRow`, and returns the helpers the rows of both catch-up modes share.
 * `options.reads` gives the bodies of the catch-up reads a context sent, in order.
 */
function scopeRows(
  cluster: NativeCluster,
  options: {
    readonly ready: (
      harness: NatsConnection,
      store: (user: StoreUser) => Promise<NatsConnection>
    ) => Promise<void>;
    readonly afterRow?: () => Promise<void>;
    readonly reads: (user: NativeSessionUser) => readonly unknown[];
  }
) {
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      await options.ready(harness, store);
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    },
  });

  afterEach(async () => {
    try {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    } finally {
      await options.afterRow?.();
    }
  });

  /** Starts `context`'s session as an ordinary context. */
  async function begin(context: Scoped, on: Run): Promise<NativeSession> {
    const session = await startSession({
      cluster,
      user: context.user,
      token: context.token,
      clock: on.clock,
      host: on.host,
      periods,
      controls: on.controls,
    });
    sessions.push(session);
    return session;
  }

  /** Moves `from` to `to`'s context. */
  async function move(from: NativeSession, to: Scoped, on: Run) {
    const change = await changeNativeScope(
      from,
      sessionOptions({
        cluster,
        user: to.user,
        token: to.token,
        clock: on.clock,
        host: on.host,
        periods,
        controls: on.controls,
      })
    );
    sessions.push(change.context);
    return change;
  }

  /** The catch-up reads `context` sent: true for a merged-view read, false for its own
   *  mailbox's. */
  function readForms(context: Scoped): boolean[] {
    return options
      .reads(context.user)
      .map((body) => typeof body === "object" && body !== null && "read_seq" in body);
  }

  /** Stores `copy` on each of `contexts`' mailboxes, as fan-out copies one source to each context
   *  it reaches, and returns the copies in that order. */
  async function storeTwins(copy: CopyOptions, ...contexts: Scoped[]) {
    const copies = [];
    for (const context of contexts) {
      copies.push(await storeCopy(cluster, harness, context.user, copy));
    }
    return copies;
  }

  return { open, begin, move, readForms, storeTwins };
}

/** Whether `answer`, a change's answer, refuses it unavailable. */
function unavailable(answer: string | undefined): boolean {
  try {
    return answer !== undefined && decodeEnvoyContextRefusal(answer).refused === "unavailable";
  } catch {
    return false;
  }
}

onService("a change of scope's merged view, on the catch-up service", () => {
  const service = catchupService(clusterDirectory);
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [W1, O1, N1, O3, N3].map((each) => each.user),
    catchup: service,
  });
  let harness: NatsConnection;
  const { open, begin, move, readForms, storeTwins } = scopeRows(cluster, {
    ready: async (opened) => {
      harness = opened;
    },
    reads: (user) => service.requestsOf("catchup", user).map((request) => request.body),
  });

  test("W{A,B} leaves B10 unread and O{A} handles A20; N{A,B,C} reads B10 and A20 through its merged view in stream order before its own C30, handles no live copy before its registration marker, and reads no other mailbox after it", async () => {
    const o = run();
    const shared = o.host;
    const [b10] = await storeTwins(direct(WIDEN, BRAVO, "B10", 10n), W1);
    const old = await begin(O1, o);
    // O's marker comes before A20, so O takes A20 after its activation point and reads no twin.
    await until("O's registration marker stored", () => service.markersOf(O1.user)[0]);
    const [a20, a20w] = await storeTwins(direct(WIDEN, ALPHA, "A20", 20n), O1, W1);
    await positionWhen(harness, O1.user, "O's A20 durable", (p) => p.mailbox_seq === a20?.seq);
    const from = shared.events().length;
    // N's first read waits on the service's work queue, so its marker's and C30's live frames
    // reach it before it reads.
    const n = run({ host: shared });
    const seen = await observe(cluster, open, N1.user);
    const queue = await pauseQueue(harness, (await service.layout()).plan);
    try {
      const change = await move(old, N1, n);
      await until("N's registration marker stored", () => service.markersOf(N1.user)[0]);
      const [c30] = await storeTwins(direct(WIDEN, CHARLIE, "C30", 30n), N1);
      // N's registration marker is C30's predecessor on N's mailbox.
      await until("N's marker and C30 on its live subject", () =>
        observedEach(seen, [c30?.previous ?? 0, c30?.seq ?? 0])
      );
      await fence(harness, WIDEN, n.controls);
      expect(called(shared, WIDEN, from)).toEqual([]);
      await queue.resume();
      await until("C30 handled", () => called(shared, WIDEN, from).includes(c30?.digest ?? ""));
      expect(called(shared, WIDEN, from)).toEqual([b10?.digest, a20w?.digest, c30?.digest]);
      expect(answered(shared, WIDEN, a20?.digest ?? "")).toEqual(["applied", "already-applied"]);
      expect(answered(shared, WIDEN, b10?.digest ?? "")).toEqual(["applied"]);
      expect(change.context.counters().frames.before_activation).toBe(2);
      expect(service.requestsOf("catchup", N1.user)[0]?.body).toMatchObject({ read_seq: 0 });
      // After its marker N takes its own subject's live copies and reads no other mailbox.
      const [, b50] = await storeTwins(direct(WIDEN, BRAVO, "B50", 50n), W1, N1);
      await until("B50 handled", () => called(shared, WIDEN, from).includes(b50?.digest ?? ""));
      expect(
        readForms(N1)
          .slice(1)
          .every((merged) => !merged)
      ).toBe(true);
      expect(change.context.counters().frames.before_activation).toBe(2);
      const position = await positionWhen(
        harness,
        N1.user,
        "N's B50",
        (p) => p.mailbox_seq === b50?.seq
      );
      // N's own source, never O's.
      expect(position).toMatchObject({ source_stream_id: SOURCE_STREAM, source_seq: 50 });
      const retirement = await settled("O's retirement", change.retirement);
      expect(retirement.retired).toBe(true);
      expect(await old.ended).toEqual({ reason: "ended" });
    } finally {
      await queue.resume();
    }
  });

  test("O{A} with backlog before N's cut: N's merged view takes the backlog, and N handles live copies while O's retirement is refused and sent again on O's clock", async () => {
    const directory = hostDirectory();
    const o = run({ directory });
    const old = await begin(O3, o);
    // The rig stores O's marker once the service commits O's registration, which can come after
    // O's first read: O takes its backlog live only past that marker.
    await positionWhen(harness, O3.user, "O activated", (p) => p.read_seq > 0);
    // O's host holds each call open, so O handles none of its backlog, and O's hand-over, which
    // waits for the calls its host holds, comes only once the row answers them.
    o.host.holdCalls(true);
    const [a40] = await storeTwins(direct(BACKLOG, ALPHA, "A40", 40n), O3);
    const [a41] = await storeTwins(direct(BACKLOG, ALPHA, "A41", 41n), O3);
    await until("O's host holds A40", () => o.host.heldCalls().includes(a40?.digest ?? ""));
    // N's host shares O's durable record, and its authority answers.
    const n = run({ directory });
    const nHost = n.host;
    // The row times the retries of the `unavailable` answers it makes the service give.
    rowDrivesRetries(o.clock);
    rowDrivesRetries(n.clock);
    const changing = move(old, N3, n);
    await until("N's registration marker stored", () => service.markersOf(N3.user)[0]);
    // While ENVOY_NOTIFICATIONS' history is unreadable the service answers O's retirement, which
    // the hand-over sends, unavailable, and N's first tail check too.
    const restore = await failHistoryRead(harness);
    let retires: readonly { readonly answer: string | undefined }[];
    try {
      o.host.answerHeld(a40?.digest ?? "", "wait");
      await until(
        "O's retirement and N's tail check answered",
        () =>
          service.requestsOf("retire", O3.user)[0]?.answer !== undefined &&
          service.requestsOf("tail", N3.user)[0]?.answer !== undefined
      );
      retires = service.requestsOf("retire", O3.user);
    } finally {
      await restore();
    }
    expect(unavailable(retires[0]?.answer)).toBe(true);
    const change = await settled("the change of scope", changing);
    await until("N's tail check retry armed", () =>
      n.clock.pending().some((timer) => timer.ms === CATCHUP_UNAVAILABLE_RETRY_AFTER_MS)
    );
    n.clock.advance(CATCHUP_UNAVAILABLE_RETRY_AFTER_MS);
    await until("the backlog handled by N", () =>
      [a40, a41].every((copy) => answered(nHost, BACKLOG, copy?.digest ?? "").includes("applied"))
    );
    const [a50] = await storeTwins(direct(BACKLOG, ALPHA, "A50", 50n), N3);
    await until("live A50 handled", () =>
      answered(nHost, BACKLOG, a50?.digest ?? "").includes("applied")
    );
    // The retirement is still refused and waits on O's clock: it blocked nothing.
    expect(service.requestsOf("retire", O3.user)).toHaveLength(1);
    expect(readForms(N3)[0]).toBe(true);
    const restoreAgain = await failHistoryRead(harness);
    try {
      o.clock.advance(CATCHUP_UNAVAILABLE_RETRY_AFTER_MS);
      await until(
        "the retirement sent again and answered",
        () => service.requestsOf("retire", O3.user)[1]?.answer
      );
    } finally {
      await restoreAgain();
    }
    expect(unavailable(service.requestsOf("retire", O3.user)[1]?.answer)).toBe(true);
    o.clock.advance(CATCHUP_UNAVAILABLE_RETRY_AFTER_MS);
    const retirement = await settled("O's retirement", change.retirement);
    expect(retirement.attempts.map((attempt) => attempt.type)).toEqual([
      "answer",
      "answer",
      "answer",
    ]);
    expect(retirement.retired).toBe(true);
    expect(new Set(retirement.attempts.map((attempt) => attempt.requestId)).size).toBe(1);
    expect(await old.ended).toEqual({ reason: "ended" });
  });
});

describe.skipIf(!takesStandInRows)("a change of scope's merged view", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      O2,
      N2,
      L1,
      L2,
      X5,
      O5,
      N5,
      O6,
      N6,
      O7,
      N7,
      O8,
      N8,
      X9,
      N9,
      X10,
      N10,
      X11,
      N11,
      X12,
      N12,
    ].map((each) => each.user),
  });
  let harness: NatsConnection;
  let catchupConnection: NatsConnection;
  let catchup: CatchupStandIn;
  /** The catch-up stand-in's own clock, which neither a session nor a host reads. */
  let catchupNow = CATCHUP_START_MS;
  const { begin, move, readForms, storeTwins } = scopeRows(cluster, {
    ready: async (opened, store) => {
      harness = opened;
      catchupConnection = await store("catchup");
    },
    afterRow: async () => {
      await catchup?.close();
    },
    reads: (user) => catchup.requestsOf("catchup", user).map((record) => record.request),
  });

  // A row's session can end before it reaches a knob the row set, a hold of its first read say; a
  // stand-in of the row's own ends that knob with the row instead of holding the next row's request.
  beforeEach(async () => {
    catchup = await catchupStandIn({ connection: catchupConnection, now: () => catchupNow });
  });

  test("O{A} to N{A,B} with B25 between N's cut and O's last handled copy A30: N's merged view hands its host B25 and then A30, which its digest record answers already-applied", async () => {
    const o = run();
    const shared = o.host;
    const old = await begin(O2, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O2.user).length > 0);
    // N's registration is stored, and so its cut and marker, before its answer comes: the held
    // answer is the commit of the registration that acknowledges N's challenge.
    catchup.holdCommit();
    const n = run({ host: shared });
    const changing = move(old, N2, n);
    await until("N's registration stored", () => catchup.registered(CUT, N2.user.ctx).length === 1);
    const [b25] = await storeTwins(direct(CUT, BRAVO, "B25", 25n), N2);
    const [a30, a30n] = await storeTwins(direct(CUT, ALPHA, "A30", 30n), O2, N2);
    await positionWhen(harness, O2.user, "O's A30 durable", (p) => p.mailbox_seq === a30?.seq);
    const from = shared.events().length;
    // The read's accounted write follows A30's: the row reads A30's own write.
    const watch = await watchPosition(harness, N2.user);
    try {
      catchup.release("register");
      const change = await settled("the change of scope", changing);
      await until("A30 answered for N", () => called(shared, CUT, from).length === 2);
      expect(called(shared, CUT, from)).toEqual([b25?.digest, a30n?.digest]);
      expect(answered(shared, CUT, a30?.digest ?? "")).toEqual(["applied", "already-applied"]);
      expect(answered(shared, CUT, b25?.digest ?? "")).toEqual(["applied"]);
      const position = await until("N's A30", () =>
        watch.writes.find((write) => write.mailbox_seq === a30n?.seq)
      );
      expect(position).toMatchObject({ source_seq: 30, outcome: "repeat" });
      expect((await settled("O's retirement", change.retirement)).retired).toBe(true);
    } finally {
      watch.stop();
    }
  });

  // The library has no legacy transport: on the move to the legacy path it gives the legacy relay
  // no native position of either context, neither as a resume hint nor as one by which retained
  // legacy mail could be filtered. The replay from the retained start and the delivery of the
  // earlier unread legacy mail are the move tool's and the listener's, which no row here drives.
  test("a return to the legacy path from two contexts that handled sources 2 and 3, with the unread source 1 retained below both, gives the legacy registration no native source position of either context, as a resume hint or a filter", async () => {
    const subject = legacyAgentSubject(LEGACY);
    const js = jetstream(harness);
    const sources = [];
    for (const label of ["one", "two", "three"]) {
      sources.push((await js.publish(subject, envelopeBody(subject, `sender-${label}`))).seq);
    }
    const [, q2, q3] = sources as [number, number, number];
    const a = run();
    const b = run({ host: a.host });
    const first = await begin(L1, a);
    const second = await begin(L2, b);
    // Both markers come before the copies, so each context takes only its own copy.
    for (const context of [L1, L2]) {
      await until(
        "the registration stored",
        () => catchup.registered(context.user.sid, context.user.ctx)[0]
      );
    }
    const legacyCopy = (label: string, source: number): CopyOptions => ({
      label,
      originSubject: subject,
      originProject: "",
      sourceSeq: BigInt(source),
      publicationId: randomId128(),
    });
    await storeTwins(legacyCopy("two", q2), L1);
    await storeTwins(legacyCopy("three", q3), L2);
    await positionWhen(harness, L1.user, "L1's source 2", (p) => p.source_seq === q2);
    await positionWhen(harness, L2.user, "L2's source 3", (p) => p.source_seq === q3);
    const legacy = createConsumerDelivery({
      sessionID: LEGACY,
      host: { deliver: () => {}, gap: () => {}, log: () => {} },
      publish: () => {},
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => a.clock.now(),
      every: () => () => {},
    });
    const before = legacy.snapshot();
    const request = await settled("the return to legacy", returnToLegacy([first, second], legacy));
    // The registration is the legacy delivery's own, which has taken no frame: its epoch, and no
    // resume point, where either context's source would stand as a hint.
    expect(request).toEqual({ consumer: true, epoch: legacy.epoch().id });
    // Nor does the legacy delivery hold a position after the return by which it would drop
    // retained mail.
    expect(legacy.snapshot()).toEqual(before);
    expect(legacy.resumePoint()).toBeUndefined();
    expect(await first.ended).toEqual({ reason: "closed" });
    expect(await second.ended).toEqual({ reason: "closed" });
    expect(catchup.requestsOf("retire", L1.user)).toEqual([]);
    expect(catchup.requestsOf("retire", L2.user)).toEqual([]);
  });

  // A read whose page ends on its byte budget leaves accounted_seq below the eligible copy it
  // withheld: the page writes neither its tail as the watermark nor its tail as read_seq, and the
  // read after it, which accounts for every copy through its tail, writes its watermark by itself
  // as accounted.
  test("a page that ends on its budget leaves accounted_seq and read_seq below the copy it withheld, and the full read after it writes its watermark as accounted, keeping the source", async () => {
    const o = run();
    const old = await begin(O5, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O5.user).length > 0);
    // X's three B copies, which X never read, are in N's view.
    const unread: StoredCopy[] = [];
    for (const label of ["B1", "B2", "B3"]) {
      unread.push(await storeCopy(cluster, harness, X5.user, direct(BUDGET, BRAVO, label, 1n)));
    }
    const [b1, b2, b3] = unread;
    const given = (b1?.seq ?? 1) - 1;
    catchup.watermark(BUDGET, N5.user.ctx, {
      accounted_seq: given,
      accounted_at: formatNatsTimeStamp(BigInt(CATCHUP_START_MS) * 1_000_000n),
    });
    const watch = await watchPosition(harness, N5.user);
    try {
      catchup.boundNextRead(1);
      const n = run({ host: o.host });
      await move(old, N5, n);
      await until("every B copy handled", () =>
        unread.every((copy) => called(o.host, BUDGET).includes(copy?.digest ?? ""))
      );
      const accounted = await until("the full read's watermark", () =>
        watch.writes.find((write) => write.accounted_seq > (b1?.seq ?? 0))
      );
      expect(readForms(N5).slice(0, 2)).toEqual([true, true]);
      // The page took B1 alone, under the watermark the registration returned.
      expect(watch.writes.find((write) => write.read_seq === b1?.seq)).toMatchObject({
        outcome: "handled",
        accounted_seq: given,
      });
      // The first write past B2, in read_seq or in the watermark, is B2's own: no write passed
      // the copy the page withheld before the host handled it.
      const pastB2 = watch.writes.find(
        (write) => write.read_seq >= (b2?.seq ?? 0) || write.accounted_seq >= (b2?.seq ?? 0)
      );
      expect(pastB2).toMatchObject({
        outcome: "handled",
        read_seq: b2?.seq,
        accounted_seq: given,
      });
      // The full read's watermark is a write of its own at the catch-up service's time, with B3's
      // source kept.
      expect(accounted).toMatchObject({
        outcome: "accounted",
        accounted_at: formatNatsTimeStamp(BigInt(catchupNow) * 1_000_000n),
        source_stream_id: SOURCE_STREAM,
        source_seq: 1,
      });
      expect(accounted.read_seq).toBeGreaterThanOrEqual(b3?.seq ?? 0);
    } finally {
      watch.stop();
    }
  });

  // A fully accounted read, an empty heartbeat tail check included, sets accounted_seq to its tail
  // and accounted_at to the time the catch-up service returned, and two fully accounted reads
  // within an hour write the watermark once.
  test("a fully accounted merged read writes its tail and the catch-up service's time as the watermark, outcome accounted; a read within the hour writes none; an empty heartbeat tail check an hour on writes that check's tail and time, keeping the position and the source", async () => {
    const o = run();
    const old = await begin(O6, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O6.user).length > 0);
    // The registration's own watermark, told apart from every one a read sets.
    catchup.watermark(MARK, N6.user.ctx, {
      accounted_seq: 1,
      accounted_at: formatNatsTimeStamp(BigInt(CATCHUP_START_MS) * 1_000_000n),
    });
    const at = (ms: number) => formatNatsTimeStamp(BigInt(ms) * 1_000_000n);
    const watch = await watchPosition(harness, N6.user);
    try {
      catchupNow = CATCHUP_START_MS + 10 * HOUR_MS;
      const readAt = catchupNow;
      const n = run({ host: o.host });
      const change = await move(old, N6, n);
      await until("N's first read", () => catchup.requestsOf("catchup", N6.user).length > 0);
      await requestsAnswered(n.clock, periods);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { tail } = await mailboxesState(jsm);
      // The first read's watermark is a write of its own: N has handled no copy yet, and its
      // registration marker, the activation point and the last write of its mailbox, moved
      // mailbox_seq to it.
      const first = await until("the first read's watermark", () =>
        watch.writes.find((write) => write.accounted_at === at(readAt))
      );
      const marker = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
        last_by_subj: sessionMailboxSubject(MARK, N6.user.ctx),
      });
      expect(first).toMatchObject({
        outcome: "accounted",
        accounted_seq: tail,
        mailbox_seq: marker?.seq,
        source_stream_id: "",
        source_seq: 0,
      });
      // A copy within the hour carries that watermark, and the heartbeat's read, which accounts
      // for it within the hour, writes no watermark.
      catchupNow += 60_000;
      const withinAt = catchupNow;
      const heartbeatRead = async () => {
        await requestsAnswered(n.clock, periods);
        const reads = catchup.requestsOf("catchup", N6.user).length;
        n.clock.advance(periods.heartbeatMs);
        await until(
          "the heartbeat's read",
          () => catchup.requestsOf("catchup", N6.user).length === reads + 1
        );
        await requestsAnswered(n.clock, periods);
      };
      const [a1] = await storeTwins(direct(MARK, ALPHA, "A1", 1n), N6);
      expect(
        await until("A1's write", () => watch.writes.find((write) => write.mailbox_seq === a1?.seq))
      ).toMatchObject({ outcome: "handled", accounted_seq: tail, accounted_at: at(readAt) });
      await heartbeatRead();
      const [a2] = await storeTwins(direct(MARK, ALPHA, "A2", 2n), N6);
      expect(
        await until("A2's write", () => watch.writes.find((write) => write.mailbox_seq === a2?.seq))
      ).toMatchObject({ outcome: "handled", accounted_seq: tail, accounted_at: at(readAt) });
      await heartbeatRead();
      // An hour on, the heartbeat's tail check finds nothing new: it writes its own tail and time
      // as the watermark, and moves nothing else.
      catchupNow += HOUR_MS;
      const tailAt = catchupNow;
      const tails = catchup.requestsOf("tail", N6.user).length;
      n.clock.advance(periods.watermarkMinIntervalMs);
      await until(
        "the tail check an hour on",
        () => catchup.requestsOf("tail", N6.user).length > tails
      );
      const moved = await until("the tail check's watermark", () =>
        watch.writes.find((write) => write.accounted_at === at(tailAt))
      );
      const beforeMoved = watch.writes[watch.writes.indexOf(moved) - 1];
      expect(moved).toEqual({
        ...beforeMoved,
        accounted_seq: a2?.seq,
        accounted_at: at(tailAt),
        outcome: "accounted",
      });
      expect(moved).toMatchObject({ source_stream_id: SOURCE_STREAM, source_seq: 2 });
      // The watermark moved twice, by the first read and by the check an hour on, each in a
      // write whose outcome is accounted; the read within the hour wrote no watermark.
      const moves = watch.writes.filter((write, index) => {
        const before = watch.writes[index - 1];
        return (
          before !== undefined &&
          (write.accounted_seq !== before.accounted_seq ||
            write.accounted_at !== before.accounted_at)
        );
      });
      expect(moves.map((write) => [write.outcome, write.accounted_at])).toEqual([
        ["accounted", at(readAt)],
        ["accounted", at(tailAt)],
      ]);
      expect(watch.writes.map((write) => write.accounted_at)).not.toContain(at(withinAt));
      expect(change.context.counters().positionWriteFailures).toBe(0);
    } finally {
      watch.stop();
    }
  });

  test("a change of scope takes the first watermark its registration answer returns, and the registration sent again after a lost answer, the same change under the same change id, gets and keeps the same one", async () => {
    const o = run();
    const old = await begin(O7, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O7.user).length > 0);
    // O's read answered first, so the hold below takes N's read's answer and not O's.
    await requestsAnswered(o.clock, periods);
    const given = {
      accounted_seq: 1,
      accounted_at: formatNatsTimeStamp(BigInt(CATCHUP_START_MS - HOUR_MS) * 1_000_000n),
    };
    catchup.watermark(FIRST, N7.user.ctx, given);
    catchup.dropCommit();
    // N's catch-up read waits, so the registration's write is the last that moves the watermark;
    // its marker's frame still comes before the read's answer and moves read_seq, so the row reads
    // the registration's own write.
    catchup.hold("catchup");
    const watch = await watchPosition(harness, N7.user);
    try {
      const n = run({ host: o.host });
      const changing = move(old, N7, n);
      await until(
        "N's acknowledged registration",
        () => catchup.requestsOf("register", N7.user).length === 2
      );
      n.clock.advance(periods.catchupAnswerWaitMs);
      await settled("the change of scope", changing);
      // The first registration met N's challenge; the one that acknowledges it lost its answer
      // and went again as the same request under the same change id.
      const sent = catchup.requestsOf("register", N7.user);
      expect(sent).toHaveLength(3);
      expect(sent[1]?.request?.request_id).toBe(sent[2]?.request?.request_id as string);
      expect(changeOf(sent[1])).toMatch(/^[0-9a-f]{32}$/);
      expect(changeOf(sent[2])).toBe(changeOf(sent[1]));
      expect(changeOf(sent[1])).not.toBe(changeOf(sent[0]));
      expect(catchup.registered(FIRST, N7.user.ctx)).toHaveLength(1);
      const position = await until("N's registration", () =>
        watch.writes.find((write) => write.outcome === "registered")
      );
      expect(position).toMatchObject({ ...given, read_seq: 0, mailbox_seq: 0, source_seq: 0 });
      expect(watch.writes.filter((write) => write.accounted_seq !== given.accounted_seq)).toEqual(
        []
      );
    } finally {
      watch.stop();
      catchup.release("catchup");
    }
  });

  test("a registration answered with no accounted_at makes N's first read, which returns no copy above the watermark, report a retention gap with first_seq L + 1; no mailbox_seq or read_seq moves with it", async () => {
    const o = run();
    const old = await begin(O8, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O8.user).length > 0);
    catchup.watermark(GAP, N8.user.ctx, { accounted_seq: 0 });
    const watch = await watchPosition(harness, N8.user);
    try {
      const n = run({ host: o.host });
      await move(old, N8, n);
      const gap = await until("the answer's gap shown", () =>
        o.host
          .events()
          .find((event) => event.session === GAP && event.item === "gap" && event.step === "effect")
      );
      const read = catchup.requestsOf("catchup", N8.user)[0];
      expect(read?.request).toMatchObject({ read_seq: 0 });
      const gapped = await until("the gap's write", () =>
        watch.writes.find((write) => write.outcome === "gap")
      );
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { identity, tail } = await mailboxesState(jsm);
      // Nothing was stored after N's registration marker: the read's tail L is that marker.
      const marker = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
        last_by_subj: sessionMailboxSubject(GAP, N8.user.ctx),
      });
      expect(marker?.seq).toBe(tail);
      expect(gap.key).toBe(
        `session ${sessionMailboxSubject(GAP, N8.user.ctx)} ${identity} retention ${tail + 1}`
      );
      // The gap's write moves no sequence: read_seq and mailbox_seq are the marker's, which the
      // marker's own write, the activation point's, moved them to before the answer's gap.
      const beforeGap = watch.writes[watch.writes.indexOf(gapped) - 1];
      expect(gapped).toEqual({ ...beforeGap, outcome: "gap" });
      expect(gapped).toMatchObject({ mailbox_seq: marker?.seq, read_seq: marker?.seq });
      expect(watch.writes[0]).toMatchObject({ outcome: "registered", accounted_seq: 0 });
      expect(watch.writes[0]?.accounted_at).toBeUndefined();
    } finally {
      watch.stop();
    }
  });

  test("a frame retention gap is reported before the first qualifying merged-view copy and waits on the host retry path without advancing its position", async () => {
    const copy = await storeCopy(
      cluster,
      harness,
      X10.user,
      direct(FRAME_GAP, BRAVO, "first-after-retention", 1n)
    );
    catchup.watermark(FRAME_GAP, N10.user.ctx, { accounted_seq: 0 });
    const watch = await watchPosition(harness, N10.user);
    const n = run();
    n.host.authorityUnavailable(true);
    try {
      await begin(N10, n);
      const key = `session ${sessionMailboxSubject(FRAME_GAP, X10.user.ctx)} ${await cluster.mailboxStreamId()} retention ${copy.seq}`;
      const waiting = await until("the first host answer of a gap", () =>
        n.host.events().find((event) => event.item === "gap" && event.step === "answered")
      );
      expect(waiting).toMatchObject({ item: "gap", key, outcome: "wait" });
      await requestsAnswered(n.clock, periods);
      expect(called(n.host, FRAME_GAP)).toEqual([]);
      await until("the registration write observed", () =>
        watch.writes.some((write) => write.outcome === "registered")
      );
      for (const write of watch.writes) {
        expect(write).toMatchObject({ outcome: "registered", read_seq: 0, mailbox_seq: 0 });
      }
      await until("the host retry armed", () =>
        n.clock.pending().some((timer) => timer.ms === periods.hostRetryMs)
      );
      n.clock.advance(periods.hostRetryMs);
      await until(
        "the gap retried while the host is away",
        () =>
          n.host.events().filter((event) => event.item === "gap" && event.step === "answered")
            .length === 2
      );
      expect(called(n.host, FRAME_GAP)).toEqual([]);
      await until("the next host retry armed", () =>
        n.clock.pending().some((timer) => timer.ms === periods.hostRetryMs)
      );
      n.host.authorityUnavailable(false);
      n.clock.advance(periods.hostRetryMs);
      const handled = await until("the copy's handled write", () =>
        watch.writes.find((write) => write.outcome === "handled")
      );
      const gapped = await until("the gap's write", () =>
        watch.writes.find((write) => write.outcome === "gap")
      );
      expect(gapped).toMatchObject({ read_seq: 0, mailbox_seq: 0, source_seq: 0 });
      expect(watch.writes.indexOf(gapped)).toBeLessThan(watch.writes.indexOf(handled));
      expect(handled).toMatchObject({ read_seq: copy.seq, mailbox_seq: 0, source_seq: 1 });
      expect(
        n.host
          .events()
          .filter((event) => event.step === "effect")
          .map((event) => [event.item, event.key])
      ).toEqual([
        ["gap", key],
        ["copy", copy.digest],
      ]);
    } finally {
      n.host.authorityUnavailable(false);
      watch.stop();
    }
  });

  test("a lost first gap-carrying frame is repaired by the next merged read reporting retention before its copy", async () => {
    const copy = await storeCopy(
      cluster,
      harness,
      X11.user,
      direct(LOST_GAP, BRAVO, "lost-gap-frame", 1n)
    );
    catchup.watermark(LOST_GAP, N11.user.ctx, { accounted_seq: 0 });
    catchup.dropFrame(0);
    catchup.delay("catchup");
    const n = run();
    try {
      const session = await begin(N11, n);
      await until("the repaired copy handled", () =>
        called(n.host, LOST_GAP).includes(copy.digest)
      );
      const reads = catchup.requestsOf("catchup", N11.user);
      expect(reads.length).toBeGreaterThanOrEqual(2);
      expect(reads[0]?.request).toMatchObject({ read_seq: 0 });
      expect(reads[1]?.request).toMatchObject({ read_seq: 0 });
      expect(session.counters().frames.broken_chain).toBeGreaterThan(0);
      const key = `session ${sessionMailboxSubject(LOST_GAP, X11.user.ctx)} ${await cluster.mailboxStreamId()} retention ${copy.seq}`;
      expect(
        n.host
          .events()
          .filter((event) => event.step === "effect")
          .map((event) => [event.item, event.key])
      ).toEqual([
        ["gap", key],
        ["copy", copy.digest],
      ]);
    } finally {
      catchup.release("catchup");
    }
  });

  test("a frame lost after the gap-carrying frame makes the next read report the retention gap again before that read's first such copy, though that copy is a repeat", async () => {
    const first = await storeCopy(
      cluster,
      harness,
      X12.user,
      direct(LATER_LOSS, BRAVO, "carries-the-gap", 1n)
    );
    const second = await storeCopy(
      cluster,
      harness,
      X12.user,
      direct(LATER_LOSS, BRAVO, "lost-from-the-first-read", 2n)
    );
    catchup.watermark(LATER_LOSS, N12.user.ctx, { accounted_seq: 0 });
    catchup.dropFrame(1);
    const n = run();
    // The host answers wait until the second read has come, so no position moves between the two
    // reads: the second starts where the first did and brings the gap-carrying copy again.
    n.host.authorityUnavailable(true);
    const session = await begin(N12, n);
    await until("the gap-carrying copy read again", () => session.counters().frames.repeat > 0);
    const reads = catchup.requestsOf("catchup", N12.user);
    expect(reads.map((read) => read.request)).toMatchObject([{ read_seq: 0 }, { read_seq: 0 }]);
    const from = n.host.events().length;
    n.host.authorityUnavailable(false);
    n.clock.advance(periods.hostRetryMs);
    await until("the second copy handled", () =>
      called(n.host, LATER_LOSS, from).includes(second.digest)
    );
    const key = `session ${sessionMailboxSubject(LATER_LOSS, X12.user.ctx)} ${await cluster.mailboxStreamId()} retention ${first.seq}`;
    expect(
      n.host
        .events()
        .slice(from)
        .filter((event) => event.step === "answered")
        .map((event) => [event.item, event.key, event.outcome])
    ).toEqual([
      ["gap", key, "applied"],
      ["copy", first.digest, "applied"],
      ["gap", key, "already-applied"],
      ["copy", second.digest, "applied"],
    ]);
  });

  // The write that handles nothing (outcome accounted):
  // (1) a fully accounted merged read whose last copies the view excludes moves read_seq past
  // them, keeping the source and, before the activation point, mailbox_seq, and only once the
  // host handled every copy the read handed over; (2) the activation point's marker, the view's
  // last item, moves read_seq and, as a marker of N's own mailbox, mailbox_seq; (3) after it, a
  // marker of N's own mailbox that carries nothing for the host moves mailbox_seq with read_seq;
  // (4) a duplicate behind the position raises repeats and keeps the position and that outcome.
  test("a fully accounted merged read whose last copies the view excludes moves read_seq past them as accounted, keeping the source and mailbox_seq, once the host handled the copy before them; after the activation point a marker moves mailbox_seq with read_seq", async () => {
    // X's mailbox: A1, which N's view holds, then B2 and B3, which N's scope does not permit.
    const [a1] = await storeTwins(direct(EXCLUDE, ALPHA, "A1", 1n), X9);
    const [b2] = await storeTwins(direct(EXCLUDE, BRAVO, "B2", 2n), X9);
    await storeTwins(direct(EXCLUDE, BRAVO, "B3", 3n), X9);
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const { tail } = await mailboxesState(jsm);
    // N's registration marker waits, so N's first merged read ends before its activation point.
    catchup.leaveUnmarked(EXCLUDE, N9.user.ctx);
    const watch = await watchPosition(harness, N9.user);
    try {
      // N's host is away: A1 waits, and the read's accounted item waits behind it.
      const n = run();
      n.host.authorityUnavailable(true);
      await begin(N9, n);
      await until("N's registration written", () =>
        watch.writes.find((write) => write.outcome === "registered")
      );
      await until("N's first read", () => catchup.requestsOf("catchup", N9.user).length > 0);
      await requestsAnswered(n.clock, periods);
      await until("the host asked for A1", () =>
        answered(n.host, EXCLUDE, a1?.digest ?? "").includes("wait")
      );
      n.host.authorityUnavailable(false);
      n.clock.advance(periods.hostRetryMs);
      const handled = await until("A1's write", () =>
        watch.writes.find((write) => write.outcome === "handled")
      );
      const passed = await until("the read's accounted write", () =>
        watch.writes.find((write) => write.outcome === "accounted")
      );
      // (1) No write moved read_seq before the host handled A1: every write before A1's own names
      // read_seq 0, A1's names A1, and the read's accounted write comes after it, moving read_seq
      // past B2 and B3, which the view excludes.
      const handledAt = watch.writes.indexOf(handled);
      expect(watch.writes.indexOf(passed)).toBeGreaterThan(handledAt);
      expect(watch.writes.slice(0, handledAt).map((write) => write.read_seq)).toEqual(
        watch.writes.slice(0, handledAt).map(() => 0)
      );
      expect(handled).toMatchObject({
        read_seq: a1?.seq,
        mailbox_seq: 0,
        source_stream_id: SOURCE_STREAM,
        source_seq: 1,
      });
      expect(passed).toEqual({ ...handled, read_seq: tail, outcome: "accounted" });
      expect(passed.read_seq).toBeGreaterThan(b2?.seq ?? 0);
      expect(new Set(called(n.host, EXCLUDE))).toEqual(new Set([a1?.digest]));
      // (2) N's marker, stored now, is its activation point: a marker of N's own mailbox, it moves
      // read_seq and mailbox_seq to it.
      const marker = await catchup.storeRegistrationMarker(EXCLUDE, N9.user.ctx);
      const activated = await until("the marker's write", () =>
        watch.writes.find((write) => write.read_seq === marker)
      );
      expect(activated).toMatchObject({ outcome: "accounted", mailbox_seq: marker, source_seq: 1 });
      // (3) After the activation point a marker that carries nothing for the host moves
      // mailbox_seq and read_seq past it.
      const mailbox = sessionMailboxSubject(EXCLUDE, N9.user.ctx);
      const rebuilt = await storeFanoutMarker(harness, {
        kind: "rebuild_complete",
        mailboxSubject: mailbox,
        recoveryId: `recovery-${randomId128()}`,
      });
      const later = await until("the later marker's write", () =>
        watch.writes.find((write) => write.mailbox_seq === rebuilt)
      );
      const beforeLater = watch.writes[watch.writes.indexOf(later) - 1];
      expect(later).toEqual({
        ...beforeLater,
        mailbox_seq: rebuilt,
        read_seq: rebuilt,
        outcome: "accounted",
      });
      expect(later).toMatchObject({ source_stream_id: SOURCE_STREAM, source_seq: 1 });
      // (4) The marker's republish again, as a server sends it a second time.
      const message = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: rebuilt });
      harness.publish(sessionLiveSubject(EXCLUDE, N9.user.ctx), new Uint8Array(), {
        headers: msgHeaders(
          republished(headerEntries(message?.header), BigInt(rebuilt), BigInt(marker), {
            mailbox,
          })
        ),
      });
      const repeated = await until("the duplicate's write", () =>
        watch.writes.find((write) => write.repeats === later.repeats + 1)
      );
      expect(repeated).toEqual({ ...later, repeats: later.repeats + 1 });
      expect(n.host.events().filter((event) => event.item === "gap")).toEqual([]);
    } finally {
      watch.stop();
    }
  });
});
