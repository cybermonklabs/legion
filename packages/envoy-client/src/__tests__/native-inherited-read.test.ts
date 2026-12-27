import { afterEach, describe, expect, spyOn, test } from "bun:test";
import {
  AGENT_INPUT_REFUSED,
  agentInputSubject,
  decodeCatchup,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  predecessorProgressKeySubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { deadLettersOf, predecessorProgressOf } from "../../test/native/catchup-records";
import {
  type ChainRow,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import {
  answerUnlisted,
  type CatchupStandIn,
  catchupStandIn,
} from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeCluster,
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { catchupFrame, republished } from "../../test/native/frame-builders";
import { writeGenerationKey } from "../../test/native/generation-key";
import {
  answered,
  type HostStandIn,
  hostStandIn,
  sessionRecordKey,
  shown,
} from "../../test/native/host-stand-in";
import { progressReports, type RequestLog, requestLog } from "../../test/native/request-log";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  fence,
  observe,
  observedEach,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  sessionOptions,
  sessionUser,
  storeCopy,
  storeCopyToTheNanosecond,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { HandleOutcome, NativeGapReport, NativeHost } from "../native/host";
import { type AgentStreamControl, type NativeSession, startNativeSession } from "../native/session";

// Predecessor mail on the three-server cluster: a heartbeat tail check that finds a predecessor
// holding deliverable mail makes the library send an inherited read, and it takes the
// predecessor's copies in catch-up frames of that pending request, after the context's
// activation as before it, page by page, and after a restart; a refused inherited copy goes to
// the dead-letter intake and the progress the library reports passes it only once the intake
// acknowledged it; an inherited read goes while the host waits on a predecessor's copy, one until
// the host takes an item, so the copy it brings again is handled a second time, which the host
// answers already-applied; and a predecessor's retention gap item is told once within a run and
// passed only after the host's answer, told again by a run that stopped before its progress was
// stored. The rows on the catch-up service (test/native/catchup-service.ts), whose chain reader
// names the predecessor gone once its copies are stored, are the ones of copies after activation;
// the service answers each request itself, so a row that keeps the intake's answer out holds the
// session's dead letter, or loses its answer, on the session's connection (`connectionGate`). The
// paged read and the gap item run on the catch-up stand-in, in a cluster of its own. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-inherited-read.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-inherited-read-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const DAY_MS = 24 * 60 * 60 * 1000;
/** A heartbeat a row moves the clock to, well inside R, and no presence put. */
const periods = nativePeriods({ heartbeatMs: 60_000, presenceMs: DAY_MS });
/** The row of a predecessor's copy answered `wait`: a host retry past the next two heartbeats and
 *  short of the third, so two tail checks fall inside the wait. */
const WAIT_PERIODS = nativePeriods({
  heartbeatMs: 60_000,
  presenceMs: DAY_MS,
  hostRetryMs: 150_000,
});

/** The token of the rows on the catch-up service, whose scope lets the service judge a
 *  predecessor's copies inheritable: the contracts' scope predicate permits a project the token
 *  names only under a person, consented, named or public scope. */
const PREDECESSOR_TOKEN: TokenAnswer = { ...TOKEN, scope: "person" };
const AFTER: NativeSessionUser = {
  sid: "sess-inherit-after",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-inherit-after"),
};
const PAGED = sessionUser("sess-inherit-paged");
const RESTART: NativeSessionUser = {
  sid: "sess-inherit-restart",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-inherit-restart"),
};
const WAITED: NativeSessionUser = {
  sid: "sess-inherit-waited",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-inherit-waited"),
};
const GAP_CARRIED: NativeSessionUser = {
  sid: "sess-inherit-gap-carried",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-inherit-gap-carried"),
};
const GAP_TOLD = sessionUser("sess-inherit-gap-told");
const GAP_RESTARTED = sessionUser("sess-inherit-gap-restarted");
/** Predecessors: mailboxes of sessions of the same principal, which hold no user of their own. */
const PRED_AFTER = sessionUser("sess-inherit-pred-after");
const PRED_FIRST = sessionUser("sess-inherit-pred-first");
const PRED_ZERO = sessionUser("sess-inherit-pred-zero");
const PRED_RESTART = sessionUser("sess-inherit-pred-restart");
const PRED_WAITED = sessionUser("sess-inherit-pred-waited");
const PRED_GAP_CARRIED = sessionUser("sess-inherit-pred-gap-carried");
const PRED_GAP_TOLD = sessionUser("sess-inherit-pred-gap-told");
const PRED_GAP_RESTARTED = sessionUser("sess-inherit-pred-gap-restarted");
const DEAD_GONE = sessionUser("sess-inherit-dead-gone");
const PRED_DEAD_GONE = sessionUser("sess-inherit-pred-dead-gone");
const DEAD_HELD = sessionUser("sess-inherit-dead-held");
/** The refusals of a dead letter that end nothing and name no retry, each with its row's session and
 *  the predecessor. */
const DEAD_CODE = (
  ["not_native", "restricted_lane", "subject_not_visible", "other_project"] as const
).map((code) => ({
  code,
  user: sessionUser(`sess-inherit-dead-${code}`),
  predecessor: sessionUser(`sess-inherit-pred-dead-${code}`),
}));
const DEAD_UNLISTED = sessionUser("sess-inherit-dead-unlisted");
const PRED_DEAD_UNLISTED = sessionUser("sess-inherit-pred-dead-unlisted");
const DEAD_CLOSED = sessionUser("sess-inherit-dead-closed");
const PRED_DEAD_CLOSED = sessionUser("sess-inherit-pred-dead-closed");
const PRED_DEAD_HELD = sessionUser("sess-inherit-pred-dead-held");
const TERMINAL_PREFIX = [
  {
    code: "copy_not_found",
    user: sessionUser("sess-inherit-prefix-gone"),
    predecessor: sessionUser("sess-inherit-prefix-pred-gone"),
  },
  {
    code: "bad_request",
    user: sessionUser("sess-inherit-prefix-bad"),
    predecessor: sessionUser("sess-inherit-prefix-pred-bad"),
  },
] as const;
const LOST_PREFIX = [
  {
    code: "copy_not_found",
    user: sessionUser("sess-inherit-prefix-lost-gone"),
    predecessor: sessionUser("sess-inherit-prefix-lost-pred-gone"),
  },
  {
    code: "bad_request",
    user: sessionUser("sess-inherit-prefix-lost-bad"),
    predecessor: sessionUser("sess-inherit-prefix-lost-pred-bad"),
  },
] as const;
const RETRIED_PREFIX = sessionUser("sess-inherit-prefix-retried");
const PRED_RETRIED_PREFIX = sessionUser("sess-inherit-prefix-pred-retried");
const PENDING_PREFIX = sessionUser("sess-inherit-prefix-pending");
const PRED_PENDING_PREFIX = sessionUser("sess-inherit-prefix-pred-pending");

/** The body of a copy the library refuses for good (`envelope_refused`): no JSON. */
const NO_JSON = new TextEncoder().encode("a message that is no JSON");

/** What a row's session is: its driven clock, its host and the controls it took, and a probe that
 *  throws once the session stopped, so a wait on it ends at once. */
interface Begun {
  readonly clock: DrivenClock;
  readonly host: HostStandIn;
  readonly session: NativeSession;
  readonly controls: AgentStreamControl[];
  readonly running: () => void;
}

/** `user`'s session on `cluster`, on a driven clock with a host on `directory`, under `token`
 *  (TOKEN unless given), `periods` (the file's unless given) and through `gate` where one is
 *  given; `sessions` holds it for the teardown. Where `closeOn` is given, the host closes the
 *  session from inside a gap report's answer that `closeOn` picks, before the library takes it. */
async function beginOn(
  cluster: NativeCluster,
  sessions: NativeSession[],
  user: NativeSessionUser,
  directory: string,
  options: {
    readonly token?: TokenAnswer;
    readonly gate?: ConnectionGate;
    readonly periods?: NativePeriods;
    readonly closeOn?: (gap: NativeGapReport, outcome: HandleOutcome) => boolean;
    readonly bufferFrames?: number;
  } = {}
): Promise<Begun> {
  const clock = drivenClock(START_MS);
  const host = hostStandIn({ directory, now: () => clock.now() });
  const controls: AgentStreamControl[] = [];
  const { closeOn } = options;
  let started: NativeSession | undefined;
  const handed: NativeHost =
    closeOn === undefined
      ? host
      : {
          ...host,
          async reportGap(gap) {
            const outcome = await host.reportGap(gap);
            if (closeOn(gap, outcome)) void started?.close();
            return outcome;
          },
        };
  const start = sessionOptions({
    cluster,
    user,
    clock,
    host: handed,
    periods: options.periods ?? periods,
    controls,
    ...(options.token === undefined ? {} : { token: options.token }),
    ...(options.gate === undefined ? {} : { connect: options.gate.connect }),
  });
  const session = await startNativeSession({
    ...start,
    ...(options.bufferFrames === undefined
      ? {}
      : {
          liveBuffer: { ...start.liveBuffer, frames: options.bufferFrames },
          rolePage: { ...start.rolePage, frames: 1, reserve: { frames: 0, bytes: 0 } },
        }),
  });
  started = session;
  sessions.push(session);
  let stopped: string | undefined;
  void session.ended.then((end) => {
    stopped = end.reason === "failed" ? `failed: ${String(end.error)}` : end.reason;
  });
  return {
    clock,
    host,
    session,
    controls,
    running: () => {
      if (stopped !== undefined) throw new Error(`the session stopped: ${stopped}`);
    },
  };
}

/** Moves `clock` to the next heartbeat and no further. */
function heartbeat(clock: DrivenClock): void {
  const due = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
  if (due === undefined) throw new Error("no heartbeat is armed");
  clock.advance(due.dueAt - clock.now());
}

/** The copies of `digests` the host showed `user`'s session, in the order it showed them. */
function shownOf(host: HostStandIn, user: NativeSessionUser, digests: readonly string[]) {
  return shown(host, user.sid).filter((digest) => digests.includes(digest));
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "predecessor mail through the inherited read, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [AFTER, RESTART, WAITED, GAP_CARRIED],
      catchup: service,
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;

    const open = clusterHooks(cluster, {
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

    /** `user`'s chain as the role service answers it and the service's own live tests set it:
     *  `predecessor` gone, so each copy stored in its mailbox before its end, an hour on, is the
     *  successor's to inherit. */
    function gone(user: NativeSessionUser, predecessor: NativeSessionUser): ChainRow[] {
      return [
        {
          Successor: user.sid,
          Predecessor: predecessor.sid,
          EffectiveEnd: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
          State: "gone",
        },
      ];
    }

    test("after the context's activation a tail check that offers predecessor mail sends an inherited read: the host gets P's copies in stream order, the same copy as a live frame and a catch-up frame of P's mailbox outside a pending read are dropped and counted, the next tail check reports P's last sequence, no position of the context's own moves, and the context's grant refuses a write of the progress key", async () => {
      const { sid, ctx } = AFTER;
      const log = await requestLog(cluster, harness, AFTER);
      const key = predecessorProgressKeySubject(sid, ctx, PRED_AFTER.sid);
      const published: string[] = [];
      const gate = connectionGate();
      const connect = gate.connect;
      gate.connect = async (options) => {
        const connection = await connect(options);
        const publish = connection.publish.bind(connection);
        connection.publish = (subject, payload, options) => {
          published.push(subject);
          publish(subject, payload, options);
        };
        return connection;
      };
      const { clock, host, session, controls, running } = await beginOn(
        cluster,
        sessions,
        AFTER,
        hostDirectory(),
        { token: PREDECESSOR_TOKEN, gate }
      );
      await positionWhen(
        harness,
        AFTER,
        "the context activated",
        (position) => position.read_seq > 0
      );
      await requestsAnswered(clock, periods);
      expect(service.requestsOf("inherited", AFTER)).toEqual([]);

      const first = await storeCopy(cluster, harness, PRED_AFTER, { label: "after-1" });
      const second = await storeCopy(cluster, harness, PRED_AFTER, { label: "after-2" });
      await service.chains.set(sid, gone(AFTER, PRED_AFTER));
      const before = await readPosition(harness, AFTER);
      heartbeat(clock);
      await until("P's copies shown", () => {
        running();
        return shownOf(host, AFTER, [first.digest, second.digest]).length === 2;
      });
      expect(shownOf(host, AFTER, [first.digest, second.digest])).toEqual([
        first.digest,
        second.digest,
      ]);
      const inherited = log.requests.find((logged) => logged.verb === "inherited");
      const read =
        inherited === undefined
          ? undefined
          : decodeCatchup("CatchupInheritedRequest", inherited.data);
      expect(read).toMatchObject({ progress: [], from: null });

      // The same copy as NATS republishes it, on the context's live subject, and a catch-up frame
      // of P's mailbox naming the inherited read that ended.
      const identity = await cluster.mailboxStreamId();
      const mailbox = sessionMailboxSubject(PRED_AFTER.sid, PRED_AFTER.ctx);
      const unreadable = session.counters().frames.unreadable_mailbox;
      const events = host.events().length;
      harness.publish(sessionLiveSubject(sid, ctx), first.envelope, {
        headers: msgHeaders(
          republished(first.headers, BigInt(first.seq), BigInt(first.previous), { mailbox })
        ),
      });
      harness.publish(sessionLiveSubject(sid, ctx), first.envelope, {
        headers: msgHeaders(
          catchupFrame(first.headers, BigInt(first.seq), 0n, {
            mailbox,
            identity,
            requestId: read?.request,
          })
        ),
      });
      await fence(harness, sid, controls);
      expect(session.counters().frames.unreadable_mailbox).toBe(unreadable + 2);
      expect(host.events()).toHaveLength(events);
      expect(
        published.filter((subject) => subject.startsWith(`$KV.${ENVOY_POSITIONS_BUCKET}.p.`))
      ).toEqual([]);

      await requestsAnswered(clock, periods);
      heartbeat(clock);
      await until("the next tail check's report", async () => {
        running();
        const kept = await predecessorProgressOf(harness, AFTER, PRED_AFTER.sid);
        return kept?.progress.progress === second.seq;
      });
      expect(progressReports(log)).toEqual([
        [{ session: PRED_AFTER.sid, last_seq: BigInt(second.seq) }],
      ]);
      const reportedBy = log.requests.filter(
        ({ verb, data }) =>
          verb === "tail" && decodeCatchup("CatchupTailRequest", data).progress !== undefined
      );
      expect(reportedBy).toHaveLength(1);

      const after = await readPosition(harness, AFTER);
      expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
      expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
      expect(shown(host, sid).filter((digest) => digest === first.digest)).toHaveLength(1);
      expect(
        published.filter((subject) => subject.startsWith(`$KV.${ENVOY_POSITIONS_BUCKET}.p.`))
      ).toEqual([]);

      // Catch-up alone writes the progress key: the context's own grant does not reach it, the
      // server refuses the write, and the key keeps the service's record.
      const kept = await predecessorProgressOf(harness, AFTER, PRED_AFTER.sid);
      const own = await cluster.connectSession(sid, ctx);
      open.push(own);
      const refusal = await settled(
        "the progress key's write",
        own.request(key, "{}", { timeout: timeLeft() }).then(
          () => undefined,
          (error: unknown) => error
        )
      );
      expect(String(refusal)).toMatch(/permissions violation for publish/i);
      expect(String(refusal)).toContain(key);
      expect(await predecessorProgressOf(harness, AFTER, PRED_AFTER.sid)).toEqual(kept);
      log.stop();
    });

    test("a refused inherited copy is dead-lettered and the progress reported passes it only after the intake acknowledged it; after a restart whose acknowledgement was lost the copy handled before is answered already-applied and the refusal is sent again when the read sends the copy again, and the intake holds one record", async () => {
      const { sid, ctx } = RESTART;
      const log = await requestLog(cluster, harness, RESTART);
      const directory = hostDirectory();
      const lossy = connectionGate();
      lossy.dropAnswer("deadletter");
      const run = await beginOn(cluster, sessions, RESTART, directory, {
        token: PREDECESSOR_TOKEN,
        gate: lossy,
      });
      // The service judges predecessor mail only for a registered context, so the chain names P
      // once the context has registered, and the next heartbeat's tail check offers P's mail.
      await positionWhen(
        harness,
        RESTART,
        "the context activated",
        (position) => position.read_seq > 0
      );
      await requestsAnswered(run.clock, periods);
      const r1 = await storeCopy(cluster, harness, PRED_RESTART, { label: "restart-1" });
      const family = agentInputSubject(PROJECT.toLowerCase(), PRED_RESTART.sid, "instruction");
      const r2 = await storeCopy(cluster, harness, PRED_RESTART, {
        label: "restart-2",
        originSubject: family,
      });
      const r3 = await storeCopy(cluster, harness, PRED_RESTART, { label: "restart-3" });
      await service.chains.set(sid, gone(RESTART, PRED_RESTART));
      heartbeat(run.clock);
      await until("r1 shown and r2's dead letter stored with its answer lost", async () => {
        run.running();
        return (
          shown(run.host, sid).includes(r1.digest) &&
          lossy.droppedAnswers("deadletter") === 1 &&
          (await deadLettersOf(harness, RESTART)).length === 1
        );
      });
      const [letter] = await deadLettersOf(harness, RESTART);
      expect(letter?.record).toMatchObject({
        recipient_session_id: sid,
        recipient_context_id: ctx,
        mailbox_subject: sessionMailboxSubject(PRED_RESTART.sid, PRED_RESTART.ctx),
        mailbox_seq: r2.seq,
        mailbox_stream_id: await cluster.mailboxStreamId(),
        reason: AGENT_INPUT_REFUSED,
        detail: "other_session",
      });
      expect(shownOf(run.host, RESTART, [r1.digest, r2.digest, r3.digest])).toEqual([r1.digest]);
      // The library stops right after it handled r1, before it reported that progress, while the
      // dead letter of r2 waits for its lost acknowledgement.
      expect(progressReports(log)).toEqual([]);
      sessions.splice(sessions.indexOf(run.session), 1);
      await run.session.close();

      const holding = connectionGate();
      holding.hold("deadletter");
      const again = await beginOn(cluster, sessions, RESTART, directory, {
        token: PREDECESSOR_TOKEN,
        gate: holding,
      });
      await until("r2's dead letter sent again", () => {
        again.running();
        return holding.held("deadletter").length === 1;
      });
      expect(answered(again.host, sid, r1.digest)).toEqual(["applied", "already-applied"]);
      // The dead letter is held; the heartbeat comes long before R would end it.
      heartbeat(again.clock);
      await until("the heartbeat's report", () => {
        again.running();
        return progressReports(log).length > 0;
      });
      // Until the intake acknowledges r2, the progress reported stops at r1.
      expect(progressReports(log)).toEqual([
        [{ session: PRED_RESTART.sid, last_seq: BigInt(r1.seq) }],
      ]);
      const held = await readPosition(harness, RESTART);
      expect(holding.release("deadletter")).toBe(1);
      await until("r3 shown and its progress reported", async () => {
        again.running();
        const kept = await predecessorProgressOf(harness, RESTART, PRED_RESTART.sid);
        return shown(again.host, sid).includes(r3.digest) && kept?.progress.progress === r3.seq;
      });
      expect(progressReports(log).at(-1)).toEqual([
        { session: PRED_RESTART.sid, last_seq: BigInt(r3.seq) },
      ]);
      const letters = await deadLettersOf(harness, RESTART);
      expect(letters).toHaveLength(1);
      expect(letters[0]?.recordSeq).toBe(letter?.recordSeq as number);
      expect(shownOf(again.host, RESTART, [r1.digest, r2.digest, r3.digest])).toEqual([
        r1.digest,
        r3.digest,
      ]);
      // Neither the context's own position nor P's moved with the acknowledgement.
      const acknowledged = await readPosition(harness, RESTART);
      expect(acknowledged?.position.mailbox_seq).toBe(held?.position.mailbox_seq as number);
      expect(acknowledged?.position.read_seq).toBe(held?.position.read_seq as number);
      expect(await readPosition(harness, PRED_RESTART)).toBeUndefined();
      log.stop();
    });

    test("the retention gap an inherited copy's frame carries is told before the copy: while the host answers its report wait neither the copy nor the progress goes on, and a restart tells it again with the same fields, and then the copy", async () => {
      const { sid } = GAP_CARRIED;
      const directory = hostDirectory();
      const options = { token: PREDECESSOR_TOKEN, periods: WAIT_PERIODS };
      const first = await beginOn(cluster, sessions, GAP_CARRIED, directory, options);
      await positionWhen(harness, GAP_CARRIED, "the context activated", (p) => p.read_seq > 0);
      await requestsAnswered(first.clock, WAIT_PERIODS);
      const lost = await storeCopy(cluster, harness, PRED_GAP_CARRIED, { label: "lost" });
      const copy = await storeCopy(cluster, harness, PRED_GAP_CARRIED, {
        label: "behind the lost one",
        // A time before retention's reach tells the missing copy lost at once.
        predecessor: { seq: BigInt(lost.seq), unixMs: 0n },
      });
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, lost.seq);
      const subject = sessionMailboxSubject(PRED_GAP_CARRIED.sid, PRED_GAP_CARRIED.ctx);
      const mailboxStreamId = await cluster.mailboxStreamId();
      const report = {
        session: sid,
        mailbox: "session",
        kind: "retention",
        subject,
        mailboxStreamId,
        firstSeq: BigInt(copy.seq),
        recordKey: sessionRecordKey(subject, mailboxStreamId, "retention", copy.seq),
        reload: [],
      } as const;
      first.host.answerReports(["wait", "wait"]);
      await service.chains.set(sid, gone(GAP_CARRIED, PRED_GAP_CARRIED));
      heartbeat(first.clock);
      await until("the gap told", () => {
        first.running();
        return answered(first.host, sid, report.recordKey).length === 1;
      });
      await requestsAnswered(first.clock, WAIT_PERIODS);
      heartbeat(first.clock);
      await requestsAnswered(first.clock, WAIT_PERIODS);
      expect(first.host.reports()).toEqual([report]);
      expect(shown(first.host, sid)).toEqual([]);
      const held = await predecessorProgressOf(harness, GAP_CARRIED, PRED_GAP_CARRIED.sid);
      expect(held?.progress.progress ?? 0).toBeLessThan(copy.seq);
      for (const session of sessions.splice(0)) await session.close();

      const second = await beginOn(cluster, sessions, GAP_CARRIED, directory, options);
      await requestsAnswered(second.clock, WAIT_PERIODS);
      if (second.host.reports().length === 0) heartbeat(second.clock);
      await until("the copy behind the gap", () => {
        second.running();
        return shown(second.host, sid).includes(copy.digest);
      });
      expect(second.host.reports()[0]).toEqual(report);
      const events = second.host.events();
      expect(
        events.findIndex((event) => event.key === report.recordKey && event.outcome === "applied")
      ).toBeLessThan(events.findIndex((event) => event.key === copy.digest));
    });

    test("a predecessor's copy the host answers wait is read again by an inherited read inside the wait: one read goes while the copy waits, the copy it brings again waits behind it and gets a second handle call, answered already-applied, a later tail check inside the wait brings it no third time, and the progress reported passes the copy once", async () => {
      const { sid } = WAITED;
      const log = await requestLog(cluster, harness, WAITED);
      const { clock, host, running } = await beginOn(cluster, sessions, WAITED, hostDirectory(), {
        token: PREDECESSOR_TOKEN,
        periods: WAIT_PERIODS,
      });
      await positionWhen(
        harness,
        WAITED,
        "the context activated",
        (position) => position.read_seq > 0
      );
      await requestsAnswered(clock, WAIT_PERIODS);
      const copy = await storeCopy(cluster, harness, PRED_WAITED, { label: "waited" });
      host.holdCalls([copy.digest]);
      await service.chains.set(sid, gone(WAITED, PRED_WAITED));
      heartbeat(clock);
      await until("the copy's first call held", () => {
        running();
        return host.heldCalls().includes(copy.digest);
      });
      host.holdCalls(false);
      host.answerHeld(copy.digest, "wait");
      await until("the host's retry armed", () =>
        clock.pending().some((timer) => timer.ms === WAIT_PERIODS.hostRetryMs)
      );
      const inherited = () =>
        service.requestsOf("inherited", WAITED).filter((request) => request.answer !== undefined);
      expect(inherited()).toHaveLength(1);

      await requestsAnswered(clock, WAIT_PERIODS);
      heartbeat(clock);
      await until("a second inherited read answered inside the wait", () => {
        running();
        return inherited().length === 2;
      });
      const [, again] = inherited();
      expect(decodeCatchup("CatchupInheritedAnswer", again?.answer as string)).toMatchObject({
        result: { covered: [{ session: PRED_WAITED.sid, last_seq: BigInt(copy.seq) }] },
      });
      expect(answered(host, sid, copy.digest)).toEqual(["wait"]);
      expect(progressReports(log)).toEqual([]);

      const tails = service.requestsOf("tail", WAITED).length;
      await requestsAnswered(clock, WAIT_PERIODS);
      heartbeat(clock);
      await until("the next tail check inside the wait answered", () => {
        running();
        return service
          .requestsOf("tail", WAITED)
          .slice(tails)
          .some((request) => request.answer !== undefined);
      });

      const retry = clock.pending().find((timer) => timer.ms === WAIT_PERIODS.hostRetryMs);
      if (retry === undefined) throw new Error("the host's retry is not armed");
      clock.advance(retry.dueAt - clock.now());
      await until("the copy's calls after the retry answered", () => {
        running();
        return answered(host, sid, copy.digest).length >= 3;
      });
      expect(shownOf(host, WAITED, [copy.digest])).toEqual([copy.digest]);

      await requestsAnswered(clock, WAIT_PERIODS);
      heartbeat(clock);
      await until("the progress past the copy stored", async () => {
        running();
        const kept = await predecessorProgressOf(harness, WAITED, PRED_WAITED.sid);
        return kept?.progress.progress === copy.seq;
      });
      expect(progressReports(log)).toEqual([
        [{ session: PRED_WAITED.sid, last_seq: BigInt(copy.seq) }],
      ]);
      expect(answered(host, sid, copy.digest)).toEqual(["wait", "applied", "already-applied"]);
      log.stop();
    });
  }
);

// The protocol check names a stand-in catch-up for its predecessor mail cases, the paged
// inherited read among them, so this row keeps it. The withheld-and-term check's case (4) runs on
// the catch-up service, whose inherited read in this branch sends no gap item; the two rows of
// R8's library part, outside that check's cases, run a predecessor's retention gap item on the
// stand-in (`gapItems`), so the library's handling of it runs where the service sends none.
describe.skipIf(!takesStandInRows)(
  "predecessor mail through the inherited read, on the catch-up stand-in",
  () => {
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [
        PAGED,
        GAP_TOLD,
        GAP_RESTARTED,
        DEAD_GONE,
        DEAD_HELD,
        ...DEAD_CODE.map(({ user }) => user),
        DEAD_UNLISTED,
        DEAD_CLOSED,
        ...TERMINAL_PREFIX.map(({ user }) => user),
        ...LOST_PREFIX.map(({ user }) => user),
        RETRIED_PREFIX,
        PENDING_PREFIX,
      ],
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
      catchup.release();
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    test("before the context's activation an inherited read whose answer ends its page names the predecessor to go on from, and the next read goes on from it with the progress of the first page: the host gets P's copies and then P0's", async () => {
      const { sid, ctx } = PAGED;
      catchup.leaveUnmarked(sid, ctx);
      catchup.predecessors(sid, [PRED_FIRST.sid, PRED_ZERO.sid]);
      catchup.pageInherited(1);
      const p1 = await storeCopy(cluster, harness, PRED_FIRST, { label: "paged-p-1" });
      const p2 = await storeCopy(cluster, harness, PRED_FIRST, { label: "paged-p-2" });
      const zero = await storeCopy(cluster, harness, PRED_ZERO, { label: "paged-zero-1" });
      const { host, running } = await beginOn(cluster, sessions, PAGED, hostDirectory());
      const digests = [p1.digest, p2.digest, zero.digest];
      await until("both pages shown", () => {
        running();
        return shownOf(host, PAGED, digests).length === 3;
      });
      expect(shownOf(host, PAGED, digests)).toEqual(digests);
      expect(catchup.requestsOf("inherited", PAGED).map((record) => record.inherited)).toEqual([
        { request: expect.any(String), progress: [], from: null },
        {
          request: expect.any(String),
          progress: [{ session: PRED_FIRST.sid, last_seq: BigInt(p2.seq) }],
          from: PRED_ZERO.sid,
        },
      ]);
      // No marker of its registration is stored, so the context still reads its merged view.
      expect(
        catchup
          .requestsOf("catchup", PAGED)
          .every((record) => record.request !== undefined && "read_seq" in record.request)
      ).toBe(true);
    });

    /** The retention gap report of the gap item at `seq` of `predecessor`'s mailbox, as `user`'s
     *  context makes it. */
    async function gapItemReport(
      user: NativeSessionUser,
      predecessor: NativeSessionUser,
      seq: number
    ): Promise<NativeGapReport> {
      const subject = sessionMailboxSubject(predecessor.sid, predecessor.ctx);
      const mailboxStreamId = await cluster.mailboxStreamId();
      return {
        session: user.sid,
        mailbox: "session",
        subject,
        mailboxStreamId,
        kind: "retention",
        firstSeq: BigInt(seq),
        recordKey: sessionRecordKey(subject, mailboxStreamId, "retention", seq),
        reload: [],
      };
    }

    /** The reports of `predecessor`'s mailbox's gaps `host` was called with, in order. */
    function told(host: HostStandIn, predecessor: NativeSessionUser): NativeGapReport[] {
      const mailbox = sessionMailboxSubject(predecessor.sid, predecessor.ctx);
      return host.reports().filter((gap) => gap.mailbox === "session" && gap.subject === mailbox);
    }

    /** The progress of `predecessor` that `log`'s tail checks and inherited reads reported. */
    function reportedOf(log: RequestLog, predecessor: NativeSessionUser): bigint[] {
      return progressReports(log)
        .flat()
        .filter(({ session }) => session === predecessor.sid)
        .map(({ last_seq }) => last_seq);
    }

    test("R8, the library's part: a predecessor's retention gap item in an inherited read is told once within a run as a retention gap of that mailbox at its sequence, answered wait and then applied; the read inside the wait sends it again and gets no second report, and the progress passes it only after applied", async () => {
      const { sid, ctx } = GAP_TOLD;
      const log = await requestLog(cluster, harness, GAP_TOLD);
      const { clock, host, running } = await beginOn(cluster, sessions, GAP_TOLD, hostDirectory(), {
        periods: WAIT_PERIODS,
      });
      await positionWhen(harness, GAP_TOLD, "the context activated", (p) => p.read_seq > 0);
      await requestsAnswered(clock, WAIT_PERIODS);
      catchup.predecessors(sid, [PRED_GAP_TOLD.sid]);
      const copy = await storeCopy(cluster, harness, PRED_GAP_TOLD, { label: "gap-told-copy" });
      const placed = await storeCopy(cluster, harness, PRED_GAP_TOLD, { label: "gap-told-item" });
      catchup.gapItems([placed.seq]);
      const item = await gapItemReport(GAP_TOLD, PRED_GAP_TOLD, placed.seq);
      host.answerReports(["wait"]);
      heartbeat(clock);
      await until("the gap item told", () => {
        running();
        return told(host, PRED_GAP_TOLD).length === 1;
      });
      expect(shownOf(host, GAP_TOLD, [copy.digest, placed.digest])).toEqual([copy.digest]);
      expect(told(host, PRED_GAP_TOLD)).toEqual([item]);
      expect(answered(host, sid, item.recordKey)).toEqual(["wait"]);
      await until("the host's retry armed", () =>
        clock.pending().some((timer) => timer.ms === WAIT_PERIODS.hostRetryMs)
      );

      await requestsAnswered(clock, WAIT_PERIODS);
      heartbeat(clock);
      await until("the item sent again inside the wait", () => {
        running();
        return catchup.requestsOf("inherited", GAP_TOLD).length === 2;
      });
      expect(catchup.predecessorProgress(sid, ctx, PRED_GAP_TOLD.sid)?.progress).toBe(copy.seq);
      expect(told(host, PRED_GAP_TOLD)).toHaveLength(1);

      const retry = clock.pending().find((timer) => timer.ms === WAIT_PERIODS.hostRetryMs);
      if (retry === undefined) throw new Error("the host's retry is not armed");
      clock.advance(retry.dueAt - clock.now());
      await until("the retry answered", () => {
        running();
        return answered(host, sid, item.recordKey).length === 2;
      });
      await requestsAnswered(clock, WAIT_PERIODS);
      heartbeat(clock);
      await until("the progress past the item stored", () => {
        running();
        return catchup.predecessorProgress(sid, ctx, PRED_GAP_TOLD.sid)?.progress === placed.seq;
      });
      expect(answered(host, sid, item.recordKey)).toEqual(["wait", "applied"]);
      expect(told(host, PRED_GAP_TOLD)).toEqual([item, item]);
      expect(reportedOf(log, PRED_GAP_TOLD)).toEqual([BigInt(copy.seq), BigInt(placed.seq)]);
      log.stop();
    });

    test("R8, the library's part: a run stopped from inside the host's applied to a predecessor's retention gap item, before any request names it, leaves catch-up's progress below it; the session's new run tells it again with the same fields, answered already-applied with nothing shown again, and the progress then passes it", async () => {
      const { sid, ctx } = GAP_RESTARTED;
      const directory = hostDirectory();
      const mailbox = sessionMailboxSubject(PRED_GAP_RESTARTED.sid, PRED_GAP_RESTARTED.ctx);
      const log = await requestLog(cluster, harness, GAP_RESTARTED);
      let armed = false;
      const first = await beginOn(cluster, sessions, GAP_RESTARTED, directory, {
        periods: WAIT_PERIODS,
        closeOn: (gap, outcome) =>
          armed && gap.mailbox === "session" && gap.subject === mailbox && outcome === "applied",
      });
      await positionWhen(harness, GAP_RESTARTED, "the context activated", (p) => p.read_seq > 0);
      await requestsAnswered(first.clock, WAIT_PERIODS);
      catchup.predecessors(sid, [PRED_GAP_RESTARTED.sid]);
      const copy = await storeCopy(cluster, harness, PRED_GAP_RESTARTED, {
        label: "gap-restarted-copy",
      });
      heartbeat(first.clock);
      await until("the copy shown", () => {
        first.running();
        return shown(first.host, sid).includes(copy.digest);
      });
      await requestsAnswered(first.clock, WAIT_PERIODS);
      heartbeat(first.clock);
      await until(
        "the progress at the copy stored",
        () => catchup.predecessorProgress(sid, ctx, PRED_GAP_RESTARTED.sid)?.progress === copy.seq
      );
      const placed = await storeCopy(cluster, harness, PRED_GAP_RESTARTED, {
        label: "gap-restarted-item",
      });
      catchup.gapItems([placed.seq]);
      const item = await gapItemReport(GAP_RESTARTED, PRED_GAP_RESTARTED, placed.seq);
      armed = true;
      await requestsAnswered(first.clock, WAIT_PERIODS);
      heartbeat(first.clock);
      const end = await settled(
        "the first run closed from inside the host's applied",
        first.session.ended
      );
      expect(end.reason).toBe("closed");
      sessions.splice(sessions.indexOf(first.session), 1);
      expect(told(first.host, PRED_GAP_RESTARTED)).toEqual([item]);
      expect(answered(first.host, sid, item.recordKey)).toEqual(["applied"]);
      expect(catchup.predecessorProgress(sid, ctx, PRED_GAP_RESTARTED.sid)?.progress).toBe(
        copy.seq
      );
      expect(reportedOf(log, PRED_GAP_RESTARTED)).toEqual([BigInt(copy.seq)]);

      const second = await beginOn(cluster, sessions, GAP_RESTARTED, directory, {
        periods: WAIT_PERIODS,
      });
      await until("the new run's report answered", () => {
        second.running();
        return answered(second.host, sid, item.recordKey).length === 2;
      });
      expect(told(second.host, PRED_GAP_RESTARTED)).toEqual([item]);
      expect(answered(second.host, sid, item.recordKey)).toEqual(["applied", "already-applied"]);
      expect(
        second.host
          .events()
          .filter((event) => event.key === item.recordKey && event.step === "effect")
      ).toHaveLength(1);
      expect(shown(second.host, sid)).toEqual([copy.digest]);
      await requestsAnswered(second.clock, WAIT_PERIODS);
      heartbeat(second.clock);
      await until("the progress past the item stored", () => {
        second.running();
        return (
          catchup.predecessorProgress(sid, ctx, PRED_GAP_RESTARTED.sid)?.progress === placed.seq
        );
      });
      log.stop();
    });

    /** Once `user`'s context activated, names `predecessor` its predecessor and stores, in the
     *  predecessor's mailbox, a copy the library refuses for good, at a time whose ninth
     *  fractional digit is not zero, and a further copy. */
    async function predecessorCopies(
      begun: Begun,
      user: NativeSessionUser,
      predecessor: NativeSessionUser
    ) {
      await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
      await requestsAnswered(begun.clock, periods);
      catchup.predecessors(user.sid, [predecessor.sid]);
      const { copy: refused, storedAt } = await storeCopyToTheNanosecond(
        cluster,
        harness,
        predecessor,
        { label: `${predecessor.sid} refused`, envelope: NO_JSON }
      );
      const further = await storeCopy(cluster, harness, predecessor, {
        label: `${predecessor.sid} further`,
      });
      return { refused, storedAt, further };
    }

    test("(d5) a dead letter of a predecessor's copy, gone from P's mailbox when the request arrives and answered copy_not_found, is asked once and ends: counted by its code, one ERROR line, no refused write, and the host gets P's further copy, which the next report of P's progress names", async () => {
      const { sid, ctx } = DEAD_GONE;
      const log = await requestLog(cluster, harness, DEAD_GONE);
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const watch = await watchPosition(harness, DEAD_GONE);
      try {
        const begun = await beginOn(cluster, sessions, DEAD_GONE, hostDirectory());
        const { clock, host, session, running } = begun;
        const { refused, storedAt, further } = await predecessorCopies(
          begun,
          DEAD_GONE,
          PRED_DEAD_GONE
        );
        const before = await readPosition(harness, DEAD_GONE);
        catchup.defer("deadletter");
        heartbeat(clock);
        await until("the dead letter asked", () => {
          running();
          return catchup.requestsOf("deadletter", DEAD_GONE).length > 0;
        });
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, refused.seq);
        expect(catchup.release("deadletter")).toBe(1);
        await until("the further copy shown", () => {
          running();
          return shown(host, sid).includes(further.digest);
        });
        await requestsAnswered(clock, periods);
        heartbeat(clock);
        await until("the progress past the further copy stored", () => {
          running();
          return (
            catchup.predecessorProgress(sid, ctx, PRED_DEAD_GONE.sid)?.progress === further.seq
          );
        });
        expect(reportedOf(log, PRED_DEAD_GONE)).toEqual([BigInt(further.seq)]);
        expect(shown(host, sid)).toEqual([further.digest]);
        expect(catchup.requestsOf("deadletter", DEAD_GONE).map((record) => record.request)).toEqual(
          [
            {
              request_id: expect.any(String),
              mailbox_seq: refused.seq,
              mailbox_stream_id: await cluster.mailboxStreamId(),
              stored_at: storedAt,
              reason: "envelope_refused",
              detail: expect.any(String),
            },
          ]
        );
        expect(catchup.deadLettersOf(DEAD_GONE)).toEqual([]);
        expect(
          Object.entries(session.counters().deadLetterRefusals).filter(([, count]) => count > 0)
        ).toEqual([["copy_not_found", 1]]);
        const lines = errors.mock.calls
          .map((call) => String(call[0]))
          .filter(
            (line) => line.startsWith("ERROR ") && line.includes(` mailbox_seq ${refused.seq} `)
          );
        expect(lines).toHaveLength(1);
        expect(lines[0]).toContain("copy_not_found");
        expect(lines[0]).toContain("envelope_refused");
        expect(lines[0]).toContain(refused.digest);
        expect(
          watch.writes.filter((write) => write.outcome === "handled" || write.outcome === "refused")
        ).toEqual([]);
        const after = await readPosition(harness, DEAD_GONE);
        expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
        expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
        expect(await readPosition(harness, PRED_DEAD_GONE)).toBeUndefined();
        expect(host.record().sessions[sid]?.copies[refused.digest]).toBeUndefined();
      } finally {
        watch.stop();
        errors.mockRestore();
        log.stop();
      }
    });

    for (const { code, user, predecessor } of DEAD_CODE) {
      test(`(e, ${code}) a dead letter of a predecessor's copy answered ${code}, which ends nothing and names no retry, holds the copy: no progress passes it and P's further copy waits, through the next heartbeat's tail check and until the session stops; a restart meets the copy again, and once an answer stores the dead letter the progress passes both`, async () => {
        const { sid, ctx } = user;
        const errors = spyOn(console, "error").mockImplementation(() => {});
        const asked = () => catchup.requestsOf("deadletter", user).length;
        const progress = () => catchup.predecessorProgress(sid, ctx, predecessor.sid)?.progress;
        try {
          const directory = hostDirectory();
          const first = await beginOn(cluster, sessions, user, directory);
          const { refused, further } = await predecessorCopies(first, user, predecessor);
          catchup.refuse("deadletter", { code }, 2);
          heartbeat(first.clock);
          await until("the first answer", () => {
            first.running();
            return asked() === 1;
          });
          await until("the pause armed", () =>
            first.clock.pending().some((timer) => timer.ms === periods.unavailableRetryMs)
          );
          const tails = catchup.requestsOf("tail", user).length;
          // The next heartbeat is past the pause, so the second request goes before it.
          heartbeat(first.clock);
          await until("the second answer and the heartbeat's tail check", () => {
            first.running();
            return (
              first.session.counters().deadLetterHolds[code] === 2 &&
              catchup.requestsOf("tail", user).length > tails
            );
          });
          expect(progress() ?? 0).toBeLessThan(refused.seq);
          expect(shown(first.host, sid)).toEqual([]);
          const lines = errors.mock.calls
            .map((call) => String(call[0]))
            .filter((line) => line.includes(` mailbox_seq ${refused.seq} `));
          expect(lines).toHaveLength(1);
          for (const session of sessions.splice(0)) await session.close();

          const second = await beginOn(cluster, sessions, user, directory);
          await until("the further copy", () => {
            second.running();
            return shown(second.host, sid).includes(further.digest);
          });
          expect(asked()).toBe(3);
          expect(catchup.deadLettersOf(user)).toHaveLength(1);
          await requestsAnswered(second.clock, periods);
          heartbeat(second.clock);
          await until("the progress past both", () => {
            second.running();
            return progress() === further.seq;
          });
        } finally {
          errors.mockRestore();
        }
      });
    }

    test("(e, unlisted) a dead letter of a predecessor's copy answered a code outside the contracts' list is not answered: the answer is dropped and counted as malformed, no progress passes the copy, and the same request goes again after the answer wait and stores the dead letter", async () => {
      const user = DEAD_UNLISTED;
      const progress = () =>
        catchup.predecessorProgress(user.sid, user.ctx, PRED_DEAD_UNLISTED.sid)?.progress;
      const begun = await beginOn(cluster, sessions, user, hostDirectory());
      const { refused, further } = await predecessorCopies(begun, user, PRED_DEAD_UNLISTED);
      catchup.defer("deadletter");
      heartbeat(begun.clock);
      const asked = await until("the dead letter", () => {
        begun.running();
        return catchup.requestsOf("deadletter", user)[0];
      });
      answerUnlisted(harness, asked);
      const { session, host, clock } = begun;
      await until("the dropped answer", () => session.counters().inbox.undecodable_answer === 1);
      expect(progress() ?? 0).toBeLessThan(refused.seq);
      expect(shown(host, user.sid)).toEqual([]);
      clock.advance(periods.catchupAnswerWaitMs);
      await until("the further copy", () => {
        begun.running();
        return shown(host, user.sid).includes(further.digest);
      });
      const requests = catchup.requestsOf("deadletter", user).map((record) => record.request);
      expect(requests).toEqual([asked.request, asked.request]);
      expect(catchup.deadLettersOf(user)).toHaveLength(1);
    });

    test("(e, closed project) after a dead-letter code hold on a predecessor's copy, a restart whose later inherited read leaves that copy out keeps its exclusion: no dead letter goes out after the start, the further copy reaches the host once, the progress passes both, and nothing says the refused copy was handled", async () => {
      const user = DEAD_CLOSED;
      const predecessor = PRED_DEAD_CLOSED;
      const { sid, ctx } = user;
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const progress = () => catchup.predecessorProgress(sid, ctx, predecessor.sid)?.progress;
      const directory = hostDirectory();
      try {
        const first = await beginOn(cluster, sessions, user, directory);
        const { refused, further } = await predecessorCopies(first, user, predecessor);
        catchup.refuse("deadletter", { code: "other_project" });
        heartbeat(first.clock);
        await until("the held dead letter counted", () => {
          first.running();
          return first.session.counters().deadLetterHolds.other_project === 1;
        });
        expect(progress() ?? 0).toBeLessThan(refused.seq);
        expect(shown(first.host, sid)).toEqual([]);
        expect(
          errors.mock.calls
            .map((call) => String(call[0]))
            .filter((line) => line.includes(` mailbox_seq ${refused.seq} `))
        ).toHaveLength(1);
        for (const session of sessions.splice(0)) await session.close();

        // Deleting X makes the stand-in's next inherited read leave it out, so what the library
        // sees is a read whose frames do not have X.
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, refused.seq);

        const deadLettersBefore = catchup.requestsOf("deadletter", user).length;
        const watch = await watchPosition(harness, user);
        try {
          const second = await beginOn(cluster, sessions, user, directory);
          await until("the further copy shown", () => {
            second.running();
            return shown(second.host, sid).includes(further.digest);
          });
          await requestsAnswered(second.clock, periods);
          heartbeat(second.clock);
          await until("the progress past both", () => {
            second.running();
            return progress() === further.seq;
          });
          await requestsAnswered(second.clock, periods);
          const tailsBefore = catchup.requestsOf("tail", user).length;
          heartbeat(second.clock);
          await until("one more heartbeat answered after restart", () => {
            second.running();
            return catchup.requestsOf("tail", user).length > tailsBefore;
          });
          expect(catchup.requestsOf("deadletter", user).slice(deadLettersBefore)).toEqual([]);
          expect(catchup.deadLettersOf(user)).toEqual([]);
          expect(shown(second.host, sid)).toEqual([further.digest]);
          expect(second.host.record().sessions[sid]?.copies[refused.digest]).toBeUndefined();
          expect(
            watch.writes.filter(
              (write) => write.outcome === "handled" || write.outcome === "refused"
            )
          ).toEqual([]);
          expect(
            watch.writes.filter(
              (write) =>
                write.mailbox_seq === refused.seq ||
                write.read_seq === refused.seq ||
                write.mailbox_seq === further.seq ||
                write.read_seq === further.seq
            )
          ).toEqual([]);
          expect(await readPosition(harness, predecessor)).toBeUndefined();
        } finally {
          watch.stop();
        }
      } finally {
        errors.mockRestore();
      }
    });

    for (const { code, user, predecessor } of TERMINAL_PREFIX) {
      test(`(d8) terminal inherited prefix ${code}: buffer=1 excludes A, reports only A before reading B, and delivers B before expiry without a handled record for A`, async () => {
        const log = await requestLog(cluster, harness, user);
        const errors = spyOn(console, "error").mockImplementation(() => {});
        const gate = connectionGate();
        const begun = await beginOn(cluster, sessions, user, hostDirectory(), {
          gate,
          bufferFrames: 1,
        });
        const { clock, host, session, controls, running } = begun;
        const seen = await observe(cluster, open, user);
        const { refused, storedAt, further } = await predecessorCopies(begun, user, predecessor);
        const before = await readPosition(harness, user);
        const watch = await watchPosition(harness, user);
        const identity = await cluster.mailboxStreamId();
        let reads = 0;
        gate.hold("inherited", { which: () => ++reads > 1 });
        catchup.refuseDeadLettersOf(identity, { code });
        catchup.hold("inherited");
        try {
          heartbeat(clock);
          await until("A and B arrived before the inherited answer", () => {
            running();
            return observedEach(seen, [refused.seq, further.seq], "catchup");
          });
          await fence(harness, user.sid, controls);
          expect(catchup.requestsOf("deadletter", user)).toEqual([]);
          const releasedAt = clock.now();
          expect(catchup.release("inherited")).toBe(1);
          await until("the next inherited read held after terminal A", () => {
            running();
            return gate.held("inherited").length === 1;
          });
          const next = gate.held("inherited")[0];
          expect(decodeCatchup("CatchupInheritedRequest", next?.data as string).progress).toEqual([
            { session: predecessor.sid, last_seq: BigInt(refused.seq) },
          ]);
          expect(shown(host, user.sid)).toEqual([]);
          expect(host.record().sessions[user.sid]?.copies[refused.digest]).toBeUndefined();
          expect(gate.release("inherited")).toBe(1);
          await until("B reached the host after terminal A", () => {
            running();
            return shown(host, user.sid).includes(further.digest);
          });
          expect(clock.now()).toBe(releasedAt);
          await requestsAnswered(clock, periods);
          heartbeat(clock);
          await until("the progress through B stored", () => {
            running();
            return (
              catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ===
              further.seq
            );
          });
          expect(reportedOf(log, predecessor)).toEqual([BigInt(refused.seq), BigInt(further.seq)]);
          expect(shown(host, user.sid)).toEqual([further.digest]);
          expect(Object.keys(host.record().sessions[user.sid]?.copies ?? {})).toEqual([
            further.digest,
          ]);
          expect(catchup.requestsOf("deadletter", user).map(({ request }) => request)).toEqual([
            {
              request_id: expect.any(String),
              mailbox_seq: refused.seq,
              mailbox_stream_id: identity,
              stored_at: storedAt,
              reason: "envelope_refused",
              detail: expect.any(String),
            },
          ]);
          expect(catchup.deadLettersOf(user)).toEqual([]);
          expect(session.counters().deadLetterRefusals).toEqual({
            copy_not_found: code === "copy_not_found" ? 1 : 0,
            bad_request: code === "bad_request" ? 1 : 0,
          });
          const lines = errors.mock.calls
            .map((call) => String(call[0]))
            .filter(
              (line) => line.startsWith("ERROR ") && line.includes(` mailbox_seq ${refused.seq} `)
            );
          expect(lines).toHaveLength(1);
          expect(lines[0]).toContain(code);
          expect(lines[0]).toContain("envelope_refused");
          expect(lines[0]).toContain(refused.digest);
          expect(
            watch.writes.filter(
              (write) => write.outcome === "handled" || write.outcome === "refused"
            )
          ).toEqual([]);
          const after = await readPosition(harness, user);
          expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
          expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
          expect(await readPosition(harness, predecessor)).toBeUndefined();
        } finally {
          catchup.refuseDeadLettersOf(identity);
          gate.release();
          watch.stop();
          errors.mockRestore();
          log.stop();
        }
      });
    }

    for (const { code, user, predecessor } of LOST_PREFIX) {
      test(`(d8) lost predecessor-progress report ${code}: buffer=1 recovers the lost prefix through terminal A and delivers B before expiry`, async () => {
        const retryPeriods = nativePeriods({
          heartbeatMs: periods.heartbeatMs,
          presenceMs: DAY_MS,
          catchupAnswerWaitMs: 10_000,
        });
        const log = await requestLog(cluster, harness, user);
        const errors = spyOn(console, "error").mockImplementation(() => {});
        const gate = connectionGate();
        const begun = await beginOn(cluster, sessions, user, hostDirectory(), {
          gate,
          bufferFrames: 1,
          periods: retryPeriods,
        });
        const { clock, host, session, controls, running } = begun;
        const { refused, storedAt, further } = await predecessorCopies(begun, user, predecessor);
        await requestsAnswered(clock, retryPeriods);
        const before = await readPosition(harness, user);
        const predecessorBefore = await readPosition(harness, predecessor);
        const watch = await watchPosition(harness, user);
        const identity = await cluster.mailboxStreamId();
        let lost: { readonly verb: string; readonly data: string } | undefined;
        for (const verb of ["tail", "inherited"] as const) {
          gate.drop(verb, {
            which: (body) => {
              const progress =
                verb === "tail"
                  ? decodeCatchup("CatchupTailRequest", body).progress
                  : decodeCatchup("CatchupInheritedRequest", body).progress;
              if (
                lost !== undefined ||
                !progress?.some(({ session }) => session === predecessor.sid)
              ) {
                return false;
              }
              expect(progress).toEqual([
                { session: predecessor.sid, last_seq: BigInt(refused.seq) },
              ]);
              lost = { verb, data: new TextDecoder().decode(body) };
              return true;
            },
          });
          gate.hold(verb, { which: () => lost !== undefined });
        }
        catchup.refuseDeadLettersOf(identity, { code });
        try {
          heartbeat(clock);
          await until("the first report through terminal A was lost before the service", () => {
            running();
            return lost;
          });
          await fence(harness, user.sid, controls);
          expect(log.requests).not.toContainEqual(lost);
          expect(reportedOf(log, predecessor)).toEqual([]);
          expect(catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)).toEqual({
            identity,
            progress: 0,
            sentThrough: further.seq,
          });
          expect(session.counters().deadLetterRefusals[code]).toBeGreaterThan(0);
          expect(shown(host, user.sid)).toEqual([]);
          expect(host.record().sessions[user.sid]?.copies[refused.digest]).toBeUndefined();

          gate.release();
          heartbeat(clock);
          const recoveredAt = clock.now();
          await until("B reaches the host before expiry after a lost progress report", () => {
            running();
            return shown(host, user.sid).includes(further.digest);
          });
          expect(clock.now()).toBe(recoveredAt);
          expect(reportedOf(log, predecessor)).toContain(BigInt(refused.seq));
          await requestsAnswered(clock, retryPeriods);
          heartbeat(clock);
          await until("the recovered prefix through B stored", () => {
            running();
            return (
              catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ===
              further.seq
            );
          });
          expect(shown(host, user.sid)).toEqual([further.digest]);
          expect(Object.keys(host.record().sessions[user.sid]?.copies ?? {})).toEqual([
            further.digest,
          ]);
          const requests = catchup.requestsOf("deadletter", user);
          expect(requests.length).toBeGreaterThan(0);
          for (const { request } of requests) {
            expect(request).toEqual({
              request_id: expect.any(String),
              mailbox_seq: refused.seq,
              mailbox_stream_id: identity,
              stored_at: storedAt,
              reason: "envelope_refused",
              detail: expect.any(String),
            });
          }
          expect(catchup.deadLettersOf(user)).toEqual([]);
          const refusals = session.counters().deadLetterRefusals;
          expect(refusals[code]).toBe(requests.length);
          expect(refusals[code === "bad_request" ? "copy_not_found" : "bad_request"]).toBe(0);
          const lines = errors.mock.calls
            .map((call) => String(call[0]))
            .filter(
              (line) => line.startsWith("ERROR ") && line.includes(` mailbox_seq ${refused.seq} `)
            );
          expect(lines).toHaveLength(refusals[code]);
          for (const line of lines) {
            expect(line).toContain(code);
            expect(line).toContain("envelope_refused");
            expect(line).toContain(refused.digest);
          }
          expect(
            watch.writes.filter(
              (write) => write.outcome === "handled" || write.outcome === "refused"
            )
          ).toEqual([]);
          const after = await readPosition(harness, user);
          expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
          expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
          expect(await readPosition(harness, predecessor)).toEqual(predecessorBefore);
        } finally {
          catchup.refuseDeadLettersOf(identity);
          gate.release();
          watch.stop();
          errors.mockRestore();
          log.stop();
        }
      });
    }

    test("(d8) inherited prefix retry barriers: buffer=1 keeps A before unavailable and lost answers, then bad_request excludes A and delivers B", async () => {
      const user = RETRIED_PREFIX;
      const predecessor = PRED_RETRIED_PREFIX;
      const retryPeriods = nativePeriods({
        heartbeatMs: periods.heartbeatMs,
        presenceMs: DAY_MS,
        catchupAnswerWaitMs: 150_000,
      });
      const log = await requestLog(cluster, harness, user);
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const begun = await beginOn(cluster, sessions, user, hostDirectory(), {
        bufferFrames: 1,
        periods: retryPeriods,
      });
      const { clock, host, session, controls, running } = begun;
      const seen = await observe(cluster, open, user);
      const { refused, storedAt, further } = await predecessorCopies(begun, user, predecessor);
      await requestsAnswered(clock, retryPeriods);
      const before = await readPosition(harness, user);
      const watch = await watchPosition(harness, user);
      const identity = await cluster.mailboxStreamId();
      const retryAfterMs = periods.heartbeatMs + 30_000;
      catchup.refuse("deadletter", { code: "unavailable", retry_after_ms: retryAfterMs });
      catchup.refuseDeadLettersOf(identity, { code: "bad_request" });
      catchup.hold("inherited");
      try {
        heartbeat(clock);
        await until("A and B arrived before the retry run's inherited answer", () => {
          running();
          return observedEach(seen, [refused.seq, further.seq], "catchup");
        });
        await fence(harness, user.sid, controls);
        expect(catchup.release("inherited")).toBe(1);
        await until("the unavailable dead letter's retry armed", () => {
          running();
          return (
            catchup.requestsOf("deadletter", user).length === 1 &&
            clock.pending().some((timer) => timer.ms === retryAfterMs)
          );
        });
        let tails = log.requests.filter(({ verb }) => verb === "tail").length;
        heartbeat(clock);
        await until(
          "the tail check during unavailable was sent",
          () => log.requests.filter(({ verb }) => verb === "tail").length > tails
        );
        await fence(harness, user.sid, controls);
        expect(reportedOf(log, predecessor)).toEqual([]);
        expect(
          catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ?? 0
        ).toBe(0);
        expect(shown(host, user.sid)).toEqual([]);
        expect(catchup.requestsOf("deadletter", user)).toHaveLength(1);
        expect(session.counters().deadLetterRefusals).toEqual({
          copy_not_found: 0,
          bad_request: 0,
        });
        await requestsAnswered(clock, retryPeriods);
        catchup.dropAnswer("deadletter");
        const retry = clock.pending().find((timer) => timer.ms === retryAfterMs);
        if (retry === undefined) throw new Error("the unavailable retry is not armed");
        clock.advance(retry.dueAt - clock.now());
        await until("the second dead letter arrived and has no answer", () => {
          running();
          return catchup.requestsOf("deadletter", user).length === 2;
        });
        const unanswered = clock
          .pending()
          .find((timer) => timer.ms === retryPeriods.catchupAnswerWaitMs);
        if (unanswered === undefined) throw new Error("the lost answer's wait is not armed");
        tails = log.requests.filter(({ verb }) => verb === "tail").length;
        heartbeat(clock);
        await until(
          "the tail check during the lost answer was answered",
          () =>
            log.requests.filter(({ verb }) => verb === "tail").length > tails &&
            clock.pending().filter((timer) => timer.ms === retryPeriods.catchupAnswerWaitMs)
              .length === 1
        );
        await fence(harness, user.sid, controls);
        expect(reportedOf(log, predecessor)).toEqual([]);
        expect(
          catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ?? 0
        ).toBe(0);
        expect(shown(host, user.sid)).toEqual([]);
        expect(catchup.requestsOf("deadletter", user)).toHaveLength(2);
        expect(catchup.deadLettersOf(user)).toEqual([]);
        expect(session.counters().deadLetterRefusals).toEqual({
          copy_not_found: 0,
          bad_request: 0,
        });
        clock.advance(unanswered.dueAt - clock.now());
        await until("bad_request ended A and B reached the host", () => {
          running();
          return shown(host, user.sid).includes(further.digest);
        });
        await requestsAnswered(clock, retryPeriods);
        heartbeat(clock);
        await until("the retry run's progress through B stored", () => {
          running();
          return (
            catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ===
            further.seq
          );
        });
        const requests = catchup.requestsOf("deadletter", user);
        const expected = {
          request_id: expect.any(String),
          mailbox_seq: refused.seq,
          mailbox_stream_id: identity,
          stored_at: storedAt,
          reason: "envelope_refused",
          detail: expect.any(String),
        };
        expect(requests.map(({ request }) => request)).toEqual([expected, expected, expected]);
        expect(new Set(requests.map(({ request }) => JSON.stringify(request))).size).toBe(1);
        expect(reportedOf(log, predecessor)).toEqual([BigInt(refused.seq), BigInt(further.seq)]);
        expect(shown(host, user.sid)).toEqual([further.digest]);
        expect(Object.keys(host.record().sessions[user.sid]?.copies ?? {})).toEqual([
          further.digest,
        ]);
        expect(catchup.deadLettersOf(user)).toEqual([]);
        expect(session.counters().deadLetterRefusals).toEqual({
          copy_not_found: 0,
          bad_request: 1,
        });
        const lines = errors.mock.calls
          .map((call) => String(call[0]))
          .filter(
            (line) => line.startsWith("ERROR ") && line.includes(` mailbox_seq ${refused.seq} `)
          );
        expect(lines).toHaveLength(1);
        expect(lines[0]).toContain("bad_request");
        expect(lines[0]).toContain("envelope_refused");
        expect(lines[0]).toContain(refused.digest);
        expect(
          watch.writes.filter((write) => write.outcome === "handled" || write.outcome === "refused")
        ).toEqual([]);
        const after = await readPosition(harness, user);
        expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
        expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
        expect(await readPosition(harness, predecessor)).toBeUndefined();
      } finally {
        catchup.refuseDeadLettersOf(identity);
        watch.stop();
        errors.mockRestore();
        log.stop();
      }
    });

    test("(d8) inherited prefix pending host work: a terminal answer passes neither an earlier pending copy nor the unprocessed answer tail", async () => {
      const user = PENDING_PREFIX;
      const predecessor = PRED_PENDING_PREFIX;
      const log = await requestLog(cluster, harness, user);
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const begun = await beginOn(cluster, sessions, user, hostDirectory(), { bufferFrames: 3 });
      const { clock, host, session, controls, running } = begun;
      await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
      await requestsAnswered(clock, periods);
      catchup.predecessors(user.sid, [predecessor.sid]);
      const earlier = await storeCopy(cluster, harness, predecessor, {
        label: "pending prefix earlier",
      });
      const { copy: refused, storedAt } = await storeCopyToTheNanosecond(
        cluster,
        harness,
        predecessor,
        { label: "pending prefix refused", envelope: NO_JSON }
      );
      const further = await storeCopy(cluster, harness, predecessor, {
        label: "pending prefix further",
      });
      const before = await readPosition(harness, user);
      const watch = await watchPosition(harness, user);
      host.holdCalls([earlier.digest, further.digest]);
      const identity = await cluster.mailboxStreamId();
      catchup.refuseDeadLettersOf(identity, { code: "bad_request" });
      catchup.defer("deadletter");
      try {
        heartbeat(clock);
        await until("the earlier copy is pending with the host", () => {
          running();
          return host.heldCalls().includes(earlier.digest);
        });
        await fence(harness, user.sid, controls);
        const ahead = catchup.requestsOf("deadletter", user).length > 0;
        if (ahead) {
          expect(catchup.release("deadletter")).toBe(1);
          await until("A's terminal answer processed while A0 is pending", () => {
            running();
            return session.counters().deadLetterRefusals.bad_request === 1;
          });
        }
        const tails = log.requests.filter(({ verb }) => verb === "tail").length;
        heartbeat(clock);
        await until(
          "the tail check while A0 is pending was sent",
          () => log.requests.filter(({ verb }) => verb === "tail").length > tails
        );
        await fence(harness, user.sid, controls);
        expect(reportedOf(log, predecessor)).toEqual([]);
        expect(
          catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ?? 0
        ).toBe(0);
        expect(host.heldCalls()).toContain(earlier.digest);
        expect(shown(host, user.sid)).toEqual([]);
        host.answerHeld(earlier.digest);
        if (!ahead) {
          await until("A's dead letter arrived after A0 completed", () => {
            running();
            return catchup.requestsOf("deadletter", user).length === 1;
          });
          expect(catchup.release("deadletter")).toBe(1);
        }
        await until("B is pending after A's terminal answer", () => {
          running();
          return host.heldCalls().includes(further.digest);
        });
        expect(session.counters().deadLetterRefusals.bad_request).toBe(1);
        await requestsAnswered(clock, periods);
        heartbeat(clock);
        await until("the prefix through terminal A stored without B", () => {
          running();
          return (
            catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ===
            refused.seq
          );
        });
        expect(reportedOf(log, predecessor)).toEqual([BigInt(refused.seq)]);
        expect(shown(host, user.sid)).toEqual([earlier.digest]);
        expect(Object.keys(host.record().sessions[user.sid]?.copies ?? {})).toEqual([
          earlier.digest,
        ]);
        host.holdCalls(false);
        host.answerHeld(further.digest);
        await until("B completed after its host answer", () => {
          running();
          return shown(host, user.sid).includes(further.digest);
        });
        await requestsAnswered(clock, periods);
        heartbeat(clock);
        await until("the completed prefix through B stored", () => {
          running();
          return (
            catchup.predecessorProgress(user.sid, user.ctx, predecessor.sid)?.progress ===
            further.seq
          );
        });
        expect(reportedOf(log, predecessor)).toEqual([BigInt(refused.seq), BigInt(further.seq)]);
        expect(catchup.deadLettersOf(user)).toEqual([]);
        expect(catchup.requestsOf("deadletter", user).map(({ request }) => request)).toEqual([
          {
            request_id: expect.any(String),
            mailbox_seq: refused.seq,
            mailbox_stream_id: identity,
            stored_at: storedAt,
            reason: "envelope_refused",
            detail: expect.any(String),
          },
        ]);
        expect(shown(host, user.sid)).toEqual([earlier.digest, further.digest]);
        expect(Object.keys(host.record().sessions[user.sid]?.copies ?? {})).toEqual([
          earlier.digest,
          further.digest,
        ]);
        expect(host.record().sessions[user.sid]?.copies[refused.digest]).toBeUndefined();
        const lines = errors.mock.calls
          .map((call) => String(call[0]))
          .filter(
            (line) => line.startsWith("ERROR ") && line.includes(` mailbox_seq ${refused.seq} `)
          );
        expect(lines).toHaveLength(1);
        expect(lines[0]).toContain("bad_request");
        expect(lines[0]).toContain("envelope_refused");
        expect(lines[0]).toContain(refused.digest);
        expect(
          watch.writes.filter((write) => write.outcome === "handled" || write.outcome === "refused")
        ).toEqual([]);
        const after = await readPosition(harness, user);
        expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
        expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
        expect(await readPosition(harness, predecessor)).toBeUndefined();
      } finally {
        catchup.refuseDeadLettersOf(identity);
        host.holdCalls(false);
        for (const digest of host.heldCalls()) host.answerHeld(digest);
        watch.stop();
        errors.mockRestore();
        log.stop();
      }
    });

    test("(d6) an inherited read whose every frame arrived and whose answer is held, short of R on the controlled clock, hands the host nothing and sends no dead letter; after its answer the refused copy is dead-lettered and the further copy reaches the host", async () => {
      const { sid } = DEAD_HELD;
      const begun = await beginOn(cluster, sessions, DEAD_HELD, hostDirectory());
      const { clock, host, controls, running } = begun;
      const seen = await observe(cluster, open, DEAD_HELD);
      const { refused, storedAt, further } = await predecessorCopies(
        begun,
        DEAD_HELD,
        PRED_DEAD_HELD
      );
      catchup.hold("inherited");
      heartbeat(clock);
      await until("every frame of the inherited read arrived", () => {
        running();
        return observedEach(seen, [refused.seq, further.seq], "catchup");
      });
      await fence(harness, sid, controls);
      expect(catchup.requestsOf("inherited", DEAD_HELD)).toHaveLength(1);
      // The clock has not moved since the read went, so its answer's wait of R still runs.
      expect(clock.pending().some((timer) => timer.ms === periods.catchupAnswerWaitMs)).toBe(true);
      expect(catchup.requestsOf("deadletter", DEAD_HELD)).toEqual([]);
      expect(shownOf(host, DEAD_HELD, [refused.digest, further.digest])).toEqual([]);
      expect(
        host
          .events()
          .filter((event) => event.session === sid && ["copy", "gap"].includes(event.item))
      ).toEqual([]);
      expect(catchup.release("inherited")).toBe(1);
      await until("the further copy shown and the dead letter stored", () => {
        running();
        return (
          shown(host, sid).includes(further.digest) && catchup.deadLettersOf(DEAD_HELD).length === 1
        );
      });
      expect(catchup.requestsOf("deadletter", DEAD_HELD).map((record) => record.request)).toEqual([
        expect.objectContaining({
          mailbox_seq: refused.seq,
          mailbox_stream_id: await cluster.mailboxStreamId(),
          stored_at: storedAt,
        }),
      ]);
      expect(catchup.deadLettersOf(DEAD_HELD).map(({ record }) => record)).toEqual([
        expect.objectContaining({
          mailbox_subject: sessionMailboxSubject(PRED_DEAD_HELD.sid, PRED_DEAD_HELD.ctx),
          mailbox_seq: refused.seq,
          mailbox_stream_id: await cluster.mailboxStreamId(),
          reason: "envelope_refused",
        }),
      ]);
      expect(shownOf(host, DEAD_HELD, [refused.digest, further.digest])).toEqual([further.digest]);
    });
  }
);
