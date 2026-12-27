import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject, issueReloadHints } from "@legion/contracts";
import {
  type CatchupCatchupRequest,
  type CatchupContextHead,
  type CatchupRegisterRequest,
  type CatchupRegisterResult,
  decodeCatchup,
  decodeEnvoyNativePosition,
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_CONTEXT_SYNC_KEY_SUBJECT,
  ENVOY_CONTEXT_SYNC_SUBJECT,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyContextBinding,
  type EnvoyNativePosition,
  encodeCatchup,
  encodeEnvoyNativePosition,
  envoyNativePositionKey,
  envoyTopicDigest,
  formatNatsTimeStamp,
  nativePositionKeySubject,
  registrationStream,
  sessionMailboxSubject,
  sessionServiceSubject,
  storedReadPageBudgetBytes,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type {
  NatsConnection,
  Payload,
  PublishOptions,
  SubscriptionOptions,
} from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  type CatchupPlan,
  catchupRigMissing,
  catchupService,
  type ServedRequest,
} from "../../test/native/catchup-service";
import {
  kvStream,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import {
  headRecords,
  readHead,
  relandHead,
  retireHead,
  writeHead,
} from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { registrationMarkerSource } from "../../test/native/frame-builders";
import {
  mintingStart,
  recordsGeneration,
  writeGenerationKey,
} from "../../test/native/generation-key";
import { answered, type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  dropHeadRecordsAbove,
  purgeNotificationsBelow,
  restoreStream,
  streamState,
} from "../../test/native/notifications-restore";
import { requestLog } from "../../test/native/request-log";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyEnvelope,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  type SessionStart,
  START_MS,
  type StoredCopy,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { CatchupClient } from "../native/catchup-client";
import { nativePeriods } from "../native/clock";
import { cryptoRandomBytes, randomId128 } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import type { NativeSession } from "../native/session";

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-pair-change-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat or presence put falls inside a row's moves of the clock unless it means one. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

const SEED = "notifications.dispatch.issue.QA.*.comment.created";

/** A context's token of the named scope, whose merged view holds the copies of its session's other
 *  contexts that the scope permits, which TOKEN, of PROJECT alone, permits none of; and the token
 *  of such another context. */
const NAMED: TokenAnswer = { ...TOKEN, scope: "named", projects: [PROJECT, "QA"] };
const SIBLING: TokenAnswer = { ...TOKEN, scope: "named", projects: ["QA"] };

/** Session `sid`'s context under `token`. */
function contextOf(token: TokenAnswer, sid: string): NativeSessionUser {
  return { sid, ctx: tokenAnswerContextId(token, sid) };
}

const CHANGED = contextOf(NAMED, "sess-pair-changed");
const CHANGED_SIBLING = contextOf(SIBLING, CHANGED.sid);
const PAGED = contextOf(NAMED, "sess-pair-paged");
const PAGED_SIBLING = contextOf(SIBLING, PAGED.sid);
/** The contexts whose host has not handled a copy when they register again: it answered the copy's
 *  call `wait`, or has not answered it. */
const UNHANDLED = (["wait", "open"] as const).map((call) => {
  const user = contextOf(NAMED, `sess-pair-unhandled-${call}`);
  return { call, user, sibling: contextOf(SIBLING, user.sid) };
});
const REPLACED = contextOf(NAMED, "sess-pair-unhandled-replaced");
const REBUILT = contextOf(NAMED, "sess-pair-rebuilt");
const REBUILT_SIBLING = contextOf(SIBLING, REBUILT.sid);
const BACK = sessionUser("sess-pair-back");
const BACK_RESTART = sessionUser("sess-pair-back-restart");
const UNKNOWN = sessionUser("sess-pair-unknown");
const UNKNOWN_RESTART = sessionUser("sess-pair-unknown-restart");
const HISTORIES = (
  [
    "no-witness-or-birth",
    "unreached-witness",
    "expired-above-b",
    "archive-before-first-restore",
  ] as const
).map((name) => ({
  name,
  user: sessionUser(`sess-pair-history-${name}`),
}));
const EQUAL = sessionUser("sess-pair-equal");
const RETRIED = sessionUser("sess-pair-retried");
const ELSEWHERE = sessionUser("sess-pair-registered-elsewhere");
const LATE = sessionUser("sess-pair-late-marker");
const KEPT = contextOf(NAMED, "sess-pair-kept-marker");
const KEPT_SIBLING = contextOf(SIBLING, KEPT.sid);

/** A topic the orders (A) and (B) follow or unfollow beside SEED. */
const OTHER_TOPIC = "notifications.dispatch.issue.OPS.*.comment.created";

/**
 * The two orders of a registration whose topics equal the registration in force's accepted set but
 * not its current follows: (A) registers SEED, follows OTHER_TOPIC, and a new run whose host
 * follows SEED registers SEED; (B) registers SEED and OTHER_TOPIC, unfollows OTHER_TOPIC, and a new
 * run whose host follows both registers both.
 */
const ORDERS = [
  {
    name: "A",
    user: sessionUser("sess-pair-order-a"),
    first: [SEED],
    change: "follow",
    rerun: [SEED],
  },
  {
    name: "B",
    user: sessionUser("sess-pair-order-b"),
    first: [SEED, OTHER_TOPIC],
    change: "unfollow",
    rerun: [SEED, OTHER_TOPIC],
  },
] as const;

type ViewEvent =
  | { readonly kind: "registered"; readonly position: EnvoyNativePosition }
  | { readonly kind: "merged_read"; readonly request: CatchupCatchupRequest };

function viewWire(connection: NatsConnection, user: NativeSessionUser, events: ViewEvent[]) {
  const writeSubject = nativePositionKeySubject(user.sid, user.ctx);
  const readSubject = sessionServiceSubject("catchup", user.sid, user.ctx);
  const pending = new Map<string, EnvoyNativePosition>();
  return new Proxy(connection, {
    get(target, key) {
      if (key === "publish") {
        return (subject: string, payload?: Payload, options?: PublishOptions) => {
          if (subject === writeSubject && options?.reply !== undefined) {
            const position = decodeEnvoyNativePosition(
              typeof payload === "string" ? payload : (payload ?? new Uint8Array())
            );
            if (position.outcome === "registered") pending.set(options.reply, position);
          }
          if (subject === readSubject) {
            const request = decodeCatchup(
              "CatchupCatchupRequest",
              typeof payload === "string" ? payload : (payload ?? new Uint8Array())
            );
            if ("read_seq" in request) events.push({ kind: "merged_read", request });
          }
          target.publish(subject, payload, options);
        };
      }
      if (key === "subscribe") {
        return (subject: string, options?: SubscriptionOptions) => {
          const callback = options?.callback;
          if (callback === undefined) return target.subscribe(subject, options);
          return target.subscribe(subject, {
            ...options,
            callback(error, message) {
              const position = pending.get(message.subject);
              if (position !== undefined) {
                pending.delete(message.subject);
                if (error === null && message.json<{ error?: unknown }>().error === undefined) {
                  events.push({ kind: "registered", position });
                }
              }
              callback(error, message);
            },
          });
        };
      }
      const value = Reflect.get(target, key, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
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
        PAGED,
        ...UNHANDLED.map(({ user }) => user),
        REPLACED,
        REBUILT,
        BACK,
        BACK_RESTART,
        UNKNOWN,
        UNKNOWN_RESTART,
        ...[UNKNOWN, UNKNOWN_RESTART].map((user) => contextOf(SIBLING, user.sid)),
        ...HISTORIES.map(({ user }) => user),
        EQUAL,
        RETRIED,
        ELSEWHERE,
        LATE,
        KEPT,
        ...ORDERS.map(({ user }) => user),
      ],
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let plan: CatchupPlan;
    let origin = START_MS;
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

    async function active(
      user: NativeSessionUser,
      directory: string = hostDirectory(),
      token: TokenAnswer = TOKEN,
      follows: readonly string[] = [SEED],
      connectSession?: SessionStart["connect"],
      runPeriods = periods
    ): Promise<{
      readonly clock: DrivenClock;
      readonly host: HostStandIn;
      readonly session: NativeSession;
      readonly position: EnvoyNativePosition;
    }> {
      const clock = retryingClock(origin);
      const host = hostStandIn({ directory, now: () => clock.now(), follows });
      const session = await startSession({
        cluster,
        user,
        clock,
        host,
        periods: runPeriods,
        token,
        ...(connectSession === undefined ? {} : { connect: connectSession }),
      });
      sessions.push(session);
      const position = await positionWhen(
        harness,
        user,
        "the context activated",
        (p) => p.activated === true
      );
      await requestsAnswered(clock, periods);
      return { clock, host, session, position };
    }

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

    // Source progress must prove earlier heads landed before a resolution may replace them.
    async function landSync(): Promise<number> {
      const ack = await jetstream(harness).publish(
        ENVOY_CONTEXT_SYNC_KEY_SUBJECT,
        encodeCatchup("CatchupContextSync", { nonce: randomId128() })
      );
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const recordsStream = kvStream(ENVOY_CONTEXT_RECORDS_BUCKET);
      await until(`sync revision ${ack.seq} landed`, async () => {
        const msg = await jsm.streams
          .getMessage(NOTIFICATIONS_STREAM, { last_by_subj: ENVOY_CONTEXT_SYNC_SUBJECT })
          .catch(() => null);
        const source = msg?.header?.get("Nats-Stream-Source") ?? "";
        return source.startsWith(recordsStream) && Number(source.split(" ")[1]) >= ack.seq;
      });
      return ack.seq;
    }

    async function writeUnconfirmedHead(
      user: NativeSessionUser
    ): Promise<{ readonly revision: number; readonly seq: number }> {
      const { revision, head } = await readHead(harness, user);
      if (head === undefined) throw new Error(`${user.sid}.${user.ctx} holds no head`);
      const origin = await recordsGeneration(harness);
      const unconfirmed: CatchupContextHead = {
        status: "registered",
        status_before: "unknown",
        registration: {
          ...head.registration,
          identity: { origin, revision: null },
          seq: null,
          stream: null,
          witness: null,
        },
        follows: head.follows,
        change: {
          ...head.change,
          id: head.registration.id,
          identity: { origin, revision: null },
          kind: "registration",
        },
        parts: head.parts,
        expected_revision: revision,
      };
      const nextRev = await writeHead(
        harness,
        user,
        encodeCatchup("CatchupContextHead", unconfirmed),
        revision
      );
      const record = (await headRecords(harness, user)).find((each) => each.revision === nextRev);
      if (record === undefined) throw new Error(`unconfirmed head revision ${nextRev} not found`);
      return { revision: nextRev, seq: record.seq };
    }

    test("(1) a marker naming another pair is answered by a tail check: the library writes registered with the tail's pair, its first watermark and read_seq 0, keeping mailbox_seq, reads its merged view again from 0, its host gets a sibling context's copy below the new pair's sequence through that read, and it activates at that marker", async () => {
      const { sid } = CHANGED;
      const events: ViewEvent[] = [];
      const { host, position } = await active(
        CHANGED,
        hostDirectory(),
        NAMED,
        [SEED],
        async (options) => viewWire(await connect(options), CHANGED, events)
      );
      const old = await storeCopy(cluster, harness, CHANGED, { label: "under the old pair" });
      const handled = await positionWhen(
        harness,
        CHANGED,
        "the old pair's copy handled",
        (p) => p.mailbox_seq === old.seq
      );
      events.splice(0);
      const tails = service.requestsOf("tail", CHANGED).length;
      const regsBefore = registrations(CHANGED).length;
      const log = await requestLog(cluster, harness, CHANGED);
      const watch = await watchPosition(harness, CHANGED);
      try {
        const moved = await movePair(CHANGED, position.registration_seq);
        const pair = {
          registration_seq: moved.seq,
          registration_stream: registrationStream(moved.identity),
        };
        expect(pair.registration_stream).not.toBe(position.registration_stream);
        const sibling = await storeCopy(cluster, harness, CHANGED_SIBLING, {
          label: "a sibling's copy below the new pair",
          originSubject: "notifications.dispatch.issue.QA.QA-7.comment.created",
          originProject: "QA",
          sourceStreamId: moved.identity,
          sourceSeq: BigInt(moved.seq - 3),
        });
        const marker = await storePairMarker(CHANGED, moved.identity, moved.seq);
        const activated = await positionWhen(
          harness,
          CHANGED,
          "the marker activates",
          (p) => p.activated === true && p.mailbox_seq === marker && p.read_seq === marker
        );
        expect(shown(host, sid)).toEqual([old.digest, sibling.digest]);
        const registered = await until("the new pair's registered write", () =>
          watch.writes.find((write) => write.outcome === "registered")
        );
        const checks = service.requestsOf("tail", CHANGED).slice(tails);
        expect(checks).toHaveLength(1);
        // The marker is answered by the tail check alone: a registration it started would be
        // answered with the moved pair too, and the write below would look the same.
        await until("the marker's tail check logged", () => log.verbs().includes("tail"));
        expect(log.verbs().find((verb) => verb === "tail" || verb === "register")).toBe("tail");
        expect(registrations(CHANGED, regsBefore)).toEqual([]);
        const answer = decodeCatchup("CatchupTailAnswer", checks[0]?.answer ?? "");
        if (!("result" in answer))
          throw new Error(`the tail check was answered ${checks[0]?.answer}`);
        const { accounted_seq, accounted_at } = answer.result.registration;
        expect(answer.result.registration.seq).toBe(pair.registration_seq);
        expect(answer.result.registration.stream).toBe(pair.registration_stream);
        const { activated: _activated, accounted_seq: _seq, accounted_at: _at, ...kept } = handled;
        expect(registered).toEqual({
          ...kept,
          ...pair,
          read_seq: 0,
          accounted_seq,
          ...(accounted_at === undefined ? {} : { accounted_at }),
          outcome: "registered",
          repeats: registered.repeats,
        });
        expect(events[0]).toEqual({ kind: "registered", position: registered });
        expect(events[1]).toEqual({
          kind: "merged_read",
          request: {
            request_id: expect.any(String),
            mailbox_stream_id: handled.mailbox_stream_id,
            read_seq: 0,
          },
        });
        expect(activated.registration_seq).toBe(pair.registration_seq);
        expect(activated.registration_stream).toBe(pair.registration_stream);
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
        for (const write of watch.writes.filter((each) => each.outcome === "registered")) {
          expect(write).toEqual({ ...registered, repeats: write.repeats });
          expect(write.repeats).toBeGreaterThanOrEqual(registered.repeats);
        }
      } finally {
        log.stop();
        watch.stop();
      }
    });

    test("own mail the context handled, more than one merged page holds, does not hold up a new pair's view: the library passes each handled copy with no second call, and the host gets the sibling context's copy behind them before the new pair's marker activates the context", async () => {
      const { sid } = PAGED;
      const { host, position } = await active(PAGED, hostDirectory(), NAMED);
      const maxPayload = harness.info?.max_payload ?? 0;
      const payload = "p".repeat(Math.floor(maxPayload / 3));
      const handled: StoredCopy[] = [];
      while (handled.length * payload.length <= storedReadPageBudgetBytes(maxPayload)) {
        const label = `handled ${handled.length}`;
        const small = new TextDecoder().decode(copyEnvelope(agentSubject(PROJECT, sid), label));
        const envelope = new TextEncoder().encode(
          JSON.stringify({ ...JSON.parse(small), payload })
        );
        handled.push(await storeCopy(cluster, harness, PAGED, { label, envelope }));
      }
      await positionWhen(
        harness,
        PAGED,
        "the old pair's copies handled",
        (p) => p.mailbox_seq === handled.at(-1)?.seq
      );
      const moved = await movePair(PAGED, position.registration_seq);
      const unread = await storeCopy(cluster, harness, PAGED_SIBLING, {
        label: "unread behind the handled mail",
        originSubject: agentSubject(PROJECT, sid),
      });
      const marker = await storePairMarker(PAGED, moved.identity, moved.seq);
      await positionWhen(
        harness,
        PAGED,
        "the new pair's marker activates",
        (p) => p.activated === true && p.mailbox_seq === marker && p.read_seq === marker
      );
      expect(shown(host, sid)).toEqual([...handled, unread].map((copy) => copy.digest));
      for (const copy of handled) {
        expect(answered(host, sid, copy.digest)).toEqual(["applied"]);
      }
    });

    /** `user`'s run on `directory` once it is activated, its host holding each copy's call and
     *  asked again after `hostRetryMs`, past the heartbeat that `registersAgain` moves its clock by. */
    async function activeHolding(user: NativeSessionUser, directory: string) {
      const hostRetryMs = 2 * DAY_MS;
      const run = await active(
        user,
        directory,
        NAMED,
        [SEED],
        undefined,
        nativePeriods({ ...periods, hostRetryMs })
      );
      run.host.holdCalls(true);
      return { ...run, askAgain: () => run.clock.advance(hostRetryMs) };
    }

    /** `user`'s context, retired under it, registers again under another pair at its next
     *  heartbeat, and its new view's first read ends. */
    async function registersAgain(user: NativeSessionUser, clock: DrivenClock): Promise<void> {
      await retireHead(harness, user);
      await heartbeat(clock);
      await until("the registration again", () => commits(user).length === 2);
      const again = commits(user)[1]?.commit;
      await positionWhen(
        harness,
        user,
        "the new pair's write",
        (p) => p.registration_seq === again?.registration_seq
      );
      await requestsAnswered(clock, periods);
    }

    for (const { call, user, sibling } of UNHANDLED) {
      test(`a copy the host ${call === "wait" ? "answered wait" : "has not answered"} when the context registers again under another pair moves the new view past no older copy: a run killed once the host handled it, and before it handled the older copy of a sibling context that the new view holds, leaves that copy to the next run`, async () => {
        const directory = hostDirectory();
        const run = await activeHolding(user, directory);
        const older = await storeCopy(cluster, harness, sibling, {
          label: "the older copy of the sibling",
          originSubject: agentSubject(PROJECT, user.sid),
        });
        const newer = await storeCopy(cluster, harness, user, { label: "the newer copy" });
        await until("the newer copy's call", () => run.host.heldCalls().includes(newer.digest));
        expect(run.host.heldCalls()).toEqual([newer.digest]);
        if (call === "wait") run.host.answerHeld(newer.digest, "wait");
        await registersAgain(user, run.clock);
        if (call === "wait") run.askAgain();
        await until("the older copy's call beside the newer's", () => {
          const held = run.host.heldCalls();
          return held.includes(older.digest) && held.includes(newer.digest);
        });
        run.host.answerHeld(newer.digest);
        await until("the newer copy handled", () =>
          answered(run.host, user.sid, newer.digest).includes("applied")
        );
        await requestsAnswered(run.clock, periods);
        for (const session of sessions.splice(0)) await session.close();
        expect(shown(run.host, user.sid)).toEqual([newer.digest]);
        const { host } = await active(user, directory, NAMED);
        expect(shown(host, user.sid)).toEqual([newer.digest, older.digest]);
      });
    }

    test("a copy the host answered wait, whose stream was replaced before the context registers again under another pair, still reaches the host, since no read of the new stream brings it", async () => {
      const run = await activeHolding(REPLACED, hostDirectory());
      const lost = await storeCopy(cluster, harness, REPLACED, { label: "in the replaced stream" });
      await until("the copy's call", () => run.host.heldCalls().includes(lost.digest));
      run.host.answerHeld(lost.digest, "wait");
      await cluster.replaceMailboxes();
      await registersAgain(REPLACED, run.clock);
      run.host.holdCalls(false);
      run.askAgain();
      await until("the copy shown", () => shown(run.host, REPLACED.sid).includes(lost.digest));
    });

    test("a later marker of the library's own pair tail-checks and durably resets its merged view before reading a sibling copy, then activates at that marker above its retained floor", async () => {
      const events: ViewEvent[] = [];
      const { host, position } = await active(
        REBUILT,
        hostDirectory(),
        NAMED,
        [SEED],
        async (options) => viewWire(await connect(options), REBUILT, events)
      );
      const old = await storeCopy(cluster, harness, REBUILT, {
        label: "before the rebuilt marker",
      });
      const handled = await positionWhen(
        harness,
        REBUILT,
        "the old copy handled",
        (p) => p.mailbox_seq === old.seq
      );
      expect(handled.activated).toBe(true);
      expect(handled.mailbox_seq).toBeGreaterThan(position.mailbox_seq);
      const identity = await identityOf(position.registration_stream);
      const tails = service.requestsOf("tail", REBUILT).length;
      events.splice(0);
      const watch = await watchPosition(harness, REBUILT);
      try {
        const sibling = await storeCopy(cluster, harness, REBUILT_SIBLING, {
          label: "a sibling's copy before the rebuilt marker",
          originSubject: agentSubject(PROJECT, REBUILT.sid),
        });
        const marker = await storePairMarker(
          REBUILT,
          identity,
          position.registration_seq,
          randomId128()
        );
        expect(marker).toBeGreaterThan(handled.mailbox_seq);
        const passed = await positionWhen(
          harness,
          REBUILT,
          "the rebuilt marker activates",
          (p) => p.activated === true && p.mailbox_seq === marker && p.read_seq === marker
        );
        const registered = await until("the same pair's reset write", () =>
          watch.writes.find((write) => write.outcome === "registered")
        );
        const checks = service.requestsOf("tail", REBUILT).slice(tails);
        expect(checks).toHaveLength(1);
        const answer = decodeCatchup("CatchupTailAnswer", checks[0]?.answer ?? "");
        if (!("result" in answer))
          throw new Error(`the tail check was answered ${checks[0]?.answer}`);
        const { accounted_seq, accounted_at } = answer.result.registration;
        expect(answer.result.registration.seq).toBe(position.registration_seq);
        expect(answer.result.registration.stream).toBe(position.registration_stream);
        const { activated: _activated, accounted_seq: _seq, accounted_at: _at, ...kept } = handled;
        expect(registered).toEqual({
          ...kept,
          read_seq: 0,
          accounted_seq,
          ...(accounted_at === undefined ? {} : { accounted_at }),
          outcome: "registered",
          repeats: registered.repeats,
        });
        expect(events[0]).toEqual({ kind: "registered", position: registered });
        expect(events[1]).toEqual({
          kind: "merged_read",
          request: {
            request_id: expect.any(String),
            mailbox_stream_id: handled.mailbox_stream_id,
            read_seq: 0,
          },
        });
        expect(passed.registration_seq).toBe(position.registration_seq);
        expect(passed.registration_stream).toBe(position.registration_stream);
        expect(passed.outcome).toBe("accounted");
        expect(
          watch.writes
            .slice(watch.writes.indexOf(registered))
            .filter((write) => write.activated === true && write.mailbox_seq < marker)
        ).toEqual([]);
        expect(
          watch.writes.every((write, index) => {
            const before = watch.writes[index - 1];
            return before === undefined || write.mailbox_seq >= before.mailbox_seq;
          })
        ).toBe(true);
        expect(shown(host, REBUILT.sid)).toEqual([old.digest, sibling.digest]);
        expect(answered(host, REBUILT.sid, old.digest)).toEqual(["applied"]);
        const later = await storeCopy(cluster, harness, REBUILT, {
          label: "after the rebuilt marker",
        });
        await positionWhen(harness, REBUILT, "the later copy handled", (p) => {
          return p.activated === true && p.mailbox_seq === later.seq;
        });
        expect(shown(host, REBUILT.sid)).toEqual([old.digest, sibling.digest, later.digest]);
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
          // activated nothing: no write of the old pair before the new marker is activated.
          expect(
            watch.writes.filter(
              (write) =>
                write.registration_seq === old.seq &&
                write.activated === true &&
                write.read_seq < again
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
        const oldPosition = await positionWhen(
          harness,
          user,
          "the old registration's watermark durable",
          (p) => p.accounted_seq > 0 && p.accounted_at !== undefined
        );
        const sibling = contextOf(SIBLING, user.sid);
        const earlier = await active(sibling, hostDirectory(), SIBLING);
        sessions.splice(sessions.indexOf(earlier.session), 1);
        await earlier.session.close();
        const stored = await readPosition(harness, sibling);
        if (stored === undefined) throw new Error("the sibling stored no position");
        // An earlier context's older watermark lowers the replacing registration's first
        // watermark below this context's own, so keeping the old one cannot pass as taking it.
        const earlierAt = formatNatsTimeStamp(BigInt(Date.now() - DAY_MS) * 1_000_000n);
        await (await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET)).update(
          envoyNativePositionKey(sibling.sid, sibling.ctx),
          encodeEnvoyNativePosition({
            ...stored.position,
            accounted_seq: 0,
            accounted_at: earlierAt,
          }),
          stored.revision
        );
        const committed = commits(user).length;
        const before = registrations(user).length;
        await unresolve(user, run.position.registration_seq);
        // The marker of a pair the resolver does not give: the stream's last sequence under its
        // identity now.
        const { identity, last } = await streamState(harness, NOTIFICATIONS_STREAM);
        const log = await requestLog(cluster, harness, user);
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
          // A running context asks catch-up which registration is in force before it registers;
          // one that starts registers first, as every start does.
          if (!restart) {
            await until("the marker's tail check logged", () => log.verbs().includes("tail"));
            expect(log.verbs().find((verb) => verb === "tail" || verb === "register")).toBe("tail");
          }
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
          const answer = resultOf(acknowledging);
          if (answer === undefined) throw new Error("the acknowledged registration has no result");
          expect(answer.accounted_seq).toBe(0);
          expect(answer.accounted_at).toBe(earlierAt);
          expect(answer.accounted_seq).not.toBe(oldPosition.accounted_seq);
          expect(answer.accounted_at).not.toBe(oldPosition.accounted_at);
          const registered = await until("the new registration's first position write", () =>
            watch.writes.find(
              (write) =>
                write.registration_seq === answer.commit.registration_seq &&
                write.registration_stream === answer.commit.registration_stream
            )
          );
          expect(registered).toMatchObject({
            outcome: "registered",
            read_seq: 0,
            accounted_seq: answer.accounted_seq,
          });
          expect(registered.accounted_at).toBe(answer.accounted_at);
        } finally {
          log.stop();
          watch.stop();
        }
      });
    }

    test("(8) a tail check answering an unknown challenge in each of the four unknown histories of registration-resolution case 8 is reported context_unknown with the follows the host holds before the registration again, which goes with acknowledges under a new change id", async () => {
      for (const { name, user } of HISTORIES) {
        const { ctx } = user;
        const beforeFirst =
          name === "archive-before-first-restore"
            ? await streamState(harness, NOTIFICATIONS_STREAM)
            : undefined;
        const afterFirst =
          beforeFirst === undefined
            ? undefined
            : await restoreStream(harness, NOTIFICATIONS_STREAM, {
                restoredThrough: beforeFirst.last,
              });
        const run = await active(user);
        const committed = commits(user).length;
        const before = registrations(user).length;
        if (name === "no-witness-or-birth") {
          const own = await writeUnconfirmedHead(user);
          await purgeNotificationsBelow(harness, own.seq + 1);
          const synced = await landSync();
          expect(synced).toBeGreaterThan(own.revision);
        } else if (name === "unreached-witness") {
          const moved = await movePair(user, run.position.registration_seq);
          run.clock.advance(periods.heartbeatMs);
          await until(
            "the witness written under the moved identity",
            async () =>
              (await readHead(harness, user)).head?.registration.witness?.stream ===
              registrationStream(moved.identity)
          );
          await requestsAnswered(run.clock, periods);
          await dropHeadRecordsAbove(harness, user, 0);
          await restoreStream(harness, NOTIFICATIONS_STREAM, {
            previous: randomId128(),
            restoredThrough: run.position.registration_seq - 1,
          });
          await landSync();
        } else if (name === "expired-above-b") {
          const moved = await movePair(user, run.position.registration_seq);
          await purgeNotificationsBelow(harness, moved.seq + 1);
          await landSync();
        } else {
          await until(
            "the witness written in the first restore's identity",
            async () =>
              (await readHead(harness, user)).head?.registration.witness?.stream ===
              registrationStream(afterFirst as string)
          );
          await dropHeadRecordsAbove(harness, user, beforeFirst?.last ?? 0);
          await restoreStream(harness, NOTIFICATIONS_STREAM, {
            previous: beforeFirst?.identity,
            restoredThrough: beforeFirst?.last ?? 0,
          });
          await landSync();
        }
        expect((await readHead(harness, user)).head?.lost).toBeUndefined();
        run.host.answerReports(["wait"]);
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

    /** Registers `user`'s context with `topics` as another process of its session does, and returns
     *  its commit answer. No marker of it is stored, so the first process learns of it only from an
     *  answer. */
    async function registerElsewhere(user: NativeSessionUser, topics: readonly string[]) {
      service.leaveUnmarked(user);
      const connection = await cluster.connectSession(user.sid, user.ctx);
      const context = { session: user.sid, context: user.ctx, random: cryptoRandomBytes };
      const inbox = new ContextInbox({ ...context, connection, clock: drivenClock(origin) });
      try {
        await connection.flush();
        const client = new CatchupClient({ ...context, inbox, periods });
        const { scope, read_only, projects } = TOKEN;
        const change = client.newChangeId();
        const outcome = await settled(
          "the other process's registration",
          client.change(
            client.stageChange("register", { change, scope, read_only, projects, topics }),
            client.newRequestId()
          )
        );
        if (outcome.type !== "answer" || !("result" in outcome.value)) {
          throw new Error(`the other process's registration ended ${JSON.stringify(outcome)}`);
        }
        return outcome.value.result.commit;
      } finally {
        inbox.close();
        await connection.close();
      }
    }

    test("a follow that commits under a registration another process made takes the first watermark of the tail check's answer, not the commit's own: a context whose stored position is older than retention is told a retention gap", async () => {
      const { sid, ctx } = ELSEWHERE;
      const { host, session } = await active(ELSEWHERE);
      const stored = await readPosition(harness, ELSEWHERE);
      if (stored === undefined) throw new Error("the context stored no position");
      const aged = formatNatsTimeStamp(BigInt(Date.now() - 80 * 60 * 60 * 1000) * 1_000_000n);
      await (await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET)).update(
        envoyNativePositionKey(sid, ctx),
        encodeEnvoyNativePosition({ ...stored.position, accounted_at: aged }),
        stored.revision
      );
      const elsewhere = await registerElsewhere(ELSEWHERE, [OTHER_TOPIC]);
      const reported = host.reports().length;
      const watch = await watchPosition(harness, ELSEWHERE);
      try {
        const commit = await settled(
          "the follow",
          session.follow([`notifications.dispatch.issue.${PROJECT}.*.comment.created`])
        );
        expect(commit.registration_seq).toBe(elsewhere.registration_seq);
        const registered = await until("the other registration's write", () =>
          watch.writes.find((write) => write.registration_seq === elsewhere.registration_seq)
        );
        expect(registered).toMatchObject({ outcome: "registered", accounted_at: aged });
        await until("the retention gap told", () => host.reports().length > reported);
        expect(host.reports().slice(reported)).toEqual([
          expect.objectContaining({ mailbox: "session", kind: "retention" }),
        ]);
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

    for (const order of ORDERS) {
      test(`(${order.name}) a new run whose host's follows equal the accepted set of the registration in force but not its current follows registers exactly its host's follows: catch-up commits a replacing registration under a new pair, and the head follows exactly that set`, async () => {
        const { user } = order;
        const directory = hostDirectory();
        const first = await active(user, directory, TOKEN, order.first);
        await (order.change === "follow"
          ? first.session.follow([OTHER_TOPIC])
          : first.session.unfollow([OTHER_TOPIC]));
        const inForce = commits(user).at(-1)?.commit;
        for (const session of sessions.splice(0)) await session.close();
        const sent = registrations(user).length;
        await active(user, directory, TOKEN, order.rerun);
        const answered = await until("the new run's registration answered", () =>
          registrations(user, sent).find((request) => resultOf(request) !== undefined)
        );
        const request = registrations(user, sent)[0]?.body as CatchupRegisterRequest | undefined;
        expect([...(request?.topics ?? [])].sort()).toEqual([...order.rerun].sort());
        const answer = resultOf(answered);
        expect(answer?.commit.change).toBe(changeOf(answered));
        expect(answer?.commit.change).not.toBe(inForce?.change);
        expect(answer?.commit.registration_seq).not.toBe(inForce?.registration_seq);
        const { head } = await readHead(harness, user);
        expect([...(head?.follows ?? [])].sort()).toEqual(order.rerun.map(envoyTopicDigest).sort());
      });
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
