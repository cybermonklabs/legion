import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject, issueReloadHints } from "@legion/contracts";
import {
  type CatchupRegisterResult,
  decodeCatchup,
  ENVOY_MAILBOXES_STREAM,
  type EnvoyContextBinding,
  type EnvoyNativePosition,
  encodeCatchup,
  registrationStream,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import {
  type CatchupPlan,
  catchupRigMissing,
  catchupService,
  type ServedRequest,
} from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import {
  loseHead,
  readHead,
  relandHead,
  retireHead,
  writeHead,
} from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { registrationMarkerSource } from "../../test/native/frame-builders";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import { answered, type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  dropHeadRecordsAbove,
  purgeNotificationsBelow,
  restoreStream,
  streamState,
} from "../../test/native/notifications-restore";
import { takesServiceRows } from "../../test/native/row-kinds";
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

// R6 on the three-server cluster with the catch-up service (test/native/catchup-service.ts): a
// registration marker of the context's own mailbox that names another pair than its position
// makes the library ask catch-up with a tail check, which commits nothing; on `registered` with
// another pair it writes `registered` with that pair, the answer's first watermark and read_seq 0
// and reads its merged view again from 0, a sibling context's copies among it, activating only at
// a marker stored above the mailbox_seq it kept; a marker of its own pair, a rebuilt one included,
// changes nothing, and a marker a restore kept at or below restored_through activates nothing; on
// a challenge it reports before it registers again; and an equal registration answered with the
// registration in force's change id keeps read_seq and the position. Each pair the service
// resolves comes from ENVOY_NOTIFICATIONS' own state: a restore's recovery record, the records it
// kept, and the head the next epoch of the bucket's source stores again
// (test/native/notifications-restore.ts), as the service's live tests make them. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-pair-change.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-pair-change-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat or presence put falls inside a row's moves of the clock unless it means one. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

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
/** The unknown histories: a head a restore of the bucket marked lost as kept, and as stale; a head
 *  a collection left as a creation record with its collect; and a registration whose witness and
 *  birth pair a restore of ENVOY_NOTIFICATIONS from another lineage leaves unreached, with its
 *  own record gone. */
const HISTORIES = (["lost", "stale", "collected", "unresolvable"] as const).map((name) => ({
  name,
  user: sessionUser(`sess-pair-history-${name}`),
}));
const EQUAL = sessionUser("sess-pair-equal");
const RETRIED = sessionUser("sess-pair-retried");
const LATE = sessionUser("sess-pair-late-marker");
const KEPT = contextOf(NAMED, "sess-pair-kept-marker");
const KEPT_SIBLING = contextOf(SIBLING, KEPT.sid);

/** A position's fields less its watermark, which a registration replaces. */
function withoutWatermark(position: EnvoyNativePosition) {
  const { accounted_seq: _seq, accounted_at: _at, ...rest } = position;
  return rest;
}

/**
 * A driven clock on which catch-up's unavailable interval passes as soon as a session arms a wait
 * of that length: catch-up answers a read unavailable while the context's read before it is still
 * on its work queue, and the library asks again only once that interval has passed on its clock.
 * Every other wait waits for the row to move the clock.
 */
function retryingClock(start: number): DrivenClock {
  const clock = drivenClock(start);
  return {
    ...clock,
    setTimer(ms, fire) {
      const cancel = clock.setTimer(ms, fire);
      if (ms === periods.unavailableRetryMs) queueMicrotask(() => clock.advance(ms));
      return cancel;
    },
  };
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a registration marker that names a new pair, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      catchup: service,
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
    let plan: CatchupPlan;
    /** Where each row's driven clock starts: a host mints the session id there, after the
     *  generation key, so the first registration of a new context it minted is answered new. */
    let origin = START_MS;
    /** The epoch of the bucket's source ENVOY_NOTIFICATIONS takes the heads from: each head stored
     *  again begins the next. */
    let epoch = 1;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        origin = mintingStart(await writeGenerationKey(harness));
        plan = (await service.layout()).plan;
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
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
      const clock = retryingClock(origin);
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

    /** The registration requests of `user`'s context catch-up got from the `from`th on, a
     *  manifest's in place of its part requests, whose bodies are no JSON. */
    function registrations(user: NativeSessionUser, from = 0): ServedRequest[] {
      return service
        .requestsOf("register", user)
        .filter((request) => request.body !== undefined)
        .slice(from);
    }

    /** What catch-up answered `request` with, when it is a registration's result. */
    function resultOf(request: ServedRequest | undefined): CatchupRegisterResult | undefined {
      if (request?.answer === undefined) return undefined;
      try {
        return decodeCatchup("CatchupRegisterResult", request.answer);
      } catch {
        return undefined;
      }
    }

    /** The registrations catch-up committed for `user`'s context, each once however often it
     *  answered it, in the order it first answered them. */
    function commits(user: NativeSessionUser): CatchupRegisterResult[] {
      const results = new Map<string, CatchupRegisterResult>();
      for (const request of service.requestsOf("register", user)) {
        const result = resultOf(request);
        if (result !== undefined && !results.has(result.commit.change)) {
          results.set(result.commit.change, result);
        }
      }
      return [...results.values()];
    }

    /** The change id a registration request names. */
    function changeOf(request: ServedRequest | undefined): string | undefined {
      return (request?.body as { readonly change?: string } | undefined)?.change;
    }

    /** The binding a registration request acknowledges, if any. */
    function acknowledgesOf(request: ServedRequest | undefined): EnvoyContextBinding | undefined {
      return (request?.body as { readonly acknowledges?: EnvoyContextBinding } | undefined)
        ?.acknowledges;
    }

    /** ENVOY_NOTIFICATIONS' identity now, which `user`'s registration in force names. */
    async function identityOf(registrationStreamOf: string): Promise<string> {
      const { identity } = await streamState(harness, NOTIFICATIONS_STREAM);
      expect(registrationStream(identity)).toBe(registrationStreamOf);
      return identity;
    }

    /** Stores on `user`'s mailbox the marker of `user`'s registration resolved to `seq` of the
     *  ENVOY_NOTIFICATIONS identity `identity`, as fan-out stores it, under `nonce` where given as
     *  fan-out stores the same marker again, and returns its sequence. */
    function storePairMarker(
      user: NativeSessionUser,
      identity: string,
      seq: number,
      nonce?: string
    ): Promise<number> {
      return storeFanoutMarker(harness, {
        kind: "registration",
        mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
        ...registrationMarkerSource(identity, BigInt(seq)),
        ...(nonce === undefined ? {} : { nonce }),
      });
    }

    /**
     * Moves `user`'s registration in force, whose own record ENVOY_NOTIFICATIONS stored at
     * `registrationSeq`, to another pair, as case 4 of the registration resolution moves it: the
     * stream restored under a new identity through the sequence before that record, which the
     * restore kept none of above it, and the next epoch of the bucket's source storing the head
     * again above it, which the resolver then gives. It returns the new identity and the sequence
     * the head landed at again, the new pair's registration_seq.
     */
    async function movePair(
      user: NativeSessionUser,
      registrationSeq: number
    ): Promise<{ readonly identity: string; readonly seq: number }> {
      const through = registrationSeq - 1;
      await dropHeadRecordsAbove(harness, user, through);
      const identity = await restoreStream(harness, NOTIFICATIONS_STREAM, {
        restoredThrough: through,
      });
      epoch += 1;
      const { revision } = await readHead(harness, user);
      return { identity, seq: await relandHead(harness, plan, epoch, user, revision) };
    }

    /**
     * Leaves `user`'s registration, whose own record and witness ENVOY_NOTIFICATIONS holds at
     * `registrationSeq`, unknown after a complete and consistent read, as the service's live test
     * "first sequence above B + 1" does: the stream restored through the sequence before that
     * record, which the restore kept none of above it, so the witness is excluded, and every record
     * through that sequence then gone, so a record above the excluded pair has left the stream.
     */
    async function unresolve(user: NativeSessionUser, registrationSeq: number): Promise<void> {
      await dropHeadRecordsAbove(harness, user, registrationSeq - 1);
      await restoreStream(harness, NOTIFICATIONS_STREAM, { restoredThrough: registrationSeq - 1 });
      await purgeNotificationsBelow(harness, registrationSeq + 1);
    }

    test("(1) a marker naming another pair is answered by a tail check: the library writes registered with the tail's pair, its first watermark and read_seq 0, keeping mailbox_seq, reads its merged view again from 0, its host gets a sibling context's copy below the new pair's sequence through that read, and it activates at that marker", async () => {
      const { sid } = CHANGED;
      const { host, position } = await active(CHANGED, hostDirectory(), NAMED);
      const old = await storeCopy(cluster, harness, CHANGED, { label: "under the old pair" });
      const handled = await positionWhen(
        harness,
        CHANGED,
        "the old pair's copy handled",
        (p) => p.mailbox_seq === old.seq
      );
      const tails = service.requestsOf("tail", CHANGED).length;
      const reads = service.requestsOf("catchup", CHANGED).length;
      const watch = await watchPosition(harness, CHANGED);
      try {
        const moved = await movePair(CHANGED, position.registration_seq);
        const pair = {
          registration_seq: moved.seq,
          registration_stream: registrationStream(moved.identity),
        };
        expect(pair.registration_stream).not.toBe(position.registration_stream);
        // A sibling context's copy of a source below the new pair's sequence under the new
        // identity, followed by the context and stored before fan-out appends the marker: only a
        // merged read under the new pair, whose cut is its sequence, holds it, since the
        // sibling's live subject is not the context's.
        const sibling = await storeCopy(cluster, harness, CHANGED_SIBLING, {
          label: "a sibling's copy below the new pair",
          originSubject: "notifications.dispatch.issue.QA.QA-7.comment.created",
          originProject: "QA",
          sourceStreamId: moved.identity,
          sourceSeq: BigInt(moved.seq - 3),
        });
        const marker = await storePairMarker(CHANGED, moved.identity, moved.seq);
        await positionWhen(harness, CHANGED, "the marker passed", (p) => p.mailbox_seq >= marker);
        expect(shown(host, sid)).toEqual([old.digest, sibling.digest]);
        const registered = await until("the new pair's registered write", () =>
          watch.writes.find((write) => write.outcome === "registered")
        );
        const checks = service.requestsOf("tail", CHANGED).slice(tails);
        expect(checks).toHaveLength(1);
        const answer = decodeCatchup("CatchupTailAnswer", checks[0]?.answer ?? "");
        if (!("result" in answer))
          throw new Error(`the tail check was answered ${checks[0]?.answer}`);
        const { accounted_seq, accounted_at, ...answeredPair } = answer.result.registration;
        expect(answeredPair).toMatchObject({
          seq: pair.registration_seq,
          stream: pair.registration_stream,
        });
        expect(registered).toEqual({
          ...withoutWatermark(handled),
          ...pair,
          read_seq: 0,
          accounted_seq,
          ...(accounted_at === undefined ? {} : { accounted_at }),
          outcome: "registered",
          repeats: registered.repeats,
        });
        // The merged view is read again from 0, up to the marker, the activation point; the old
        // copy, at or below the mailbox_seq the registration kept, is not handed over again.
        const read = await until(
          "the merged read from 0",
          () =>
            service
              .requestsOf("catchup", CHANGED)
              .slice(reads)
              .find(
                (request) =>
                  typeof request.body === "object" &&
                  request.body !== null &&
                  "read_seq" in request.body
              )?.body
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
      const { position } = await active(REBUILT);
      const identity = await identityOf(position.registration_stream);
      const tails = service.requestsOf("tail", REBUILT).length;
      const watch = await watchPosition(harness, REBUILT);
      try {
        const marker = await storePairMarker(
          REBUILT,
          identity,
          position.registration_seq,
          randomId128()
        );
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
        expect(service.requestsOf("tail", REBUILT)).toHaveLength(tails);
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
        const directory = hostDirectory();
        const { position } = await active(user, directory);
        const firstMarker = position.read_seq;
        const old = { seq: position.registration_seq };
        const first = await identityOf(position.registration_stream);
        // The pair moves to a new identity, which the library takes at its marker.
        const moved = await movePair(user, old.seq);
        const newMarker = await storePairMarker(user, moved.identity, moved.seq);
        await positionWhen(
          harness,
          user,
          "the new pair's marker activates",
          (p) => p.registration_seq === moved.seq && p.read_seq === newMarker
        );
        // ENVOY_NOTIFICATIONS is restored from an archive of its first identity, kept through the
        // old pair's sequence, so the resolver gives the old pair again; fan-out stores a marker of
        // it under an id of its own.
        await restoreStream(harness, NOTIFICATIONS_STREAM, {
          previous: first,
          restoredThrough: old.seq,
        });
        if (restart) {
          for (const session of sessions.splice(0)) await session.close();
        }
        const watch = await watchPosition(harness, user);
        try {
          const again = await storePairMarker(user, first, old.seq, randomId128());
          expect(again).toBeGreaterThan(newMarker);
          if (restart) await active(user, directory);
          const activated = await positionWhen(
            harness,
            user,
            "the old pair's new marker activates",
            (p) => p.registration_seq === old.seq && p.read_seq >= again
          );
          expect(activated.registration_stream).toBe(position.registration_stream);
          expect(registrationStream(moved.identity)).not.toBe(position.registration_stream);
          // The first marker of the old pair, at or below the mailbox_seq the registration kept,
          // activated nothing: no write of the old pair rests on it.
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
        const { ctx } = user;
        const directory = hostDirectory();
        const run = await active(user, directory);
        const committed = commits(user).length;
        const before = registrations(user).length;
        await unresolve(user, run.position.registration_seq);
        // The marker of a pair the resolver does not give: the stream's last sequence under its
        // identity now.
        const { identity, last } = await streamState(harness, NOTIFICATIONS_STREAM);
        const watch = await watchPosition(harness, user);
        try {
          // The host answers the challenge's first report `wait`: only the report asked again,
          // which it records and answers success, lets the registration go.
          let host = run.host;
          if (restart) {
            for (const session of sessions.splice(0)) await session.close();
            await storePairMarker(user, identity, last);
            const clock = retryingClock(origin);
            host = hostStandIn({ directory, now: () => clock.now(), follows: [SEED] });
            host.answerReports(["wait"]);
            sessions.push(await startSession({ cluster, user, clock, host, periods }));
          } else {
            host.answerReports(["wait"]);
            await storePairMarker(user, identity, last);
          }
          await until("registered again", () => commits(user).length === committed + 1);
          const sent = registrations(user, before);
          const acknowledging = sent.at(-1);
          expect(acknowledging?.body).toMatchObject({
            topics: [SEED],
            acknowledges: { reason: "unknown" },
          });
          expect(changeOf(acknowledging)).not.toBe(changeOf(registrations(user)[0]));
          const report = expect.objectContaining({
            mailbox: "context",
            kind: "context_unknown",
            ctx,
          });
          expect(host.reports()).toEqual([report, report]);
          expect(
            host
              .events()
              .filter((event) => event.item === "gap" && event.step === "answered")
              .map((event) => event.outcome)
          ).toEqual(["wait", "applied"]);
          const answer = commits(user).at(-1);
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
      for (const { name, user } of HISTORIES) {
        const { ctx } = user;
        const run = await active(user);
        const committed = commits(user).length;
        const before = registrations(user).length;
        // The host answers the challenge's first report `wait`: only the report asked again,
        // which it records and answers success, lets the registration go.
        run.host.answerReports(["wait"]);
        if (name === "lost" || name === "stale") {
          await loseHead(harness, user, name === "lost" ? "kept" : name);
        } else if (name === "collected") {
          const { revision } = await readHead(harness, user);
          const collected = encodeCatchup("CatchupContextCreation", {
            create: true,
            collect: { keys: 2 },
          });
          await writeHead(harness, user, collected, revision);
        } else {
          await unresolve(user, run.position.registration_seq);
        }
        run.clock.advance(periods.heartbeatMs);
        await until(
          `registered again after the ${name} history`,
          () => commits(user).length === committed + 1
        );
        const [first, again] = registrations(user, before - 1);
        expect(acknowledgesOf(again)).toMatchObject({ reason: "unknown" });
        expect(again?.body).toMatchObject({ topics: [SEED] });
        expect(changeOf(again)).not.toBe(changeOf(first));
        const report = expect.objectContaining({
          mailbox: "context",
          kind: "context_unknown",
          ctx,
          reload: issueReloadHints([SEED]),
        });
        expect(run.host.reports()).toEqual([report, report]);
        expect(
          run.host
            .events()
            .filter((event) => event.item === "gap" && event.step === "answered")
            .map((event) => event.outcome)
        ).toEqual(["wait", "applied"]);
      }
    });

    test("an equal registration answered with the registration in force's change id and seq equal to registration_seq keeps read_seq and the position: the restarted library writes no registration and its next copy is taken", async () => {
      const { sid } = EQUAL;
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
      const inForce = commits(EQUAL).at(-1)?.commit;
      const sent = registrations(EQUAL).length;
      const watch = await watchPosition(harness, EQUAL);
      try {
        const { host } = await active(EQUAL, directory);
        // The answer is the registration in force's own: its change id and its pair.
        const answer = await until("the equal registration answered", () =>
          registrations(EQUAL, sent)
            .map(resultOf)
            .find((result) => result !== undefined)
        );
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
      const moved = await movePair(RETRIED, before.registration_seq);
      const other = {
        registration_seq: moved.seq,
        registration_stream: registrationStream(moved.identity),
      };
      const sent = registrations(RETRIED).length;
      const watch = await watchPosition(harness, RETRIED);
      try {
        await active(RETRIED, directory);
        const registered = await until("the registration's write", () =>
          watch.writes.find((write) => write.outcome === "registered")
        );
        const answer = registrations(RETRIED, sent)
          .map(resultOf)
          .find((result) => result !== undefined);
        expect(answer?.commit).toMatchObject(other);
        expect(registered).toMatchObject({
          ...other,
          read_seq: 0,
          mailbox_seq: before.mailbox_seq,
          accounted_seq: answer?.accounted_seq,
        });
        expect(registered.accounted_at).toBe(answer?.accounted_at);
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

    /**
     * Replaces ENVOY_MAILBOXES as a restore does and records that restore's recovery record in its
     * metadata, kept through the sequence the stream's next message takes, so a marker the row
     * stores next is at restored_through; it returns the new identity and that sequence.
     */
    async function restoreMailboxes(): Promise<{
      readonly identity: string;
      readonly through: number;
    }> {
      const previous = await cluster.mailboxStreamId();
      const identity = await cluster.replaceMailboxes();
      const { last } = await streamState(harness, ENVOY_MAILBOXES_STREAM);
      await restoreStream(harness, ENVOY_MAILBOXES_STREAM, {
        identity,
        previous,
        restoredThrough: last + 1,
      });
      return { identity, through: last + 1 };
    }

    // The last two rows replace the stream every row above them stores in.
    test("(3) R1 retired for absence before the library read its marker: the library registers R2 and keeps its mailbox_seq floor, and R1's marker read afterwards is answered by a tail check naming R2, which changes nothing; after a later restore that keeps R1's marker at or below restored_through, the rebuilt marker names R2, and neither marker changes the position or the activation point", async () => {
      service.leaveUnmarked(LATE);
      const clock = retryingClock(origin);
      const host = hostStandIn({
        directory: hostDirectory(),
        now: () => clock.now(),
        follows: [SEED],
      });
      sessions.push(await startSession({ cluster, user: LATE, clock, host, periods }));
      await until("R1 registered", () => commits(LATE).length === 1);
      const r1 = commits(LATE)[0]?.commit;
      const r1Identity = await identityOf(r1?.registration_stream ?? "");
      await requestsAnswered(clock, periods);
      await retireHead(harness, LATE);
      await heartbeat(clock);
      await until("R2 registered", () => commits(LATE).length === 2);
      const r2 = commits(LATE)[1]?.commit;
      const r2Identity = await identityOf(r2?.registration_stream ?? "");
      await storePairMarker(LATE, r2Identity, r2?.registration_seq ?? 0);
      const active = await positionWhen(
        harness,
        LATE,
        "R2's marker activates",
        (p) => p.registration_seq === r2?.registration_seq && p.read_seq > 0
      );
      await requestsAnswered(clock, periods);
      const tails = service.requestsOf("tail", LATE).length;
      const watch = await watchPosition(harness, LATE);
      try {
        const marker = await storePairMarker(LATE, r1Identity, r1?.registration_seq ?? 0);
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
        expect(service.requestsOf("tail", LATE)).toHaveLength(tails + 1);
        expect(watch.writes.filter((write) => write.outcome === "registered")).toEqual([]);
        // The read that brought R1's marker is answered before the restore: the service answers
        // the context's next read unavailable until that read's run has ended, and a run the
        // restore cuts into can hold it past this row's guard.
        await requestsAnswered(clock, periods);
        // A later restore of ENVOY_MAILBOXES keeps R1's marker at or below restored_through, and
        // fan-out rebuilds R2's marker above it.
        const { identity, through } = await restoreMailboxes();
        const kept = await storePairMarker(LATE, r1Identity, r1?.registration_seq ?? 0);
        expect(kept).toBe(through);
        await until("the restored stream read past R1's kept marker", () =>
          watch.writes.some(
            (write) => write.mailbox_stream_id === identity && write.read_seq >= kept
          )
        );
        // R1's kept marker activated nothing: the context still reads its merged view, so no
        // write under the new identity moved mailbox_seq.
        const restored = watch.writes.filter((write) => write.mailbox_stream_id === identity);
        expect(restored.map((write) => write.mailbox_seq)).toEqual(restored.map(() => 0));
        const rebuilt = await storePairMarker(
          LATE,
          r2Identity,
          r2?.registration_seq ?? 0,
          randomId128()
        );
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
      const { sid } = KEPT;
      const run = await active(KEPT, hostDirectory(), NAMED);
      const r1 = commits(KEPT)[0]?.commit;
      const r1Identity = await identityOf(r1?.registration_stream ?? "");
      await retireHead(harness, KEPT);
      await heartbeat(run.clock);
      await until("R2 registered", () => commits(KEPT).length === 2);
      const r2 = commits(KEPT)[1]?.commit;
      const r2Identity = await identityOf(r2?.registration_stream ?? "");
      await positionWhen(
        harness,
        KEPT,
        "R2's marker activates",
        (p) => p.registration_seq === r2?.registration_seq && p.read_seq > 0
      );
      await requestsAnswered(run.clock, periods);
      const watch = await watchPosition(harness, KEPT);
      try {
        const { identity, through } = await restoreMailboxes();
        const kept = await storePairMarker(KEPT, r1Identity, r1?.registration_seq ?? 0);
        expect(kept).toBe(through);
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
          watch.writes.some(
            (write) => write.mailbox_stream_id === identity && write.read_seq >= kept
          )
        );
        const rebuilt = await storePairMarker(
          KEPT,
          r2Identity,
          r2?.registration_seq ?? 0,
          randomId128()
        );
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
  }
);
