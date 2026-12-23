import { afterEach, describe, expect, test } from "bun:test";
import {
  decodeCatchup,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyContextRefusal,
  envoyTopicDigest,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import {
  catchupRigMissing,
  catchupService,
  type ServedRequest,
} from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { loseHead, readHead } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { writeGenerationKey } from "../../test/native/generation-key";
import { hostStandIn } from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  fence,
  positionWhen,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
} from "../../test/native/session-harness";
import {
  type AgentStreamControl,
  NativeChangeRefused,
  type NativeSession,
  nativePeriods,
} from "../native";

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-change-recovery-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const SEED = "notifications.issue.INFRA.INFRA-1";
const TOPIC = "notifications.issue.INFRA.INFRA-2";
const OTHER = "notifications.issue.INFRA.INFRA-3";

const CASES = [
  {
    verb: "follow",
    user: sessionUser("sess-change-recovery-follow"),
    before: [SEED],
    after: [SEED, TOPIC],
  },
  {
    verb: "unfollow",
    user: sessionUser("sess-change-recovery-unfollow"),
    before: [SEED, TOPIC],
    after: [SEED],
  },
] as const;
const SUPERSEDED = sessionUser("sess-change-recovery-superseded");
const GUARDED = [
  { verb: "follow", user: sessionUser("sess-change-result-follow"), partial: false },
  { verb: "unfollow", user: sessionUser("sess-change-result-unfollow"), partial: false },
  { verb: "follow", user: sessionUser("sess-change-result-follow-subset"), partial: true },
  { verb: "unfollow", user: sessionUser("sess-change-result-unfollow-subset"), partial: true },
] as const;
const UNKNOWN = [
  { verb: "follow", user: sessionUser("sess-change-result-unknown-follow"), partial: false },
  { verb: "unfollow", user: sessionUser("sess-change-result-unknown-unfollow"), partial: false },
  { verb: "follow", user: sessionUser("sess-change-result-unknown-follow-subset"), partial: true },
  {
    verb: "unfollow",
    user: sessionUser("sess-change-result-unknown-unfollow-subset"),
    partial: true,
  },
] as const;

