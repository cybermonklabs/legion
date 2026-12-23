import { afterEach, describe, expect, test } from "bun:test";
import {
  type CatchupRegisterResult,
  decodeCatchup,
  decodeEnvoyContextCommitAnswer,
  envoyTopicDigest,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { type CatchupStandIn, catchupStandIn, changeOf } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { loseHead, readHead } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { firstRegistrationReports } from "../../test/native/first-registration-reports";
import { REGISTRATION_STREAM } from "../../test/native/frame-builders";
import { writeGenerationKey } from "../../test/native/generation-key";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { type RequestLog, requestLog } from "../../test/native/request-log";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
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

// The service answers immediately, so refusal-order cases hold requests on the session's wire.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-changes-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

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

// The protocol check lets its refusal-word cases run against a stand-in catch-up, and the
// merged-view check its change cases, so these rows keep the stand-in.
describe.skipIf(!takesStandInRows)(
  "a context's follow and unfollow, on the catch-up stand-in",
  () => {
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [
        APPLIED,
        UNFOLLOWED,
        RECOVERY,
        REFUSED,
        RECHECK,
        AGED,
        AGED_RETIRED,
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

    async function registerAgain(
      user: NativeSessionUser,
      clock: DrivenClock,
      host: HostStandIn
    ): Promise<void> {
      await requestsAnswered(clock, periods);
      const registrations = catchup.requestsOf("register", user).length;
      const durable = catchup.registered(user.sid, user.ctx);
      catchup.tailState(user.sid, user.ctx, { state: "unknown" });
      host.authorityUnavailable(true);
      const heartbeat = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
      if (heartbeat === undefined) throw new Error("no heartbeat is armed");
      clock.advance(heartbeat.dueAt - clock.now());
      try {
        await until(
          "the report's retry armed, or a registration sent before the report succeeded",
          () =>
            clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
            catchup.requestsOf("register", user).length > registrations
        );
        await requestsAnswered(clock, periods);
        expect(catchup.requestsOf("register", user)).toHaveLength(registrations);
        expect(catchup.registered(user.sid, user.ctx)).toEqual(durable);
        expect(host.reports().at(-1)).toMatchObject({
          mailbox: "context",
          ctx: user.ctx,
          kind: "context_unknown",
        });
      } finally {
        host.authorityUnavailable(false);
      }
      clock.advance(periods.hostRetryMs);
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
      await registerAgain(APPLIED, clock, host);
      expect(catchup.requestsOf("register", APPLIED).at(-1)?.request).toMatchObject({
        topics: [SEED, TOPIC_A, TOPIC_B],
      });
    });

    test("an unfollow is applied by its commit answer, its retries after unavailable and after a lost answer go under the same change id and new request ids and apply it once, and a new unfollow draws a new change id", async () => {
      const { sid, ctx } = UNFOLLOWED;
      const { clock, host, session } = await begin(UNFOLLOWED);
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
      await registerAgain(UNFOLLOWED, clock, host);
      expect(catchup.requestsOf("register", UNFOLLOWED).at(-1)?.request).toMatchObject({
        topics: [],
      });
    });

    test("the pending follow and the next change wait until recovery has reported its context gap, and the registration again goes only after the report", async () => {
      const { sid, ctx } = RECOVERY;
      const { clock, host, session } = await begin(RECOVERY);
      const registrations = catchup.requestsOf("register", RECOVERY).length;
      const durable = catchup.registered(sid, ctx);
      host.authorityUnavailable(true);
      catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 17 });
      const following = session.follow([TOPIC_A]);
      const unfollowing = session.unfollow([SEED]);
      try {
        await until(
          "the report's retry armed, or a registration sent before the report succeeded",
          () =>
            clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
            catchup.requestsOf("register", RECOVERY).length > registrations
        );
        await requestsAnswered(clock, periods);
        expect(catchup.applied(sid, ctx)).toEqual([]);
        expect(catchup.requestsOf("follow", RECOVERY)).toHaveLength(1);
        expect(catchup.requestsOf("unfollow", RECOVERY)).toEqual([]);
        expect(catchup.requestsOf("register", RECOVERY)).toHaveLength(registrations);
        expect(catchup.registered(sid, ctx)).toEqual(durable);
        expect(contextGaps(host, sid)).toEqual(["context_retired 17"]);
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
      const { clock, host, session } = await begin(REFUSED);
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
      await registerAgain(REFUSED, clock, host);
      expect(catchup.requestsOf("register", REFUSED).at(-1)?.request).toMatchObject({
        topics: [SEED, TOPIC_B],
      });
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
      const registrations = catchup.requestsOf("register", AGED_RETIRED).length;
      const durable = catchup.registered(sid, ctx);
      catchup.ageOutChanges(sid, ctx);
      catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 11 });
      host.authorityUnavailable(true);
      clock.advance(periods.catchupAnswerWaitMs);
      try {
        await until(
          "the report's retry armed, or a registration sent before the report succeeded",
          () =>
            clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
            catchup.requestsOf("register", AGED_RETIRED).length > registrations
        );
        await requestsAnswered(clock, periods);
        expect(catchup.requestsOf("register", AGED_RETIRED)).toHaveLength(registrations);
        expect(catchup.registered(sid, ctx)).toEqual(durable);
        expect(gaps(host, sid, "effect")).toEqual([]);
        expect(contextGaps(host, sid)).toEqual(["context_retired 11"]);
      } finally {
        host.authorityUnavailable(false);
      }
      clock.advance(periods.hostRetryMs);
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
      expect(contextGaps(host, sid)).toEqual(["context_retired 11", "context_retired 11"]);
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
      const registrations = catchup.requestsOf("register", SCOPE_OLD).length;
      const durable = catchup.registered(SCOPE_OLD.sid, SCOPE_OLD.ctx);
      const reported = gaps(host, SCOPE_OLD.sid, "effect").length;
      catchup.tailState(SCOPE_OLD.sid, SCOPE_OLD.ctx, {
        state: "retired",
        retirementSeq: 13,
        lost: true,
      });
      host.authorityUnavailable(true);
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
      try {
        await until(
          "the report's retry armed, or a registration sent before the report succeeded",
          () =>
            clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
            catchup.requestsOf("register", SCOPE_OLD).length > registrations
        );
        await requestsAnswered(clock, periods);
        expect(catchup.requestsOf("register", SCOPE_OLD)).toHaveLength(registrations);
        expect(catchup.registered(SCOPE_OLD.sid, SCOPE_OLD.ctx)).toEqual(durable);
        expect(gaps(host, SCOPE_OLD.sid, "effect")).toHaveLength(reported);
        expect(contextGaps(host, SCOPE_OLD.sid)).toEqual(["context_unknown"]);
      } finally {
        host.authorityUnavailable(false);
      }
      clock.advance(periods.hostRetryMs);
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
            sentAt: START_MS + periods.hostRetryMs,
            answeredAt: START_MS + periods.hostRetryMs,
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
      expect(contextGaps(host, SCOPE_OLD.sid)).toEqual(["context_unknown", "context_unknown"]);
    });
  }
);

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a context's follow and unfollow, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [SERIAL, RETIRED, UNKNOWN, ENDED],
      catchup: service,
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        await writeGenerationKey(harness);
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** `user`'s session on a driven clock, its host following SEED, through `gate` where one is
     *  given, once its first read is answered and no request of it waits for an answer, with the
     *  count of the reports of its first registration's challenges, each asked for before that
     *  registration committed, which the cases leave out. */
    async function begin(
      user: NativeSessionUser,
      options: { readonly periods?: NativePeriods; readonly gate?: ConnectionGate } = {}
    ): Promise<{
      readonly clock: DrivenClock;
      readonly host: HostStandIn;
      readonly session: NativeSession;
      readonly firstReports: number;
    }> {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({
        directory: hostDirectory(),
        now: () => clock.now(),
        follows: [SEED],
      });
      const reports = firstRegistrationReports(service, user, host);
      const reads = service.requestsOf("catchup", user).length;
      const session = await startSession({
        cluster,
        user,
        clock,
        host: reports.host,
        periods: options.periods ?? periods,
        ...(options.gate === undefined ? {} : { connect: options.gate.connect }),
      });
      sessions.push(session);
      await until(
        "the context's first read",
        () => service.requestsOf("catchup", user).length > reads
      );
      await requestsAnswered(clock, options.periods ?? periods);
      return { clock, host, session, firstReports: reports.leftOut() };
    }

    /**
     * Retires `user`'s context as another instance of its session does: a second session of the
     * context, whose host follows SEED as the first one's registration did, so its registration
     * is the one in force again, ends, and its end retires the context. Returns the retirement's
     * sequence in ENVOY_NOTIFICATIONS.
     */
    async function retireByAnotherInstance(user: NativeSessionUser): Promise<number> {
      const other = await begin(user);
      const report = await settled("the other instance's end", endNativeSession([other.session]));
      const last = report.contexts[0]?.attempts.at(-1);
      if (!report.contexts[0]?.retired || last?.type !== "answer" || !("result" in last.reply)) {
        throw new Error(`the other instance's end retired nothing: ${JSON.stringify(report)}`);
      }
      return last.reply.result.seq;
    }

    /** The change ids of the follows `log` holds, from its `from`th request. */
    function followChanges(log: RequestLog, from: number): string[] {
      return log.requests
        .slice(from)
        .filter((logged) => logged.verb === "follow")
        .map((logged) => decodeCatchup("CatchupFollowRequest", logged.data).change);
    }

    /** The registration in force that the service's answer to `user`'s last registration
     *  committed. */
    function lastRegistration(user: NativeSessionUser): CatchupRegisterResult {
      return decodeCatchup(
        "CatchupRegisterResult",
        service.requestsOf("register", user).at(-1)?.answer ?? ""
      );
    }

    /** The digests of the topics `user`'s head follows, sorted. */
    async function headFollows(user: NativeSessionUser): Promise<string[]> {
      return [...((await readHead(harness, user)).head?.follows ?? [])].sort();
    }

    /** The digests of `topics`, sorted, as a head lists the topics it follows. */
    function digests(topics: readonly string[]): string[] {
      return topics.map(envoyTopicDigest).sort();
    }

    test("the changes of a context go one at a time in call order: the second is sent only once the first is applied", async () => {
      const beat = nativePeriods({ heartbeatMs: 60_000, presenceMs: DAY_MS });
      const gate = connectionGate();
      const { clock, session } = await begin(SERIAL, { periods: beat, gate });
      gate.hold("follow");
      const first = session.follow([TOPIC_A]);
      const second = session.unfollow([SEED]);
      await until("the first change sent", () => gate.held("follow").length === 1);
      // While the follow is out, the heartbeat's tail check goes on the same connection after any
      // change sent before it, so an unfollow sent at once would reach the service first.
      const tails = service.requestsOf("tail", SERIAL).length;
      clock.advance(beat.heartbeatMs);
      await until(
        "the heartbeat's tail check",
        () => service.requestsOf("tail", SERIAL).length > tails
      );
      expect(service.requestsOf("unfollow", SERIAL)).toEqual([]);
      expect(gate.release("follow")).toBe(1);
      const followed = await settled("the follow", first);
      const unfollowed = await settled("the unfollow", second);
      // The observer reads each answer on a route of its own, which can come after the session's.
      await until("both answers observed", () =>
        (["follow", "unfollow"] as const).every(
          (verb) => service.requestsOf(verb, SERIAL)[0]?.answer !== undefined
        )
      );
      const applied = (verb: "follow" | "unfollow") =>
        service.requestsOf(verb, SERIAL).map((request) => ({
          topics: decodeCatchup(
            verb === "follow" ? "CatchupFollowRequest" : "CatchupUnfollowRequest",
            JSON.stringify(request.body)
          ).topics,
          answer: decodeEnvoyContextCommitAnswer(request.answer ?? ""),
        }));
      expect(applied("follow")).toEqual([{ topics: [TOPIC_A], answer: followed }]);
      expect(applied("unfollow")).toEqual([{ topics: [SEED], answer: unfollowed }]);
      expect(unfollowed.seq).toBeGreaterThan(followed.seq);
      expect(await headFollows(SERIAL)).toEqual(digests([TOPIC_A]));
    });

    test("a follow refused retired takes the tail check first, then one context_retired report of the challenge's retirement pair, then the registration again with the follow set still without it and `acknowledges`, and the follow sent again under its change id and applied", async () => {
      const { sid } = RETIRED;
      const log = await requestLog(cluster, harness, RETIRED);
      const { clock, host, session, firstReports } = await begin(RETIRED);
      // Another instance of the session ends and retires the context.
      const retirementSeq = await retireByAnotherInstance(RETIRED);
      const from = log.requests.length;
      const registrations = service.requestsOf("register", RETIRED).length;
      const durable = await readHead(harness, RETIRED);
      const recorded = host.record();
      host.authorityUnavailable(true);
      const following = session.follow([TOPIC_A]);
      try {
        await until(
          "the report's retry armed, or a registration sent before the report succeeded",
          () =>
            clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
            service.requestsOf("register", RETIRED).length > registrations
        );
        await requestsAnswered(clock, periods);
        expect(service.requestsOf("register", RETIRED)).toHaveLength(registrations);
        expect(await readHead(harness, RETIRED)).toEqual(durable);
        expect(host.record()).toEqual(recorded);
        expect(contextGaps(host, sid).slice(firstReports)).toEqual([
          `context_retired ${retirementSeq}`,
        ]);
      } finally {
        host.authorityUnavailable(false);
      }
      clock.advance(periods.hostRetryMs);
      const commit = await settled("the follow", following);
      await positionWhen(
        harness,
        RETIRED,
        "the recovered registration's view accounted",
        (position) => position.registration_seq === commit.registration_seq && position.read_seq > 0
      );
      // The cases leave out the reports of the first registration's challenges.
      expect(contextGaps(host, sid).slice(firstReports)).toEqual([
        `context_retired ${retirementSeq}`,
        `context_retired ${retirementSeq}`,
      ]);

      // The refusal, the tail check, the registration again, the tail check it asks, the follow.
      expect(
        log
          .verbs()
          .slice(from)
          .filter((verb) => verb !== "catchup")
      ).toEqual(["follow", "tail", "register", "tail", "follow"]);
      const sent = followChanges(log, from);
      expect(sent[1]).toBe(sent[0] as string);
      const registration = log.requests.filter((logged) => logged.verb === "register").at(-1);
      expect(decodeCatchup("CatchupRegisterRequest", registration?.data ?? "")).toMatchObject({
        topics: [SEED],
        acknowledges: { reason: "retired", retirement: { seq: retirementSeq } },
      });
      expect(commit).toMatchObject({
        change: sent[0],
        registration_seq: lastRegistration(RETIRED).commit.registration_seq,
      });
      expect(await headFollows(RETIRED)).toEqual(digests([SEED, TOPIC_A]));
      log.stop();
    });

    test("a follow refused unknown takes the tail check first, then one context_unknown report, then the registration again with `acknowledges`, and the follow sent again under its change id and applied", async () => {
      const { sid } = UNKNOWN;
      const log = await requestLog(cluster, harness, UNKNOWN);
      const { clock, host, session, firstReports } = await begin(UNKNOWN);
      // A restore of the context records leaves the head marked lost.
      await loseHead(harness, UNKNOWN, "kept");
      const from = log.requests.length;
      const registrations = service.requestsOf("register", UNKNOWN).length;
      const durable = await readHead(harness, UNKNOWN);
      const recorded = host.record();
      host.authorityUnavailable(true);
      const following = session.follow([TOPIC_A]);
      try {
        await until(
          "the report's retry armed, or a registration sent before the report succeeded",
          () =>
            clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
            service.requestsOf("register", UNKNOWN).length > registrations
        );
        await requestsAnswered(clock, periods);
        expect(service.requestsOf("register", UNKNOWN)).toHaveLength(registrations);
        expect(await readHead(harness, UNKNOWN)).toEqual(durable);
        expect(host.record()).toEqual(recorded);
        expect(contextGaps(host, sid).slice(firstReports)).toEqual(["context_unknown"]);
      } finally {
        host.authorityUnavailable(false);
      }
      clock.advance(periods.hostRetryMs);
      const commit = await settled("the follow", following);

      expect(
        log
          .verbs()
          .slice(from)
          .filter((verb) => verb !== "catchup")
      ).toEqual(["follow", "tail", "register", "tail", "follow"]);
      const sent = followChanges(log, from);
      expect(sent[1]).toBe(sent[0] as string);
      const registration = log.requests.filter((logged) => logged.verb === "register").at(-1);
      expect(decodeCatchup("CatchupRegisterRequest", registration?.data ?? "")).toMatchObject({
        topics: [SEED],
        acknowledges: { reason: "unknown" },
      });
      expect(commit).toMatchObject({
        change: sent[0],
        registration_seq: lastRegistration(UNKNOWN).commit.registration_seq,
      });
      expect(await headFollows(UNKNOWN)).toEqual(digests([SEED, TOPIC_A]));
      // The cases leave out the reports of the first registration's challenges.
      await until("the gap shown", () => gaps(host, sid, "effect").length > firstReports);
      expect(contextGaps(host, sid).slice(firstReports)).toEqual([
        "context_unknown",
        "context_unknown",
      ]);
      log.stop();
    });

    test("the end of a session whose retirement is refused unknown for a retired head that carries lost reports that answer and sends no tail check and no registration", async () => {
      const { sid, ctx } = ENDED;
      const log = await requestLog(cluster, harness, ENDED);
      const { host, session, firstReports } = await begin(ENDED);
      // Another instance of the session retires the context, and a restore of the context records
      // then leaves the retired head marked lost.
      await retireByAnotherInstance(ENDED);
      await loseHead(harness, ENDED, "kept");
      const from = log.requests.length;
      const report = await settled("the end", endNativeSession([session]));
      const [retire] = log.requests.slice(from);
      const asked = decodeCatchup("CatchupRetireRequest", retire?.data ?? "");
      expect<unknown>(report).toEqual({
        session: sid,
        contexts: [
          {
            context: ctx,
            attempts: [
              {
                type: "answer",
                requestId: asked.request_id,
                sentAt: START_MS,
                answeredAt: START_MS,
                reply: {
                  refusal: { change: asked.change, refused: "unknown", retry_after_ms: 0 },
                },
              },
            ],
            retired: false,
          },
        ],
      });
      expect(log.verbs().slice(from)).toEqual(["retire"]);
      // The cases leave out the reports of the first registration's challenges.
      expect(gaps(host, sid, "called")).toHaveLength(firstReports);
      log.stop();
    });
  }
);
