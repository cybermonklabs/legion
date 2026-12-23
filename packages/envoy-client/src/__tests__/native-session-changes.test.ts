import { afterEach, describe, expect, test } from "bun:test";
import { type TokenAnswer, tokenAnswerContextId } from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn, changeOf } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { REGISTRATION_STREAM } from "../../test/native/frame-builders";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import {
  clusterHooks,
  PROJECT,
  positionWhen,
  requestsAnswered,
  START_MS,
  sessionOptions,
  sessionUser,
  startSession,
  TOKEN,
} from "../../test/native/session-harness";
import { type NativePeriods, nativePeriods } from "../native/clock";
import { changeNativeScope } from "../native/scope";
import { NativeChangeRefused, type NativeSession } from "../native/session";
import { endNativeSession } from "../native/session-end";

// A context's follow and unfollow on the three-server cluster with the catch-up stand-in: each is
// one change under a change id every retry keeps, applied by its commit answer, one at a time in
// call order; a change refused `retired` or `unknown` takes the tail check first, then the
// challenge's report and the registration again with `acknowledges`, or no gap where another
// instance registered the context in between; a retry whose change record aged out is applied as
// a new change; and a retirement refused `unknown` for a lost retired head takes the same path
// while the session runs on in a new context, and is only reported at the session's end. Run it
// alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-changes.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-changes-host");

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat and no presence put falls inside a row's moves of the clock unless it means one. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

/** The topic every row's host follows when its context first registers. */
const SEED = `notifications.issue.${PROJECT}.${PROJECT}-1`;
const TOPIC_A = `notifications.issue.${PROJECT}.${PROJECT}-2`;
const TOPIC_B = `notifications.issue.${PROJECT}.${PROJECT}-3`;

const APPLIED = sessionUser("sess-changes-follow");
const UNFOLLOWED = sessionUser("sess-changes-unfollow");
const SERIAL = sessionUser("sess-changes-serial");
const RECOVERY = sessionUser("sess-changes-recovery");
const REFUSED = sessionUser("sess-changes-refused");
const RETIRED = sessionUser("sess-changes-retired");
const UNKNOWN = sessionUser("sess-changes-unknown");
const RECHECK = sessionUser("sess-changes-recheck");
const AGED = sessionUser("sess-changes-aged");
const AGED_RETIRED = sessionUser("sess-changes-aged-retired");
const ENDED = sessionUser("sess-changes-end");
/** The context a change of scope replaces, and the context it moves to. */
const SCOPE_OLD = sessionUser("sess-changes-scope");
const SCOPE_NEW_TOKEN: TokenAnswer = { ...TOKEN, projects: [PROJECT, "OPS"] };
const SCOPE_NEW: NativeSessionUser = {
  sid: SCOPE_OLD.sid,
  ctx: tokenAnswerContextId(SCOPE_NEW_TOKEN, SCOPE_OLD.sid),
};

/** The keys of the gaps `host` was called with for session `sid`, at `step`. */
function gaps(host: HostStandIn, sid: string, step: "called" | "effect"): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "gap" && event.step === step)
    .map((event) => event.key);
}

/** The context gaps `host` was asked to report for session `sid`, in order: each kind, with the
 *  retirement record's sequence for `context_retired`. */
function contextGaps(host: HostStandIn, sid: string): string[] {
  return host
    .reports()
    .filter((report) => report.session === sid)
    .map((report) =>
      report.kind === "context_retired" ? `${report.kind} ${report.retirementSeq}` : report.kind
    );
}

