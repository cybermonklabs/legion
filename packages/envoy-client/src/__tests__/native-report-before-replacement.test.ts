import { afterEach, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { agentSubject, issueReloadHints, SUBJECT_MAX_BYTES } from "@legion/contracts";
import {
  CATCHUP_LIMITS,
  type CatchupRegisterRequest,
  type EnvoyContextBinding,
  encodeCatchup,
  envoyContextCkey,
  gapChallengeRecordKey,
  gapLossRecordKey,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import {
  bindingTime,
  type CatchupRequestRecord,
  type CatchupStandIn,
  catchupStandIn,
  changeOf,
} from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import {
  type HostCrashPoint,
  type HostStandIn,
  hostStandIn,
} from "../../test/native/host-stand-in";
import {
  clusterHooks,
  PROJECT,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
} from "../../test/native/session-harness";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativeSession } from "../native/session";

// R5 on the three-server cluster with the catch-up stand-in and a host stand-in that records each
// report and answers success only once it recorded it, and answers contextIsNew `new` only when its
// minting, its age, the challenge's generation_seen and no begun registration allow it: no
// recovery state is replaced before the host reported it, or answered `new` over a missing head;
// each challenge's report names the context and the binding's record key, and is asked again after
// `wait`, a throw or no answer; the registration again goes under a new change id with
// `acknowledges`; a missing head (no value, or the creation record a registration in parts
// writes) asks contextIsNew first, and any other unknown challenge is reported without asking;
// and a `context_unknown` marker, in a context's own mailbox or through another context's merged
// view, is reported for the context it names, keyed by its loss, with that context's applied
// follows. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 src/__tests__/native-report-before-replacement.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-report-before-replacement-host");

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat or presence put falls inside a row's moves of the clock unless it means one. */
const periods = nativePeriods({
  heartbeatMs: DAY_MS,
  presenceMs: DAY_MS,
  hostAnswerWaitMs: 30_000,
});

/** Follows whose reload lists differ: an event filter of one project each. */
const SEED = "notifications.dispatch.issue.QA.*.comment.created";
const COMMITTED = "notifications.dispatch.issue.OPS.*.comment.created";
const PENDING = "notifications.dispatch.issue.HOLD.*.comment.created";

/** A token whose authority spans three parts, so a registration goes in parts. */
const LARGE_TOKEN: TokenAnswer = {
  ...TOKEN,
  projects: Array.from({ length: 45_000 }, (_, i) => `P${String(i).padStart(9, "0")}`),
};
/** 256 topics of the longest subject, each byte past its prefix one JSON writes as two. */
const LARGE_TOPICS = Array.from({ length: CATCHUP_LIMITS.topics }, (_, i) => {
  const prefix = `notifications.${String(i).padStart(3, "0")}.`;
  return prefix + '"'.repeat(SUBJECT_MAX_BYTES - prefix.length);
});
/** A second context's token in a session: another project list. */
const SIBLING_TOKEN: TokenAnswer = { ...TOKEN, projects: ["INFRA", "OPS"] };

const START = sessionUser("sess-rbr-start");
const REORDERED = sessionUser("sess-rbr-reordered");
const REBOUND = sessionUser("sess-rbr-rebound");
const HISTORY = sessionUser("sess-rbr-history");
const MINTED = sessionUser("sess-rbr-minted");
const UNMINTED = sessionUser("sess-rbr-unminted");
const AGED = sessionUser("sess-rbr-aged");
const ASKED = sessionUser("sess-rbr-asked");
const KEPT = sessionUser("sess-rbr-kept");
const COLLECTED = sessionUser("sess-rbr-collected");
const FULL = sessionUser("sess-rbr-full");
const CRASHES = (
  ["before-effect", "after-effect-before-record", "after-record-before-receipt"] as const
).map((point) => ({ point, user: sessionUser(`sess-rbr-crash-${point}`) }));
const COMMIT_LOST = sessionUser("sess-rbr-commit-lost");
const PARTS = { sid: "sess-rbr-parts", ctx: tokenAnswerContextId(LARGE_TOKEN, "sess-rbr-parts") };
const UNFOLLOWED = sessionUser("sess-rbr-unfollowed");
const RELOAD = sessionUser("sess-rbr-reload");
const LOSS_C = sessionUser("sess-rbr-loss");
const LOSS_A: NativeSessionUser = {
  sid: LOSS_C.sid,
  ctx: tokenAnswerContextId(SIBLING_TOKEN, LOSS_C.sid),
};

/** The SHA-256 of `text`'s UTF-8 bytes, as a binding names a head's state. */
function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

/** A loss identity of 64 lowercase hexadecimal characters. */
function lossOf(digit: string): string {
  return digit.repeat(64);
}

describe.skipIf(!nativeClusterEnabled)("report before replacement in a native session", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      START,
      REORDERED,
      REBOUND,
      HISTORY,
      MINTED,
      UNMINTED,
      AGED,
      ASKED,
      KEPT,
      COLLECTED,
      FULL,
      ...CRASHES.map(({ user }) => user),
      COMMIT_LOST,
      PARTS,
      UNFOLLOWED,
      RELOAD,
      LOSS_C,
      LOSS_A,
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
    catchup.generationSeen(bindingTime(0));
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** `user`'s session on a driven clock, its host following `follows` (SEED unless given) and
   *  minting the session id unless told not to; `prepare` sets the host up before the start. */
  async function begin(
    user: NativeSessionUser,
    options: {
      readonly follows?: readonly string[];
      readonly minted?: false;
      readonly token?: TokenAnswer;
      readonly directory?: string;
      readonly clock?: DrivenClock;
      readonly prepare?: (host: HostStandIn) => void;
      readonly periods?: NativePeriods;
    } = {}
  ): Promise<{
    readonly clock: DrivenClock;
    readonly host: HostStandIn;
    readonly session: NativeSession;
  }> {
    const clock = options.clock ?? drivenClock(START_MS);
    const host = hostStandIn({
      directory: options.directory ?? hostDirectory(),
      now: () => clock.now(),
      follows: options.follows ?? [SEED],
    });
    options.prepare?.(host);
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods: options.periods ?? periods,
      ...(options.minted === false ? { minter: false as const } : {}),
      ...(options.token === undefined ? {} : { token: options.token }),
    });
    sessions.push(session);
    return { clock, host, session };
  }

  /** The registration requests of `user`'s context, a manifest's in place of its parts. */
  function registrations(user: NativeSessionUser): CatchupRequestRecord[] {
    return catchup
      .requestsOf("register", user)
      .filter((record) => record.part === undefined && record.unanswered === undefined);
  }

  /** The binding a registration request acknowledges, if any. */
  function acknowledgesOf(
    record: CatchupRequestRecord | undefined
  ): EnvoyContextBinding | undefined {
    return (
      (record?.request as CatchupRegisterRequest | undefined)?.acknowledges ??
      record?.manifest?.acknowledges
    );
  }

  /** The registration requests of `user`'s context that acknowledge a challenge. */
  function acknowledged(user: NativeSessionUser): CatchupRequestRecord[] {
    return registrations(user).filter((record) => acknowledgesOf(record) !== undefined);
  }

  /** `host`'s events of `item` at `step`. */
  function steps(host: HostStandIn, item: "gap" | "context", step: string) {
    return host.events().filter((event) => event.item === item && event.step === step);
  }

  /** Waits until `clock` holds a wait of `ms`, then moves it past that wait. */
  async function pass(clock: DrivenClock, ms: number, what: string): Promise<void> {
    await until(what, () => clock.pending().some((timer) => timer.ms === ms));
    clock.advance(ms);
  }

  test("(1, a) a start whose registration resolves unknown reports it before any registration with acknowledges, asked again after wait, a throw and no answer, and registers once under a new change id after the host's success", async () => {
    const { sid, ctx } = START;
    catchup.tailState(sid, ctx, { state: "unknown" });
    const { clock, host } = await begin(START, {
      prepare: (stand) => stand.answerReports(["wait", "throw", "silent"]),
    });
    for (const [n, ms] of [
      [1, periods.hostRetryMs],
      [2, periods.hostRetryMs],
      [3, periods.hostAnswerWaitMs],
    ] as const) {
      await until(`report ${n}`, () => steps(host, "gap", "called").length === n);
      expect(acknowledged(START)).toEqual([]);
      await pass(clock, ms, `the wait after report ${n}`);
    }
    await pass(clock, periods.hostRetryMs, "the retry after a report with no answer");
    await until(
      "the registration again committed",
      () => catchup.registered(sid, ctx).length === 1
    );
    const [first, again] = registrations(START);
    expect(registrations(START)).toHaveLength(2);
    expect(acknowledgesOf(first)).toBeUndefined();
    const binding = acknowledgesOf(again) as EnvoyContextBinding;
    expect(binding).toMatchObject({ context: envoyContextCkey(sid, ctx), reason: "unknown" });
    expect(changeOf(again)).not.toBe(changeOf(first));
    const report = {
      session: sid,
      mailbox: "context",
      kind: "context_unknown",
      ctx,
      recordKey: gapChallengeRecordKey(binding),
      reload: issueReloadHints([SEED]),
    } as const;
    expect(host.reports()).toEqual([report, report, report, report]);
    expect(steps(host, "gap", "recorded")).toHaveLength(1);
    expect(steps(host, "context", "called")).toEqual([]);
  });

  test("(record key) a challenge whose members arrive in another order than the contracts write them is reported under the record key of its decoded binding", async () => {
    const { sid, ctx } = REORDERED;
    catchup.tailState(sid, ctx, { state: "unknown" });
    catchup.reorderChallenges(sid, ctx);
    const { host } = await begin(REORDERED);
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    const binding = acknowledgesOf(acknowledged(REORDERED)[0]) as EnvoyContextBinding;
    expect(host.reports()).toEqual([
      expect.objectContaining({
        kind: "context_unknown",
        ctx,
        recordKey: gapChallengeRecordKey(binding),
      }),
    ]);
  });

  test("(4, 6, 11) an acknowledgement whose state changed meanwhile meets a challenge with another binding, which gets its own report under its own key and a registration under another new change id", async () => {
    const { sid, ctx } = REBOUND;
    catchup.tailState(sid, ctx, { state: "unknown", head: '{"v":2,"lost":"kept","n":1}' });
    const { clock, host } = await begin(REBOUND, {
      prepare: (stand) => stand.answerReports(["wait"]),
    });
    await until("the first report", () => steps(host, "gap", "called").length === 1);
    catchup.tailState(sid, ctx, { state: "unknown", head: '{"v":2,"lost":"stale","n":2}' });
    await pass(clock, periods.hostRetryMs, "the report's retry");
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    const sent = registrations(REBOUND);
    expect(sent).toHaveLength(3);
    expect(new Set(sent.map(changeOf)).size).toBe(3);
    const [, stale, fresh] = sent.map(acknowledgesOf);
    expect(stale?.state).toBe(sha256('{"v":2,"lost":"kept","n":1}'));
    expect(fresh?.state).toBe(sha256('{"v":2,"lost":"stale","n":2}'));
    const keys = host
      .reports()
      .map((report) => (report.mailbox === "context" ? report.recordKey : ""));
    expect(keys).toEqual([
      gapChallengeRecordKey(stale as EnvoyContextBinding),
      gapChallengeRecordKey(stale as EnvoyContextBinding),
      gapChallengeRecordKey(fresh as EnvoyContextBinding),
    ]);
    expect(steps(host, "gap", "recorded")).toHaveLength(2);
  });

  test("(9, second history) two challenges over one retired head whose bindings differ in their time alone each get a report under their own key", async () => {
    const { sid, ctx } = HISTORY;
    const { clock, host } = await begin(HISTORY);
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    for (const n of [1, 2]) {
      // Every check the last registration set off is answered first, so only the heartbeat's
      // check meets the retired head.
      await requestsAnswered(clock, periods);
      catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 5, revision: 3 });
      await pass(clock, periods.heartbeatMs, "the heartbeat");
      await until(`registration ${n} again`, () => catchup.registered(sid, ctx).length === n + 1);
    }
    const bindings = acknowledged(HISTORY)
      .map(acknowledgesOf)
      .filter((binding) => binding?.reason === "retired") as EnvoyContextBinding[];
    expect(bindings).toHaveLength(2);
    expect({ ...bindings[0], at: "" }).toEqual({ ...bindings[1], at: "" });
    expect(bindings[0]?.at).not.toBe(bindings[1]?.at);
    const retired = host.reports().filter((report) => report.kind === "context_retired");
    expect(retired.map((report) => (report.mailbox === "context" ? report.recordKey : ""))).toEqual(
      bindings.map(gapChallengeRecordKey)
    );
    expect(retired[0]).toMatchObject({ ctx, retirementSeq: 5n });
    expect(steps(host, "gap", "recorded")).toHaveLength(2);
  });

  test("(9) a new context of a minted session meets a challenge over its missing head, asks contextIsNew with the challenge's generation_seen, and on new registers with acknowledges and reports nothing", async () => {
    const { sid, ctx } = MINTED;
    const seen = bindingTime(START_MS - 3 * 60 * 60 * 1000);
    catchup.generationSeen(seen);
    const { host } = await begin(MINTED);
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    expect(steps(host, "context", "called")).toEqual([
      expect.objectContaining({ session: sid, key: ctx, generationSeen: seen }),
    ]);
    expect(steps(host, "context", "answered")).toEqual([
      expect.objectContaining({ outcome: "new" }),
    ]);
    const [first, again] = registrations(MINTED);
    expect(acknowledgesOf(first)).toBeUndefined();
    expect(acknowledgesOf(again)).toMatchObject({
      reason: "unknown",
      revision: 0,
      state: sha256(""),
    });
    expect(host.reports()).toEqual([]);
  });

  test("(9) a new context of a session whose minting the host does not hold, and one 48 hours after its minting, is answered known and reports context_unknown before it registers", async () => {
    for (const [user, options] of [
      [UNMINTED, { minted: false }],
      [AGED, {}],
    ] as const) {
      const clock = drivenClock(START_MS);
      const directory = hostDirectory();
      if (user === AGED) {
        hostStandIn({ directory, now: () => clock.now() }).mint(user.sid, START_MS - 2 * DAY_MS);
      }
      const { host } = await begin(user, { ...options, clock, directory });
      await until("registered", () => catchup.registered(user.sid, user.ctx).length === 1);
      expect(steps(host, "context", "answered")).toEqual([
        expect.objectContaining({ outcome: "known" }),
      ]);
      const binding = acknowledgesOf(registrations(user)[1]) as EnvoyContextBinding;
      expect(host.reports()).toEqual([
        {
          session: user.sid,
          mailbox: "context",
          kind: "context_unknown",
          ctx: user.ctx,
          recordKey: gapChallengeRecordKey(binding),
          reload: issueReloadHints([SEED]),
        },
      ]);
    }
  });

  test("(b) a contextIsNew call that throws, then one that does not answer, is asked again, and the context registers only after new, with no report", async () => {
    const { sid, ctx } = ASKED;
    const { clock, host } = await begin(ASKED, {
      prepare: (stand) => stand.answerContextIsNew(["throw", "silent"]),
    });
    await until("the first question", () => steps(host, "context", "called").length === 1);
    expect(acknowledged(ASKED)).toEqual([]);
    await pass(clock, periods.hostRetryMs, "the retry after the throw");
    await until("the second question", () => steps(host, "context", "called").length === 2);
    await pass(clock, periods.hostAnswerWaitMs, "the wait for an answer");
    expect(acknowledged(ASKED)).toEqual([]);
    await pass(clock, periods.hostRetryMs, "the retry after no answer");
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    expect(steps(host, "context", "called")).toHaveLength(3);
    expect(steps(host, "context", "answered")).toEqual([
      expect.objectContaining({ outcome: "new" }),
    ]);
    expect(host.reports()).toEqual([]);
  });

  test("(c, d) an unknown challenge over a lost head kept by a restore, and over a creation record with a collection's collect, is reported without asking contextIsNew, though a host asked would answer new", async () => {
    const collect = encodeCatchup("CatchupContextCreation", { create: true, collect: { keys: 3 } });
    for (const [user, head] of [
      [KEPT, '{"v":2,"lost":"kept"}'],
      [COLLECTED, collect],
    ] as const) {
      catchup.tailState(user.sid, user.ctx, { state: "unknown", head });
      const { host } = await begin(user);
      await until("registered", () => catchup.registered(user.sid, user.ctx).length === 1);
      expect(steps(host, "context", "called")).toEqual([]);
      expect(host.reports()).toEqual([
        expect.objectContaining({ kind: "context_unknown", ctx: user.ctx }),
      ]);
      expect(acknowledgesOf(registrations(user)[1])?.state).toBe(sha256(head));
    }
  });

  test("(13) an acknowledged registration that the full store answers unavailable is sent again after its interval under the same change id and commits once", async () => {
    const { sid, ctx } = FULL;
    catchup.tailState(sid, ctx, { state: "unknown" });
    const { clock, host } = await begin(FULL, {
      prepare: (stand) => stand.answerReports(["wait"]),
    });
    await until("the report", () => steps(host, "gap", "called").length === 1);
    catchup.refuse("register", { refused: "unavailable", retry_after_ms: 7_000 });
    await pass(clock, periods.hostRetryMs, "the report's retry");
    await pass(clock, 7_000, "the interval the refusal names");
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    const [, refused, again] = registrations(FULL);
    expect(changeOf(again)).toBe(changeOf(refused));
    expect(acknowledgesOf(again)).toEqual(acknowledgesOf(refused));
    expect(registrations(FULL)).toHaveLength(3);
  });

  for (const { point, user } of CRASHES) {
    test(`(5) a host that crashes ${point} of a challenge's report leaves the context unregistered, and the restarted library reports again before it registers`, async () => {
      const { sid, ctx } = user;
      catchup.tailState(sid, ctx, { state: "unknown" });
      const directory = hostDirectory();
      // The session's record exists, as for a session that handled mail before: a crash on its
      // very first item leaves the record's marker with no record, which answers wait for good.
      expect(
        await hostStandIn({ directory }).handle({
          session: sid,
          publicationDigest: "0".repeat(64),
          origin: { subject: agentSubject(PROJECT, sid), project: PROJECT },
          envelope: new Uint8Array(),
          mailbox: { subject: sessionMailboxSubject(sid, ctx), sequence: 1n, mailboxStreamId: "x" },
          replay: false,
        })
      ).toBe("applied");
      const { host, session } = await begin(user, {
        directory,
        prepare: (stand) => stand.crashAt(point as HostCrashPoint),
      });
      await until("the crash", () => host.events().some((event) => event.step === "crashed"));
      expect(acknowledged(user)).toEqual([]);
      await session.close();
      const restarted = await begin(user, { directory });
      await until("registered", () => catchup.registered(sid, ctx).length === 1);
      expect(acknowledged(user)).toHaveLength(1);
      const recorded = steps(restarted.host, "gap", "recorded");
      expect(recorded.length).toBeGreaterThan(0);
      expect(registrations(user)).toHaveLength(3);
    });
  }

  test("(5) the acknowledged registration's commit answer lost before a restart: the restarted library registers over the registered head and reports no gap again", async () => {
    const { sid, ctx } = COMMIT_LOST;
    catchup.tailState(sid, ctx, { state: "unknown" });
    const directory = hostDirectory();
    const { host, session } = await begin(COMMIT_LOST, { directory });
    await until("the report recorded", () => steps(host, "gap", "recorded").length === 1);
    catchup.dropAnswer("register");
    await until("committed", () => catchup.registered(sid, ctx).length === 1);
    await session.close();
    const restarted = await begin(COMMIT_LOST, { directory });
    await until("registered again", () => catchup.registered(sid, ctx).length === 2);
    expect(restarted.host.reports()).toEqual([]);
    expect(steps(restarted.host, "gap", "recorded")).toHaveLength(1);
  });

  test("(7, codecs creation record) a registration in parts over a missing head writes the creation record and asks contextIsNew over its manifest's challenge; a later registration in parts a retirement lands under is reported, then sent again with acknowledges", async () => {
    const { sid, ctx } = PARTS;
    const directory = hostDirectory();
    const first = await begin(PARTS, { token: LARGE_TOKEN, follows: LARGE_TOPICS, directory });
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    expect(steps(first.host, "context", "answered")).toEqual([
      expect.objectContaining({ outcome: "new" }),
    ]);
    const creation = encodeCatchup("CatchupContextCreation", { create: true });
    expect(acknowledgesOf(acknowledged(PARTS)[0])).toMatchObject({
      reason: "unknown",
      state: sha256(creation),
    });
    expect(first.host.reports()).toEqual([]);
    await first.session.close();

    // The restart's registration, in parts, meets a retirement between its first part and its
    // manifest.
    const parts = () =>
      catchup.requestsOf("register", PARTS).filter((record) => record.part !== undefined);
    const before = parts().length;
    catchup.hold("register");
    const restarted = await begin(PARTS, { token: LARGE_TOKEN, follows: LARGE_TOPICS, directory });
    await until("the first part held", () => parts().length === before + 1);
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 9 });
    catchup.release("register");
    await until("registered again", () => catchup.registered(sid, ctx).length === 2);
    expect(restarted.host.reports()).toEqual([
      expect.objectContaining({ kind: "context_retired", ctx, retirementSeq: 9n }),
    ]);
    expect(acknowledgesOf(acknowledged(PARTS).at(-1))).toMatchObject({ reason: "retired" });
  });

  test("(8, 10) an unfollow refused unknown takes the tail check, answered unavailable once and asked again after its interval, then its challenge's report, the registration again and the unfollow applied", async () => {
    const { sid, ctx } = UNFOLLOWED;
    const { clock, host, session } = await begin(UNFOLLOWED);
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    await requestsAnswered(clock, periods);
    catchup.tailState(sid, ctx, { state: "unknown" });
    catchup.refuse("tail", { code: "unavailable", retry_after_ms: 3_000 });
    const unfollowing = session.unfollow([SEED]);
    await pass(clock, 3_000, "the tail check's interval");
    const commit = await settled("the unfollow", unfollowing);
    expect(host.reports()).toEqual([expect.objectContaining({ kind: "context_unknown", ctx })]);
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "unfollow", topics: [SEED], answer: commit },
    ]);
    expect(acknowledged(UNFOLLOWED).at(-1)?.request).toMatchObject({ topics: [SEED] });
  });

  test("(e) a challenge's report while a follow is committed and another pending names the follows the registration again carries: the committed one, never the pending one", async () => {
    const { sid, ctx } = RELOAD;
    // The heartbeat comes within the pending follow's answer wait, so moving the clock to it
    // leaves that follow pending.
    const { clock, host, session } = await begin(RELOAD, {
      periods: nativePeriods({ heartbeatMs: 60_000, presenceMs: DAY_MS, hostAnswerWaitMs: 30_000 }),
    });
    await until("registered", () => catchup.registered(sid, ctx).length === 1);
    await settled("the committed follow", session.follow([COMMITTED]));
    catchup.hold("follow");
    const pending = session.follow([PENDING]);
    await until("the pending follow sent", () => catchup.requestsOf("follow", RELOAD).length === 2);
    catchup.tailState(sid, ctx, { state: "unknown" });
    clock.advance(60_000);
    await until("the report", () => host.reports().length === 1);
    const expected = issueReloadHints([SEED, COMMITTED]);
    expect(host.reports()[0]?.reload).toEqual(expected);
    expect(expected).not.toEqual(issueReloadHints([SEED, COMMITTED, PENDING]));
    expect(expected).not.toEqual(issueReloadHints([SEED]));
    catchup.release("follow");
    await settled("the pending follow", pending);
  });

  test("(UM1, UM2, e) a context_unknown marker naming C, read in C's own mailbox and through A's merged view, gives one record keyed by its loss with C's applied follows; a marker naming a context the library does not serve has none; a second loss is a record of its own; and C takes no copy until it registers again after its challenge's report", async () => {
    const { sid } = LOSS_C;
    const directory = hostDirectory();
    const clock = drivenClock(START_MS);
    const c = await begin(LOSS_C, { directory, clock });
    await until("C registered", () => catchup.registered(sid, LOSS_C.ctx).length === 1);
    await settled("C's committed follow", c.session.follow([COMMITTED]));
    catchup.hold("follow");
    const pending = c.session.follow([PENDING]);
    await until("C's pending follow sent", () => catchup.requestsOf("follow", LOSS_C).length === 2);
    // A reads its merged view up to its own marker, which the row stores after the loss markers.
    catchup.leaveUnmarked(sid, LOSS_A.ctx);
    const a = await begin(LOSS_A, { directory, clock, token: SIBLING_TOKEN, follows: [PENDING] });
    await until("A registered", () => catchup.registered(sid, LOSS_A.ctx).length === 1);
    const marker = (mailbox: NativeSessionUser, context: string, loss: string) =>
      storeFanoutMarker(harness, {
        kind: "context_unknown",
        mailboxSubject: sessionMailboxSubject(mailbox.sid, mailbox.ctx),
        gapContext: context,
        gapLoss: loss,
      });
    const unserved = tokenAnswerContextId({ ...TOKEN, projects: ["NONE"] }, sid);
    await marker(LOSS_A, LOSS_C.ctx, lossOf("1"));
    await marker(LOSS_A, unserved, lossOf("2"));
    await catchup.storeRegistrationMarker(sid, LOSS_A.ctx);
    await until("A's reports", () => a.host.reports().length === 2);
    catchup.tailState(sid, LOSS_C.ctx, { state: "unknown" });
    const reregistered = registrations(LOSS_C).length;
    await marker(LOSS_C, LOSS_C.ctx, lossOf("1"));
    await until("C's report of the marker", () =>
      c.host.reports().some((report) => report.kind === "context_unknown")
    );
    const held = await storeCopy(cluster, harness, LOSS_C, { label: "after the loss" });
    await until("C registered again", () => catchup.registered(sid, LOSS_C.ctx).length === 2);
    await until("the copy handled", () =>
      c.host.events().some((event) => event.key === held.digest && event.step === "recorded")
    );
    const reload = issueReloadHints([SEED, COMMITTED]);
    const loss = {
      session: sid,
      mailbox: "context",
      kind: "context_unknown",
      ctx: LOSS_C.ctx,
      recordKey: gapLossRecordKey(lossOf("1")),
      reload,
    } as const;
    expect(a.host.reports()).toEqual([
      loss,
      { ...loss, ctx: unserved, recordKey: gapLossRecordKey(lossOf("2")), reload: [] },
    ]);
    const cReports = c.host.reports();
    expect(cReports[0]).toEqual(loss);
    // The challenge's report comes after the marker's and before the registration again.
    expect(cReports[1]).toMatchObject({ kind: "context_unknown", ctx: LOSS_C.ctx });
    expect(registrations(LOSS_C).length).toBeGreaterThan(reregistered);
    // One record for the loss, whichever mailbox's marker came first: the second answer is
    // already-applied, and shows nothing.
    const lossKey = `context ${LOSS_C.ctx} ${gapLossRecordKey(lossOf("1"))}`;
    expect(
      c.host.events().filter((event) => event.key === lossKey && event.step === "effect")
    ).toHaveLength(1);
    // C took the copy stored after the loss only once its challenge's report was recorded.
    const events = c.host.events();
    const challengeRecorded = events.findIndex(
      (event) =>
        event.item === "gap" &&
        event.step === "recorded" &&
        event.key.startsWith(`context ${LOSS_C.ctx} `) &&
        event.key !== lossKey
    );
    expect(challengeRecorded).toBeGreaterThanOrEqual(0);
    expect(
      events.findIndex((event) => event.key === held.digest && event.step === "called")
    ).toBeGreaterThan(challengeRecorded);
    await marker(LOSS_C, LOSS_C.ctx, lossOf("3"));
    const second = `context ${LOSS_C.ctx} ${gapLossRecordKey(lossOf("3"))}`;
    await until("the second loss recorded", () =>
      c.host.events().some((event) => event.key === second && event.step === "recorded")
    );
    catchup.release("follow");
    await settled(
      "C's pending follow",
      pending.catch(() => undefined)
    );
  });
});