// The row moves a heartbeat without expiring an unanswered request.
const periods = nativePeriods({
  heartbeatMs: 60_000,
  presenceMs: 24 * 60 * 60 * 1000,
  catchupAnswerWaitMs: 10 * 60_000,
});

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a follow change and a recovery registration of the same context, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [
        ...CASES.map(({ user }) => user),
        SUPERSEDED,
        ...GUARDED.map(({ user }) => user),
        ...UNKNOWN.map(({ user }) => user),
      ],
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

    /** `user`'s session through a gate, its host following `follows`, once it has activated and
     *  no request of it waits for an answer. */
    async function begin(
      user: NativeSessionUser,
      follows: readonly string[]
    ): Promise<{
      readonly clock: DrivenClock;
      readonly gate: ConnectionGate;
      readonly controls: AgentStreamControl[];
      readonly session: NativeSession;
    }> {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now(), follows });
      const gate = connectionGate();
      const controls: AgentStreamControl[] = [];
      const session = await startSession({
        cluster,
        user,
        clock,
        host,
        periods,
        controls,
        connect: gate.connect,
      });
      sessions.push(session);
      await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
      await requestsAnswered(clock, periods);
      return { clock, gate, controls, session };
    }

    function registrationCommitted(
      user: NativeSessionUser,
      from: number
    ): ServedRequest | undefined {
      return service
        .requestsOf("register", user)
        .slice(from)
        .find((request) => request.answer !== undefined && "commit" in JSON.parse(request.answer));
    }

    async function headFollows(user: NativeSessionUser): Promise<string[]> {
      return [...((await readHead(harness, user)).head?.follows ?? [])].sort();
    }

    /** Moves `clock` to its next wait of `ms`. */
    function advanceTo(clock: DrivenClock, ms: number, what: string): void {
      const timer = clock.pending().find((pending) => pending.ms === ms);
      if (timer === undefined) throw new Error(`no wait of ${what} on the clock`);
      clock.advance(timer.dueAt - clock.now());
    }

    /** Loses `user`'s head once more and returns the topics of the registration the recovery
     *  commits, with the follows the head holds after it. */
    async function nextRecovery(
      user: NativeSessionUser,
      clock: DrivenClock
    ): Promise<{ readonly topics: readonly string[]; readonly follows: string[] }> {
      const from = service.requestsOf("register", user).length;
      await loseHead(harness, user, "kept");
      advanceTo(clock, periods.heartbeatMs, "the heartbeat");
      const registered = await until("the next recovery's registration committed", () =>
        registrationCommitted(user, from)
      );
      await requestsAnswered(clock, periods);
      return {
        topics: decodeCatchup("CatchupRegisterRequest", JSON.stringify(registered.body)).topics,
        follows: await headFollows(user),
      };
    }

    for (const { verb, user, before, after } of CASES) {
      test(`the next recovery keeps ${verb === "follow" ? "a follow" : "an unfollow"} committed after the lost answer of the recovery before it`, async () => {
        const { clock, gate, controls, session } = await begin(user, before);

        gate.hold(verb);
        const changing = session[verb]([TOPIC]);
        await until(`the ${verb} held on the connection`, () => gate.held(verb).length === 1);
        expect(service.requestsOf(verb, user)).toHaveLength(0);

        const registrations = service.requestsOf("register", user).length;
        await loseHead(harness, user, "kept");
        gate.dropAnswer("register", { count: 1 });
        clock.advance(periods.heartbeatMs);
        const recovery = await until(
          "the recovery's registration committed and its answer lost",
          () => gate.droppedAnswers("register") === 1 && registrationCommitted(user, registrations)
        );
        const registered = decodeCatchup("CatchupRegisterResult", recovery.answer ?? "");
        const recoveryRequest = decodeCatchup(
          "CatchupRegisterRequest",
          JSON.stringify(recovery.body)
        );
        expect(recoveryRequest.topics).toEqual(before);

        expect(gate.release(verb)).toBe(1);
        const changed = await until(`the service answered the ${verb}`, () =>
          service.requestsOf(verb, user).find((request) => request.answer !== undefined)
        );
        const commit = decodeEnvoyContextCommitAnswer(changed.answer ?? "");
        expect(commit.registration_seq).toBe(registered.commit.registration_seq);
        expect(commit.registration_stream).toBe(registered.commit.registration_stream);
        expect(commit.seq).toBeGreaterThan(registered.commit.seq);
        const digests = after.map(envoyTopicDigest).sort();
        expect(await headFollows(user)).toEqual(digests);
        // The session takes the commit answer, and any check it sends for it is answered, before
        // the registration goes again, so the order this row proves is not left to timing.
        await fence(harness, user.sid, controls);
        await until(
          "only the lost registration answer outstanding",
          () =>
            clock.pending().filter((timer) => timer.ms === periods.catchupAnswerWaitMs).length === 1
        );

        advanceTo(clock, periods.catchupAnswerWaitMs, "the lost registration answer");
        const retry = await until("the recovery's registration sent again and answered", () =>
          service
            .requestsOf("register", user)
            .find(
              (request) =>
                request !== recovery &&
                request.answer !== undefined &&
                decodeCatchup("CatchupRegisterRequest", JSON.stringify(request.body)).change ===
                  recoveryRequest.change
            )
        );
        const retried = decodeCatchup("CatchupRegisterResult", retry.answer ?? "");
        expect(retried.commit).toEqual(registered.commit);
        expect(retried.mailbox_stream_id).toBe(registered.mailbox_stream_id);
        expect(await settled(`the ${verb}`, changing)).toEqual(commit);
        await requestsAnswered(clock, periods);

        const tails = service.requestsOf("tail", user).length;
        advanceTo(clock, periods.heartbeatMs, "the heartbeat");
        await until("the heartbeat's tail check after the recovery answered", () =>
          service
            .requestsOf("tail", user)
            .slice(tails)
            .some((request) => request.answer !== undefined)
        );
        await requestsAnswered(clock, periods);
        expect(await headFollows(user)).toEqual(digests);

        expect(await nextRecovery(user, clock)).toEqual({ topics: after, follows: digests });
      });
    }

    test("a follow whose commit a recovery registration replaced is sent again under a new change id against the registration in force", async () => {
      const { clock, gate, session } = await begin(SUPERSEDED, [SEED]);
      const both = [SEED, TOPIC].map(envoyTopicDigest).sort();

      gate.dropAnswer("follow");
      const following = session.follow([TOPIC]);
      const first = await until(
        "the follow committed and its answer lost",
        () =>
          gate.droppedAnswers("follow") === 1 &&
          service.requestsOf("follow", SUPERSEDED).find((request) => request.answer !== undefined)
      );
      const lost = decodeEnvoyContextCommitAnswer(first.answer ?? "");
      expect(await headFollows(SUPERSEDED)).toEqual(both);

      const registrations = service.requestsOf("register", SUPERSEDED).length;
      await loseHead(harness, SUPERSEDED, "kept");
      clock.advance(periods.heartbeatMs);
      const recovery = await until("the recovery's registration committed", () =>
        registrationCommitted(SUPERSEDED, registrations)
      );
      const registered = decodeCatchup("CatchupRegisterResult", recovery.answer ?? "");
      expect(decodeCatchup("CatchupRegisterRequest", JSON.stringify(recovery.body)).topics).toEqual(
        [SEED]
      );
      expect(registered.commit.registration_seq).toBeGreaterThan(lost.registration_seq);
      expect(await headFollows(SUPERSEDED)).toEqual([envoyTopicDigest(SEED)]);
      await until(
        "only the follow's lost answer outstanding",
        () =>
          clock.pending().filter((timer) => timer.ms === periods.catchupAnswerWaitMs).length === 1
      );

      advanceTo(clock, periods.catchupAnswerWaitMs, "the follow's lost answer");
      const changeOf = (request: ServedRequest | undefined) =>
        decodeCatchup("CatchupFollowRequest", JSON.stringify(request?.body)).change;
      const retried = await until(
        "the follow sent again under its change id and answered",
        () => service.requestsOf("follow", SUPERSEDED)[1]?.answer
      );
      expect(changeOf(service.requestsOf("follow", SUPERSEDED)[1])).toBe(changeOf(first));
      expect(decodeEnvoyContextCommitAnswer(retried)).toEqual(lost);

      const commit = await settled("the follow", following);
      const sent = service.requestsOf("follow", SUPERSEDED);
      expect(sent).toHaveLength(3);
      expect(changeOf(sent[2])).not.toBe(changeOf(first));
      expect(commit.change).toBe(changeOf(sent[2]));
      expect(commit.registration_seq).toBe(registered.commit.registration_seq);
      expect(commit.registration_stream).toBe(registered.commit.registration_stream);
      await requestsAnswered(clock, periods);
      expect(await headFollows(SUPERSEDED)).toEqual(both);

      expect(await nextRecovery(SUPERSEDED, clock)).toEqual({
        topics: [SEED, TOPIC],
        follows: both,
      });
    });

    for (const { verb, user, partial } of GUARDED) {
      test(`a historical ${verb} ${partial ? "resends only the still-desired topic" : "returns its exact commit without resending"} after a later opposite call`, async () => {
        const before = verb === "follow" ? [SEED] : [SEED, TOPIC, OTHER];
        const topics = partial ? [TOPIC, OTHER] : [TOPIC];
        const { clock, gate, controls, session } = await begin(user, before);
        gate.dropAnswer(verb);
        const changing = session[verb](topics);
        const first = await until(
          `the ${verb} committed and its answer was lost`,
          () =>
            gate.droppedAnswers(verb) === 1 &&
            service.requestsOf(verb, user).find((request) => request.answer !== undefined)
        );
        const historical = decodeEnvoyContextCommitAnswer(first.answer ?? "");

        const registrations = service.requestsOf("register", user).length;
        await loseHead(harness, user, "kept");
        advanceTo(clock, periods.heartbeatMs, "the heartbeat");
        const recovery = await until("the replacing registration committed", () =>
          registrationCommitted(user, registrations)
        );
        const registered = decodeCatchup("CatchupRegisterResult", recovery.answer ?? "");
        expect(registered.commit.registration_seq).toBeGreaterThan(historical.registration_seq);
        await until(
          "only the change's lost answer outstanding",
          () =>
            clock.pending().filter((timer) => timer.ms === periods.catchupAnswerWaitMs).length === 1
        );

        const opposite = verb === "follow" ? "unfollow" : "follow";
        gate.hold(opposite);
        const reversing = session[opposite]([TOPIC]);
        expect(service.requestsOf(opposite, user)).toHaveLength(0);
        advanceTo(clock, periods.catchupAnswerWaitMs, "the lost change answer");
        const result = await settled(`the historical ${verb}`, changing);
        await until(
          "the queued opposite reached the connection",
          () => gate.held(opposite).length === 1
        );
        const sent = service.requestsOf(verb, user);
        expect(sent).toHaveLength(partial ? 3 : 2);
        expect(decodeEnvoyContextCommitAnswer(sent[1]?.answer ?? "")).toEqual(historical);
        if (partial) {
          const resent = decodeCatchup("CatchupFollowRequest", JSON.stringify(sent[2]?.body));
          expect(resent.topics).toEqual([OTHER]);
          expect(resent.change).not.toBe(historical.change);
          expect(result.change).toBe(resent.change);
          expect(result.registration_seq).toBe(registered.commit.registration_seq);
          expect(result.registration_stream).toBe(registered.commit.registration_stream);
        } else {
          expect(result).toEqual(historical);
          expect(result.change).toBe(historical.change);
        }
        const desired = partial ? (verb === "follow" ? [SEED, OTHER] : [SEED, TOPIC]) : before;
        expect(await headFollows(user)).toEqual(desired.map(envoyTopicDigest).sort());
        await fence(harness, user.sid, controls);
        await positionWhen(
          harness,
          user,
          "the position keeps the registration in force",
          (position) =>
            position.registration_seq === registered.commit.registration_seq &&
            position.registration_stream === registered.commit.registration_stream
        );

        expect(gate.release(opposite)).toBe(1);
        const reversed = await settled(`the queued ${opposite}`, reversing);
        expect(reversed.registration_seq).toBe(registered.commit.registration_seq);
        await requestsAnswered(clock, periods);
        const after =
          verb === "follow"
            ? desired.filter((topic) => topic !== TOPIC)
            : [...new Set([...desired, TOPIC])];
        expect(await nextRecovery(user, clock)).toEqual({
          topics: after,
          follows: after.map(envoyTopicDigest).sort(),
        });
      });
    }

    for (const { verb, user, partial } of UNKNOWN) {
      test(`an unknown ${verb} with a registered tail ${partial ? "restages only still-desired topics under a new change id" : "preserves its actual refusal when a later opposite leaves nothing desired"}`, async () => {
        const before = verb === "follow" ? [SEED] : [SEED, TOPIC, OTHER];
        const topics = partial ? [TOPIC, OTHER] : [TOPIC];
        const { clock, gate, session } = await begin(user, before);
        gate.hold(verb);
        const changing = session[verb](topics).then(
          (commit) => ({ commit }),
          (error: unknown) => ({ error })
        );
        await until(
          "the original change held before reaching the service",
          () => gate.held(verb).length === 1
        );
        await loseHead(harness, user, "kept");
        gate.hold("tail");
        expect(gate.release(verb)).toBe(1);
        const refused = await until("the real service refused the operation unknown", () =>
          service
            .requestsOf(verb, user)
            .find(
              (request) =>
                request.answer !== undefined && JSON.parse(request.answer).refused === "unknown"
            )
        );
        const refusal = decodeEnvoyContextRefusal(refused.answer ?? "");
        expect(refusal.refused).toBe("unknown");
        await until("the refusal's tail check held", () => gate.held("tail").length > 0);

        const replacement = await begin(user, before);
        await replacement.session.close();
        const opposite = verb === "follow" ? "unfollow" : "follow";
        gate.hold(opposite);
        const reversing = session[opposite]([TOPIC]);
        const tails = service.requestsOf("tail", user).length;
        expect(gate.release("tail")).toBeGreaterThan(0);
        const outcome = await settled(`the unknown ${verb}`, changing);
        const tail = await until("the refusal's tail answered registered", () =>
          service
            .requestsOf("tail", user)
            .slice(tails)
            .find((request) => {
              if (request.answer === undefined) return false;
              return "result" in decodeCatchup("CatchupTailAnswer", request.answer);
            })
        );
        const answer = decodeCatchup("CatchupTailAnswer", tail.answer ?? "");
        if (!("result" in answer)) throw new Error("the tail did not answer registered");
        const inForce = answer.result.registration;
        const sent = service.requestsOf(verb, user);
        expect(sent).toHaveLength(partial ? 2 : 1);
        if (partial) {
          expect(outcome).toHaveProperty("commit");
          if (!("commit" in outcome)) throw new Error("the still-desired change was refused");
          const first = decodeCatchup("CatchupFollowRequest", JSON.stringify(refused.body));
          const resent = decodeCatchup("CatchupFollowRequest", JSON.stringify(sent[1]?.body));
          expect(resent.topics).toEqual([OTHER]);
          expect(resent.change).not.toBe(first.change);
          expect(outcome.commit.change).toBe(resent.change);
          expect(outcome.commit.registration_seq).toBe(inForce.seq);
          expect(outcome.commit.registration_stream).toBe(inForce.stream);
        } else {
          expect(outcome).toHaveProperty("error");
          if (!("error" in outcome)) throw new Error("the unknown operation returned a commit");
          expect(outcome.error).toBeInstanceOf(NativeChangeRefused);
          const error = outcome.error as NativeChangeRefused;
          expect(error.verb).toBe(verb);
          expect(error.answer).toEqual({ refusal });
        }
        await until(
          "the queued opposite reached the connection",
          () => gate.held(opposite).length === 1
        );
        const desired = partial ? (verb === "follow" ? [SEED, OTHER] : [SEED, TOPIC]) : before;
        expect(await headFollows(user)).toEqual(desired.map(envoyTopicDigest).sort());
        expect(gate.release(opposite)).toBe(1);
        await settled(`the queued ${opposite}`, reversing);
        await requestsAnswered(clock, periods);
        const after =
          verb === "follow"
            ? desired.filter((topic) => topic !== TOPIC)
            : [...new Set([...desired, TOPIC])];
        expect(await nextRecovery(user, clock)).toEqual({
          topics: after,
          follows: after.map(envoyTopicDigest).sort(),
        });
      });
    }
  }
);
