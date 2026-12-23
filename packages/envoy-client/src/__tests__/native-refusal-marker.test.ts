import { afterEach, describe, expect, test } from "bun:test";
import type { EnvoyNativePosition } from "@legion/contracts/envoy-native";
import {
  ENVOY_MAILBOXES_STREAM,
  FANOUT_MSG_ID_PREFIX,
  NATS_MSG_ID_HEADER,
  NATS_STREAM_HEADER,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  mailboxesState,
  msgHeaders,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  nativeClusterEnabled,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { republished } from "../../test/native/frame-builders";
import {
  answered,
  type HostEvent,
  type HostStandIn,
  hostStandIn,
  type RefusalAnswer,
  shown,
} from "../../test/native/host-stand-in";
import {
  clusterHooks,
  fence,
  observe,
  observedEach,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  type StoredCopy,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  storedPredecessor,
  watchPosition,
} from "../../test/native/session-harness";
import { type NativePeriods, nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import { type AgentStreamControl, headerEntries, type NativeSession } from "../native/session";

// A session mailbox's refusal marker, fan-out's count of the copies to that mailbox it refused, on
// the three-server cluster with the catch-up stand-in and a host whose durable record is a file and
// whose answers to a marker's notice a row names, a wait or a throw answering every copy call
// `wait` until the marker's next call: case (4) of the withheld-and-term check, one row for each
// run, and a row that gives one marker the same id live, live after fan-out deleted it and in a
// catch-up read. The library takes a marker only from a frame of ENVOY_MAILBOXES, takes the next
// copy live whether its Nats-Last-Sequence names the marker or the marker's own predecessor, hands
// it to the host through `refusedCopies` under the marker id it computes from the frame, among the
// copies' calls and under their wait rule, and writes `accounted` past it, or lets a predecessor's
// progress pass it, only once the host answered. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 src/__tests__/native-refusal-marker.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-refusal-host");

const LIVE = sessionUser("sess-refusal-live");
const DELETED = sessionUser("sess-refusal-deleted");
const LOST = sessionUser("sess-refusal-lost");
const ALREADY = sessionUser("sess-refusal-already");
const ERROR = sessionUser("sess-refusal-error");
const FORGED = sessionUser("sess-refusal-forged");
const CATCHUP = sessionUser("sess-refusal-catchup");
const PREDECESSOR = sessionUser("sess-refusal-predecessor");
/** PREDECESSOR's predecessor: a mailbox of a session of the same principal, with no user of its
 *  own. */
const PRIOR = sessionUser("sess-refusal-prior");
const PATHS = sessionUser("sess-refusal-paths");

const DAY_MS = 24 * 60 * 60 * 1000;
/** A retry period no other wait of the session arms, so a row reads the host's retry by its
 *  length, and shorter than the heartbeat, so no tail check reads catch-up during it. */
const periods = nativePeriods({ hostRetryMs: 4_321 });
/** The predecessor run's: a heartbeat within the retry period, so a tail check reports the
 *  predecessor's progress while its marker waits, and no presence put. */
const PREDECESSOR_PERIODS = nativePeriods({
  heartbeatMs: 60_000,
  presenceMs: DAY_MS,
  hostRetryMs: 75_000,
});

/** The refusals a marker counts unless a row names another count and first time. */
const FIRST_MS = 1_799_999_000_000n;
const LAST_MS = 1_799_999_500_000n;

/** What the host's notice of a marker on `mailbox` counting `count` from `firstMs` names. */
function notice(mailbox: string, count = 3n, firstMs = FIRST_MS) {
  return {
    subject: mailbox,
    count: `${count}`,
    firstMs: `${firstMs}`,
    lastMs: `${LAST_MS}`,
    limit: "copies",
  };
}

/** The host's calls of `sid`, a copy's by its digest and a refusal marker's by its id, from its
 *  `from`th event on. */
function calls(host: HostStandIn, sid: string, from = 0): string[] {
  return host
    .events()
    .slice(from)
    .filter(
      (event) =>
        event.session === sid &&
        event.step === "called" &&
        (event.item === "copy" || event.item === "refusal")
    )
    .map((event) => event.key);
}

/** The refusal notices `host` was called with for `sid`. */
function refusalCalls(host: HostStandIn, sid: string): HostEvent[] {
  return host
    .events()
    .filter(
      (event) => event.session === sid && event.item === "refusal" && event.step === "called"
    );
}

/** Where in `host`'s events `key` of `sid` first took `step` with `outcome`, or -1. */
function stepAt(
  host: HostStandIn,
  sid: string,
  key: string,
  step: HostEvent["step"],
  outcome?: string
): number {
  return host
    .events()
    .findIndex(
      (event) =>
        event.session === sid &&
        event.key === key &&
        event.step === step &&
        (outcome === undefined || event.outcome === outcome)
    );
}

/** Where in `host`'s events `key` of `sid` last took `step`, or -1. */
function lastStepAt(host: HostStandIn, sid: string, key: string, step: HostEvent["step"]): number {
  const events = host.events();
  for (let at = events.length - 1; at >= 0; at -= 1) {
    const event = events[at] as HostEvent;
    if (event.session === sid && event.key === key && event.step === step) return at;
  }
  return -1;
}

/**
 * What every run but Forged and Predecessor passes on: copy 20 applied once, then one notice for
 * each of the marker's `answers` (a throw is one), each naming the mailbox, the marker id fan-out
 * wrote, count 3, the two times and the limit, then copy 22 applied once and copy 23, if given,
 * once after it; no gap; and no position record at the marker's sequence with a copy's or a gap's
 * outcome.
 */
function expectRun(
  host: HostStandIn,
  user: NativeSessionUser,
  run: {
    readonly c20: StoredCopy;
    readonly marker: { readonly seq: number; readonly id: string };
    readonly answers: readonly ("applied" | "already-applied" | "wait" | "throw")[];
    readonly c22: StoredCopy;
    readonly c23?: StoredCopy;
    readonly writes: readonly EnvoyNativePosition[];
  }
): void {
  const { sid } = user;
  const { c20, marker, answers, c22, c23, writes } = run;
  const mailbox = sessionMailboxSubject(user.sid, user.ctx);
  expect(answered(host, sid, c20.digest)).toEqual(["applied"]);
  expect(refusalCalls(host, sid)).toEqual(
    answers.map(() => expect.objectContaining({ key: marker.id, refusal: notice(mailbox) }))
  );
  expect(answered(host, sid, marker.id)).toEqual(answers.filter((answer) => answer !== "throw"));
  expect(
    host.events().filter((event) => event.key === marker.id && event.step === "threw")
  ).toHaveLength(answers.filter((answer) => answer === "throw").length);
  expect(stepAt(host, sid, c20.digest, "answered", "applied")).toBeLessThan(
    stepAt(host, sid, marker.id, "called")
  );
  for (const later of c23 === undefined ? [c22] : [c22, c23]) {
    expect(answered(host, sid, later.digest).filter((answer) => answer !== "wait")).toEqual([
      "applied",
    ]);
  }
  expect(lastStepAt(host, sid, marker.id, "answered")).toBeLessThan(
    stepAt(host, sid, c22.digest, "answered", "applied")
  );
  if (c23 !== undefined) {
    expect(stepAt(host, sid, c22.digest, "answered", "applied")).toBeLessThan(
      stepAt(host, sid, c23.digest, "answered", "applied")
    );
  }
  expect(host.events().filter((event) => event.session === sid && event.item === "gap")).toEqual(
    []
  );
  expect(
    writes.filter(
      (write) =>
        write.mailbox_seq === marker.seq &&
        ["handled", "repeat", "refused", "gap"].includes(write.outcome)
    )
  ).toEqual([]);
}

describe.skipIf(!nativeClusterEnabled)("a session mailbox's refusal marker", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [LIVE, DELETED, LOST, ALREADY, ERROR, FORGED, CATCHUP, PREDECESSOR, PATHS],
  });
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;

  const open = clusterHooks(cluster, {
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
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** A session of `user` on a driven clock with a host of its own that answers the marker's
   *  notices as `answers` name, dialing the harness's server alone so a fence through it follows
   *  every frame the session was sent before. */
  async function begin(
    user: NativeSessionUser,
    options: { readonly answers?: readonly RefusalAnswer[]; readonly periods?: NativePeriods } = {}
  ) {
    const clock = drivenClock(START_MS);
    const stand = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    stand.answerRefusals(options.answers ?? []);
    const controls: AgentStreamControl[] = [];
    const session = await startSession({
      cluster,
      user,
      clock,
      host: stand,
      periods: options.periods ?? periods,
      controls,
      servers: [serverOf(harness)],
    });
    sessions.push(session);
    return { clock, stand, controls, session };
  }

  /** `begin`, once the context passed its activation point, with the catch-up reads it sent so
   *  far. */
  async function activated(
    user: NativeSessionUser,
    options: { readonly answers?: readonly RefusalAnswer[]; readonly periods?: NativePeriods } = {}
  ) {
    const run = await begin(user, options);
    await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
    return { ...run, reads: catchup.requestsOf("catchup", user).length };
  }

  /** Stores a refusal marker on `user`'s mailbox, counting `count` refusals from `firstMs`, under
   *  a retry nonce when `again`, as fan-out stores the same marker again, and returns its sequence
   *  and the marker id fan-out wrote in its `Nats-Msg-Id`. */
  async function storeRefusal(
    user: NativeSessionUser,
    options: { readonly count?: bigint; readonly firstMs?: bigint; readonly again?: boolean } = {}
  ) {
    const seq = await storeFanoutMarker(harness, {
      kind: "refusal",
      mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
      refusalCount: options.count ?? 3n,
      refusalFirstMs: options.firstMs ?? FIRST_MS,
      refusalLastMs: LAST_MS,
      refusalLimit: "copies",
      ...(options.again === true ? { nonce: randomId128() } : {}),
    });
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const stored = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq });
    const msgId = stored?.header?.get(NATS_MSG_ID_HEADER) ?? "";
    expect(msgId.startsWith(FANOUT_MSG_ID_PREFIX)).toBe(true);
    const [id] = msgId.slice(FANOUT_MSG_ID_PREFIX.length).split(":");
    return { seq, id: id as string };
  }

  /** Deletes the message at `seq` from ENVOY_MAILBOXES, as fan-out deletes a refusal marker once
   *  the session's handled position passed it. */
  async function deleteStored(seq: number): Promise<void> {
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    expect(await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, seq)).toBe(true);
  }

  /** Waits until the host's retry is armed on `clock`, once every call it ends settled. */
  async function retryArmed(clock: DrivenClock, retryMs = periods.hostRetryMs): Promise<void> {
    await until("the host retry armed", () =>
      clock.pending().some((timer) => timer.ms === retryMs)
    );
  }

  /** Stores copy 23 after the marker's wait or error, and checks that its call does not start and
   *  mailbox_seq stays at copy 20 before the retry period ends. */
  async function copyDuringRetry(
    run: {
      readonly clock: DrivenClock;
      readonly stand: HostStandIn;
      readonly controls: AgentStreamControl[];
    },
    user: NativeSessionUser,
    c20: StoredCopy
  ): Promise<StoredCopy> {
    const seen = await observe(cluster, open, user);
    const c23 = await storeCopy(cluster, harness, user, { label: "23" });
    await until("copy 23 on the live subject", () => observedEach(seen, [c23.seq]));
    await fence(harness, user.sid, run.controls);
    await retryArmed(run.clock);
    expect(calls(run.stand, user.sid)).not.toContain(c23.digest);
    expect((await readPosition(harness, user))?.position.mailbox_seq).toBe(c20.seq);
    return c23;
  }

  test("Live: the marker answered wait and then applied; copy 23, stored during the wait, starts only after the retry period, behind the marker's next call; no catch-up read", async () => {
    const run = await activated(LIVE, { answers: ["wait"] });
    const watch = await watchPosition(harness, LIVE);
    try {
      const c20 = await storeCopy(cluster, harness, LIVE, { label: "20" });
      const marker = await storeRefusal(LIVE);
      const c22 = await storeCopy(cluster, harness, LIVE, {
        label: "22",
        predecessor: await storedPredecessor(harness, c20.seq),
      });
      expect(c22.previous).toBe(marker.seq);
      await until("the marker answered wait", () =>
        answered(run.stand, LIVE.sid, marker.id).includes("wait")
      );
      const c23 = await copyDuringRetry(run, LIVE, c20);
      const mark = run.stand.events().length;
      run.clock.advance(periods.hostRetryMs);
      await positionWhen(harness, LIVE, "mailbox_seq at copy 23", (p) => p.mailbox_seq === c23.seq);
      expect(calls(run.stand, LIVE.sid, mark)).toEqual([marker.id, c22.digest, c23.digest]);
      expectRun(run.stand, LIVE, {
        c20,
        marker,
        answers: ["wait", "applied"],
        c22,
        c23,
        writes: watch.writes,
      });
      expect(catchup.requestsOf("catchup", LIVE)).toHaveLength(run.reads);
      expect(watch.writes.find((write) => write.read_seq === marker.seq)).toMatchObject({
        outcome: "accounted",
        mailbox_seq: marker.seq,
      });
    } finally {
      watch.stop();
    }
  });

  test("Deleted: fan-out deletes the applied marker once mailbox_seq passed it, so copy 22's Nats-Last-Sequence is copy 20, and copy 22 is taken live with no catch-up read", async () => {
    const run = await activated(DELETED);
    const watch = await watchPosition(harness, DELETED);
    try {
      const c20 = await storeCopy(cluster, harness, DELETED, { label: "20" });
      const marker = await storeRefusal(DELETED);
      await positionWhen(harness, DELETED, "mailbox_seq past the marker", (p) => {
        return p.mailbox_seq === marker.seq;
      });
      await deleteStored(marker.seq);
      const c22 = await storeCopy(cluster, harness, DELETED, {
        label: "22",
        predecessor: await storedPredecessor(harness, c20.seq),
      });
      expect(c22.previous).toBe(c20.seq);
      await positionWhen(harness, DELETED, "mailbox_seq at copy 22", (p) => {
        return p.mailbox_seq === c22.seq;
      });
      expect(calls(run.stand, DELETED.sid)).toEqual([c20.digest, marker.id, c22.digest]);
      expectRun(run.stand, DELETED, {
        c20,
        marker,
        answers: ["applied"],
        c22,
        writes: watch.writes,
      });
      expect(catchup.requestsOf("catchup", DELETED)).toHaveLength(run.reads);
    } finally {
      watch.stop();
    }
  });

  test("Lost republish: copy 20's republish is lost, so the marker arrives naming it before it is held; one catch-up read from mailbox_seq brings it, and the marker's notice comes only after copy 20 is applied", async () => {
    const run = await activated(LOST, { answers: ["wait"] });
    const watch = await watchPosition(harness, LOST);
    try {
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
      const c20 = await storeCopy(cluster, harness, LOST, { label: "20" });
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
      const marker = await storeRefusal(LOST);
      const c22 = await storeCopy(cluster, harness, LOST, {
        label: "22",
        predecessor: await storedPredecessor(harness, c20.seq),
      });
      await until("the marker answered wait", () =>
        answered(run.stand, LOST.sid, marker.id).includes("wait")
      );
      await retryArmed(run.clock);
      expect((await readPosition(harness, LOST))?.position.mailbox_seq).toBe(c20.seq);
      const mark = run.stand.events().length;
      run.clock.advance(periods.hostRetryMs);
      await positionWhen(harness, LOST, "mailbox_seq at copy 22", (p) => p.mailbox_seq === c22.seq);
      expect(calls(run.stand, LOST.sid, mark)).toEqual([marker.id, c22.digest]);
      expectRun(run.stand, LOST, {
        c20,
        marker,
        answers: ["wait", "applied"],
        c22,
        writes: watch.writes,
      });
      const reads = catchup.requestsOf("catchup", LOST).slice(run.reads);
      expect(reads).toHaveLength(1);
      const from = (reads[0]?.request as { readonly mailbox_seq?: number } | undefined)
        ?.mailbox_seq;
      expect(from).toBeLessThan(c20.seq);
    } finally {
      watch.stop();
    }
  });

  test("Already applied: the marker answered already-applied once, and the position goes past it to copy 22 with no further call of it", async () => {
    const run = await activated(ALREADY, { answers: ["already-applied"] });
    const watch = await watchPosition(harness, ALREADY);
    try {
      const c20 = await storeCopy(cluster, harness, ALREADY, { label: "20" });
      const marker = await storeRefusal(ALREADY);
      const c22 = await storeCopy(cluster, harness, ALREADY, {
        label: "22",
        predecessor: await storedPredecessor(harness, c20.seq),
      });
      await positionWhen(harness, ALREADY, "mailbox_seq at copy 22", (p) => {
        return p.mailbox_seq === c22.seq;
      });
      expect(calls(run.stand, ALREADY.sid)).toEqual([c20.digest, marker.id, c22.digest]);
      expectRun(run.stand, ALREADY, {
        c20,
        marker,
        answers: ["already-applied"],
        c22,
        writes: watch.writes,
      });
      expect(catchup.requestsOf("catchup", ALREADY)).toHaveLength(run.reads);
    } finally {
      watch.stop();
    }
  });

  test("Error: the marker's notice throws once and is then applied; copy 23, stored after the error, starts only after the retry period, behind the marker's next call, and nothing passes the marker before it", async () => {
    const run = await activated(ERROR, { answers: ["throw"] });
    const watch = await watchPosition(harness, ERROR);
    try {
      const c20 = await storeCopy(cluster, harness, ERROR, { label: "20" });
      const marker = await storeRefusal(ERROR);
      const c22 = await storeCopy(cluster, harness, ERROR, {
        label: "22",
        predecessor: await storedPredecessor(harness, c20.seq),
      });
      await until("the marker's notice threw", () =>
        run.stand.events().some((event) => event.key === marker.id && event.step === "threw")
      );
      const c23 = await copyDuringRetry(run, ERROR, c20);
      expect(watch.writes.filter((write) => write.read_seq >= marker.seq)).toEqual([]);
      const mark = run.stand.events().length;
      run.clock.advance(periods.hostRetryMs);
      await positionWhen(harness, ERROR, "mailbox_seq at copy 23", (p) => {
        return p.mailbox_seq === c23.seq;
      });
      expect(calls(run.stand, ERROR.sid, mark)).toEqual([marker.id, c22.digest, c23.digest]);
      expectRun(run.stand, ERROR, {
        c20,
        marker,
        answers: ["throw", "applied"],
        c22,
        c23,
        writes: watch.writes,
      });
      expect(catchup.requestsOf("catchup", ERROR)).toHaveLength(run.reads);
    } finally {
      watch.stop();
    }
  });

  test("Forged: once mailbox_seq passed a marker, two frames carrying its marker headers at the next sequence, one with no Nats-Stream and one naming ENVOY_NOTIFICATIONS, are dropped and counted with no call and no position moved, and the genuine marker then stored at that sequence gets its own call", async () => {
    const run = await activated(FORGED);
    const mailbox = sessionMailboxSubject(FORGED.sid, FORGED.ctx);
    const c20 = await storeCopy(cluster, harness, FORGED, { label: "20" });
    const marker = await storeRefusal(FORGED);
    await positionWhen(harness, FORGED, "mailbox_seq past the marker", (p) => {
      return p.mailbox_seq === marker.seq;
    });
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const stored = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: marker.seq });
    const next = (await mailboxesState(jsm)).tail + 1;
    const forged = republished(headerEntries(stored?.header), BigInt(next), BigInt(marker.seq), {
      mailbox,
    });
    const live = sessionLiveSubject(FORGED.sid, FORGED.ctx);
    const before = run.session.counters().frames;
    harness.publish(live, new Uint8Array(), {
      headers: msgHeaders(forged.filter(([name]) => name !== NATS_STREAM_HEADER)),
    });
    harness.publish(live, new Uint8Array(), {
      headers: msgHeaders(
        forged.map(([name, value]) =>
          name === NATS_STREAM_HEADER ? [name, NOTIFICATIONS_STREAM] : [name, value]
        )
      ),
    });
    await fence(harness, FORGED.sid, run.controls);
    expect(run.session.counters().frames).toMatchObject({
      missing_header: before.missing_header + 1,
      wrong_stream: before.wrong_stream + 1,
    });
    expect(refusalCalls(run.stand, FORGED.sid)).toHaveLength(1);
    expect((await readPosition(harness, FORGED))?.position.read_seq).toBe(marker.seq);
    const second = await storeRefusal(FORGED, { count: 1n, firstMs: LAST_MS });
    expect(second.seq).toBe(next);
    await positionWhen(harness, FORGED, "mailbox_seq past the second marker", (p) => {
      return p.mailbox_seq === second.seq;
    });
    expect(calls(run.stand, FORGED.sid)).toEqual([c20.digest, marker.id, second.id]);
    expect(refusalCalls(run.stand, FORGED.sid)).toEqual([
      expect.objectContaining({ key: marker.id, refusal: notice(mailbox) }),
      expect.objectContaining({ key: second.id, refusal: notice(mailbox, 1n, LAST_MS) }),
    ]);
  });

  test("Catch-up: copy 20, the marker and copy 22 come in catch-up frames, the marker's with its refusal headers and no Nats-Msg-Id; the marker answered wait and then applied gets the id fan-out wrote, and is called again before copy 22", async () => {
    const c20 = await storeCopy(cluster, harness, CATCHUP, { label: "20" });
    const marker = await storeRefusal(CATCHUP);
    const c22 = await storeCopy(cluster, harness, CATCHUP, {
      label: "22",
      predecessor: await storedPredecessor(harness, c20.seq),
    });
    const watch = await watchPosition(harness, CATCHUP);
    try {
      const run = await begin(CATCHUP, { answers: ["wait"] });
      await until("the marker answered wait", () =>
        answered(run.stand, CATCHUP.sid, marker.id).includes("wait")
      );
      await retryArmed(run.clock);
      expect((await readPosition(harness, CATCHUP))?.position.mailbox_seq).toBe(c20.seq);
      const mark = run.stand.events().length;
      run.clock.advance(periods.hostRetryMs);
      // The registration's marker, stored after copy 22, activates the context and moves
      // mailbox_seq past it.
      await positionWhen(harness, CATCHUP, "mailbox_seq past copy 22", (p) => {
        return p.mailbox_seq >= c22.seq;
      });
      expect(calls(run.stand, CATCHUP.sid, mark)).toEqual([marker.id, c22.digest]);
      expectRun(run.stand, CATCHUP, {
        c20,
        marker,
        answers: ["wait", "applied"],
        c22,
        writes: watch.writes,
      });
    } finally {
      watch.stop();
    }
  });

  test("Predecessor: an inherited read of a same-principal predecessor's mailbox brings a copy, a refusal marker and a copy; the marker's notice names that mailbox between the copies, is called again after its wait before the later copy, and no progress reported passes it until it is applied", async () => {
    const { sid, ctx } = PREDECESSOR;
    const run = await activated(PREDECESSOR, { answers: ["wait"], periods: PREDECESSOR_PERIODS });
    await requestsAnswered(run.clock, PREDECESSOR_PERIODS);
    catchup.predecessors(sid, [PRIOR.sid]);
    const first = await storeCopy(cluster, harness, PRIOR, { label: "prior-1" });
    const marker = await storeRefusal(PRIOR);
    const last = await storeCopy(cluster, harness, PRIOR, {
      label: "prior-2",
      predecessor: await storedPredecessor(harness, first.seq),
    });
    const heartbeat = () => {
      const due = run.clock.pending().find((timer) => timer.ms === PREDECESSOR_PERIODS.heartbeatMs);
      if (due === undefined) throw new Error("no heartbeat is armed");
      run.clock.advance(due.dueAt - run.clock.now());
    };
    heartbeat();
    await until("the marker answered wait", () =>
      answered(run.stand, sid, marker.id).includes("wait")
    );
    await retryArmed(run.clock, PREDECESSOR_PERIODS.hostRetryMs);
    expect(calls(run.stand, sid)).toEqual([first.digest, marker.id]);
    await requestsAnswered(run.clock, PREDECESSOR_PERIODS);
    heartbeat();
    await until(
      "the tail check's report during the wait",
      () => catchup.predecessorProgress(sid, ctx, PRIOR.sid)?.progress === first.seq
    );
    const mark = run.stand.events().length;
    const retry = run.clock.pending().find((timer) => timer.ms === PREDECESSOR_PERIODS.hostRetryMs);
    run.clock.advance((retry?.dueAt ?? run.clock.now()) - run.clock.now());
    await until("the later copy shown", () => shown(run.stand, sid).includes(last.digest));
    expect(calls(run.stand, sid, mark)).toEqual([marker.id, last.digest]);
    expect(answered(run.stand, sid, marker.id)).toEqual(["wait", "applied"]);
    expect(refusalCalls(run.stand, sid)).toEqual([
      expect.objectContaining({
        key: marker.id,
        refusal: notice(sessionMailboxSubject(PRIOR.sid, PRIOR.ctx)),
      }),
      expect.objectContaining({ key: marker.id }),
    ]);
    await requestsAnswered(run.clock, PREDECESSOR_PERIODS);
    heartbeat();
    await until(
      "the progress past the marker reported",
      () => catchup.predecessorProgress(sid, ctx, PRIOR.sid)?.progress === last.seq
    );
  });

  test("one marker gives the host the same id live, live again once fan-out deleted the marker stored again, and in a catch-up read to the context made again with a host of its own", async () => {
    const mailbox = sessionMailboxSubject(PATHS.sid, PATHS.ctx);
    const first = await activated(PATHS);
    const a = await storeCopy(cluster, harness, PATHS, { label: "a" });
    const marker = await storeRefusal(PATHS);
    const b = await storeCopy(cluster, harness, PATHS, {
      label: "b",
      predecessor: await storedPredecessor(harness, a.seq),
    });
    await positionWhen(harness, PATHS, "the position past b", (p) => p.mailbox_seq === b.seq);
    const again = await storeRefusal(PATHS, { again: true });
    expect(again.id).toBe(marker.id);
    await positionWhen(harness, PATHS, "the position past the marker stored again", (p) => {
      return p.read_seq === again.seq;
    });
    await deleteStored(again.seq);
    const c = await storeCopy(cluster, harness, PATHS, {
      label: "c",
      predecessor: await storedPredecessor(harness, b.seq),
    });
    expect(c.previous).toBe(b.seq);
    await positionWhen(harness, PATHS, "the position past c", (p) => p.mailbox_seq === c.seq);
    expect(calls(first.stand, PATHS.sid)).toEqual([
      a.digest,
      marker.id,
      b.digest,
      marker.id,
      c.digest,
    ]);
    expect(answered(first.stand, PATHS.sid, marker.id)).toEqual(["applied", "already-applied"]);
    expect(catchup.requestsOf("catchup", PATHS)).toHaveLength(first.reads);
    await first.session.close();
    const read = await storeRefusal(PATHS, { again: true });
    const second = await begin(PATHS);
    await positionWhen(harness, PATHS, "the position past the marker read again", (p) => {
      return p.read_seq >= read.seq;
    });
    expect(calls(second.stand, PATHS.sid)).toEqual([marker.id]);
    for (const stand of [first.stand, second.stand]) {
      for (const event of refusalCalls(stand, PATHS.sid)) {
        expect(event).toMatchObject({ key: marker.id, refusal: notice(mailbox) });
      }
    }
  });
});
