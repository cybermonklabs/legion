import { afterEach, beforeEach, describe, expect, spyOn, test } from "bun:test";
import { agentSubject, legacyAgentSubject } from "@legion/contracts";
import {
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  decodeCatchup,
  decodeEnvoyContextRefusal,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  encodeCatchup,
  encodeEnvoyNativePosition,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionServiceSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  answerUnlisted,
  type CatchupStandIn,
  catchupStandIn,
  changeOf,
} from "../../test/native/catchup-stand-in";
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
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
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
  readPosition,
  requestsAnswered,
  requestsWaiting,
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
import type { NativeCopy } from "../native/host";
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
const LONG_QUIET = "sess-merged-long-quiet";
const LONG_OWN = scoped(LONG_QUIET, ALPHA);
const LONG_SIBLING = scoped(LONG_QUIET, ALPHA, BRAVO);
const LONG_PREDECESSOR = scoped("sess-merged-long-predecessor", ALPHA);
const RECOMPUTED = "sess-merged-recomputed";
const O13 = scoped(RECOMPUTED, ALPHA);
const N13 = scoped(RECOMPUTED, ALPHA, BRAVO);
const COUNTED = "sess-merged-counted";
const O15 = scoped(COUNTED, ALPHA);
const N15 = scoped(COUNTED, ALPHA, BRAVO);
const RETURNED = "sess-merged-returned";
const O16 = scoped(RETURNED, ALPHA);
const N16 = scoped(RETURNED, ALPHA, BRAVO);
const EXCLUDED_GAP = "sess-merged-excluded-gap";
const X14 = scoped(EXCLUDED_GAP, BRAVO);
const N14 = scoped(EXCLUDED_GAP, ALPHA, BRAVO);