describe.skipIf(!nativeClusterEnabled)("a context's follow and unfollow", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      APPLIED,
      UNFOLLOWED,
      SERIAL,
      RECOVERY,
      REFUSED,
      RETIRED,
      UNKNOWN,
      RECHECK,
      AGED,
      AGED_RETIRED,
      ENDED,
      SCOPE_OLD,
      SCOPE_NEW,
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

  /** `user`'s session on a driven clock, its host following SEED, once its first read is answered
   *  and no request of it waits for an answer. */
  async function begin(
    user: NativeSessionUser,
    options: { readonly periods?: NativePeriods } = {}
  ): Promise<{
    readonly clock: DrivenClock;
    readonly host: HostStandIn;
    readonly session: NativeSession;
  }> {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({
      directory: hostDirectory(),
      now: () => clock.now(),
      follows: [SEED],
    });
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods: options.periods ?? periods,
    });
    sessions.push(session);
    await until("the context's first read", () => catchup.requestsOf("catchup", user).length > 0);
    await requestsAnswered(clock, options.periods ?? periods);
    return { clock, host, session };
  }

  /** The verbs of every request `user`'s context sent, in the order the stand-in took them. */
  function verbsOf(user: NativeSessionUser): string[] {
    return catchup.requests
      .filter((record) => record.sid === user.sid && record.ctx === user.ctx)
      .map((record) => record.verb);
  }

  /** The verbs of the changes and tail checks `user`'s context sent from its `from`th request. */
  function changeVerbs(user: NativeSessionUser, from: number): string[] {
    return verbsOf(user)
      .slice(from)
      .filter((verb) => verb !== "catchup");
  }

  /** Has `user`'s context registered again through the next heartbeat's tail check, answered
   *  `unknown`. The clock moves to that heartbeat and no further, so the check's own wait for its
   *  answer does not fall due in the same move. */
  async function registerAgain(user: NativeSessionUser, clock: DrivenClock): Promise<void> {
    const registrations = catchup.requestsOf("register", user).length;
    catchup.tailState(user.sid, user.ctx, { state: "unknown" });
    await requestsAnswered(clock, periods);
    const heartbeat = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
    if (heartbeat === undefined) throw new Error("no heartbeat is armed");
    clock.advance(heartbeat.dueAt - clock.now());
    await until(
      "the registration again",
      () => catchup.requestsOf("register", user).length === registrations + 1
    );
  }

  test("a follow is applied by its commit answer, its retry after a lost answer goes under the same change id and a new request id and is applied once, a new follow draws a new change id, and a later registration sends the follow set the library holds", async () => {
    const { sid, ctx } = APPLIED;
    const { clock, host, session } = await begin(APPLIED);
    catchup.dropAnswer("follow");
    const following = session.follow([TOPIC_A]);
    await until("the follow sent", () => catchup.requestsOf("follow", APPLIED).length === 1);
    clock.advance(periods.catchupAnswerWaitMs);
    const commit = await settled("the follow", following);

    const sent = catchup.requestsOf("follow", APPLIED);
    expect(sent).toHaveLength(2);
    const change = changeOf(sent[0]);
    expect(change).toMatch(/^[0-9a-f]{32}$/);
    expect(changeOf(sent[1])).toBe(change);
    expect(sent[1]?.request?.request_id).not.toBe(sent[0]?.request?.request_id);
    expect(sent.map((record) => record.request)).toMatchObject([
      { topics: [TOPIC_A] },
      { topics: [TOPIC_A] },
    ]);
    // The commit answer of the one change, naming the registration in force.
    const [registration] = catchup.registered(sid, ctx);
    expect(commit).toMatchObject({
      change,
      registration_seq: registration?.commit.registration_seq,
      registration_stream: REGISTRATION_STREAM,
    });
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "follow", topics: [TOPIC_A], answer: commit },
    ]);
    expect(catchup.follows(sid, ctx)).toEqual([SEED, TOPIC_A]);

    const second = await settled("the second follow", session.follow([TOPIC_B]));
    expect(second.change).not.toBe(change);
    expect(changeOf(catchup.requestsOf("follow", APPLIED)[2])).toBe(second.change);

    // The host's follows are not what a registration sends from now on: the library's set is.
    host.setFollows([]);
    await registerAgain(APPLIED, clock);
    expect(catchup.requestsOf("register", APPLIED).at(-1)?.request).toMatchObject({
      topics: [SEED, TOPIC_A, TOPIC_B],
    });
  });

  test("an unfollow is applied by its commit answer, its retries after unavailable and after a lost answer go under the same change id and new request ids and apply it once, and a new unfollow draws a new change id", async () => {
    const { sid, ctx } = UNFOLLOWED;
    const { clock, session } = await begin(UNFOLLOWED);
    catchup.refuse("unfollow", { refused: "unavailable", retry_after_ms: 1_000 });
    const unfollowing = session.unfollow([SEED]);
    await until("the wait the refusal names", () =>
      clock.pending().some((timer) => timer.ms === 1_000)
    );
    expect(catchup.requestsOf("unfollow", UNFOLLOWED)).toHaveLength(1);
    catchup.dropAnswer("unfollow");
    clock.advance(1_000);
    await until(
      "the unfollow sent again",
      () => catchup.requestsOf("unfollow", UNFOLLOWED).length === 2
    );
    clock.advance(periods.catchupAnswerWaitMs);
    const commit = await settled("the unfollow", unfollowing);

    const sent = catchup.requestsOf("unfollow", UNFOLLOWED);
    expect(sent).toHaveLength(3);
    expect(new Set(sent.map(changeOf))).toEqual(new Set([commit.change]));
    expect(new Set(sent.map((record) => record.request?.request_id)).size).toBe(3);
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "unfollow", topics: [SEED], answer: commit },
    ]);
    expect(catchup.follows(sid, ctx)).toEqual([]);

    const again = await settled("a second unfollow", session.unfollow([TOPIC_A]));
    expect(again.change).not.toBe(commit.change);
    await registerAgain(UNFOLLOWED, clock);
    expect(catchup.requestsOf("register", UNFOLLOWED).at(-1)?.request).toMatchObject({
      topics: [],
    });
  });

  test("the changes of a context go one at a time in call order: the second is sent only once the first is applied", async () => {
    const { sid, ctx } = SERIAL;
    const beat = nativePeriods({ heartbeatMs: 60_000, presenceMs: DAY_MS });
    const { clock, session } = await begin(SERIAL, { periods: beat });
    catchup.hold("follow");
    const first = session.follow([TOPIC_A]);
    const second = session.unfollow([SEED]);
    await until("the first change sent", () => catchup.requestsOf("follow", SERIAL).length === 1);
    // The heartbeat's tail check goes on the same connection after any change sent before it, so
    // a second change sent at once would reach the stand-in first.
    const tails = catchup.requestsOf("tail", SERIAL).length;
    clock.advance(beat.heartbeatMs);
    await until(
      "the heartbeat's tail check",
      () => catchup.requestsOf("tail", SERIAL).length > tails
    );
    expect(catchup.requestsOf("unfollow", SERIAL)).toEqual([]);
    expect(catchup.release("follow")).toBe(1);
    const followed = await settled("the follow", first);
    const unfollowed = await settled("the unfollow", second);
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "follow", topics: [TOPIC_A], answer: followed },
      { verb: "unfollow", topics: [SEED], answer: unfollowed },
    ]);
    expect(catchup.follows(sid, ctx)).toEqual([TOPIC_A]);
  });

  test("the pending follow and the next change wait until recovery has reported its context gap, and the registration again goes only after the report", async () => {
    const { sid, ctx } = RECOVERY;
    const { clock, host, session } = await begin(RECOVERY);
    const registrations = catchup.requestsOf("register", RECOVERY).length;
    host.authorityUnavailable(true);
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 17 });
    const following = session.follow([TOPIC_A]);
    const unfollowing = session.unfollow([SEED]);
    try {
      await until("the gap waiting on the host", () => gaps(host, sid, "called").length > 0);
      await requestsAnswered(clock, periods);
      expect(catchup.applied(sid, ctx)).toEqual([]);
      expect(catchup.requestsOf("follow", RECOVERY)).toHaveLength(1);
      expect(catchup.requestsOf("unfollow", RECOVERY)).toEqual([]);
      expect(catchup.requestsOf("register", RECOVERY)).toHaveLength(registrations);
    } finally {
      host.authorityUnavailable(false);
      clock.advance(periods.hostRetryMs);
    }
    const followed = await settled("the recovered follow", following);
    const unfollowed = await settled("the next change", unfollowing);
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "follow", topics: [TOPIC_A], answer: followed },
      { verb: "unfollow", topics: [SEED], answer: unfollowed },
    ]);
    expect(catchup.requestsOf("register", RECOVERY).at(-1)?.request).toMatchObject({
      topics: [SEED],
      acknowledges: { reason: "retired", retirement: { seq: 17 } },
    });
    expect(gaps(host, sid, "effect")).toHaveLength(1);
    expect(contextGaps(host, sid)).toEqual(["context_retired 17", "context_retired 17"]);
  });

  test("a follow refused bare with a word that is no retry and neither retired nor unknown, or answered with a Services error, is returned to the caller with nothing changed, a follow of no topic is refused before anything is sent, and the next change goes on", async () => {
    const { sid, ctx } = REFUSED;
    const { clock, session } = await begin(REFUSED);
    catchup.refuse("follow", { refused: "too_many_topics" });
    const refused = await settled(
      "the refused follow",
      session.follow([TOPIC_A]).catch((error: unknown) => error)
    );
    expect(refused).toBeInstanceOf(NativeChangeRefused);
    expect(refused).toMatchObject({
      verb: "follow",
      answer: {
        refusal: {
          change: changeOf(catchup.requestsOf("follow", REFUSED)[0]),
          refused: "too_many_topics",
          retry_after_ms: 0,
        },
      },
    });
    expect(catchup.requestsOf("follow", REFUSED)).toHaveLength(1);

    catchup.refuse("follow", { serviceError: "private_subject" });
    const unread = await settled(
      "the follow catch-up will not read",
      session.follow([TOPIC_A]).catch((error: unknown) => error)
    );
    expect(unread).toBeInstanceOf(NativeChangeRefused);
    expect(unread).toMatchObject({ verb: "follow", answer: { serviceError: "private_subject" } });
    expect(catchup.requestsOf("follow", REFUSED)).toHaveLength(2);

    const empty = await settled(
      "a follow of no topic",
      session.follow([]).catch((error: unknown) => error)
    );
    expect(empty).toBeInstanceOf(Error);
    expect(empty).not.toBeInstanceOf(NativeChangeRefused);
    expect(catchup.requestsOf("follow", REFUSED)).toHaveLength(2);

    const later = await settled("a later follow", session.follow([TOPIC_B]));
    expect(catchup.applied(sid, ctx)).toEqual([
      { verb: "follow", topics: [TOPIC_B], answer: later },
    ]);
    await registerAgain(REFUSED, clock);
    expect(catchup.requestsOf("register", REFUSED).at(-1)?.request).toMatchObject({
      topics: [SEED, TOPIC_B],
    });
  });

  test("a follow refused retired takes the tail check first, then one context_retired report of the challenge's retirement pair, then the registration again with the follow set still without it and `acknowledges`, and the follow sent again under its change id and applied", async () => {
    const { sid, ctx } = RETIRED;
    const { host, session } = await begin(RETIRED);
    const from = verbsOf(RETIRED).length;
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 7 });
    const commit = await settled("the follow", session.follow([TOPIC_A]));
    await positionWhen(
      harness,
      RETIRED,
      "the recovered registration's view accounted",
      (position) => position.registration_seq === commit.registration_seq && position.read_seq > 0
    );
    expect(contextGaps(host, sid)).toEqual(["context_retired 7"]);

    // The refusal, the tail check, the registration again, the tail check it asks, the follow.
    expect(changeVerbs(RETIRED, from)).toEqual(["follow", "tail", "register", "tail", "follow"]);
    const sent = catchup.requestsOf("follow", RETIRED);
    expect(changeOf(sent[1])).toBe(changeOf(sent[0]));
    expect(catchup.requestsOf("register", RETIRED).at(-1)?.request).toMatchObject({
      topics: [SEED],
      acknowledges: { reason: "retired", retirement: { seq: 7 } },
    });
    const again = catchup.registered(sid, ctx)[1];
    expect(commit).toMatchObject({
      change: changeOf(sent[0]),
      registration_seq: again?.commit.registration_seq,
    });
    expect(catchup.follows(sid, ctx)).toEqual([SEED, TOPIC_A]);
  });

  test("a follow refused unknown takes the tail check first, then one context_unknown report, then the registration again with `acknowledges`, and the follow sent again under its change id and applied", async () => {
    const { sid, ctx } = UNKNOWN;
    const { host, session } = await begin(UNKNOWN);
    const from = verbsOf(UNKNOWN).length;
    catchup.tailState(sid, ctx, { state: "unknown" });
    const commit = await settled("the follow", session.follow([TOPIC_A]));

    expect(changeVerbs(UNKNOWN, from)).toEqual(["follow", "tail", "register", "tail", "follow"]);
    const sent = catchup.requestsOf("follow", UNKNOWN);
    expect(changeOf(sent[1])).toBe(changeOf(sent[0]));
    expect(catchup.requestsOf("register", UNKNOWN).at(-1)?.request).toMatchObject({
      topics: [SEED],
      acknowledges: { reason: "unknown" },
    });
    expect(commit).toMatchObject({
      change: changeOf(sent[0]),
      registration_seq: catchup.registered(sid, ctx)[1]?.commit.registration_seq,
    });
    expect(catchup.follows(sid, ctx)).toEqual([SEED, TOPIC_A]);
    await until("the gap shown", () => gaps(host, sid, "effect").length > 0);
    expect(contextGaps(host, sid)).toEqual(["context_unknown"]);
  });

  test("a follow refused retired while another instance of the session registers the context again before the tail check is sent again against that registration, which the library then holds, and reports no gap", async () => {
    const { sid, ctx } = RECHECK;
    const { host, session } = await begin(RECHECK);
    const from = verbsOf(RECHECK).length;
    const registered = catchup.requestsOf("register", RECHECK).length;
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 9 });
    catchup.registerOnRefusal(sid, ctx);
    const commit = await settled("the follow", session.follow([TOPIC_A]));
    // The other instance saw the retired head and reported its gap through the session's host.
    await settled(
      "the other instance's gap",
      host.reportGap({
        session: sid,
        mailbox: "context",
        kind: "context_retired",
        ctx,
        recordKey: "9".repeat(64),
        retirementSeq: 9n,
        retirementStream: "n".repeat(32),
        reload: [],
      })
    );

    // The tail checks, the refused follow's and the one the other instance's registration marker
    // asks for, answered the tail: no registration by this instance.
    const verbs = changeVerbs(RECHECK, from);
    expect(verbs.filter((verb) => verb !== "tail")).toEqual(["follow", "follow"]);
    expect(verbs.slice(0, 2)).toEqual(["follow", "tail"]);
    expect(catchup.requestsOf("register", RECHECK)).toHaveLength(registered);
    const registrations = catchup.registered(sid, ctx);
    expect(registrations).toHaveLength(2);
    const sent = catchup.requestsOf("follow", RECHECK);
    expect(changeOf(sent[1])).toBe(changeOf(sent[0]));
    expect(commit).toMatchObject({
      change: changeOf(sent[0]),
      registration_seq: registrations[1]?.commit.registration_seq,
    });
    // The position names the registration the commit answer named, and has read its view: every
    // item the context queued before that read, a gap among them, was handed over first.
    await positionWhen(
      harness,
      RECHECK,
      "the position under the other instance's registration",
      (position) =>
        position.registration_seq === registrations[1]?.commit.registration_seq &&
        position.read_seq > 0
    );
    expect(contextGaps(host, sid)).toEqual(["context_retired 9"]);
  });

  test("a follow retried after its change record aged out, against the registration in force, is applied again as the host's intent now, with no refusal and no gap", async () => {
    const { sid, ctx } = AGED;
    const { clock, host, session } = await begin(AGED);
    catchup.dropAnswer("follow");
    const following = session.follow([TOPIC_A]);
    await until("the follow applied", () => catchup.applied(sid, ctx).length === 1);
    const from = verbsOf(AGED).length;
    catchup.ageOutChanges(sid, ctx);
    clock.advance(periods.catchupAnswerWaitMs);
    const commit = await settled("the follow", following);

    expect(changeVerbs(AGED, from)).toEqual(["follow"]);
    const sent = catchup.requestsOf("follow", AGED);
    expect(changeOf(sent[1])).toBe(changeOf(sent[0]));
    const applied = catchup.applied(sid, ctx);
    expect(applied.map((change) => change.answer.change)).toEqual([commit.change, commit.change]);
    expect(applied[1]?.answer).toEqual(commit);
    expect(commit.seq).toBeGreaterThan(applied[0]?.answer.seq ?? Number.MAX_SAFE_INTEGER);
    expect(catchup.follows(sid, ctx)).toEqual([SEED, TOPIC_A]);
    expect(gaps(host, sid, "called")).toEqual([]);
  });

  test("a follow retried after its change record aged out, against a retired head, is refused retired and takes the refusal path: the tail check, one context_retired report, the registration again without it, and the follow sent again and applied", async () => {
    const { sid, ctx } = AGED_RETIRED;
    const { clock, host, session } = await begin(AGED_RETIRED);
    catchup.dropAnswer("follow");
    const following = session.follow([TOPIC_A]);
    await until("the follow applied", () => catchup.applied(sid, ctx).length === 1);
    const from = verbsOf(AGED_RETIRED).length;
    catchup.ageOutChanges(sid, ctx);
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 11 });
    clock.advance(periods.catchupAnswerWaitMs);
    const commit = await settled("the follow", following);

    expect(changeVerbs(AGED_RETIRED, from)).toEqual([
      "follow",
      "tail",
      "register",
      "tail",
      "follow",
    ]);
    const sent = catchup.requestsOf("follow", AGED_RETIRED);
    expect(sent).toHaveLength(3);
    expect(new Set(sent.map(changeOf))).toEqual(new Set([commit.change]));
    // The first application's answer never reached the library, so its set holds no TOPIC_A.
    expect(catchup.requestsOf("register", AGED_RETIRED).at(-1)?.request).toMatchObject({
      topics: [SEED],
    });
    expect(commit).toMatchObject({
      registration_seq: catchup.registered(sid, ctx)[1]?.commit.registration_seq,
    });
    expect(catchup.applied(sid, ctx).map((change) => change.answer.change)).toEqual([
      commit.change,
      commit.change,
    ]);
    expect(catchup.follows(sid, ctx)).toEqual([SEED, TOPIC_A]);
    await until("the gap shown", () => gaps(host, sid, "effect").length > 0);
    expect(contextGaps(host, sid)).toEqual(["context_retired 11"]);
  });

  test("a change of scope's retirement of the old context refused unknown for a retired head that carries lost takes the tail check, reports context_unknown, registers the old context again with its follow set and `acknowledges`, and sends the retirement again under its change id, applied", async () => {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({
      directory: hostDirectory(),
      now: () => clock.now(),
      follows: [SEED],
    });
    const old = await startSession({ cluster, user: SCOPE_OLD, clock, host, periods });
    sessions.push(old);
    await until("O's first read", () => catchup.requestsOf("catchup", SCOPE_OLD).length > 0);
    await requestsAnswered(clock, periods);
    const from = verbsOf(SCOPE_OLD).length;
    catchup.tailState(SCOPE_OLD.sid, SCOPE_OLD.ctx, {
      state: "retired",
      retirementSeq: 13,
      lost: true,
    });
    const change = await changeNativeScope(
      old,
      sessionOptions({
        cluster,
        user: SCOPE_NEW,
        token: SCOPE_NEW_TOKEN,
        clock,
        host,
        periods,
      })
    );
    sessions.push(change.context);
    const retirement = await settled("O's retirement", change.retirement);

    const retires = catchup.requestsOf("retire", SCOPE_OLD);
    expect(retires).toHaveLength(2);
    const requestId = retires[0]?.request?.request_id;
    expect(retires[1]?.request?.request_id).toBe(requestId as string);
    expect(changeOf(retires[1])).toBe(changeOf(retires[0]));
    expect<unknown>(retirement).toEqual({
      context: SCOPE_OLD.ctx,
      attempts: [
        {
          type: "answer",
          requestId,
          sentAt: START_MS,
          answeredAt: START_MS,
          reply: {
            refusal: { change: changeOf(retires[0]), refused: "unknown", retry_after_ms: 0 },
          },
        },
        {
          type: "answer",
          requestId,
          sentAt: START_MS,
          answeredAt: START_MS,
          reply: { result: expect.objectContaining({ change: changeOf(retires[0]) }) },
        },
      ],
      retired: true,
    });
    expect(changeVerbs(SCOPE_OLD, from)).toEqual(["retire", "tail", "register", "retire"]);
    expect(catchup.requestsOf("register", SCOPE_OLD).at(-1)?.request).toMatchObject({
      topics: [SEED],
      acknowledges: { reason: "unknown" },
    });
    expect(contextGaps(host, SCOPE_OLD.sid)).toEqual(["context_unknown"]);
  });

  test("the end of a session whose retirement is refused unknown for a retired head that carries lost reports that answer and sends no tail check and no registration", async () => {
    const { sid, ctx } = ENDED;
    const { host, session } = await begin(ENDED);
    const from = verbsOf(ENDED).length;
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 15, lost: true });
    const report = await settled("the end", endNativeSession([session]));
    expect<unknown>(report).toEqual({
      session: sid,
      contexts: [
        {
          context: ctx,
          attempts: [
            {
              type: "answer",
              requestId: catchup.requestsOf("retire", ENDED)[0]?.request?.request_id,
              sentAt: START_MS,
              answeredAt: START_MS,
              reply: {
                refusal: {
                  change: changeOf(catchup.requestsOf("retire", ENDED)[0]),
                  refused: "unknown",
                  retry_after_ms: 0,
                },
              },
            },
          ],
          retired: false,
        },
      ],
    });
    expect(changeVerbs(ENDED, from)).toEqual(["retire"]);
    expect(gaps(host, sid, "called")).toEqual([]);
  });
});
