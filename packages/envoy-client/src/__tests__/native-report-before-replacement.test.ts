import { afterEach, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { agentSubject, issueReloadHints, SUBJECT_MAX_BYTES } from "@legion/contracts";
import {
  CATCHUP_LIMITS,
  CATCHUP_RECOVERY_METADATA_PREFIX,
  type CatchupContextHead,
  type CatchupRegisterRequest,
  type CatchupRegisterResult,
  contextHeadKeySubject,
  decodeCatchup,
  decodeEnvoyContextChallenge,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyContextRefusal,
  ENVOY_CONTEXT_CHANGE_VERSION,
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_CONTEXT_SYNC_KEY_SUBJECT,
  ENVOY_CONTEXT_SYNC_SUBJECT,
  ENVOY_MAILBOXES_STREAM,
  type EnvoyContextBinding,
  type EnvoyContextRefusal,
  encodeCatchup,
  encodeEnvoyContextChallenge,
  envoyContextCkey,
  gapChallengeRecordKey,
  gapLossRecordKey,
  NATS_MSG_ID_HEADER,
  NATS_TTL_HEADER,
  registrationStream,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import {
  type ConnectionOptions,
  headers,
  type NatsConnection,
  type SubscriptionOptions,
} from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  catchupRigMissing,
  catchupService,
  type ServedRequest,
  storeRegistrationMarker,
} from "../../test/native/catchup-service";
import {
  type CatchupRequestRecord,
  type CatchupStandIn,
  catchupStandIn,
} from "../../test/native/catchup-stand-in";
import { failHistoryRead, fillRecords } from "../../test/native/catchup-states";
import {
  kvStream,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  publishExpecting,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { connectionGate } from "../../test/native/connection-gate";
import {
  collectHead,
  headRecords,
  loseHead,
  readHead,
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
import {
  answered,
  contextRecordKey,
  type HostCrashPoint,
  type HostStandIn,
  hostStandIn,
  shown,
} from "../../test/native/host-stand-in";
import {
  dropHeadRecordsAbove,
  purgeNotificationsBelow,
  restoreStream,
  streamState,
} from "../../test/native/notifications-restore";
import { refuseTails } from "../../test/native/refused-tails";
import { type LoggedRequest, requestLog } from "../../test/native/request-log";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  type StoredCopy,
  sessionOptions,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
} from "../../test/native/session-harness";
import { rowDrivesRetries } from "../../test/native/unavailable-retries";
import { type NativePeriods, nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import { changeNativeScope } from "../native/scope";
import type { NativeSession } from "../native/session";
import { endNativeSession } from "../native/session-end";

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-report-before-replacement-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const DAY_MS = 24 * 60 * 60 * 1000;
const periods = nativePeriods({
  heartbeatMs: DAY_MS,
  presenceMs: DAY_MS,
  hostAnswerWaitMs: 30_000,
});

const SEED = "notifications.dispatch.issue.QA.*.comment.created";
const COMMITTED = "notifications.dispatch.issue.OPS.*.comment.created";
const PENDING = "notifications.dispatch.issue.HOLD.*.comment.created";

const LARGE_TOKEN: TokenAnswer = {
  ...TOKEN,
  projects: Array.from({ length: 45_000 }, (_, i) => `P${String(i).padStart(9, "0")}`),
};
const LARGE_TOPICS = Array.from({ length: CATCHUP_LIMITS.topics }, (_, i) => {
  const prefix = `notifications.${String(i).padStart(3, "0")}.`;
  return prefix + '"'.repeat(SUBJECT_MAX_BYTES - prefix.length);
});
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
const INDEPENDENT = sessionUser("sess-rbr-independent");
const NEVER_REPORTS = sessionUser("sess-rbr-never-reports");
const CRASHES = (
  ["before-effect", "after-effect-before-record", "after-record-before-receipt"] as const
).map((point) => ({ point, user: sessionUser(`sess-rbr-crash-${point}`) }));
const AFTER_SUCCESS = sessionUser("sess-rbr-after-success");
const COMMIT_LOST = sessionUser("sess-rbr-commit-lost");
const PARTS = { sid: "sess-rbr-parts", ctx: tokenAnswerContextId(LARGE_TOKEN, "sess-rbr-parts") };
const RETRIED = sessionUser("sess-rbr-retried");
const CREATED = {
  sid: "sess-rbr-created",
  ctx: tokenAnswerContextId(LARGE_TOKEN, "sess-rbr-created"),
};
const PAIR_TRIES = 20;
const PAIRS = Array.from({ length: PAIR_TRIES }, (_, i) => {
  const sid = `sess-rbr-pair-${i}`;
  return [
    { user: sessionUser(sid), token: TOKEN },
    { user: { sid, ctx: tokenAnswerContextId(SIBLING_TOKEN, sid) }, token: SIBLING_TOKEN },
  ] as const;
});
const UNFOLLOWED = sessionUser("sess-rbr-unfollowed");
const RELOAD = sessionUser("sess-rbr-reload");
const LOSS_C = sessionUser("sess-rbr-loss");
const LOSS_A: NativeSessionUser = {
  sid: LOSS_C.sid,
  ctx: tokenAnswerContextId(SIBLING_TOKEN, LOSS_C.sid),
};
const MARKER_LOST = sessionUser("sess-rbr-marker-lost");
const COMPETING = sessionUser("sess-rbr-competing");
const MOVED_EQUAL = sessionUser("sess-rbr-moved-equal");
const STALE_COLLECTED = sessionUser("sess-rbr-stale-collected");
const STALE_AGED = sessionUser("sess-rbr-stale-aged");
const PARTS_LOSS = {
  sid: "sess-rbr-parts-loss",
  ctx: tokenAnswerContextId(LARGE_TOKEN, "sess-rbr-parts-loss"),
};
const PARTS_COLLECT = {
  sid: "sess-rbr-parts-collect",
  ctx: tokenAnswerContextId(LARGE_TOKEN, "sess-rbr-parts-collect"),
};
const UNFOLLOW_UNAVAIL = sessionUser("sess-rbr-unfollow-unavail");
const RET_UNRESOLVED = sessionUser("sess-rbr-ret-unresolved");
const RET_EXPIRED = sessionUser("sess-rbr-ret-expired");
const RET_COLLECTED = sessionUser("sess-rbr-ret-collected");
const COLLECTED_BEGUN = sessionUser("sess-rbr-collected-begun");
const SCOPE_OLD = sessionUser("sess-rbr-scope-aged");
const SCOPE_NEW: NativeSessionUser = {
  sid: SCOPE_OLD.sid,
  ctx: tokenAnswerContextId(SIBLING_TOKEN, SCOPE_OLD.sid),
};
const CLOCK_STEP = sessionUser("sess-rbr-clock-step");
const NOTIF_RESTORED = sessionUser("sess-rbr-notif-restored");
const UNAVAIL_LOST = sessionUser("sess-rbr-unavail-lost");
const UNAVAIL_MISSING_ID = sessionUser("sess-rbr-unavail-missing-id");
const UNAVAIL_WITNESS_ID = sessionUser("sess-rbr-unavail-witness-id");
const UNAVAIL_WITNESS_DIFF = sessionUser("sess-rbr-unavail-witness-diff");
const UNAVAIL_BEFORE_RELAND = sessionUser("sess-rbr-unavail-before-reland");
const UNAVAIL_CORRUPT = sessionUser("sess-rbr-unavail-corrupt");
const STALE_BUCKET = sessionUser("sess-rbr-stale-bucket");
const RESTORED_C = sessionUser("sess-rbr-restored-c");
const PARTIAL_SCAN = sessionUser("sess-rbr-partial-scan");
const RESTORE_SCAN = sessionUser("sess-rbr-restore-scan");
const UNAVAIL_UNCONFIRMED = sessionUser("sess-rbr-unavail-unconfirmed");
const E1_E2 = sessionUser("sess-rbr-e1-e2");
const FOUND_LOST = sessionUser("sess-rbr-found-lost");
function sha256(bytes: string | Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}

function lossOf(digit: string): string {
  return digit.repeat(64);
}

function steps(host: HostStandIn, item: "gap" | "context", step: string) {
  return host.events().filter((event) => event.item === item && event.step === step);
}

async function pass(clock: DrivenClock, ms: number, what: string): Promise<void> {
  await until(what, () => clock.pending().some((timer) => timer.ms === ms));
  clock.advance(ms);
}

interface Begun {
  readonly clock: DrivenClock;
  readonly host: HostStandIn;
  readonly session: NativeSession;
}

interface BeginOptions {
  readonly follows?: readonly string[];
  readonly minted?: false;
  readonly token?: TokenAnswer;
  readonly directory?: string;
  readonly clock?: DrivenClock;
  readonly clockMarginMs?: number;
  readonly prepare?: (host: HostStandIn) => void;
  readonly periods?: NativePeriods;
  readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "report before replacement in a native session, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      catchup: service,
      sessions: [
        START,
        REBOUND,
        HISTORY,
        MINTED,
        UNMINTED,
        AGED,
        ASKED,
        KEPT,
        COLLECTED,
        FULL,
        INDEPENDENT,
        NEVER_REPORTS,
        ...CRASHES.map(({ user }) => user),
        AFTER_SUCCESS,
        COMMIT_LOST,
        PARTS,
        RETRIED,
        CREATED,
        ...PAIRS.flatMap((pair) => pair.map(({ user }) => user)),
        UNFOLLOWED,
        RELOAD,
        LOSS_C,
        LOSS_A,
        MARKER_LOST,
        COMPETING,
        MOVED_EQUAL,
        STALE_COLLECTED,
        STALE_AGED,
        PARTS_LOSS,
        PARTS_COLLECT,
        UNFOLLOW_UNAVAIL,
        RET_UNRESOLVED,
        RET_EXPIRED,
        RET_COLLECTED,
        COLLECTED_BEGUN,
        SCOPE_OLD,
        SCOPE_NEW,
        CLOCK_STEP,
        NOTIF_RESTORED,
        UNAVAIL_LOST,
        UNAVAIL_MISSING_ID,
        UNAVAIL_WITNESS_ID,
        UNAVAIL_WITNESS_DIFF,
        UNAVAIL_BEFORE_RELAND,
        UNAVAIL_CORRUPT,
        STALE_BUCKET,
        RESTORED_C,
        PARTIAL_SCAN,
        RESTORE_SCAN,
        UNAVAIL_UNCONFIRMED,
        E1_E2,
        FOUND_LOST,
      ],
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    // A newly minted session must postdate the server's generation key.
    let generationAt = START_MS;
    let origin = START_MS;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        generationAt = await writeGenerationKey(harness);
        origin = mintingStart(generationAt);
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    async function begin(user: NativeSessionUser, options: BeginOptions = {}): Promise<Begun> {
      const clock = options.clock ?? drivenClock(origin);
      const host = hostStandIn({
        directory: options.directory ?? hostDirectory(),
        now: () => clock.now(),
        follows: options.follows ?? [SEED],
        ...(options.clockMarginMs === undefined ? {} : { clockMarginMs: options.clockMarginMs }),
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
        ...(options.connect === undefined ? {} : { connect: options.connect }),
      });
      sessions.push(session);
      return { clock, host, session };
    }

    function forget(session: NativeSession): void {
      sessions.splice(sessions.indexOf(session), 1);
    }

    function registrations(user: NativeSessionUser, from = 0): ServedRequest[] {
      return service
        .requestsOf("register", user)
        .filter((request) => request.body !== undefined)
        .slice(from);
    }

    function acknowledgesOf(request: ServedRequest | undefined): EnvoyContextBinding | undefined {
      return (request?.body as { readonly acknowledges?: EnvoyContextBinding } | undefined)
        ?.acknowledges;
    }

    function changeOf(request: ServedRequest | undefined): string | undefined {
      return (request?.body as { readonly change?: string } | undefined)?.change;
    }

    function acknowledged(user: NativeSessionUser, from = 0): ServedRequest[] {
      return registrations(user, from).filter((request) => acknowledgesOf(request) !== undefined);
    }

    /**
     * Waits until `clock` holds the retry of a report its host answered `wait`, or `user`'s
     * context sent a registration that acknowledges a challenge from the `from`th on, as a library
     * that registers before its host's success does at once. No other wait of that period is armed
     * before the context registers.
     */
    async function reportRetryArmed(
      clock: DrivenClock,
      user: NativeSessionUser,
      from: number
    ): Promise<void> {
      await until(
        "the report's retry armed, or a registration sent",
        () =>
          clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
          acknowledged(user, from).length > 0
      );
    }

    function answerAs<T>(request: ServedRequest, decode: (answer: string) => T): T | undefined {
      if (request.answer === undefined) return undefined;
      try {
        return decode(request.answer);
      } catch {
        return undefined;
      }
    }

    /** `pick`'s request once the service's observer holds its answer, which it can record after
     *  the session took that answer. */
    async function observedAnswer(
      what: string,
      pick: () => ServedRequest | undefined
    ): Promise<ServedRequest> {
      return until(`${what} answered on the service's observer`, () => {
        const request = pick();
        return request?.answer === undefined ? undefined : request;
      });
    }

    /**
     * Waits until `user`'s context has activated, its position's read_seq above 0. Catch-up answers
     * a read unavailable while the context's read before it is still on its work queue, and the
     * library reads again only once that interval has passed on `clock`, which this moves on.
     */
    async function activated(user: NativeSessionUser, clock: DrivenClock): Promise<void> {
      await until(`${user.sid}'s context activated`, async () => {
        if (clock.pending().some((timer) => timer.ms === periods.unavailableRetryMs)) {
          clock.advance(periods.unavailableRetryMs);
        }
        const read = await readPosition(harness, user);
        return read !== undefined && read.position.read_seq > 0;
      });
    }

    function commits(user: NativeSessionUser): CatchupRegisterResult[] {
      const results = new Map<string, CatchupRegisterResult>();
      for (const request of service.requestsOf("register", user)) {
        const result = answerAs(request, (answer) =>
          decodeCatchup("CatchupRegisterResult", answer)
        );
        if (result !== undefined && !results.has(result.commit.change)) {
          results.set(result.commit.change, result);
        }
      }
      return [...results.values()];
    }

    async function registerFirst(
      user: NativeSessionUser,
      options: Pick<BeginOptions, "token" | "follows"> = {}
    ): Promise<void> {
      const { session } = await begin(user, options);
      await until(`${user.sid}'s first read's watermark stored`, async () => {
        const tails = service
          .requestsOf("catchup", user)
          .map((request) => answerAs(request, (raw) => decodeCatchup("CatchupCatchupAnswer", raw)))
          .flatMap((answer) =>
            answer !== undefined && "result" in answer ? [answer.result.tail_seq] : []
          );
        const read = await readPosition(harness, user);
        return read !== undefined && tails.includes(read.position.accounted_seq);
      });
      expect(commits(user)).toHaveLength(1);
      forget(session);
      await session.close();
    }

    test("(1, a) a start whose registration resolves unknown reports it before any registration with acknowledges, asked again after wait, a throw and no answer, and registers once under a new change id after the host's success", async () => {
      const { sid, ctx } = START;
      await registerFirst(START);
      const lost = await loseHead(harness, START, "kept");
      const before = registrations(START).length;
      const { clock, host } = await begin(START, {
        prepare: (stand) => stand.answerReports(["wait", "throw", "silent"]),
      });
      for (const [n, ms] of [
        [1, periods.hostRetryMs],
        [2, periods.hostRetryMs],
        [3, periods.hostAnswerWaitMs],
      ] as const) {
        await until(`report ${n}`, () => steps(host, "gap", "called").length === n);
        expect(acknowledged(START, before)).toEqual([]);
        await pass(clock, ms, `the wait after report ${n}`);
      }
      await pass(clock, periods.hostRetryMs, "the retry after a report with no answer");
      await until("the registration again committed", () => commits(START).length === 2);
      const [first, again] = registrations(START, before);
      expect(registrations(START, before)).toHaveLength(2);
      expect(acknowledgesOf(first)).toBeUndefined();
      const binding = acknowledgesOf(again) as EnvoyContextBinding;
      expect(binding).toMatchObject({
        context: envoyContextCkey(sid, ctx),
        reason: "unknown",
        revision: lost.revision,
        state: sha256(lost.bytes),
      });
      expect(changeOf(again)).not.toBe(changeOf(first));
      const report = {
        session: sid,
        mailbox: "context",
        kind: "context_unknown",
        ctx,
        recordKey: contextRecordKey(ctx, gapChallengeRecordKey(binding)),
        reload: issueReloadHints([SEED]),
      } as const;
      expect(host.reports()).toEqual([report, report, report, report]);
      expect(steps(host, "gap", "recorded")).toHaveLength(1);
      expect(steps(host, "context", "called")).toEqual([]);
    });

    test("(4, 6, 11) an acknowledgement whose state changed meanwhile meets a challenge with another binding, which gets its own report under its own key and a registration under another new change id", async () => {
      await registerFirst(REBOUND);
      const kept = await loseHead(harness, REBOUND, "kept");
      const before = registrations(REBOUND).length;
      const { clock, host } = await begin(REBOUND, {
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("the first report", () => steps(host, "gap", "called").length === 1);
      const stale = await loseHead(harness, REBOUND, "stale");
      await pass(clock, periods.hostRetryMs, "the report's retry");
      await until("registered", () => commits(REBOUND).length === 2);
      const sent = registrations(REBOUND, before);
      expect(sent).toHaveLength(3);
      expect(new Set(sent.map(changeOf)).size).toBe(3);
      const [, earlier, later] = sent.map(acknowledgesOf);
      expect(earlier?.state).toBe(sha256(kept.bytes));
      expect(later?.state).toBe(sha256(stale.bytes));
      expect(host.reports().map((report) => report.recordKey)).toEqual(
        [earlier, earlier, later].map((binding) =>
          contextRecordKey(REBOUND.ctx, gapChallengeRecordKey(binding as EnvoyContextBinding))
        )
      );
      expect(steps(host, "gap", "recorded")).toHaveLength(2);
    });

    test("(4, exact E1/E2) an acknowledgement of E1 after another instance registers R1 and a restore makes R1 unresolvable is answered with E2, which is reported before replacement", async () => {
      await registerFirst(E1_E2);
      await loseHead(harness, E1_E2, "kept");
      const before = registrations(E1_E2).length;
      const first = await begin(E1_E2, {
        follows: [COMMITTED],
        prepare: (host) => host.answerReports(["wait"]),
      });
      await until("E1 report held", () => steps(first.host, "gap", "called").length === 1);
      await reportRetryArmed(first.clock, E1_E2, before);
      // A tail check of the rival answered unavailable would have the pacer move this clock and
      // fire the report retry, of the same interval, before the restore.
      const paced = rowDrivesRetries(first.clock);
      // A marker of R1 would reach the first run's live subscription and start a tail check that
      // takes R1 in force, so the first run would never send its E1 acknowledgement.
      service.leaveUnmarked(E1_E2);
      const rival = await begin(E1_E2);
      await until("R1 committed", () => commits(E1_E2).length === 2);
      forget(rival.session);
      await rival.session.close();
      const r1 = commits(E1_E2)[1]?.commit.registration_seq ?? 0;
      await dropHeadRecordsAbove(harness, E1_E2, r1 - 1);
      await restoreStream(harness, NOTIFICATIONS_STREAM, { restoredThrough: r1 - 1 });
      await purgeNotificationsBelow(harness, r1 + 1);
      await landSync();
      await pass(first.clock, periods.hostRetryMs, "E1 report success");
      paced();
      await until("replacement after E2", () => commits(E1_E2).length === 3);
      const stale = await until("the acknowledgement answered with E2 observed", () =>
        registrations(E1_E2, before).find(
          (request) =>
            acknowledgesOf(request)?.revision !== undefined &&
            answerAs(request, decodeEnvoyContextChallenge) !== undefined
        )
      );
      const e2 = answerAs(stale, decodeEnvoyContextChallenge)?.challenge;
      expect(e2?.revision).not.toBe(acknowledgesOf(stale)?.revision);
      expect(first.host.reports().at(-1)).toMatchObject({
        recordKey: contextRecordKey(E1_E2.ctx, gapChallengeRecordKey(e2 as EnvoyContextBinding)),
        kind: "context_unknown",
      });
      expect(acknowledgesOf(acknowledged(E1_E2).at(-1))).toEqual(e2);
    });

    test("(11, found change over lost head) retrying a committed registration whose answer was lost meets a lost head and reports its challenge before committing under a new change id", async () => {
      await registerFirst(FOUND_LOST);
      await loseHead(harness, FOUND_LOST, "kept");
      const gate = connectionGate();
      gate.dropAnswer("register", {
        which: (body) => new TextDecoder().decode(body).includes("acknowledges"),
      });
      const run = await begin(FOUND_LOST, { connect: gate.connect });
      await until("acknowledged registration committed", () => commits(FOUND_LOST).length === 2);
      await until("commit answer lost", () => gate.droppedAnswers("register") === 1);
      const before = registrations(FOUND_LOST).length;
      const lost = await loseHead(harness, FOUND_LOST, "kept");
      run.host.answerReports(["wait"]);
      await pass(run.clock, periods.catchupAnswerWaitMs, "registration answer wait");
      await until("the found change's challenge reported", () => run.host.reports().length === 2);
      await reportRetryArmed(run.clock, FOUND_LOST, before);
      const retry = await observedAnswer("the retry", () => registrations(FOUND_LOST, before)[0]);
      expect(changeOf(retry)).toBe(commits(FOUND_LOST)[1]?.commit.change);
      expect(answerAs(retry, decodeEnvoyContextChallenge)?.challenge).toMatchObject({
        revision: lost.revision,
        state: sha256(lost.bytes),
      });
      expect(commits(FOUND_LOST)).toHaveLength(2);
      await pass(run.clock, periods.hostRetryMs, "the found change's report retry");
      await until("replacement after found change", () => commits(FOUND_LOST).length === 3);
      expect(changeOf(acknowledged(FOUND_LOST).at(-1))).not.toBe(changeOf(retry));
    });

    test("(9, second history) a context that registers, retires, is collected and registers again once its head's delete marker has expired meets two challenges whose bindings differ in their time alone, and each gets a report under its own key", async () => {
      const directory = hostDirectory();
      const first = await begin(HISTORY, { directory, minted: false });
      await until("registered", () => commits(HISTORY).length === 1);
      forget(first.session);
      await endNativeSession([first.session]);
      await collectHead(harness, HISTORY, "1s");
      const second = await begin(HISTORY, { directory, minted: false });
      await until("registered again", () => commits(HISTORY).length === 2);
      const bindings = acknowledged(HISTORY).map(acknowledgesOf) as EnvoyContextBinding[];
      expect(bindings).toHaveLength(2);
      expect(bindings.map((binding) => binding.reason)).toEqual(["unknown", "unknown"]);
      expect({ ...bindings[0], at: "" }).toEqual({ ...bindings[1], at: "" });
      expect(bindings[0]?.at).not.toBe(bindings[1]?.at);
      const reports = [...first.host.reports(), ...second.host.reports()];
      expect(reports.map((report) => report.kind)).toEqual(["context_unknown", "context_unknown"]);
      expect(reports.map((report) => report.recordKey)).toEqual(
        bindings.map((binding) => contextRecordKey(HISTORY.ctx, gapChallengeRecordKey(binding)))
      );
      expect(steps(second.host, "gap", "recorded")).toHaveLength(2);
    });

    test("(9) a new context of a minted session meets a challenge over its missing head, asks contextIsNew with the challenge's generation_seen, and on new registers with acknowledges and reports nothing", async () => {
      const { sid, ctx } = MINTED;
      const { host } = await begin(MINTED);
      await until("registered", () => commits(MINTED).length === 1);
      const [first, again] = registrations(MINTED);
      const challenge = decodeEnvoyContextChallenge(first?.answer ?? "");
      expect(challenge.generation_seen).toBeDefined();
      expect(steps(host, "context", "called")).toEqual([
        expect.objectContaining({
          session: sid,
          key: ctx,
          generationSeen: challenge.generation_seen,
        }),
      ]);
      expect(steps(host, "context", "answered")).toEqual([
        expect.objectContaining({ outcome: "new" }),
      ]);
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
        const clock = drivenClock(origin);
        const directory = hostDirectory();
        if (user === AGED) {
          hostStandIn({ directory, now: () => clock.now() }).mint(user.sid, origin - 2 * DAY_MS);
        }
        const { host } = await begin(user, { ...options, clock, directory });
        await until("registered", () => commits(user).length === 1);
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
            recordKey: contextRecordKey(user.ctx, gapChallengeRecordKey(binding)),
            reload: issueReloadHints([SEED]),
          },
        ]);
      }
    });

    test("(9, a later run) a first registration whose acknowledged attempt never reached catch-up, retried in a later run of the session, asks contextIsNew, is answered known, and reports context_unknown once before it registers", async () => {
      const { sid, ctx } = RETRIED;
      const directory = hostDirectory();
      const gate = connectionGate();
      gate.hold("register", {
        which: (body) => new TextDecoder().decode(body).includes("acknowledges"),
      });
      const earlier = await begin(RETRIED, { directory, connect: gate.connect });
      await until(
        "the earlier run's acknowledged registration held",
        () => gate.held().length === 1
      );
      expect(steps(earlier.host, "context", "answered")).toEqual([
        expect.objectContaining({ outcome: "new" }),
      ]);
      forget(earlier.session);
      await earlier.session.close();
      expect(commits(RETRIED)).toEqual([]);

      const later = await begin(RETRIED, { directory });
      await until("registered", () => commits(RETRIED).length === 1);
      expect(steps(later.host, "context", "answered").map((event) => event.outcome)).toEqual([
        "new",
        "known",
      ]);
      expect(acknowledged(RETRIED)).toHaveLength(1);
      const binding = acknowledgesOf(acknowledged(RETRIED)[0]) as EnvoyContextBinding;
      expect(binding).toMatchObject({ reason: "unknown", revision: 0, state: sha256("") });
      expect(earlier.host.reports()).toEqual([]);
      expect(later.host.reports()).toEqual([
        {
          session: sid,
          mailbox: "context",
          kind: "context_unknown",
          ctx,
          recordKey: contextRecordKey(ctx, gapChallengeRecordKey(binding)),
          reload: issueReloadHints([SEED]),
        },
      ]);
      expect(steps(later.host, "gap", "recorded")).toHaveLength(1);
    });

    test("(b) a contextIsNew call that throws, then one that does not answer, is asked again, and the context registers only after new, with no report", async () => {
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
      await until("registered", () => commits(ASKED).length === 1);
      expect(steps(host, "context", "called")).toHaveLength(3);
      expect(steps(host, "context", "answered")).toEqual([
        expect.objectContaining({ outcome: "new" }),
      ]);
      expect(host.reports()).toEqual([]);
    });

    test("(c, d) an unknown challenge over a lost head kept by a restore, and over a creation record with a collection's collect, is reported without asking contextIsNew, though a host asked would answer new", async () => {
      await registerFirst(KEPT);
      const kept = await loseHead(harness, KEPT, "kept");
      const collect = encodeCatchup("CatchupContextCreation", {
        create: true,
        collect: { keys: 3 },
      });
      await writeHead(harness, COLLECTED, collect, 0);
      for (const [user, state] of [
        [KEPT, kept.bytes],
        [COLLECTED, collect],
      ] as const) {
        const before = registrations(user).length;
        const committed = commits(user).length;
        const { host } = await begin(user);
        await until("registered", () => commits(user).length === committed + 1);
        expect(steps(host, "context", "called")).toEqual([]);
        expect(host.reports()).toEqual([
          expect.objectContaining({ kind: "context_unknown", ctx: user.ctx }),
        ]);
        expect(acknowledgesOf(registrations(user, before)[1])?.state).toBe(sha256(state));
      }
    });

    test("(13) an acknowledged registration that the full store answers unavailable is sent again after its interval under the same change id and commits once while an independent session's copies continue, and an independent session keeps receiving while another session never reports", async () => {
      await registerFirst(FULL);
      const lost = await loseHead(harness, FULL, "kept");
      await registerFirst(NEVER_REPORTS);
      await loseHead(harness, NEVER_REPORTS, "kept");
      const independent = await begin(INDEPENDENT);
      await until("independent registered", () => commits(INDEPENDENT).length === 1);
      await activated(INDEPENDENT, independent.clock);
      await requestsAnswered(independent.clock, periods);
      const before = registrations(FULL).length;
      const { clock, host } = await begin(FULL, {
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("the report", () => steps(host, "gap", "called").length === 1);
      const free = await fillRecords(harness);
      let refusal: EnvoyContextRefusal;
      let duringFull: StoredCopy;
      try {
        await pass(clock, periods.hostRetryMs, "the report's retry");
        refusal = await until("the acknowledged registration refused", () =>
          acknowledged(FULL, before)
            .map((request) => answerAs(request, decodeEnvoyContextRefusal))
            .find((answer) => answer !== undefined)
        );
        expect((await readHead(harness, FULL)).revision).toBe(lost.revision);
        duringFull = await storeCopy(cluster, harness, INDEPENDENT, { label: "while bucket full" });
        await positionWhen(
          harness,
          INDEPENDENT,
          "independent copy handled while bucket full",
          (p) => p.mailbox_seq === duringFull.seq
        );
        expect(shown(independent.host, INDEPENDENT.sid)).toEqual([duringFull.digest]);
      } finally {
        await free();
      }
      expect(refusal).toMatchObject({ refused: "unavailable" });
      await pass(clock, refusal.retry_after_ms ?? 0, "the interval the refusal names");
      await until("registered", () => commits(FULL).length === 2);
      const [, refused, again] = registrations(FULL, before);
      expect(changeOf(again)).toBe(changeOf(refused));
      expect(acknowledgesOf(again)).toEqual(acknowledgesOf(refused));
      expect(registrations(FULL, before)).toHaveLength(3);

      const silentBefore = registrations(NEVER_REPORTS).length;
      const silent = await begin(NEVER_REPORTS, {
        prepare: (stand) => stand.answerReports(["silent"]),
      });
      await until(
        "unanswered report called",
        () => steps(silent.host, "gap", "called").length === 1
      );
      const duringSilent = await storeCopy(cluster, harness, INDEPENDENT, {
        label: "while another never reports",
      });
      await positionWhen(
        harness,
        INDEPENDENT,
        "independent copy handled while another never reports",
        (p) => p.mailbox_seq === duringSilent.seq
      );
      expect(shown(independent.host, INDEPENDENT.sid)).toEqual([
        duringFull.digest,
        duringSilent.digest,
      ]);
      expect(acknowledged(NEVER_REPORTS, silentBefore)).toEqual([]);
      expect(commits(NEVER_REPORTS)).toHaveLength(1);
    });

    for (const { point, user } of CRASHES) {
      test(`(5) a host that crashes ${point} of a challenge's report leaves the context unregistered, and the restarted library reports again before it registers`, async () => {
        const { sid, ctx } = user;
        await registerFirst(user);
        await loseHead(harness, user, "kept");
        const before = registrations(user).length;
        const directory = hostDirectory();
        // The session's record exists, as for a session that handled mail before: a crash on its
        // very first item leaves the record's marker with no record, which answers wait for good.
        expect(
          await hostStandIn({ directory }).handle({
            session: sid,
            publicationDigest: "0".repeat(64),
            origin: { subject: agentSubject(PROJECT, sid), project: PROJECT },
            envelope: new Uint8Array(),
            mailbox: {
              subject: sessionMailboxSubject(sid, ctx),
              sequence: 1n,
              mailboxStreamId: "x",
            },
            storedAtNs: 0n,
            replay: false,
          })
        ).toBe("applied");
        const { clock, host, session } = await begin(user, {
          directory,
          prepare: (stand) => {
            stand.answerReports(["wait"]);
            stand.crashAt(point as HostCrashPoint);
          },
        });
        await until("the first report", () => steps(host, "gap", "called").length === 1);
        await reportRetryArmed(clock, user, before);
        expect(acknowledged(user, before)).toEqual([]);
        await pass(clock, periods.hostRetryMs, "the report's retry");
        await until("the crash", () => host.events().some((event) => event.step === "crashed"));
        expect(acknowledged(user, before)).toEqual([]);
        expect(host.reports()).toHaveLength(2);
        expect(new Set(host.reports().map((report) => report.recordKey)).size).toBe(1);
        forget(session);
        await session.close();
        const restarted = await begin(user, { directory });
        await until("registered", () => commits(user).length === 2);
        expect(acknowledged(user, before)).toHaveLength(1);
        const recorded = steps(restarted.host, "gap", "recorded");
        expect(recorded.length).toBeGreaterThan(0);
        expect(registrations(user, before)).toHaveLength(3);
      });
    }

    test("(5) a crash after the host answered success and before the acknowledged registration commits leaves the context unregistered, and the restarted library reports again before it registers", async () => {
      await registerFirst(AFTER_SUCCESS);
      await loseHead(harness, AFTER_SUCCESS, "kept");
      const directory = hostDirectory();
      const before = registrations(AFTER_SUCCESS).length;
      const gate = connectionGate();
      gate.hold("register", {
        which: (body) => new TextDecoder().decode(body).includes("acknowledges"),
      });
      const first = await begin(AFTER_SUCCESS, { directory, connect: gate.connect });
      await until(
        "the acknowledged registration held after the host's success",
        () => gate.held("register").length === 1
      );
      expect(steps(first.host, "gap", "recorded")).toHaveLength(1);
      expect(steps(first.host, "gap", "answered").map((event) => event.outcome)).toEqual([
        "applied",
      ]);
      expect(acknowledged(AFTER_SUCCESS, before)).toEqual([]);
      expect(commits(AFTER_SUCCESS)).toHaveLength(1);
      forget(first.session);
      await first.session.close();

      const restarted = await begin(AFTER_SUCCESS, {
        directory,
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("the restarted run's report", () => restarted.host.reports().length === 1);
      await reportRetryArmed(restarted.clock, AFTER_SUCCESS, before);
      expect(acknowledged(AFTER_SUCCESS, before)).toEqual([]);
      expect(commits(AFTER_SUCCESS)).toHaveLength(1);
      await pass(restarted.clock, periods.hostRetryMs, "the restarted report's retry");
      await until("registered after restart", () => commits(AFTER_SUCCESS).length === 2);
      expect(acknowledged(AFTER_SUCCESS, before)).toHaveLength(1);
      expect(steps(restarted.host, "gap", "recorded").length).toBeGreaterThanOrEqual(1);
      expect(restarted.host.reports()).toHaveLength(2);
    });

    test("(5) the acknowledged registration's commit answer lost before a restart: the restarted library registers over the registered head and reports no gap again", async () => {
      await registerFirst(COMMIT_LOST);
      await loseHead(harness, COMMIT_LOST, "kept");
      const directory = hostDirectory();
      const before = registrations(COMMIT_LOST).length;
      const gate = connectionGate();
      gate.dropAnswer("register", {
        which: (body) => new TextDecoder().decode(body).includes("acknowledges"),
      });
      const { clock, host, session } = await begin(COMMIT_LOST, {
        directory,
        connect: gate.connect,
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("the first report", () => steps(host, "gap", "called").length === 1);
      await reportRetryArmed(clock, COMMIT_LOST, before);
      expect(acknowledged(COMMIT_LOST, before)).toEqual([]);
      await pass(clock, periods.hostRetryMs, "the report's retry");
      await until("the report recorded", () => steps(host, "gap", "recorded").length === 1);
      await until("committed", () => commits(COMMIT_LOST).length === 2);
      expect(steps(host, "gap", "answered").map((event) => event.outcome)).toEqual([
        "wait",
        "applied",
      ]);
      forget(session);
      await session.close();
      const sent = service.requestsOf("register", COMMIT_LOST).length;
      const restarted = await begin(COMMIT_LOST, { directory });
      await until("registered again", () =>
        service
          .requestsOf("register", COMMIT_LOST)
          .slice(sent)
          .some((request) =>
            answerAs(request, (answer) => decodeCatchup("CatchupRegisterResult", answer))
          )
      );
      expect(restarted.host.reports()).toEqual([]);
      expect(steps(restarted.host, "gap", "recorded")).toHaveLength(1);
    });

    test("(7, codecs creation record) a registration in parts over a missing head writes the creation record and asks contextIsNew over its manifest's challenge; a later registration in parts a retirement lands under between its first part and its manifest is reported, then sent again with acknowledges", async () => {
      const { ctx } = PARTS;
      const directory = hostDirectory();
      const first = await begin(PARTS, { token: LARGE_TOKEN, follows: LARGE_TOPICS, directory });
      await until("registered", () => commits(PARTS).length === 1);
      expect(steps(first.host, "context", "answered")).toEqual([
        expect.objectContaining({ outcome: "new" }),
      ]);
      const creation = encodeCatchup("CatchupContextCreation", { create: true });
      expect(acknowledgesOf(acknowledged(PARTS)[0])).toMatchObject({
        reason: "unknown",
        state: sha256(creation),
      });
      expect(first.host.reports()).toEqual([]);
      forget(first.session);
      await first.session.close();

      const parts = () =>
        service.requestsOf("register", PARTS).filter((request) => request.body === undefined);
      const partsBefore = parts().length;
      const gate = connectionGate();
      gate.hold("register", { which: (body) => body[0] !== ENVOY_CONTEXT_CHANGE_VERSION });
      const restarted = await begin(PARTS, {
        token: LARGE_TOKEN,
        follows: LARGE_TOPICS,
        directory,
        connect: gate.connect,
      });
      await until("the manifest held", () => gate.held().length === 1);
      expect(parts().length).toBeGreaterThan(partsBefore);
      await retireHead(harness, PARTS);
      expect(gate.release()).toBe(1);
      await until("registered again", () => commits(PARTS).length === 2);
      const binding = acknowledgesOf(acknowledged(PARTS).at(-1));
      expect(binding).toMatchObject({ reason: "retired" });
      expect(restarted.host.reports()).toEqual([
        expect.objectContaining({
          kind: "context_retired",
          ctx,
          retirementSeq: BigInt(binding?.retirement?.seq ?? -1),
        }),
      ]);
    });

    test("(8, 10) an unfollow refused unknown takes the tail check, answered unavailable once and asked again after its interval, then its challenge's report, the registration again and the unfollow applied", async () => {
      const { clock, host, session } = await begin(UNFOLLOWED);
      rowDrivesRetries(clock);
      await until("registered", () => commits(UNFOLLOWED).length === 1);
      await requestsAnswered(clock, periods);
      await loseHead(harness, UNFOLLOWED, "kept");
      const tails = await refuseTails(service, UNFOLLOWED);
      const unfollowing = session.unfollow([SEED]);
      await tails.refused();
      expect(await tails.release(clock)).toBe(1);
      const commit = await settled("the unfollow", unfollowing);
      expect(host.reports()).toEqual([
        expect.objectContaining({ kind: "context_unknown", ctx: UNFOLLOWED.ctx }),
      ]);
      const refusedUnfollow = await observedAnswer(
        "the first unfollow",
        () => service.requestsOf("unfollow", UNFOLLOWED)[0]
      );
      expect(answerAs(refusedUnfollow, decodeEnvoyContextRefusal)).toMatchObject({
        refused: "unknown",
      });
      const committed = await until("catch-up's commit answer to the unfollow observed", () => {
        const answers = service.requestsOf("unfollow", UNFOLLOWED).flatMap((request) => {
          const answer = answerAs(request, decodeEnvoyContextCommitAnswer);
          return answer === undefined ? [] : [answer];
        });
        return answers.length > 0 ? answers : undefined;
      });
      expect(committed).toEqual([commit]);
      expect(acknowledged(UNFOLLOWED).at(-1)?.body).toMatchObject({ topics: [SEED] });
    });

    test("(e) a challenge's report while a follow is committed and another pending names the follows the registration again carries: the committed one, never the pending one", async () => {
      const gate = connectionGate();
      const { clock, host, session } = await begin(RELOAD, {
        periods: nativePeriods({
          heartbeatMs: 60_000,
          presenceMs: DAY_MS,
          hostAnswerWaitMs: 30_000,
        }),
        connect: gate.connect,
      });
      await until("registered", () => commits(RELOAD).length === 1);
      await settled("the committed follow", session.follow([COMMITTED]));
      gate.hold("follow");
      const pending = session.follow([PENDING]);
      await until("the pending follow sent", () => gate.held().length === 1);
      await loseHead(harness, RELOAD, "kept");
      clock.advance(60_000);
      await until("the report", () => host.reports().length === 1);
      const expected = issueReloadHints([SEED, COMMITTED]);
      expect(host.reports()[0]?.reload).toEqual(expected);
      expect(expected).not.toEqual(issueReloadHints([SEED, COMMITTED, PENDING]));
      expect(expected).not.toEqual(issueReloadHints([SEED]));
      gate.release();
      await settled("the pending follow", pending);
    });

    test("(UM1, UM2, e) a context_unknown marker naming C, read in C's own mailbox and through A's merged view, gives one record keyed by its loss with C's applied follows; a marker naming a context the library does not serve has none; a second loss is a record of its own; and C takes no copy until it registers again after its challenge's report", async () => {
      const { sid } = LOSS_C;
      const directory = hostDirectory();
      const clock = drivenClock(origin);
      const gate = connectionGate();
      const c = await begin(LOSS_C, { directory, clock, connect: gate.connect });
      await until("C registered", () => commits(LOSS_C).length === 1);
      await activated(LOSS_C, clock);
      await settled("C's committed follow", c.session.follow([COMMITTED]));
      gate.hold("follow");
      const pending = c.session.follow([PENDING]);
      await until("C's pending follow sent", () => gate.held().length === 1);
      service.leaveUnmarked(LOSS_A);
      const a = await begin(LOSS_A, {
        directory,
        clock,
        token: SIBLING_TOKEN,
        follows: [PENDING],
      });
      await until("A registered", () => commits(LOSS_A).length === 1);
      const marker = (mailbox: NativeSessionUser, context: string, loss: string) =>
        storeFanoutMarker(harness, {
          kind: "context_unknown",
          mailboxSubject: sessionMailboxSubject(mailbox.sid, mailbox.ctx),
          gapContext: context,
          gapLoss: loss,
        });
      const unserved = tokenAnswerContextId({ ...TOKEN, projects: ["NONE"] }, sid);
      const read = await marker(LOSS_A, LOSS_C.ctx, lossOf("1"));
      await marker(LOSS_A, unserved, lossOf("2"));
      await storeRegistrationMarker(
        harness,
        LOSS_A,
        commits(LOSS_A)[0]?.commit.registration_seq ?? 0
      );
      await until("A's reports", () => a.host.reports().length === 2);
      await loseHead(harness, LOSS_C, "kept");
      const reregistered = registrations(LOSS_C).length;
      const log = await requestLog(cluster, harness, LOSS_C);
      const own = await marker(LOSS_C, LOSS_C.ctx, lossOf("1"));
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const [readId, ownId] = await Promise.all(
        [read, own].map(async (seq) => {
          const stored = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq });
          return stored?.header.get(NATS_MSG_ID_HEADER);
        })
      );
      expect(readId).toMatch(/./);
      expect(ownId).not.toBe(readId);
      await until("C's report of the marker", () =>
        c.host.reports().some((report) => report.kind === "context_unknown")
      );
      const held = await storeCopy(cluster, harness, LOSS_C, { label: "after the loss" });
      await until("C registered again", () => commits(LOSS_C).length === 2);
      await until("the copy handled", () =>
        c.host.events().some((event) => event.key === held.digest && event.step === "recorded")
      );
      const reload = issueReloadHints([SEED, COMMITTED]);
      const loss = {
        session: sid,
        mailbox: "context",
        kind: "context_unknown",
        ctx: LOSS_C.ctx,
        recordKey: contextRecordKey(LOSS_C.ctx, gapLossRecordKey(lossOf("1"))),
        reload,
      } as const;
      expect(a.host.reports()).toEqual([
        loss,
        {
          ...loss,
          ctx: unserved,
          recordKey: contextRecordKey(unserved, gapLossRecordKey(lossOf("2"))),
          reload: [],
        },
      ]);
      const cReports = c.host.reports();
      expect(cReports[0]).toEqual(loss);
      expect(cReports[1]).toMatchObject({ kind: "context_unknown", ctx: LOSS_C.ctx });
      expect(registrations(LOSS_C).length).toBeGreaterThan(reregistered);
      expect(log.verbs().find((verb) => verb === "tail" || verb === "register")).toBe("tail");
      log.stop();
      const lossKey = `context ${LOSS_C.ctx} ${gapLossRecordKey(lossOf("1"))}`;
      expect(
        c.host.events().filter((event) => event.key === lossKey && event.step === "effect")
      ).toHaveLength(1);
      // The host that recorded the loss from the first mailbox's marker answers the second so.
      expect(answered(c.host, sid, lossKey)).toEqual(["applied", "already-applied"]);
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
      gate.release();
      await settled(
        "C's pending follow",
        pending.catch(() => undefined)
      );
    });

    test("(f) one session registers two new contexts at once until one context's own acknowledged registration has its commit refused and meets a challenge over the creation record it wrote: both contexts commit with no gap report and one contextIsNew call each", async () => {
      const creation = sha256(encodeCatchup("CatchupContextCreation", { create: true }));
      for (const [n, pair] of PAIRS.entries()) {
        const directory = hostDirectory();
        const begun = await Promise.all(
          pair.map(({ user, token }) => begin(user, { directory, token }))
        );
        await until(`try ${n + 1}: both contexts registered`, () => {
          for (const { clock } of begun) {
            if (clock.pending().some((timer) => timer.ms === periods.unavailableRetryMs)) {
              clock.advance(periods.unavailableRetryMs);
            }
          }
          return pair.every(({ user }) => commits(user).length === 1);
        });
        for (const [i, { user }] of pair.entries()) {
          const { host } = begun[i] as Begun;
          expect(host.reports()).toEqual([]);
          expect(
            steps(host, "context", "called").filter((event) => event.key === user.ctx)
          ).toHaveLength(1);
        }
        await Promise.all(
          begun.map(({ session }) => {
            forget(session);
            return session.close();
          })
        );
        const exercised = pair.some(({ user }) =>
          acknowledged(user).some(
            (request) =>
              acknowledgesOf(request)?.state === sha256("") &&
              answerAs(request, decodeEnvoyContextChallenge)?.challenge.state === creation
          )
        );
        if (exercised) return;
      }
      throw new Error(
        `(f) not exercised: in ${PAIR_TRIES} tries no context's own acknowledged registration met a challenge over the creation record it wrote`
      );
    });

    test("(g) a later run of the session meets a challenge over the creation record an earlier run's registration left standing: it asks contextIsNew, is answered known, and reports context_unknown before it registers", async () => {
      const { sid, ctx } = CREATED;
      const directory = hostDirectory();
      const creation = encodeCatchup("CatchupContextCreation", { create: true });
      const gate = connectionGate();
      gate.hold("register", {
        which: (body) => new TextDecoder().decode(body).includes("acknowledges"),
      });
      const earlier = await begin(CREATED, {
        token: LARGE_TOKEN,
        follows: LARGE_TOPICS,
        directory,
        connect: gate.connect,
      });
      await until("the earlier run's acknowledged manifest held", () => gate.held().length === 1);
      expect(steps(earlier.host, "context", "answered")).toEqual([
        expect.objectContaining({ outcome: "new" }),
      ]);
      forget(earlier.session);
      await earlier.session.close();
      expect(commits(CREATED)).toEqual([]);
      expect(sha256((await readHead(harness, CREATED)).bytes)).toBe(sha256(creation));

      const later = await begin(CREATED, { token: LARGE_TOKEN, follows: LARGE_TOPICS, directory });
      await until("registered", () => commits(CREATED).length === 1);
      expect(steps(later.host, "context", "answered").map((event) => event.outcome)).toEqual([
        "new",
        "known",
      ]);
      const binding = acknowledgesOf(acknowledged(CREATED).at(-1)) as EnvoyContextBinding;
      expect(binding).toMatchObject({ reason: "unknown", state: sha256(creation) });
      expect(earlier.host.reports()).toEqual([]);
      expect(later.host.reports()).toEqual([
        expect.objectContaining({
          session: sid,
          kind: "context_unknown",
          ctx,
          recordKey: contextRecordKey(ctx, gapChallengeRecordKey(binding)),
        }),
      ]);
    });

    async function writeDeleteMarker(user: NativeSessionUser, ttl: string): Promise<number> {
      const { revision } = await readHead(harness, user);
      const marker = headers();
      marker.set("KV-Operation", "DEL");
      marker.set(NATS_TTL_HEADER, ttl);
      const ack = await publishExpecting(
        harness,
        contextHeadKeySubject(user.sid, user.ctx),
        new Uint8Array(),
        { headers: marker, expect: { lastSubjectSequence: revision } }
      );
      return ack.seq;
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

    async function restoreBucketGeneration(nextGeneration: string): Promise<void> {
      const recordsStream = kvStream(ENVOY_CONTEXT_RECORDS_BUCKET);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { config, state } = await jsm.streams.info(recordsStream);
      const previous = config.metadata?.envoy_stream_id ?? "";
      const record = encodeCatchup("CatchupBucketRecoveryRecord", {
        recovery_id: randomId128(),
        previous_stream_id: previous,
        stream_id: nextGeneration,
        restored_through: state.last_seq,
        epoch: 1,
        sync_completed: true,
      });
      await jsm.streams.update(recordsStream, {
        ...config,
        metadata: {
          ...config.metadata,
          [`${CATCHUP_RECOVERY_METADATA_PREFIX}${nextGeneration}`]: record,
          envoy_stream_id: nextGeneration,
        },
      });
    }

    function archiveControl(action: "snapshot" | "restore", name: string, stream: string) {
      const credentials = cluster.storeOptions("harness");
      return service.control(`/streams/${action}`, {
        name,
        stream,
        server: cluster.urls[0],
        user: credentials.user,
        password: credentials.pass,
      });
    }

    async function archiveBoth(name: string): Promise<void> {
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { config } = await jsm.streams.info(NOTIFICATIONS_STREAM);
      await jsm.streams.update(NOTIFICATIONS_STREAM, { ...config, sources: [] });
      try {
        await archiveControl("snapshot", `${name}-records`, kvStream(ENVOY_CONTEXT_RECORDS_BUCKET));
        await archiveControl("snapshot", `${name}-notifications`, NOTIFICATIONS_STREAM);
      } finally {
        await jsm.streams.update(NOTIFICATIONS_STREAM, config);
      }
    }

    async function restoreBoth(name: string): Promise<number> {
      await service.control("/pinned/cut", {});
      try {
        await archiveControl("restore", `${name}-notifications`, NOTIFICATIONS_STREAM);
        await archiveControl("restore", `${name}-records`, kvStream(ENVOY_CONTEXT_RECORDS_BUCKET));
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        const notifications = await streamState(harness, NOTIFICATIONS_STREAM);
        await restoreBucketGeneration(randomId128());
        await restoreStream(harness, NOTIFICATIONS_STREAM, {
          restoredThrough: notifications.last,
        });
        const { plan } = await service.layout();
        for (const consumer of plan.stores.find(
          (store) => store.stream.name === NOTIFICATIONS_STREAM
        )?.consumers ?? []) {
          await jsm.consumers.add(NOTIFICATIONS_STREAM, consumer);
        }
        await jsm.consumers.add(plan.head_source.stream, plan.head_source.consumer);
        const { config } = await jsm.streams.info(NOTIFICATIONS_STREAM);
        await jsm.streams.update(NOTIFICATIONS_STREAM, {
          ...config,
          sources: [plan.head_source.source],
        });
        return await writeGenerationKey(harness);
      } finally {
        await service.control("/pinned/restore", {});
      }
    }

    function ageFirstChallenge(ageMs: number) {
      let aged = false;
      return async (options: ConnectionOptions): Promise<NatsConnection> => {
        const connection = await connect(options);
        const subscribe = connection.subscribe.bind(connection);
        connection.subscribe = (subject: string, options?: SubscriptionOptions) => {
          const callback = options?.callback;
          if (callback === undefined) return subscribe(subject, options);
          return subscribe(subject, {
            ...options,
            callback(error, message) {
              let answer: ReturnType<typeof decodeEnvoyContextChallenge> | undefined;
              if (error === null && !aged) {
                try {
                  answer = decodeEnvoyContextChallenge(message.data);
                } catch {}
              }
              if (answer === undefined) return callback(error, message);
              const older = new Date(Date.parse(answer.challenge.at) - ageMs)
                .toISOString()
                .replace(/\.\d{3}Z$/, answer.challenge.at.slice(-11));
              const data = new TextEncoder().encode(
                encodeEnvoyContextChallenge({
                  ...answer,
                  challenge: { ...answer.challenge, at: older },
                })
              );
              aged = true;
              callback(
                null,
                new Proxy(message, {
                  get(target, key) {
                    if (key === "data") return data;
                    const value = Reflect.get(target, key, target);
                    return typeof value === "function" ? value.bind(target) : value;
                  },
                })
              );
            },
          });
        };
        return connection;
      };
    }

    test("(2) a registration started by a marker whose commit answer is lost, followed by a library restart: the first run reports before registering, and the restarted library registers over the committed head with no second gap", async () => {
      const directory = hostDirectory();
      const gate = connectionGate();
      const first = await begin(MARKER_LOST, { directory, connect: gate.connect });
      await until("registered", () => commits(MARKER_LOST).length === 1);
      await activated(MARKER_LOST, first.clock);
      await requestsAnswered(first.clock, periods);
      await loseHead(harness, MARKER_LOST, "kept");
      const before = registrations(MARKER_LOST).length;
      first.host.answerReports(["wait"]);
      gate.dropAnswer("register", {
        which: (body) => new TextDecoder().decode(body).includes("acknowledges"),
      });
      const log = await requestLog(cluster, harness, MARKER_LOST);
      const { identity, last } = await streamState(harness, NOTIFICATIONS_STREAM);
      await storeFanoutMarker(harness, {
        kind: "registration",
        mailboxSubject: sessionMailboxSubject(MARKER_LOST.sid, MARKER_LOST.ctx),
        ...registrationMarkerSource(identity, BigInt(last + 1_000)),
      });
      await until(
        "the marker's challenge report",
        () => steps(first.host, "gap", "called").length === 1
      );
      await reportRetryArmed(first.clock, MARKER_LOST, before);
      expect(acknowledged(MARKER_LOST, before)).toEqual([]);
      await pass(first.clock, periods.hostRetryMs, "the report's retry");
      await until("committed", () => commits(MARKER_LOST).length === 2);
      expect(log.verbs().find((verb) => verb === "tail" || verb === "register")).toBe("tail");
      log.stop();
      const committedChange = commits(MARKER_LOST)[1]?.commit.change;
      expect(steps(first.host, "gap", "recorded")).toHaveLength(1);
      forget(first.session);
      await first.session.close();

      const sent = service.requestsOf("register", MARKER_LOST).length;
      const restarted = await begin(MARKER_LOST, { directory });
      const result = await until("restarted registration answered", () =>
        service
          .requestsOf("register", MARKER_LOST)
          .slice(sent)
          .map((request) =>
            answerAs(request, (answer) => decodeCatchup("CatchupRegisterResult", answer))
          )
          .find((answer) => answer !== undefined)
      );
      expect(result.commit.change).toBe(committedChange);
      expect(commits(MARKER_LOST)).toHaveLength(2);
      expect(restarted.host.reports()).toEqual([]);
      expect(steps(restarted.host, "gap", "recorded")).toHaveLength(1);
    });

    /** A request of `requestLog` as rows (3) and (6) read their order: a registration that
     *  acknowledges a challenge, one that does not, or a tail check flagged `registration_set`. */
    function movedKind({ verb, data }: LoggedRequest): string | undefined {
      const body = JSON.parse(data) as {
        readonly acknowledges?: unknown;
        readonly registration_set?: boolean;
      };
      if (verb === "register") {
        return body.acknowledges === undefined ? "registration" : "acknowledged registration";
      }
      return verb === "tail" && body.registration_set === true ? "flagged tail check" : undefined;
    }

    /**
     * Two instances of `user`'s context meet the same challenge over a lost head, and each holds
     * its report until the row lets it go. The first's acknowledged registration commits and
     * activates, and only then does the second's report go. The second's acknowledged registration
     * is refused `registration_moved` with nothing committed; it reads a flagged tail check, which
     * finds the first's registration in force, and only after that registers with no
     * `acknowledges`. Answers that registration's result and the first's commit.
     */
    async function movedUnderSecond(
      user: NativeSessionUser,
      follows: { readonly first: readonly string[]; readonly second: readonly string[] }
    ): Promise<{ readonly again: CatchupRegisterResult; readonly first: CatchupRegisterResult }> {
      await registerFirst(user, { follows: follows.first });
      await loseHead(harness, user, "kept");
      const before = registrations(user).length;
      const holding = async (topics: readonly string[], which: string) => {
        const begun = await begin(user, {
          follows: topics,
          prepare: (stand) => stand.answerReports(["wait"]),
        });
        await until(`${which} report`, () => steps(begun.host, "gap", "called").length === 1);
        await reportRetryArmed(begun.clock, user, before);
        // As in (4, exact E1/E2): the other instance's requests would fire this retry.
        return { ...begun, paced: rowDrivesRetries(begun.clock) };
      };
      const first = await holding(follows.first, "the first instance's");
      const second = await holding(follows.second, "the second instance's");
      expect(acknowledged(user, before)).toEqual([]);

      await pass(first.clock, periods.hostRetryMs, "the first instance's report retry");
      first.paced();
      await until("the first instance committed", () => commits(user).length === 2);
      await activated(user, first.clock);
      const firstCommit = commits(user)[1] as CatchupRegisterResult;
      const firstAcknowledged = acknowledgesOf(acknowledged(user, before)[0]);

      const from = registrations(user).length;
      const log = await requestLog(cluster, harness, user);
      await pass(second.clock, periods.hostRetryMs, "the second instance's report retry");
      second.paced();
      const again = await until("the second instance's registration again answered", () =>
        registrations(user, from)
          .filter((request) => acknowledgesOf(request) === undefined)
          .map((request) =>
            answerAs(request, (answer) => decodeCatchup("CatchupRegisterResult", answer))
          )
          .find((answer) => answer !== undefined)
      );
      log.stop();

      const refused = await observedAnswer("the second instance's acknowledged registration", () =>
        registrations(user, from).find((request) => acknowledgesOf(request) !== undefined)
      );
      expect({ ...acknowledgesOf(refused), at: "" }).toEqual({ ...firstAcknowledged, at: "" });
      expect(answerAs(refused, decodeEnvoyContextRefusal)?.refused).toBe("registration_moved");
      const tail = await observedAnswer("the flagged tail check", () =>
        service
          .requestsOf("tail", user)
          .find(
            (request) =>
              (request.body as { readonly registration_set?: boolean } | undefined)
                ?.registration_set === true
          )
      );
      const read = decodeCatchup("CatchupTailAnswer", tail.answer as string);
      expect("result" in read ? read.result.registration.change : undefined).toBe(
        firstCommit.commit.change
      );
      const order = log.requests.map(movedKind);
      const flagged = order.indexOf("flagged tail check");
      expect(order.lastIndexOf("acknowledged registration")).toBeLessThan(flagged);
      expect(order.indexOf("acknowledged registration")).toBeGreaterThanOrEqual(0);
      expect(order.indexOf("registration")).toBeGreaterThan(flagged);

      expect(steps(first.host, "gap", "recorded")).toHaveLength(1);
      expect(new Set(steps(second.host, "gap", "called").map((event) => event.key)).size).toBe(1);
      expect(steps(second.host, "gap", "recorded")).toHaveLength(1);
      return { again, first: firstCommit };
    }

    test("(3) two instances acknowledge the same challenge, each after its own report: the first's registration commits and activates, and the second's, refused registration_moved, reads a flagged tail check and registers again with no acknowledges, committing its other follow set after the first", async () => {
      const { again, first } = await movedUnderSecond(COMPETING, {
        first: [SEED],
        second: [COMMITTED],
      });
      expect(again.commit.change).not.toBe(first.commit.change);
      expect(commits(COMPETING).map((result) => result.commit.change)).toEqual([
        expect.any(String),
        first.commit.change,
        again.commit.change,
      ]);
    });

    test("(6, moved registration) an acknowledgement whose context another instance's acknowledged registration took, with the same follow set, is refused registration_moved, reads a flagged tail check, and registers again with no acknowledges, answered with that registration in force and no second challenge", async () => {
      const { again, first } = await movedUnderSecond(MOVED_EQUAL, {
        first: [COMMITTED],
        second: [COMMITTED],
      });
      expect(again.commit.change).toBe(first.commit.change);
      expect(commits(MOVED_EQUAL)).toHaveLength(2);
    });

    test("(6, collection of retired head) an acknowledgement made stale by a collection of a retired head meets a new unknown challenge, reported under its own key before committing under a new change id", async () => {
      await registerFirst(STALE_COLLECTED);
      await retireHead(harness, STALE_COLLECTED);
      const before = registrations(STALE_COLLECTED).length;
      const { clock, host } = await begin(STALE_COLLECTED, {
        minted: false,
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("retired report", () => steps(host, "gap", "called").length === 1);
      expect(host.reports()[0]).toMatchObject({
        kind: "context_retired",
        ctx: STALE_COLLECTED.ctx,
      });
      const deletedRev = await writeDeleteMarker(STALE_COLLECTED, "72h");
      await pass(clock, periods.hostRetryMs, "the retired report's retry");
      await until("registered after collection", () => commits(STALE_COLLECTED).length === 2);
      const sent = registrations(STALE_COLLECTED, before);
      expect(sent).toHaveLength(3);
      expect(new Set(sent.map(changeOf)).size).toBe(3);
      const [, earlier, later] = sent.map(acknowledgesOf);
      expect(earlier?.reason).toBe("retired");
      expect(later).toMatchObject({ reason: "unknown", revision: deletedRev });
      expect(steps(host, "gap", "recorded")).toHaveLength(2);
    });

    test("(6, acknowledgement older than 72 hours) a stale acknowledgement whose at is more than 72 hours old is answered with a fresh challenge, reported under its own key before committing under a new change id", async () => {
      await registerFirst(STALE_AGED);
      await loseHead(harness, STALE_AGED, "kept");
      const before = registrations(STALE_AGED).length;
      const { clock, host } = await begin(STALE_AGED, {
        connect: ageFirstChallenge(73 * 60 * 60 * 1000),
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("aged binding report waiting", () => steps(host, "gap", "called").length === 1);
      await reportRetryArmed(clock, STALE_AGED, before);
      expect(acknowledged(STALE_AGED, before)).toEqual([]);
      expect(commits(STALE_AGED)).toHaveLength(1);
      await pass(clock, periods.hostRetryMs, "the aged binding report retry");
      await until("registered after aged acknowledgement", () => commits(STALE_AGED).length === 2);
      const sent = registrations(STALE_AGED, before);
      expect(sent).toHaveLength(3);
      expect(new Set(sent.map(changeOf)).size).toBe(3);
      const [, aged, fresh] = sent.map(acknowledgesOf) as [
        undefined,
        EnvoyContextBinding,
        EnvoyContextBinding,
      ];
      expect({ ...aged, at: "" }).toEqual({ ...fresh, at: "" });
      expect(Date.parse(fresh.at) - Date.parse(aged.at)).toBeGreaterThan(72 * 60 * 60 * 1000);
      expect(host.reports().map((report) => report.recordKey)).toEqual(
        [aged, aged, fresh].map((binding) =>
          contextRecordKey(STALE_AGED.ctx, gapChallengeRecordKey(binding))
        )
      );
      expect(steps(host, "gap", "recorded")).toHaveLength(2);
    });

    for (const [kind, user] of [
      ["loss-mark", PARTS_LOSS],
      ["collection", PARTS_COLLECT],
    ] as const) {
      test(`(7, ${kind}) a registration in parts without acknowledges whose manifest meets a ${kind} between its part requests and step 2 is answered an unknown challenge, commits nothing, reports context_unknown and commits only with acknowledges`, async () => {
        const directory = hostDirectory();
        const first = await begin(user, { token: LARGE_TOKEN, follows: LARGE_TOPICS, directory });
        await until("registered", () => commits(user).length === 1);
        forget(first.session);
        await first.session.close();

        const parts = () =>
          service.requestsOf("register", user).filter((request) => request.body === undefined);
        const partsBefore = parts().length;
        const gate = connectionGate();
        gate.hold("register", { which: (body) => body[0] !== ENVOY_CONTEXT_CHANGE_VERSION });
        const restarted = await begin(user, {
          token: LARGE_TOKEN,
          follows: LARGE_TOPICS,
          directory,
          connect: gate.connect,
        });
        await until("the manifest held", () => gate.held().length === 1);
        expect(parts().length).toBeGreaterThan(partsBefore);
        if (kind === "loss-mark") await loseHead(harness, user, "kept");
        else await writeDeleteMarker(user, "72h");
        expect(gate.release()).toBe(1);
        await until("registered again", () => commits(user).length === 2);
        const bindings = acknowledged(user).map(acknowledgesOf) as EnvoyContextBinding[];
        expect(bindings.at(-1)).toMatchObject({ reason: "unknown" });
        expect(restarted.host.reports()).toEqual(
          bindings.slice(1).map((binding) =>
            expect.objectContaining({
              kind: "context_unknown",
              ctx: user.ctx,
              recordKey: contextRecordKey(user.ctx, gapChallengeRecordKey(binding)),
            })
          )
        );
      });
    }

    test("(8, unfollow unavailable) an unfollow over a registration that resolves unavailable is answered unavailable, retried after its interval under the same change id and a new request id, and commits once", async () => {
      const { clock, session } = await begin(UNFOLLOW_UNAVAIL);
      await until("registered", () => commits(UNFOLLOW_UNAVAIL).length === 1);
      await requestsAnswered(clock, periods);
      rowDrivesRetries(clock);
      const restore = await failHistoryRead(harness);
      let refusal: EnvoyContextRefusal;
      const unfollowing = session.unfollow([SEED]);
      try {
        refusal = await until("unfollow answered unavailable", () =>
          service
            .requestsOf("unfollow", UNFOLLOW_UNAVAIL)
            .map((request) => answerAs(request, decodeEnvoyContextRefusal))
            .find((answer) => answer !== undefined)
        );
      } finally {
        await restore();
      }
      expect(refusal).toMatchObject({ refused: "unavailable" });
      await pass(clock, refusal.retry_after_ms ?? 0, "the unfollow retry interval");
      await settled("the unfollow", unfollowing);
      const sent = service.requestsOf("unfollow", UNFOLLOW_UNAVAIL);
      expect(sent).toHaveLength(2);
      expect(changeOf(sent[1])).toBe(changeOf(sent[0]));
      expect((sent[1]?.body as { readonly request_id?: string } | undefined)?.request_id).not.toBe(
        (sent[0]?.body as { readonly request_id?: string } | undefined)?.request_id
      );
    });

    test("(9, collected, late scope change) a collected context whose registration the host began and a change of scope 48 hours after minting are each answered known and report context_unknown", async () => {
      const collectedDir = hostDirectory();
      const first = await begin(COLLECTED_BEGUN, { directory: collectedDir });
      await until("registered", () => commits(COLLECTED_BEGUN).length === 1);
      expect(first.host.reports()).toEqual([]);
      forget(first.session);
      await endNativeSession([first.session]);
      await collectHead(harness, COLLECTED_BEGUN, "1s");
      const again = await begin(COLLECTED_BEGUN, { directory: collectedDir });
      await until("registered again", () => commits(COLLECTED_BEGUN).length === 2);
      expect(steps(again.host, "context", "answered").map((e) => e.outcome)).toEqual([
        "new",
        "known",
      ]);
      expect(again.host.reports()).toEqual([
        expect.objectContaining({ kind: "context_unknown", ctx: COLLECTED_BEGUN.ctx }),
      ]);

      const scopeDir = hostDirectory();
      const scopeClock = drivenClock(origin);
      const old = await begin(SCOPE_OLD, { directory: scopeDir, clock: scopeClock });
      await until("old scope registered", () => commits(SCOPE_OLD).length === 1);
      await requestsAnswered(scopeClock, periods);
      expect(old.host.reports()).toEqual([]);
      scopeClock.advance(2 * DAY_MS);
      const newHost = hostStandIn({
        directory: scopeDir,
        now: () => scopeClock.now(),
        follows: [SEED],
      });
      const moved = await changeNativeScope(
        old.session,
        sessionOptions({
          cluster,
          user: SCOPE_NEW,
          token: SIBLING_TOKEN,
          clock: scopeClock,
          host: newHost,
          periods,
        })
      );
      forget(old.session);
      sessions.push(moved.context);
      await settled("old scope retired", moved.retirement);
      expect(steps(newHost, "context", "answered").at(-1)).toMatchObject({ outcome: "known" });
      expect(newHost.reports()).toEqual([
        expect.objectContaining({ kind: "context_unknown", ctx: SCOPE_NEW.ctx }),
      ]);
    });

    test("(c, ENVOY_NOTIFICATIONS restore) an unknown resolution after a restore of ENVOY_NOTIFICATIONS keeping the bucket and its generation is reported context_unknown without asking contextIsNew", async () => {
      await registerFirst(NOTIF_RESTORED);
      const regSeq = commits(NOTIF_RESTORED)[0]?.commit.registration_seq ?? 0;
      await dropHeadRecordsAbove(harness, NOTIF_RESTORED, regSeq - 1);
      await restoreStream(harness, NOTIFICATIONS_STREAM, { restoredThrough: regSeq - 1 });
      await purgeNotificationsBelow(harness, regSeq + 1);
      await landSync();
      const head = await readHead(harness, NOTIF_RESTORED);
      expect(head.head?.lost).toBeUndefined();
      // Fresh minted directory: a library that asked contextIsNew would get `new`.
      const { host } = await begin(NOTIF_RESTORED);
      await until("registered again", () => commits(NOTIF_RESTORED).length === 2);
      expect(steps(host, "context", "called")).toEqual([]);
      expect(host.reports()).toEqual([
        expect.objectContaining({ kind: "context_unknown", ctx: NOTIF_RESTORED.ctx }),
      ]);
      expect(acknowledgesOf(acknowledged(NOTIF_RESTORED).at(-1))).toMatchObject({
        reason: "unknown",
        revision: head.revision,
        state: sha256(head.bytes),
      });
    });

    test("(8, retirement histories) a retirement over an unresolved registration, a retirement whose own record left ENVOY_NOTIFICATIONS (with no head write), and a collection of a retired head each classify unknown and report context_unknown before registering", async () => {
      await registerFirst(RET_UNRESOLVED);
      {
        const { revision, head } = await readHead(harness, RET_UNRESOLVED);
        if (head === undefined) throw new Error("RET_UNRESOLVED holds no head");
        const unresolved: CatchupContextHead = {
          ...head,
          registration: {
            ...head.registration,
            identity: {
              ...head.registration.identity,
              revision: head.registration.identity.revision ?? revision,
            },
            stream: registrationStream(randomId128()),
            witness: null,
          },
          change: {
            ...head.change,
            identity: {
              ...head.change.identity,
              revision: head.change.identity.revision ?? revision,
            },
          },
          expected_revision: revision,
        };
        await writeHead(
          harness,
          RET_UNRESOLVED,
          encodeCatchup("CatchupContextHead", unresolved),
          revision
        );
        await dropHeadRecordsAbove(harness, RET_UNRESOLVED, 0);
        await retireHead(harness, RET_UNRESOLVED);
        const before = registrations(RET_UNRESOLVED).length;
        const { clock, host } = await begin(RET_UNRESOLVED, {
          prepare: (stand) => stand.answerReports(["wait"]),
        });
        await until("8a report", () => steps(host, "gap", "called").length === 1);
        await reportRetryArmed(clock, RET_UNRESOLVED, before);
        expect(acknowledged(RET_UNRESOLVED, before)).toEqual([]);
        await pass(clock, periods.hostRetryMs, "8a report retry");
        await until("8a registered", () => commits(RET_UNRESOLVED).length === 2);
        expect(acknowledgesOf(acknowledged(RET_UNRESOLVED, before)[0])).toMatchObject({
          reason: "unknown",
        });
        expect(host.reports()).toEqual([
          expect.objectContaining({ kind: "context_unknown", ctx: RET_UNRESOLVED.ctx }),
          expect.objectContaining({ kind: "context_unknown", ctx: RET_UNRESOLVED.ctx }),
        ]);
      }

      await registerFirst(RET_EXPIRED);
      {
        const retiredRev = await retireHead(harness, RET_EXPIRED);
        const retRecord = (await headRecords(harness, RET_EXPIRED)).find(
          (each) => each.revision === retiredRev
        );
        if (retRecord === undefined) throw new Error("retirement record not found");
        await purgeNotificationsBelow(harness, retRecord.seq + 1);
        const before = registrations(RET_EXPIRED).length;
        const retryPeriods = nativePeriods({ ...periods, hostRetryMs: 3_000 });
        const { clock, host } = await begin(RET_EXPIRED, {
          periods: retryPeriods,
          prepare: (stand) => stand.answerReports(["wait"]),
        });
        await until("8b report", () => {
          if (clock.pending().some((timer) => timer.ms === periods.unavailableRetryMs)) {
            clock.advance(periods.unavailableRetryMs);
          }
          return steps(host, "gap", "called").length === 1;
        });
        expect((await readHead(harness, RET_EXPIRED)).revision).toBe(retiredRev);
        expect(acknowledged(RET_EXPIRED, before)).toEqual([]);
        await pass(clock, retryPeriods.hostRetryMs, "8b report retry");
        await until("8b registered", () => commits(RET_EXPIRED).length === 2);
        expect(acknowledgesOf(acknowledged(RET_EXPIRED, before)[0])).toMatchObject({
          reason: "unknown",
          revision: retiredRev,
        });
        expect(host.reports()).toEqual([
          expect.objectContaining({ kind: "context_unknown", ctx: RET_EXPIRED.ctx }),
          expect.objectContaining({ kind: "context_unknown", ctx: RET_EXPIRED.ctx }),
        ]);
      }

      await registerFirst(RET_COLLECTED);
      {
        await retireHead(harness, RET_COLLECTED);
        const deletedRev = await writeDeleteMarker(RET_COLLECTED, "72h");
        const before = registrations(RET_COLLECTED).length;
        const { clock, host } = await begin(RET_COLLECTED, {
          minted: false,
          prepare: (stand) => stand.answerReports(["wait"]),
        });
        await until("8c report", () => steps(host, "gap", "called").length === 1);
        await reportRetryArmed(clock, RET_COLLECTED, before);
        expect(acknowledged(RET_COLLECTED, before)).toEqual([]);
        await pass(clock, periods.hostRetryMs, "8c report retry");
        await until("8c registered", () => commits(RET_COLLECTED).length === 2);
        expect(acknowledgesOf(acknowledged(RET_COLLECTED, before)[0])).toMatchObject({
          reason: "unknown",
          revision: deletedRev,
        });
        expect(host.reports()).toEqual([
          expect.objectContaining({ kind: "context_unknown", ctx: RET_COLLECTED.ctx }),
          expect.objectContaining({ kind: "context_unknown", ctx: RET_COLLECTED.ctx }),
        ]);
      }
    });

    test("(10, failed history read and case-8 unavailable inputs) a lost head whose history read fails and each store-state unavailable input of case 8 answers unavailable and advances no position", async () => {
      await registerFirst(UNAVAIL_LOST);
      const lostPosition = await readPosition(harness, UNAVAIL_LOST);
      if (lostPosition === undefined) throw new Error("the first run stored no position");
      await loseHead(harness, UNAVAIL_LOST, "kept");
      const beforeLost = registrations(UNAVAIL_LOST).length;
      const restore = await failHistoryRead(harness);
      let lostRun: Begun;
      let lostRefusal: EnvoyContextRefusal;
      try {
        const clock = drivenClock(origin);
        rowDrivesRetries(clock);
        lostRun = await begin(UNAVAIL_LOST, { clock });
        lostRefusal = await until("lost head answered unavailable", () =>
          registrations(UNAVAIL_LOST, beforeLost)
            .map((request) => answerAs(request, decodeEnvoyContextRefusal))
            .find((answer) => answer !== undefined)
        );
        expect(lostRefusal).toMatchObject({ refused: "unavailable" });
        expect(lostRun.host.reports()).toEqual([]);
        expect((await readPosition(harness, UNAVAIL_LOST))?.position).toEqual(
          lostPosition.position
        );
      } finally {
        await restore();
      }
      await pass(lostRun.clock, lostRefusal.retry_after_ms ?? 0, "retry after history restored");
      await until("lost head recovered", () => commits(UNAVAIL_LOST).length === 2);
      expect(lostRun.host.reports()).toEqual([
        expect.objectContaining({ kind: "context_unknown", ctx: UNAVAIL_LOST.ctx }),
      ]);

      const jsm = await jetstreamManager(harness, { checkAPI: false });
      for (const [label, user] of [
        ["missing-identity", UNAVAIL_MISSING_ID],
        ["witness-other-identity", UNAVAIL_WITNESS_ID],
        ["witness-differs-birth", UNAVAIL_WITNESS_DIFF],
        ["before-reland", UNAVAIL_BEFORE_RELAND],
        ["corrupt-record", UNAVAIL_CORRUPT],
        ["before-reland-unconfirmed", UNAVAIL_UNCONFIRMED],
      ] as const) {
        const run = await begin(user);
        await until(`${label} registered`, () => commits(user).length === 1);
        await activated(user, run.clock);
        await requestsAnswered(run.clock, periods);
        const posBefore = (await readPosition(harness, user))?.position;
        if (posBefore === undefined) throw new Error(`${label} has no position`);
        const { revision, head } = await readHead(harness, user);
        if (head === undefined) throw new Error(`${label} has no head`);
        let restoreSource: (() => Promise<unknown>) | undefined;
        if (label === "missing-identity") {
          const ack = await publishExpecting(
            harness,
            contextHeadKeySubject(user.sid, user.ctx),
            '{"v":2,"status":"registered"}',
            { expect: { lastSubjectSequence: revision } }
          );
          await until("missing-identity landed", async () =>
            (await headRecords(harness, user)).some((each) => each.revision === ack.seq)
          );
        } else if (label === "witness-other-identity") {
          const witness = head.registration.witness;
          if (witness === null) throw new Error("expected confirmed witness");
          const bad: CatchupContextHead = {
            ...head,
            registration: {
              ...head.registration,
              witness: {
                ...witness,
                identity: {
                  ...witness.identity,
                  revision: (witness.identity.revision ?? revision) + 1,
                },
              },
            },
            expected_revision: revision,
          };
          await writeHead(harness, user, encodeCatchup("CatchupContextHead", bad), revision);
        } else if (label === "witness-differs-birth") {
          const witness = head.registration.witness;
          if (witness === null) throw new Error("expected confirmed witness");
          const bad: CatchupContextHead = {
            ...head,
            registration: {
              ...head.registration,
              witness: { ...witness, seq: (head.registration.seq ?? 1) + 1 },
            },
            expected_revision: revision,
          };
          await writeHead(harness, user, encodeCatchup("CatchupContextHead", bad), revision);
        } else if (label === "before-reland") {
          const regSeq = posBefore.registration_seq;
          await dropHeadRecordsAbove(harness, user, regSeq - 1);
          await restoreStream(harness, NOTIFICATIONS_STREAM, { restoredThrough: regSeq - 1 });
          await landSync();
        } else if (label === "before-reland-unconfirmed") {
          const generation = await recordsGeneration(harness);
          const unconfirmed: CatchupContextHead = {
            ...head,
            registration: {
              ...head.registration,
              identity: { origin: generation, revision: null },
              seq: null,
              stream: null,
              witness: null,
            },
            change: {
              ...head.change,
              id: head.registration.id,
              kind: "registration",
              identity: { origin: generation, revision: null },
            },
            expected_revision: revision,
          };
          const own = await writeHead(
            harness,
            user,
            encodeCatchup("CatchupContextHead", unconfirmed),
            revision
          );
          const ownSeq = (await headRecords(harness, user)).find(
            (record) => record.revision === own
          )?.seq;
          if (ownSeq === undefined) throw new Error("unconfirmed own record missing");
          await dropHeadRecordsAbove(harness, user, ownSeq - 1);
          await restoreStream(harness, NOTIFICATIONS_STREAM, { restoredThrough: ownSeq - 1 });
          const { plan } = await service.layout();
          const { config } = await jsm.streams.info(NOTIFICATIONS_STREAM);
          const durable = "envoy_context_heads_2";
          const deliver = "envoy.context.heads.2";
          await jsm.consumers.add(plan.head_source.stream, {
            ...plan.head_source.consumer,
            durable_name: durable,
            deliver_subject: deliver,
            opt_start_seq: own,
            pause_until: new Date(Date.now() + DAY_MS).toISOString(),
          });
          await jsm.streams.update(NOTIFICATIONS_STREAM, {
            ...config,
            sources: [
              { ...plan.head_source.source, consumer: { name: durable, deliver_subject: deliver } },
            ],
          });
          restoreSource = () => jsm.streams.update(NOTIFICATIONS_STREAM, config);
        } else {
          const originGen = await recordsGeneration(harness);
          const unconfirmed: CatchupContextHead = {
            status: "registered",
            status_before: "unknown",
            registration: {
              ...head.registration,
              identity: { origin: originGen, revision: null },
              seq: null,
              stream: null,
              witness: null,
            },
            follows: head.follows,
            change: {
              ...head.change,
              id: head.registration.id,
              identity: { origin: originGen, revision: null },
              kind: "registration",
            },
            parts: head.parts,
            expected_revision: revision,
          };
          const ownRev = await writeHead(
            harness,
            user,
            encodeCatchup("CatchupContextHead", unconfirmed),
            revision
          );
          const ownSeq = (await headRecords(harness, user)).find((r) => r.revision === ownRev)?.seq;
          if (ownSeq === undefined) throw new Error("own unconfirmed record missing");
          const corruptAck = await publishExpecting(
            harness,
            contextHeadKeySubject(user.sid, user.ctx),
            '{"v":2,"status":"registered"}',
            { expect: { lastSubjectSequence: ownRev } }
          );
          await until("corrupt record landed", async () =>
            (await headRecords(harness, user)).some((r) => r.revision === corruptAck.seq)
          );
          const validAfter: CatchupContextHead = {
            ...unconfirmed,
            registration: {
              ...unconfirmed.registration,
              identity: { origin: originGen, revision: ownRev },
            },
            change: {
              ...unconfirmed.change,
              identity: { origin: originGen, revision: ownRev },
            },
            expected_revision: corruptAck.seq,
          };
          await writeHead(
            harness,
            user,
            encodeCatchup("CatchupContextHead", validAfter),
            corruptAck.seq
          );
          await jsm.streams.deleteMessage(NOTIFICATIONS_STREAM, ownSeq, false);
        }
        rowDrivesRetries(run.clock);
        const tailsBefore = service.requestsOf("tail", user).length;
        run.clock.advance(periods.heartbeatMs);
        const answer = await until(`${label} tail answered unavailable`, () =>
          service
            .requestsOf("tail", user)
            .slice(tailsBefore)
            .map((request) => answerAs(request, (raw) => decodeCatchup("CatchupTailAnswer", raw)))
            .find((decoded) => decoded !== undefined)
        );
        expect(answer).toMatchObject({ refusal: { code: "unavailable" } });
        expect(run.host.reports()).toEqual([]);
        expect((await readPosition(harness, user))?.position).toMatchObject({
          mailbox_seq: posBefore.mailbox_seq,
          read_seq: posBefore.read_seq,
        });
        await restoreSource?.();
      }
    });

    for (const [label, user] of [
      ["partial head-subject read", PARTIAL_SCAN],
      ["restore across the reads", RESTORE_SCAN],
    ] as const) {
      test(`(10, ${label}) a tail check whose evidence scan meets ${label} answers unavailable and advances no position`, async () => {
        const run = await begin(user);
        await activated(user, run.clock);
        await requestsAnswered(run.clock, periods);
        const position = await readPosition(harness, user);
        const { revision, head } = await readHead(harness, user);
        if (head === undefined) throw new Error("registered head missing");
        const generation = await recordsGeneration(harness);
        const unconfirmed: CatchupContextHead = {
          ...head,
          registration: {
            ...head.registration,
            identity: { origin: generation, revision: null },
            seq: null,
            stream: null,
            witness: null,
          },
          change: {
            ...head.change,
            id: head.registration.id,
            kind: "registration",
            identity: { origin: generation, revision: null },
          },
          expected_revision: revision,
        };
        const own = await writeHead(
          harness,
          user,
          encodeCatchup("CatchupContextHead", unconfirmed),
          revision
        );
        await dropHeadRecordsAbove(harness, user, 0);
        const { head: stored } = await readHead(harness, user);
        if (stored === undefined) throw new Error("unconfirmed head missing");
        await writeHead(
          harness,
          user,
          encodeCatchup("CatchupContextHead", {
            ...stored,
            registration: {
              ...stored.registration,
              identity: { origin: generation, revision: own },
            },
            change: {
              ...stored.change,
              identity: { origin: generation, revision: own },
            },
            expected_revision: own,
          }),
          own
        );
        await landSync();
        const scan = `${user.sid}-scan`;
        const info = `${user.sid}-info`;
        await service.control("/pinned/hold", {
          name: scan,
          subject: `$JS.API.STREAM.MSG.GET.${NOTIFICATIONS_STREAM}`,
          contains: `"next_by_subj":"notifications.envoy.context.${user.sid}.${user.ctx}"`,
        });
        const before = service.requestsOf("tail", user).length;
        rowDrivesRetries(run.clock);
        run.clock.advance(periods.heartbeatMs);
        try {
          await service.control("/pinned/await", { name: scan });
          if (label === "partial head-subject read") {
            await service.control("/pinned/cut", {});
          } else {
            await service.control("/pinned/hold", {
              name: info,
              subject: `$JS.API.STREAM.INFO.${NOTIFICATIONS_STREAM}`,
            });
            await service.control("/pinned/release", { name: scan });
            await service.control("/pinned/await", { name: info });
            const { last } = await streamState(harness, NOTIFICATIONS_STREAM);
            await restoreStream(harness, NOTIFICATIONS_STREAM, { restoredThrough: last });
            await service.control("/pinned/release", { name: info });
          }
          const answer = await until("the interrupted tail check answered", () =>
            service
              .requestsOf("tail", user)
              .slice(before)
              .map((request) => answerAs(request, (raw) => decodeCatchup("CatchupTailAnswer", raw)))
              .find((value) => value !== undefined)
          );
          expect(answer).toMatchObject({ refusal: { code: "unavailable" } });
          expect(await readPosition(harness, user)).toEqual(position);
          expect(run.host.reports()).toEqual([]);
          expect((await readHead(harness, user)).head?.registration.identity.revision).toBe(own);
        } finally {
          if (label === "partial head-subject read") {
            await service.control("/pinned/release", { name: scan });
            await service.control("/pinned/restore", {});
          }
        }
      });
    }

    test("(6, bucket restore reusing revisions) an acknowledgement made stale by a restore of the bucket that reuses revision 0 meets a new challenge under the new generation, reported under its own key before committing", async () => {
      const before = registrations(STALE_BUCKET).length;
      const { clock, host } = await begin(STALE_BUCKET, {
        minted: false,
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("initial challenge reported", () => steps(host, "gap", "called").length === 1);
      await reportRetryArmed(clock, STALE_BUCKET, before);
      const g2 = randomId128();
      await restoreBucketGeneration(g2);
      await pass(clock, periods.hostRetryMs, "report retry after bucket restore");
      await until("registered under new generation", () => commits(STALE_BUCKET).length === 1);
      const sent = registrations(STALE_BUCKET, before);
      expect(sent).toHaveLength(3);
      expect(new Set(sent.map(changeOf)).size).toBe(3);
      const [, earlier, later] = sent.map(acknowledgesOf) as [
        undefined,
        EnvoyContextBinding,
        EnvoyContextBinding,
      ];
      expect(earlier.revision).toBe(0);
      expect(later.revision).toBe(0);
      expect(later.generation).toBe(g2);
      expect(later.generation).not.toBe(earlier.generation);
      expect(steps(host, "gap", "recorded")).toHaveLength(2);
    });

    test("(9, second process and both streams restored) a context registered by a second process before both streams are restored from earlier backups reports context_unknown when the minting process registers it within 48 hours, also after the minting clocks step back three minutes", async () => {
      for (const [user, stepBack] of [
        [RESTORED_C, false],
        [CLOCK_STEP, true],
      ] as const) {
        const name = stepBack ? "clock-step" : "second-process";
        const mintDir = hostDirectory();
        const wallMinted = Date.now();
        let offset = stepBack ? 2 * 60 * 1000 : 0;
        const baseClock = drivenClock(wallMinted);
        const mintClock: DrivenClock = {
          ...baseClock,
          now: () => baseClock.now() + offset,
        };
        const mintedAt = mintClock.now();
        hostStandIn({ directory: mintDir, now: () => mintClock.now() }).mint(user.sid, mintedAt);
        // NATS stays on its server clock. Both the host and library share the clock offset,
        // then its three-minute backward step; generation_seen stays the actual key's stored time.
        if (stepBack) {
          offset -= 3 * 60 * 1000;
          expect(mintClock.now()).toBe(mintedAt - 3 * 60 * 1000);
        }
        await archiveBoth(name);
        const second = await begin(user, { minted: false });
        await until("second process registered C", () => commits(user).length === 1);
        forget(second.session);
        await second.session.close();

        const generationSeen = await restoreBoth(name);
        expect((await readHead(harness, user)).revision).toBe(0);
        expect(generationSeen - wallMinted).toBeGreaterThanOrEqual(0);
        expect(generationSeen - wallMinted).toBeLessThan(60_000);
        if (stepBack) {
          expect(mintedAt - generationSeen).toBeGreaterThan(1_000);
          expect(mintedAt - generationSeen).toBeLessThan(60 * 60 * 1000 + 1_000);
        } else {
          expect(generationSeen).toBeGreaterThanOrEqual(mintedAt);
        }
        const mintRun = await begin(user, {
          directory: mintDir,
          clock: mintClock,
          clockMarginMs: 1_000,
          minted: false,
        });
        // Reconnect uses real time while each refused registration waits on the injected clock.
        let retried = 0;
        await until("minting process registered C", () => {
          const sent = service.requestsOf("register", user);
          const latest = sent.at(-1);
          const refusal =
            latest === undefined ? undefined : answerAs(latest, decodeEnvoyContextRefusal);
          if (
            refusal?.refused === "unavailable" &&
            sent.length > retried &&
            mintClock.pending().some((timer) => timer.ms === refusal.retry_after_ms)
          ) {
            retried = sent.length;
            mintClock.advance(refusal.retry_after_ms ?? 0);
          }
          return commits(user).length === 2;
        });
        expect(steps(mintRun.host, "context", "answered")).toEqual([
          expect.objectContaining({ outcome: "known" }),
        ]);
        expect(mintRun.host.reports()).toEqual([
          expect.objectContaining({ kind: "context_unknown", ctx: user.ctx }),
        ]);
        forget(mintRun.session);
        await mintRun.session.close();
      }
    });
  }
);

// The catch-up service writes each challenge's members in the contracts' order and cannot be made
// to write another, so the one row whose case is a challenge whose members arrive in another order
// runs on the catch-up stand-in (test/native/catchup-stand-in.ts).
describe.skipIf(!takesStandInRows)(
  "report before replacement in a native session, a challenge the catch-up stand-in reorders",
  () => {
    const cluster = nativeCluster(clusterDirectory, { sessions: [REORDERED] });
    const sessions: NativeSession[] = [];
    let catchup: CatchupStandIn;

    clusterHooks(cluster, {
      async ready(store) {
        catchup = await catchupStandIn({ connection: await store("catchup") });
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
        await catchup?.close().catch(() => {});
      },
    });

    test("(record key) a challenge whose members arrive in another order than the contracts write them is reported under the record key of its decoded binding", async () => {
      const { sid, ctx } = REORDERED;
      catchup.tailState(sid, ctx, { state: "unknown" });
      catchup.reorderChallenges(sid, ctx);
      const clock = drivenClock(START_MS);
      const host = hostStandIn({
        directory: hostDirectory(),
        now: () => clock.now(),
        follows: [SEED],
      });
      sessions.push(await startSession({ cluster, user: REORDERED, clock, host, periods }));
      await until("registered", () => catchup.registered(sid, ctx).length === 1);
      const binding = catchup
        .requestsOf("register", REORDERED)
        .map(
          (record: CatchupRequestRecord) =>
            (record.request as CatchupRegisterRequest | undefined)?.acknowledges
        )
        .find((acknowledges) => acknowledges !== undefined) as EnvoyContextBinding;
      expect(host.reports()).toEqual([
        expect.objectContaining({
          kind: "context_unknown",
          ctx,
          recordKey: contextRecordKey(ctx, gapChallengeRecordKey(binding)),
        }),
      ]);
    });
  }
);