const HELD_LETTER = {
  "with a code that ends nothing": {
    o: scoped("sess-merged-letter-code", ALPHA),
    n: scoped("sess-merged-letter-code", ALPHA, BRAVO),
  },
  "with a code outside the contracts' list": {
    o: scoped("sess-merged-letter-unlisted", ALPHA),
    n: scoped("sess-merged-letter-unlisted", ALPHA, BRAVO),
  },
} as const;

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
  async function begin(context: Scoped, on: Run, runPeriods = periods): Promise<NativeSession> {
    const session = await startSession({
      cluster,
      user: context.user,
      token: context.token,
      clock: on.clock,
      host: on.host,
      periods: runPeriods,
      controls: on.controls,
    });
    sessions.push(session);
    return session;
  }

  /** Moves `from` to `to`'s context, on a connection `connect` opens where one is given. */
  async function move(
    from: NativeSession,
    to: Scoped,
    on: Run,
    connect?: ConnectionGate["connect"]
  ) {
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
        ...(connect === undefined ? {} : { connect }),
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
    const gate = connectionGate();
    gate.hold("tail");
    const changing = move(old, N3, n, gate.connect);
    await until("N's registration marker stored", () => service.markersOf(N3.user)[0]);
    await until("N's first tail check held", () => gate.held("tail").length > 0);
    // While ENVOY_NOTIFICATIONS' history is unreadable the service answers O's retirement, which
    // the hand-over sends, unavailable, and N's first tail check too.
    const restore = await failHistoryRead(harness);
    let retires: readonly { readonly answer: string | undefined }[];
    try {
      gate.release("tail");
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
      LONG_OWN,
      LONG_SIBLING,
      LONG_PREDECESSOR,
      O13,
      N13,
      X14,
      N14,
      O15,
      N15,
      O16,
      N16,
      ...Object.values(HELD_LETTER).flatMap(({ o, n }) => [o, n]),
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
  // as accounted. The context reads on only from a cursor the page's copies moved, so while the
  // host holds one of them it sends no read, which would bring the same page. N5's marker is
  // stored after that, since a live frame before the activation point asks for a read of its own.
  test("a page that ends on its budget leaves accounted_seq and read_seq below the copy it withheld, no read follows it while the host holds its copy, and the full read after it writes its watermark as accounted, keeping the source", async () => {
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
      catchup.leaveUnmarked(BUDGET, N5.user.ctx);
      o.host.holdCalls([b1?.digest ?? ""]);
      const n = run({ host: o.host });
      await move(old, N5, n);
      await until("B1's call", () => o.host.heldCalls().length > 0);
      await requestsAnswered(n.clock, periods);
      expect(readForms(N5)).toEqual([true]);
      o.host.answerHeld(b1?.digest ?? "");
      await catchup.storeRegistrationMarker(BUDGET, N5.user.ctx);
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

  test("an activated context keeps its merged watermark above its own tail for 80 quiet hours, and an inherited read moves neither watermark field", async () => {
    const user = LONG_OWN.user;
    const heartbeatMs = 40 * 60 * 1000;
    const quietPeriods = nativePeriods({
      heartbeatMs,
      presenceMs: heartbeatMs,
      catchupAnswerWaitMs: HOUR_MS,
    });
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const at = (ms: number) => formatNatsTimeStamp(BigInt(ms) * 1_000_000n);
    catchupNow = CATCHUP_START_MS;
    await cluster.replaceMailboxes();
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { seq: 99 });
    const predecessor = await storeCopy(
      cluster,
      harness,
      LONG_PREDECESSOR.user,
      direct(LONG_PREDECESSOR.user.sid, ALPHA, "inherited-before-the-watermark", 1n)
    );
    expect(predecessor.seq).toBe(99);
    catchup.holdCommit();
    const starting = begin(LONG_OWN, { clock, host, controls: [] }, quietPeriods);
    await until(
      "the registration committed before the merged read",
      () => catchup.registered(user.sid, user.ctx)[0]
    );
    const marker = await until("the registration marker stored", () =>
      jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
        last_by_subj: sessionMailboxSubject(user.sid, user.ctx),
      })
    );
    expect(marker.seq).toBe(100);
    const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
    await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
    try {
      const filler = sessionMailboxSubject(BUDGET, X5.user.ctx);
      const body = new Uint8Array();
      for (let seq = 101; seq < 150; seq += 1) harness.publish(filler, body);
      await settled("the sequence filler published", harness.flush());
      await until("the stream leader holds sequence 149", async () => {
        const { state } = await jsm.streams.info(ENVOY_MAILBOXES_STREAM);
        return state.last_seq === 149;
      });
      await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { filter: filler });
    } finally {
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
    }
    const sibling = await storeCopy(
      cluster,
      harness,
      LONG_SIBLING.user,
      direct(LONG_QUIET, ALPHA, "sibling-after-activation-marker", 2n)
    );
    expect(sibling.seq).toBe(150);
    catchup.readTailSeq(user.sid, user.ctx, sibling.seq);
    expect(catchup.release("register")).toBe(1);
    const session = await settled("the native context's start", starting);
    try {
      await positionWhen(
        harness,
        user,
        "the merged read accounted past the activation marker",
        (position) => position.activated === true && position.accounted_seq === sibling.seq
      );
      await requestsAnswered(clock, quietPeriods);
      const initial = await until("the merged watermark's durable record", () =>
        readPosition(harness, user)
      );
      expect(initial.position).toMatchObject({
        mailbox_seq: marker.seq,
        read_seq: marker.seq,
        accounted_seq: sibling.seq,
        accounted_at: at(CATCHUP_START_MS),
      });
      expect(catchup.requestsOf("catchup", user)[0]?.request).toMatchObject({ read_seq: 0 });
      expect(
        catchup
          .requestsOf("catchup", user)
          .filter((record) => record.request !== undefined && "read_seq" in record.request)
      ).toHaveLength(1);
      catchup.readTailSeq(user.sid, user.ctx, marker.seq);
      catchup.retentionAge(user.sid, user.ctx, 72 * HOUR_MS);
      const unrelated = await storeCopy(
        cluster,
        harness,
        X5.user,
        direct(BUDGET, ALPHA, "outside-the-quiet-session", 3n)
      );
      expect(unrelated.seq).toBeGreaterThan(sibling.seq);
      catchup.tailSeq(user.sid, user.ctx, unrelated.seq);
      const reads = catchup.requestsOf("catchup", user).length;
      let previous = initial;
      for (let tick = 1; tick <= 120; tick += 1) {
        catchupNow += heartbeatMs;
        clock.advance(heartbeatMs);
        await until(
          "the heartbeat's own-mailbox read",
          () => catchup.requestsOf("catchup", user).length === reads + tick
        );
        await requestsAnswered(clock, quietPeriods);
        const expectedAt = at(CATCHUP_START_MS + Math.floor(tick / 2) * 2 * heartbeatMs);
        const current = await until("the quiet read's durable position", async () => {
          const position = await readPosition(harness, user);
          return position?.position.accounted_at === expectedAt ? position : undefined;
        });
        expect(current.revision).toBe(initial.revision + Math.floor(tick / 2));
        expect(current.position).toEqual({ ...initial.position, accounted_at: expectedAt });
        expect(catchup.requestsOf("catchup", user)).toHaveLength(reads + tick);
        expect(catchup.requestsOf("catchup", user).at(-1)?.request).toMatchObject({
          mailbox_seq: marker.seq,
        });
        expect(host.reports()).toEqual([]);
        previous = current;
      }
      expect(catchupNow - CATCHUP_START_MS).toBe(80 * HOUR_MS);
      expect(previous.position.accounted_at).toBe(at(catchupNow));
      catchup.tailSeq(user.sid, user.ctx, marker.seq);
      catchup.predecessors(user.sid, [LONG_PREDECESSOR.user.sid]);
      catchup.defer("inherited");
      catchupNow += heartbeatMs;
      clock.advance(heartbeatMs);
      await until(
        "the inherited read answered below the context's watermark",
        () => catchup.requestsOf("inherited", user).length === 1
      );
      expect(predecessor.seq).toBeLessThan(previous.position.accounted_seq);
      const beforeInherited = await until("the watermark before the inherited answer", () =>
        readPosition(harness, user)
      );
      expect(beforeInherited).toEqual(previous);
      await until(
        "the heartbeat's presence write answered",
        () => !clock.pending().some((timer) => timer.ms === quietPeriods.requestTimeoutMs)
      );
      catchupNow += HOUR_MS - heartbeatMs;
      clock.advance(HOUR_MS - heartbeatMs);
      expect(catchup.release("inherited")).toBe(1);
      await until("the inherited copy handled", () =>
        answered(host, user.sid, predecessor.digest).includes("applied")
      );
      await requestsAnswered(clock, quietPeriods);
      expect(
        catchup.predecessorProgress(user.sid, user.ctx, LONG_PREDECESSOR.user.sid)?.sentThrough
      ).toBe(predecessor.seq);
      const inherited = await until("the watermark after the inherited answer", () =>
        readPosition(harness, user)
      );
      expect(inherited).toEqual(beforeInherited);
      expect(catchup.requestsOf("catchup", user)).toHaveLength(reads + 120);
      expect(host.reports()).toEqual([]);
    } finally {
      await session.close();
    }
  });

  test("a change of scope takes its registration answer's first watermark, and a lost-answer retry keeps it when the captured triple, qualifying contexts and their durable positions stay unchanged", async () => {
    const o = run();
    const old = await begin(O7, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O7.user).length > 0);
    await requestsAnswered(o.clock, periods);
    const earlier = await until("O's durable position", () => readPosition(harness, O7.user));
    catchup.dropCommit();
    // No read answer or clock tick moves either selected position before the retry.
    catchup.hold("catchup");
    const watch = await watchPosition(harness, N7.user);
    try {
      const n = run({ host: o.host });
      const changing = move(old, N7, n);
      const first = await until(
        "N's committed answer",
        () => catchup.registered(FIRST, N7.user.ctx)[0]
      );
      expect(await readPosition(harness, O7.user)).toEqual(earlier);
      expect(await readPosition(harness, N7.user)).toBeUndefined();
      n.clock.advance(periods.catchupAnswerWaitMs);
      await settled("the change of scope", changing);
      expect(catchup.registered(FIRST, N7.user.ctx)[0]).toEqual(first);
      expect(await readPosition(harness, O7.user)).toEqual(earlier);
      const sent = catchup.requestsOf("register", N7.user);
      expect(sent).toHaveLength(3);
      expect(sent[1]?.request?.request_id).toBe(sent[2]?.request?.request_id as string);
      expect(changeOf(sent[1])).toMatch(/^[0-9a-f]{32}$/);
      expect(changeOf(sent[2])).toBe(changeOf(sent[1]));
      expect(changeOf(sent[1])).not.toBe(changeOf(sent[0]));
      expect(catchup.registered(FIRST, N7.user.ctx)).toHaveLength(1);
      const given = {
        accounted_seq: earlier.position.accounted_seq,
        accounted_at: earlier.position.accounted_at,
      };
      expect(first).toMatchObject(given);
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

  test("a lost-answer retry and tail registration recompute from changed qualifying durable positions while keeping the captured triple", async () => {
    const o = run();
    const old = await begin(O13, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O13.user).length > 0);
    await requestsAnswered(o.clock, periods);
    catchup.dropCommit();
    catchup.hold("catchup");
    const watch = await watchPosition(harness, N13.user);
    try {
      const n = run({ host: o.host });
      const changing = move(old, N13, n);
      const first = await until(
        "N's lost committed answer",
        () => catchup.registered(RECOMPUTED, N13.user.ctx)[0]
      );
      const earlier = await until("O's selected position", () => readPosition(harness, O13.user));
      const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
      const changed = {
        accounted_seq: 0,
        accounted_at: formatNatsTimeStamp(BigInt(CATCHUP_START_MS - HOUR_MS) * 1_000_000n),
      };
      const revision = await kv.update(
        envoyNativePositionKey(RECOMPUTED, O13.user.ctx),
        encodeEnvoyNativePosition({ ...earlier.position, ...changed }),
        earlier.revision
      );
      n.clock.advance(periods.catchupAnswerWaitMs);
      await settled("the change with the current answer", changing);
      const retried = catchup.registered(RECOMPUTED, N13.user.ctx)[0];
      expect(retried).toEqual({ ...first, ...changed });
      expect(retried).not.toEqual(first);
      expect(catchup.registered(RECOMPUTED, N13.user.ctx)).toHaveLength(1);
      const sent = catchup.requestsOf("register", N13.user);
      expect(changeOf(sent[2])).toBe(changeOf(sent[1]));
      expect(sent[2]?.request?.request_id).toBe(sent[1]?.request?.request_id);
      await until("N installs the retry's current watermark", () =>
        watch.writes.find(
          (write) =>
            write.outcome === "registered" &&
            write.accounted_seq === changed.accounted_seq &&
            write.accounted_at === changed.accounted_at
        )
      );
      const tailFirst = {
        accounted_seq: 0,
        accounted_at: formatNatsTimeStamp(BigInt(CATCHUP_START_MS - 2 * HOUR_MS) * 1_000_000n),
      };
      await kv.update(
        envoyNativePositionKey(RECOMPUTED, O13.user.ctx),
        encodeEnvoyNativePosition({ ...earlier.position, ...tailFirst }),
        revision
      );
      async function tailRegistrationAnswer() {
        const reply = await harness.request(
          sessionServiceSubject("tail", RECOMPUTED, N13.user.ctx),
          encodeCatchup("CatchupTailRequest", { request_id: randomId128() })
        );
        const tail = decodeCatchup("CatchupTailAnswer", reply.string());
        if (!("result" in tail)) throw new Error("the tail returned no registered result");
        return tail.result.registration;
      }
      expect(await tailRegistrationAnswer()).toMatchObject({
        change: first.commit.change,
        seq: first.commit.registration_seq,
        stream: first.commit.registration_stream,
        watermark: {
          mailbox_stream_id: first.mailbox_stream_id,
          ...first.commit.watermark,
        },
        ...tailFirst,
      });
      await kv.put(
        envoyNativePositionKey(RECOMPUTED, O13.user.ctx),
        encodeEnvoyNativePosition({
          ...earlier.position,
          accounted_seq: first.commit.watermark.seq + 1,
          accounted_at: formatNatsTimeStamp(BigInt(catchupNow + HOUR_MS) * 1_000_000n),
        })
      );
      expect(await tailRegistrationAnswer()).toMatchObject({
        accounted_seq: first.commit.watermark.seq,
        accounted_at: first.commit.watermark.at,
      });
      for (const invalid of [
        { ...earlier.position, accounted_seq: 0, accounted_at: undefined },
        { ...earlier.position, mailbox_stream_id: randomId128() },
      ]) {
        await kv.put(
          envoyNativePositionKey(RECOMPUTED, O13.user.ctx),
          encodeEnvoyNativePosition(invalid)
        );
        const unknown = await tailRegistrationAnswer();
        expect(unknown.accounted_seq).toBe(0);
        expect(unknown.accounted_at).toBeUndefined();
      }
      await kv.delete(envoyNativePositionKey(RECOMPUTED, O13.user.ctx));
      const missing = await tailRegistrationAnswer();
      expect(missing.accounted_seq).toBe(0);
      expect(missing.accounted_at).toBeUndefined();
      await kv.put(
        envoyNativePositionKey(RECOMPUTED, O13.user.ctx),
        encodeEnvoyNativePosition(earlier.position)
      );
      const own = await until("N's position before its next registration", () =>
        readPosition(harness, N13.user)
      );
      catchup.leaveUnmarked(RECOMPUTED, N13.user.ctx);
      const request = decodeCatchup("CatchupRegisterRequest", JSON.stringify(sent[1]?.request));
      const nextReply = await harness.request(
        sessionServiceSubject("register", RECOMPUTED, N13.user.ctx),
        encodeCatchup("CatchupRegisterRequest", {
          ...request,
          request_id: randomId128(),
          change: randomId128(),
        })
      );
      const next = decodeCatchup("CatchupRegisterResult", nextReply.string());
      expect(next).toMatchObject({
        accounted_seq: own.position.accounted_seq,
        accounted_at: own.position.accounted_at,
      });
      await kv.update(
        envoyNativePositionKey(RECOMPUTED, N13.user.ctx),
        encodeEnvoyNativePosition({
          ...own.position,
          accounted_seq: 0,
          accounted_at: undefined,
        }),
        own.revision
      );
      const ownWithoutTime = await tailRegistrationAnswer();
      expect(ownWithoutTime.accounted_seq).toBe(0);
      expect(ownWithoutTime.accounted_at).toBeUndefined();
    } finally {
      watch.stop();
      catchup.release("catchup");
    }
  });

  test("a registration answered with no accounted_at makes N's first read report a retention gap at captured tail + 1 above tail_seq; no mailbox_seq or read_seq moves with it", async () => {
    const o = run();
    const old = await begin(O8, o);
    await until("O's first read", () => catchup.requestsOf("catchup", O8.user).length > 0);
    await requestsAnswered(o.clock, periods);
    catchup.holdCommit();
    catchup.watermark(GAP, N8.user.ctx, { accounted_seq: 0 });
    const watch = await watchPosition(harness, N8.user);
    try {
      const n = run({ host: o.host });
      const changing = move(old, N8, n);
      await until("N's registration committed", () => catchup.registered(GAP, N8.user.ctx)[0]);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const marker = await until("N's registration marker stored", () =>
        jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
          last_by_subj: sessionMailboxSubject(GAP, N8.user.ctx),
        })
      );
      const outside = await storeCopy(
        cluster,
        harness,
        X5.user,
        direct(BUDGET, ALPHA, "after-the-gap-context-marker", 1n)
      );
      catchup.readTailSeq(GAP, N8.user.ctx, marker.seq);
      const { identity, tail } = await mailboxesState(jsm);
      expect(tail).toBe(outside.seq);
      expect(tail).toBeGreaterThan(marker.seq);
      expect(catchup.release("register")).toBe(1);
      await settled("the change of scope", changing);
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
      expect(gap.key).toBe(
        `session ${sessionMailboxSubject(GAP, N8.user.ctx)} ${identity} retention ${tail + 1}`
      );
      const beforeGap = watch.writes[watch.writes.indexOf(gapped) - 1];
      expect(gapped).toEqual({ ...beforeGap, outcome: "gap" });
      expect(gapped).toMatchObject({ mailbox_seq: marker.seq, read_seq: marker.seq });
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

  test("an excluded sibling's sole retention gap after activation holds later own delivery and completed-read accounting until the host applies it", async () => {
    const before = await storeCopy(
      cluster,
      harness,
      N14.user,
      direct(EXCLUDED_GAP, ALPHA, "before-activation", 1n)
    );
    const firstAt = formatNatsTimeStamp(BigInt(catchupNow - HOUR_MS) * 1_000_000n);
    catchup.watermark(EXCLUDED_GAP, N14.user.ctx, {
      accounted_seq: before.seq,
      accounted_at: firstAt,
    });
    catchup.retentionAge(EXCLUDED_GAP, N14.user.ctx, HOUR_MS);
    catchup.holdCommit();
    catchup.hold("catchup");
    const watch = await watchPosition(harness, N14.user);
    const n = run();
    const deliveries: NativeCopy[] = [];
    const handle = n.host.handle;
    n.host.handle = (copy) => {
      deliveries.push(copy);
      return handle(copy);
    };
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
    try {
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
      const starting = begin(N14, n);
      await until(
        "the registration committed before its merged read",
        () => catchup.registered(EXCLUDED_GAP, N14.user.ctx)[0]
      );
      const marker = await until("the activation marker stored", () =>
        jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, {
          last_by_subj: sessionMailboxSubject(EXCLUDED_GAP, N14.user.ctx),
        })
      );
      const [sibling, own] = await storeTwins(
        direct(EXCLUDED_GAP, BRAVO, "after-activation", 2n),
        X14,
        N14
      );
      if (sibling === undefined || own === undefined) throw new Error("the twins were not stored");
      expect(before.seq).toBeLessThan(marker.seq);
      expect(marker.seq).toBeLessThan(sibling.seq);
      expect(sibling.seq).toBeLessThan(own.seq);
      const identity = await cluster.mailboxStreamId();
      const key = `session ${sessionMailboxSubject(EXCLUDED_GAP, X14.user.ctx)} ${identity} retention ${sibling.seq}`;
      n.host.holdCalls([key]);
      expect(catchup.release("register")).toBe(1);
      const session = await settled("the native context's start", starting);
      const read = await until(
        "the selected merged read",
        () => catchup.requestsOf("catchup", N14.user)[0]
      );
      expect(read.request).toMatchObject({ mailbox_stream_id: identity, read_seq: 0 });
      await until("the excluded sibling's gap held at the host", () =>
        n.host.heldCalls().includes(key)
      );
      expect(catchup.release("catchup")).toBe(1);
      await requestsAnswered(n.clock, periods);
      await fence(harness, EXCLUDED_GAP, n.controls);
      expect(session.counters().frames.after_activation).toBe(1);
      const activated = await positionWhen(
        harness,
        N14.user,
        "the own marker's durable activation",
        (position) => position.activated === true && position.mailbox_seq === marker.seq
      );
      expect(activated).toMatchObject({
        mailbox_seq: marker.seq,
        read_seq: marker.seq,
        source_stream_id: SOURCE_STREAM,
        source_seq: 1,
        accounted_seq: before.seq,
      });
      expect(activated.accounted_at).toBe(firstAt);
      expect(called(n.host, EXCLUDED_GAP)).toEqual([before.digest]);
      expect(n.host.reports().filter((report) => report.mailbox === "session")).toEqual([
        expect.objectContaining({
          subject: sessionMailboxSubject(EXCLUDED_GAP, X14.user.ctx),
          mailboxStreamId: identity,
          kind: "retention",
          firstSeq: BigInt(sibling.seq),
        }),
      ]);
      expect(watch.writes.every((write) => write.accounted_seq === before.seq)).toBe(true);
      n.host.answerHeld(key, "wait");
      await until("the gap retry armed after wait", () =>
        n.clock.pending().some((timer) => timer.ms === periods.hostRetryMs)
      );
      expect(answered(n.host, EXCLUDED_GAP, key)).toEqual(["wait"]);
      expect(called(n.host, EXCLUDED_GAP)).toEqual([before.digest]);
      expect((await readPosition(harness, N14.user))?.position).toEqual(activated);
      n.host.holdCalls(false);
      n.clock.advance(periods.hostRetryMs);
      const accounted = await until("the completed read's accounting after the gap", () =>
        watch.writes.find((write) => write.accounted_seq === own.seq)
      );
      const gapped = await until("the gap's durable write", () =>
        watch.writes.find((write) => write.outcome === "gap")
      );
      const handled = await until("the own copy's durable write", () =>
        watch.writes.find((write) => write.outcome === "handled" && write.mailbox_seq === own.seq)
      );
      expect(gapped).toEqual({ ...activated, outcome: "gap" });
      expect(handled).toMatchObject({
        mailbox_seq: own.seq,
        read_seq: own.seq,
        source_stream_id: SOURCE_STREAM,
        source_seq: 2,
        accounted_seq: before.seq,
      });
      expect(accounted).toEqual({
        ...handled,
        outcome: "accounted",
        accounted_seq: own.seq,
        accounted_at: formatNatsTimeStamp(BigInt(catchupNow) * 1_000_000n),
      });
      expect(watch.writes.indexOf(gapped)).toBeLessThan(watch.writes.indexOf(handled));
      expect(watch.writes.indexOf(handled)).toBeLessThan(watch.writes.indexOf(accounted));
      expect(deliveries.map((copy) => [copy.mailbox.subject, copy.mailbox.sequence])).toEqual([
        [sessionMailboxSubject(EXCLUDED_GAP, N14.user.ctx), BigInt(before.seq)],
        [sessionMailboxSubject(EXCLUDED_GAP, N14.user.ctx), BigInt(own.seq)],
      ]);
      expect(called(n.host, EXCLUDED_GAP)).toEqual([before.digest, own.digest]);
      expect(
        n.host
          .events()
          .filter((event) => event.item === "gap" || event.item === "copy")
          .filter((event) => event.step === "answered")
          .map((event) => [event.item, event.key, event.outcome])
      ).toEqual([
        ["copy", before.digest, "applied"],
        ["gap", key, "wait"],
        ["gap", key, "applied"],
        ["copy", own.digest, "applied"],
      ]);
      expect(catchup.requestsOf("catchup", N14.user)).toHaveLength(1);
    } finally {
      n.host.holdCalls(false);
      for (const key of n.host.heldCalls()) n.host.answerHeld(key);
      catchup.release("register");
      catchup.release("catchup");
      watch.stop();
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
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

  // No later context counts them: the next one's view leaves a copy its scope does not permit out
  // with no item in its place.
  test("the count of the withheld copies of a read is told when a change of scope ends the old context while a copy before them waits for the host", async () => {
    const { sid, ctx } = O15.user;
    const o = run();
    const waiting = await storeCopy(cluster, harness, O15.user, direct(sid, ALPHA, "A1", 1n));
    const withheld = await storeCopy(cluster, harness, O15.user, direct(sid, ALPHA, "A2", 2n));
    catchup.withhold([withheld.seq]);
    o.host.holdCalls(true);
    const old = await begin(O15, o);
    await until("A1's call", () => o.host.heldCalls().length > 0);
    o.host.answerHeld(waiting.digest, "wait");
    await requestsAnswered(o.clock, periods);
    const counts = () => o.host.events().filter((event) => event.item === "withheld");
    expect(counts()).toEqual([]);
    o.host.holdCalls(false);
    await move(old, N15, run({ host: o.host }));
    expect(counts()).toMatchObject([{ key: ctx, count: 1 }]);
  });

  test("a change back to the first access that catch-up answered unavailable, so that it waits to register again, rejects once a second change back replaces it, and the second hands over the session's mail", async () => {
    const { sid } = O16.user;
    const on = run();
    rowDrivesRetries(on.clock);
    const old = await begin(O16, on);
    await until("the first read", () => catchup.requestsOf("catchup", O16.user).length > 0);
    catchup.refuse("register", { refused: "unavailable", retry_after_ms: 60_000 }, 2);
    const refused = async (to: Scoped) => {
      const change = move(old, to, on).then(
        () => undefined,
        (error: unknown) => error
      );
      await until("the refusal", () => catchup.contextRefusals(sid, to.user.ctx).length === 1);
      return { change };
    };
    const away = await refused(N16);
    const back = await refused(O16);
    await settled("the second change back", move(old, O16, on));
    expect(await settled("the first change back", back.change)).toBeInstanceOf(Error);
    expect(await settled("the change away", away.change)).toBeInstanceOf(Error);
    const copy = await storeCopy(cluster, harness, O16.user, direct(sid, ALPHA, "A1", 1n));
    await until("its mail", () => called(on.host, sid).includes(copy.digest));
  });

  for (const [how, { o, n }] of Object.entries(HELD_LETTER)) {
    test(`a change of scope while catch-up answers the old context's dead letter ${how} ends two heartbeats after its start: the position never passes the copy, and the new context meets it again and stores its dead letter`, async () => {
      const { sid } = o.user;
      const on = run();
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const watch = await watchPosition(harness, o.user);
      const asked = (each: Scoped) => catchup.requestsOf("deadletter", each.user);
      const unlisted = how.includes("outside");
      try {
        if (unlisted) catchup.defer("deadletter");
        else catchup.refuse("deadletter", { code: "other_project" }, 2);
        const refused = await storeCopy(cluster, harness, o.user, {
          ...direct(sid, ALPHA, "refused", 1n),
          envelope: new TextEncoder().encode("a message that is no JSON"),
        });
        const old = await begin(o, on);
        const refusals = (times: number) =>
          until(`answer ${times}`, () => {
            const { inbox, deadLetterHolds } = old.counters();
            return (unlisted ? inbox.undecodable_answer : deadLetterHolds.other_project) === times;
          });
        const request = await until("the dead letter", () => asked(o)[0]);
        if (unlisted) answerUnlisted(harness, request);
        await refusals(1);
        const owed = requestsWaiting(on.clock, periods);
        let ended = false;
        const change = move(old, n, on).finally(() => {
          ended = true;
        });
        await until("N registered", () => catchup.requestsOf("tail", n.user).length > 0);
        await requestsAnswered(on.clock, periods, owed);
        on.clock.advance(2 * periods.heartbeatMs - 1);
        // An answer of no listed code leaves its request waiting, longer than the two heartbeats.
        if (!unlisted) await refusals(2);
        await harness.flush();
        expect(ended).toBe(false);
        expect(asked(n)).toEqual([]);
        on.clock.advance(1);
        await settled("the change", change);
        await until("N's dead letter", () => catchup.deadLettersOf(n.user).length === 1);
        expect(asked(o)).toHaveLength(unlisted ? 1 : 2);
        expect(catchup.deadLettersOf(o.user)).toEqual([]);
        expect(called(on.host, sid)).toEqual([]);
        expect(watch.writes.filter((write) => write.read_seq >= refused.seq)).toEqual([]);
      } finally {
        watch.stop();
        errors.mockRestore();
      }
    });
  }
});
