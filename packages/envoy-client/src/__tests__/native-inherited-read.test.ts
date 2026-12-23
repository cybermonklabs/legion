import { afterEach, describe, expect, test } from "bun:test";
import {
  AGENT_INPUT_REFUSED,
  agentInputSubject,
  decodeCatchup,
  type PredecessorSeq,
  predecessorProgressKeySubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { deadLettersOf, predecessorProgressOf } from "../../test/native/catchup-records";
import {
  type ChainRow,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeCluster,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { catchupFrame, republished } from "../../test/native/frame-builders";
import { writeGenerationKey } from "../../test/native/generation-key";
import { answered, type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import { type RequestLog, requestLog } from "../../test/native/request-log";
import {
  clusterHooks,
  fence,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { AgentStreamControl, NativeSession } from "../native/session";

// Predecessor mail on the three-server cluster: a heartbeat tail check that finds a predecessor
// holding deliverable mail makes the library send an inherited read, and it takes the
// predecessor's copies in catch-up frames of that pending request, after the context's
// activation as before it, page by page, and after a restart; a refused inherited copy goes to
// the dead-letter intake and the progress the library reports passes it only once the intake
// acknowledged it. The rows after activation and of the refused copy run on the catch-up service
// (test/native/catchup-service.ts), whose chain reader names the predecessor gone once its copies
// are stored; the service answers each request itself, so a row that keeps the intake's answer
// out holds the session's dead letter, or loses its answer, on the session's connection
// (`connectionGate`). The paged read runs on the catch-up stand-in, in a cluster of its own. Run
// it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-inherited-read.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-inherited-read-host");
const catchupGate = hostGate({ reason: nativeClusterEnabled ? catchupRigMissing() : "" });

const DAY_MS = 24 * 60 * 60 * 1000;
/** A heartbeat a row moves the clock to, well inside R, and no presence put. */
const periods = nativePeriods({ heartbeatMs: 60_000, presenceMs: DAY_MS });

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
/** Predecessors: mailboxes of sessions of the same principal, which hold no user of their own. */
const PRED_AFTER = sessionUser("sess-inherit-pred-after");
const PRED_FIRST = sessionUser("sess-inherit-pred-first");
const PRED_ZERO = sessionUser("sess-inherit-pred-zero");
const PRED_RESTART = sessionUser("sess-inherit-pred-restart");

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
 *  (TOKEN unless given) and through `gate` where one is given; `sessions` holds it for the
 *  teardown. */
async function beginOn(
  cluster: NativeCluster,
  sessions: NativeSession[],
  user: NativeSessionUser,
  directory: string,
  options: { readonly token?: TokenAnswer; readonly gate?: ConnectionGate } = {}
): Promise<Begun> {
  const clock = drivenClock(START_MS);
  const host = hostStandIn({ directory, now: () => clock.now() });
  const controls: AgentStreamControl[] = [];
  const session = await startSession({
    cluster,
    user,
    clock,
    host,
    periods,
    controls,
    ...(options.token === undefined ? {} : { token: options.token }),
    ...(options.gate === undefined ? {} : { connect: options.gate.connect }),
  });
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

(nativeClusterEnabled ? catchupGate.describe : describe.skip)(
  "predecessor mail through the inherited read, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [AFTER, RESTART],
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

    /** The progress reports `log`'s tail checks and inherited reads carried, in the order the
     *  session sent them, the empty ones left out. */
    function reports(log: RequestLog): (readonly PredecessorSeq[])[] {
      return log.requests.flatMap(({ verb, data }) => {
        const report =
          verb === "tail"
            ? decodeCatchup("CatchupTailRequest", data).progress
            : verb === "inherited"
              ? decodeCatchup("CatchupInheritedRequest", data).progress
              : undefined;
        return report === undefined || report.length === 0 ? [] : [report];
      });
    }

    test("after the context's activation a tail check that offers predecessor mail sends an inherited read: the host gets P's copies in stream order, the same copy as a live frame and a catch-up frame of P's mailbox outside a pending read are dropped and counted, the next tail check reports P's last sequence, no position of the context's own moves, and the context's grant refuses a write of the progress key", async () => {
      const { sid, ctx } = AFTER;
      const log = await requestLog(cluster, harness, AFTER);
      const { clock, host, session, controls, running } = await beginOn(
        cluster,
        sessions,
        AFTER,
        hostDirectory(),
        { token: PREDECESSOR_TOKEN }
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

      await requestsAnswered(clock, periods);
      heartbeat(clock);
      await until("the next tail check's report", async () => {
        running();
        const kept = await predecessorProgressOf(harness, AFTER, PRED_AFTER.sid);
        return kept?.progress.progress === second.seq;
      });
      expect(reports(log)).toEqual([[{ session: PRED_AFTER.sid, last_seq: BigInt(second.seq) }]]);
      const reportedBy = log.requests.filter(
        ({ verb, data }) =>
          verb === "tail" && decodeCatchup("CatchupTailRequest", data).progress !== undefined
      );
      expect(reportedBy).toHaveLength(1);

      const after = await readPosition(harness, AFTER);
      expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
      expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
      expect(shown(host, sid).filter((digest) => digest === first.digest)).toHaveLength(1);

      // Catch-up alone writes the progress key: the context's own grant does not reach it, the
      // server refuses the write, and the key keeps the service's record.
      const key = predecessorProgressKeySubject(sid, ctx, PRED_AFTER.sid);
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
      expect(reports(log)).toEqual([]);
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
        return reports(log).length > 0;
      });
      // Until the intake acknowledges r2, the progress reported stops at r1.
      expect(reports(log)).toEqual([[{ session: PRED_RESTART.sid, last_seq: BigInt(r1.seq) }]]);
      const held = await readPosition(harness, RESTART);
      expect(holding.release("deadletter")).toBe(1);
      await until("r3 shown and its progress reported", async () => {
        again.running();
        const kept = await predecessorProgressOf(harness, RESTART, PRED_RESTART.sid);
        return shown(again.host, sid).includes(r3.digest) && kept?.progress.progress === r3.seq;
      });
      expect(reports(log).at(-1)).toEqual([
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
  }
);

// The protocol check names a stand-in catch-up for its predecessor mail cases, the paged
// inherited read among them, so this row keeps it.
describe.skipIf(!nativeClusterEnabled)(
  "predecessor mail through the inherited read, on the catch-up stand-in",
  () => {
    const cluster = nativeCluster(clusterDirectory, { sessions: [PAGED] });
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
  }
);
