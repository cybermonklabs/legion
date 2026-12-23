import { afterEach, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { agentSubject, issueReloadHints, SUBJECT_MAX_BYTES } from "@legion/contracts";
import {
  CATCHUP_LIMITS,
  type CatchupRegisterRequest,
  type CatchupRegisterResult,
  decodeCatchup,
  decodeEnvoyContextChallenge,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyContextRefusal,
  ENVOY_CONTEXT_CHANGE_VERSION,
  type EnvoyContextBinding,
  type EnvoyContextRefusal,
  encodeCatchup,
  envoyContextCkey,
  gapChallengeRecordKey,
  gapLossRecordKey,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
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
import { fillRecords } from "../../test/native/catchup-states";
import {
  type NativeSessionUser,
  nativeCluster,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { connectionGate } from "../../test/native/connection-gate";
import {
  collectHead,
  loseHead,
  readHead,
  retireHead,
  writeHead,
} from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import {
  type HostCrashPoint,
  type HostStandIn,
  hostStandIn,
} from "../../test/native/host-stand-in";
import { refuseTails } from "../../test/native/refused-tails";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  PROJECT,
  readPosition,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
} from "../../test/native/session-harness";
import { rowDrivesRetries } from "../../test/native/unavailable-retries";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativeSession } from "../native/session";
import { endNativeSession } from "../native/session-end";

// R5 on the three-server cluster with the catch-up service (test/native/catchup-service.ts) and a
// host stand-in that records each report and answers success only once it recorded it, and
// answers contextIsNew `new` only when its minting, its age, the challenge's generation_seen and no
// begun registration allow it: no recovery state is replaced before the host reported it, or
// answered `new` over a missing head; each challenge's report names the context and the binding's
// record key, and is asked again after `wait`, a throw or no answer; the registration again goes
// under a new change id with `acknowledges`; a missing head (no value, or the creation record a
// registration in parts writes) asks contextIsNew first, except the creation record of the
// context's own acknowledged registration after `new` in the same run, and any other unknown
// challenge is reported without asking; and a `context_unknown` marker, in a context's own mailbox
// or through another context's merged view, is reported for the context it names, keyed by its
// loss, with that context's applied follows. Each recovery state is the service's own, from heads
// written in envoy_context_records as the service's live tests write them
// (test/native/context-heads.ts). The last describe holds the one row the service cannot serve, on
// the catch-up stand-in. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-report-before-replacement.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-report-before-replacement-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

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
const RETRIED = sessionUser("sess-rbr-retried");
const CREATED = {
  sid: "sess-rbr-created",
  ctx: tokenAnswerContextId(LARGE_TOKEN, "sess-rbr-created"),
};
/** The most tries (f) makes, each a session of its own with two new contexts. */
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

/** The SHA-256 of `bytes`, of a text's UTF-8 bytes for a text, as a binding names a head's
 *  state. */
function sha256(bytes: string | Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}

/** A loss identity of 64 lowercase hexadecimal characters. */
function lossOf(digit: string): string {
  return digit.repeat(64);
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
        ...CRASHES.map(({ user }) => user),
        COMMIT_LOST,
        PARTS,
        RETRIED,
        CREATED,
        ...PAIRS.flatMap((pair) => pair.map(({ user }) => user)),
        UNFOLLOWED,
        RELOAD,
        LOSS_C,
        LOSS_A,
      ],
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    /** Where each row's driven clock starts: a host mints the session id there, after the
     *  generation key, so the first registration of a new context it minted is answered new. */
    let origin = START_MS;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        origin = mintingStart(await writeGenerationKey(harness));
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** `user`'s session on a driven clock, its host following `follows` (SEED unless given) and
     *  minting the session id unless told not to; `prepare` sets the host up before the start. */
    async function begin(user: NativeSessionUser, options: BeginOptions = {}): Promise<Begun> {
      const clock = options.clock ?? drivenClock(origin);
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
        ...(options.connect === undefined ? {} : { connect: options.connect }),
      });
      sessions.push(session);
      return { clock, host, session };
    }

    /** Takes `session` out of the row's list, for a row that ends or closes it itself. */
    function forget(session: NativeSession): void {
      sessions.splice(sessions.indexOf(session), 1);
    }

    /** The registration requests of `user`'s context catch-up got from the `from`th on, a
     *  manifest's in place of its part requests, whose bodies are no JSON. */
    function registrations(user: NativeSessionUser, from = 0): ServedRequest[] {
      return service
        .requestsOf("register", user)
        .filter((request) => request.body !== undefined)
        .slice(from);
    }

    /** The binding a registration request acknowledges, if any. */
    function acknowledgesOf(request: ServedRequest | undefined): EnvoyContextBinding | undefined {
      return (request?.body as { readonly acknowledges?: EnvoyContextBinding } | undefined)
        ?.acknowledges;
    }

    /** The change id a registration request names. */
    function changeOf(request: ServedRequest | undefined): string | undefined {
      return (request?.body as { readonly change?: string } | undefined)?.change;
    }

    /** The registration requests of `user`'s context from the `from`th on that acknowledge a
     *  challenge. */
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

    /** What catch-up answered `request`, as `decode` reads it, or undefined for an answer of
     *  another form or none yet. */
    function answerAs<T>(request: ServedRequest, decode: (answer: string) => T): T | undefined {
      if (request.answer === undefined) return undefined;
      try {
        return decode(request.answer);
      } catch {
        return undefined;
      }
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

    /** The registrations catch-up committed for `user`'s context, each once however often it
     *  answered it, in the order it first answered them. */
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

    /** Registers `user`'s context through a session of its own, on a host directory of its own,
     *  and suspends it once its first read was answered, so its head holds a registration in
     *  force that the row then changes. */
    async function registerFirst(
      user: NativeSessionUser,
      options: Pick<BeginOptions, "token" | "follows"> = {}
    ): Promise<void> {
      const { session } = await begin(user, options);
      await until(`${user.sid}'s first read answered`, () =>
        service.requestsOf("catchup", user).some((read) => read.answer !== undefined)
      );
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
        recordKey: gapChallengeRecordKey(binding),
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
      const keys = host
        .reports()
        .map((report) => (report.mailbox === "context" ? report.recordKey : ""));
      expect(keys).toEqual([
        gapChallengeRecordKey(earlier as EnvoyContextBinding),
        gapChallengeRecordKey(earlier as EnvoyContextBinding),
        gapChallengeRecordKey(later as EnvoyContextBinding),
      ]);
      expect(steps(host, "gap", "recorded")).toHaveLength(2);
    });

    test("(9, second history) a context that registers, retires, is collected and registers again once its head's delete marker has expired meets two challenges whose bindings differ in their time alone, and each gets a report under its own key", async () => {
      const directory = hostDirectory();
      // A host that minted nothing answers each missing head known, so each challenge is reported.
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
      expect(
        reports.map((report) => (report.mailbox === "context" ? report.recordKey : ""))
      ).toEqual(bindings.map(gapChallengeRecordKey));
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
            recordKey: gapChallengeRecordKey(binding),
            reload: issueReloadHints([SEED]),
          },
        ]);
      }
    });

    test("(9, a later run) a first registration whose acknowledged attempt never reached catch-up, retried in a later run of the session, asks contextIsNew, is answered known, and reports context_unknown once before it registers", async () => {
      const { sid, ctx } = RETRIED;
      const directory = hostDirectory();
      // The earlier run's acknowledged registration, sent after its host answered new, never
      // leaves the session's connection.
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
          recordKey: gapChallengeRecordKey(binding),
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

    test("(13) an acknowledged registration that the full store answers unavailable is sent again after its interval under the same change id and commits once", async () => {
      await registerFirst(FULL);
      await loseHead(harness, FULL, "kept");
      const before = registrations(FULL).length;
      const { clock, host } = await begin(FULL, {
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      await until("the report", () => steps(host, "gap", "called").length === 1);
      const free = await fillRecords(harness);
      let refusal: EnvoyContextRefusal;
      try {
        await pass(clock, periods.hostRetryMs, "the report's retry");
        refusal = await until("the acknowledged registration refused", () =>
          acknowledged(FULL, before)
            .map((request) => answerAs(request, decodeEnvoyContextRefusal))
            .find((answer) => answer !== undefined)
        );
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
            replay: false,
          })
        ).toBe("applied");
        // The host answers the first report `wait`, so only the report asked again, at which it
        // crashes, could let a registration go.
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

    test("(5) the acknowledged registration's commit answer lost before a restart: the restarted library registers over the registered head and reports no gap again", async () => {
      await registerFirst(COMMIT_LOST);
      await loseHead(harness, COMMIT_LOST, "kept");
      const directory = hostDirectory();
      const before = registrations(COMMIT_LOST).length;
      // The answer is lost on the session's own connection, after catch-up committed it.
      const gate = connectionGate();
      gate.dropAnswer("register", {
        which: (body) => new TextDecoder().decode(body).includes("acknowledges"),
      });
      // The host answers the first report `wait`, so only the report asked again, which it records
      // and answers success, lets the registration go.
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

      // The restart's registration, in parts, meets a retirement between its part requests and
      // its manifest, which the gate holds while the retirement lands.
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
      // The row counts and times the tail checks the service answers `unavailable`.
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
      const unfollows = service.requestsOf("unfollow", UNFOLLOWED);
      expect(answerAs(unfollows[0] as ServedRequest, decodeEnvoyContextRefusal)).toMatchObject({
        refused: "unknown",
      });
      // The service's observer can record an answer after the session already took it.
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
      // The pending follow waits on the session's own connection, so catch-up has not seen it when
      // the heartbeat's tail check meets the challenge.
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
      // A reads its merged view up to its own marker, which the row stores after the loss markers.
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
      await marker(LOSS_A, LOSS_C.ctx, lossOf("1"));
      await marker(LOSS_A, unserved, lossOf("2"));
      await storeRegistrationMarker(
        harness,
        LOSS_A,
        commits(LOSS_A)[0]?.commit.registration_seq ?? 0
      );
      await until("A's reports", () => a.host.reports().length === 2);
      await loseHead(harness, LOSS_C, "kept");
      const reregistered = registrations(LOSS_C).length;
      await marker(LOSS_C, LOSS_C.ctx, lossOf("1"));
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
        // Catch-up can answer either context's registration unavailable, and the library sends it
        // again only once that interval has passed on its clock.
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
        // A context's own acknowledged registration over its missing head answered with a challenge
        // over the creation record it wrote, which only a commit it did not make leaves standing.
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
      // The earlier run's part requests write the creation record, and its acknowledged manifest,
      // sent after its host answered new, never leaves the session's connection.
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
          recordKey: gapChallengeRecordKey(binding),
        }),
      ]);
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
          recordKey: gapChallengeRecordKey(binding),
        }),
      ]);
    });
  }
);
