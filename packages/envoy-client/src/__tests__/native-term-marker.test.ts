import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  buildFanoutMarkerHeader,
  decodeCatchup,
  ENVOY_MAILBOXES_STREAM,
  formatMailboxPredecessor,
  MAILBOX_PREDECESSOR_HEADER,
  type NativeHeaders,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { predecessorProgressOf } from "../../test/native/catchup-records";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  mailboxesState,
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  publishFanout,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import {
  CREATION_CODEC_RUN,
  registerCreationCodecCase,
} from "../../test/native/codec-creation-case";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { republished } from "../../test/native/frame-builders";
import {
  answered,
  type HostStandIn,
  hostStandIn,
  sessionRecordKey,
  shown,
} from "../../test/native/host-stand-in";
import { progressReports, type RequestLog, requestLog } from "../../test/native/request-log";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyEnvelope,
  copyHeaders,
  fence,
  type Minter,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  storedPredecessor,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { GapOutcome, NativeGapReport, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { AgentStreamControl, NativeSession } from "../native/session";

// Cases (2), (3) and (4) of the withheld-and-term check on the three-server cluster with the real
// ENVOY_MAILBOXES republish, the catch-up service (test/native/catchup-service.ts) and a host
// stand-in that records each call: a term marker that fan-out stores, built by the contracts'
// marker builder with kind term and an Envoy-Mailbox-Predecessor naming the subject's last copy,
// and a copy after it naming the marker, are taken live by their predecessors: the host gets the
// copy once and nothing for the marker, mailbox_seq passes the marker, and no catch-up read is
// sent; a term marker under another mailbox_stream_id is dropped as a copy of another identity
// is, and moves no position; a live copy whose Envoy-Mailbox-Predecessor does not parse is
// dropped and counted before any catch-up read, reaches no host and moves no position, and a copy
// with no such header is taken. In (4) an inherited read of a same-principal predecessor's
// mailbox sends a retention gap item in the place of a copy that is not the successor's, after a
// missing copy its predecessor header names: the host is told the gap once within a run, the
// predecessor's progress passes the item only after the host's applied, and a run stopped between
// that answer and catch-up's storing of the progress tells it again, answered already-applied. A
// report of that item answered with a word that is none of a gap's three ends the session with an
// error, and neither a position nor the predecessor's progress passes the item.
// Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 src/__tests__/native-term-marker.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-term-marker-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

if (process.env[CREATION_CODEC_RUN] === "1") {
  (takesServiceRows ? catchupGate.describe : describe.skip)(
    "the in-parts creation codec scenario",
    registerCreationCodecCase
  );
}

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat or presence put falls due, so no tail check reads catch-up during a row. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

const TERM = sessionUser("sess-term-live");
const OTHER = sessionUser("sess-term-other-identity");
const UNPARSED = sessionUser("sess-term-unparsed");
/** Case (4)'s periods: a host retry past the next heartbeat and short of the one after, so one
 *  tail check falls inside the host's wait, and no presence put. */
const GAP_ITEM_PERIODS = nativePeriods({
  heartbeatMs: 60_000,
  presenceMs: DAY_MS,
  hostRetryMs: 90_000,
});
/** Case (4)'s token, whose scope lets the service judge a predecessor's copy inheritable: the
 *  contracts' scope predicate permits a project the token names only under a person, consented,
 *  named or public scope. */
const PREDECESSOR_TOKEN: TokenAnswer = { ...TOKEN, scope: "person" };
const SUCCESSOR: NativeSessionUser = {
  sid: "sess-term-successor",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-term-successor"),
};
const RESTARTED: NativeSessionUser = {
  sid: "sess-term-restarted",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-term-restarted"),
};
const UNOPENED_GAP: NativeSessionUser = {
  sid: "sess-term-unopened-gap",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-term-unopened-gap"),
};
/** Predecessors: mailboxes of sessions of the same principal, which hold no user of their own. */
const PRED_SUCCESSOR = sessionUser("sess-term-pred-successor");
const PRED_RESTARTED = sessionUser("sess-term-pred-restarted");
const PRED_UNOPENED_GAP = sessionUser("sess-term-pred-unopened-gap");
/** The origin of a predecessor's copy that is not the successor's: a team topic, never the
 *  predecessor's direct mail. */
const NOT_FOR_SUCCESSOR = "notifications.team.alpha";

/** Moves `clock` to the next heartbeat of GAP_ITEM_PERIODS and no further. */
function heartbeat(clock: DrivenClock): void {
  const due = clock.pending().find((timer) => timer.ms === GAP_ITEM_PERIODS.heartbeatMs);
  if (due === undefined) throw new Error("no heartbeat is armed");
  clock.advance(due.dueAt - clock.now());
}

/** One run of a case (4) session: its clock, its host stand-in, the switch that closes it from
 *  inside the stand-in's `applied` to the predecessor's gap, and the switch that has its host
 *  answer each report of that gap `unopened`, with the reports so answered, none of which reaches
 *  the stand-in. */
interface GapItemRun {
  readonly clock: DrivenClock;
  readonly stand: HostStandIn;
  readonly session: NativeSession;
  readonly stop: { onApplied: boolean };
  readonly unopened: { answered: boolean; readonly reports: NativeGapReport[] };
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a session mailbox's term marker and predecessor header",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [TERM, OTHER, UNPARSED, SUCCESSOR, RESTARTED, UNOPENED_GAP],
      catchup: service,
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** A session `activated` started, with the catch-up reads it sent by its activation. */
    interface ActivatedRun {
      readonly host: HostStandIn;
      readonly session: NativeSession;
      readonly controls: AgentStreamControl[];
      readonly clock: DrivenClock;
      readonly reads: number;
    }

    /** `user`'s session on a driven clock with a host of its own, dialing the harness's server
     *  alone so a fence through it follows every frame the session was sent before, once its
     *  context passed its activation point; with the catch-up reads it sent by then. */
    async function activated(user: NativeSessionUser): Promise<ActivatedRun> {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const controls: AgentStreamControl[] = [];
      const session = await startSession({
        cluster,
        user,
        clock,
        host,
        periods,
        controls,
        servers: [serverOf(harness)],
      });
      sessions.push(session);
      await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
      return { host, session, controls, clock, reads: service.requestsOf("catchup", user).length };
    }

    /** `activated(user)`, once every catch-up read it sent is answered and the last answer's
     *  accounted watermark is durable, so no write of the activation lands after a later
     *  snapshot of the position. */
    async function accountedActivation(user: NativeSessionUser): Promise<ActivatedRun> {
      const run = await activated(user);
      await requestsAnswered(run.clock, periods);
      const accounted = await until("the activation read's answer", () => {
        for (const request of [...service.requestsOf("catchup", user)].reverse()) {
          if (request.answer === undefined) continue;
          const answer = decodeCatchup("CatchupCatchupAnswer", request.answer);
          if ("result" in answer) return answer.result;
        }
        return undefined;
      });
      await positionWhen(
        harness,
        user,
        "the activation read's accounted watermark durable",
        (position) =>
          position.accounted_seq === accounted.tail_seq &&
          position.accounted_at === accounted.tail_at
      );
      return run;
    }

    /** The headers fan-out writes on a term marker of `user`'s mailbox under `identity`
     *  (ENVOY_MAILBOXES' own unless given), conditional on the subject's last sequence and naming
     *  that message as its predecessor; and that sequence. */
    async function termHeaders(
      user: NativeSessionUser,
      identity?: string
    ): Promise<{ readonly headers: NativeHeaders; readonly last: number }> {
      const mailbox = sessionMailboxSubject(user.sid, user.ctx);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const last = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { last_by_subj: mailbox });
      if (last === null) throw new Error("the mailbox holds nothing to name");
      const header = buildFanoutMarkerHeader({
        kind: "term",
        mailboxSubject: mailbox,
        mailboxStreamId: identity ?? (await mailboxesState(jsm)).identity,
        fencePartition: 0n,
        fenceSeq: 0n,
        expectedSeq: BigInt(last.seq),
        nonce: randomId128(),
      });
      const predecessor = formatMailboxPredecessor(await storedPredecessor(harness, last.seq));
      return { headers: [...header, [MAILBOX_PREDECESSOR_HEADER, predecessor]], last: last.seq };
    }

    /** Stores a term marker on `user`'s mailbox (`termHeaders`) and returns its sequence. */
    async function storeTerm(user: NativeSessionUser): Promise<number> {
      const { headers } = await termHeaders(user);
      const mailbox = sessionMailboxSubject(user.sid, user.ctx);
      return (await publishFanout(harness, mailbox, new Uint8Array(), headers)).seq;
    }

    /** Stores a copy on `user`'s mailbox whose `Envoy-Mailbox-Predecessor` names `predecessor`. */
    async function storeNamed(user: NativeSessionUser, label: string, predecessor: number) {
      return storeCopy(cluster, harness, user, {
        label,
        predecessor: await storedPredecessor(harness, predecessor),
      });
    }

    test("(2) a term marker naming the subject's last copy and a copy naming the marker are taken live: the host gets the copy once and nothing for the marker, accounted moves mailbox_seq past the marker, and no catch-up read is sent", async () => {
      const run = await activated(TERM);
      const first = await storeCopy(cluster, harness, TERM, { label: "before the term" });
      await positionWhen(
        harness,
        TERM,
        "the first copy handled",
        (p) => p.mailbox_seq === first.seq
      );
      // The service challenges a new context's first registration, and the host's report of that
      // challenge is a call too: the host's calls are counted from the term marker's run on.
      const from = run.host.events().length;
      const watch = await watchPosition(harness, TERM);
      try {
        const term = await storeTerm(TERM);
        const after = await storeNamed(TERM, "after the term", term);
        const position = await positionWhen(
          harness,
          TERM,
          "the copy after the term handled",
          (p) => p.mailbox_seq === after.seq
        );
        expect(position.outcome).toBe("handled");
        expect(watch.writes.find((write) => write.mailbox_seq === term)).toMatchObject({
          outcome: "accounted",
          read_seq: term,
        });
        expect(shown(run.host, TERM.sid)).toEqual([first.digest, after.digest]);
        expect(
          run.host
            .events()
            .slice(from)
            .filter((event) => event.step === "called" && event.item !== "context")
        ).toHaveLength(1);
        expect(service.requestsOf("catchup", TERM)).toHaveLength(run.reads);
        expect(run.session.counters().frames).toMatchObject({
          invalid_header: 0,
          other_identity: 0,
        });
      } finally {
        watch.stop();
      }
    });

    test("(2) a term marker under another mailbox_stream_id than the context holds is dropped as a copy of another identity is, and moves no position", async () => {
      const run = await accountedActivation(OTHER);
      const first = await storeCopy(cluster, harness, OTHER, { label: "before the term" });
      const before = await positionWhen(
        harness,
        OTHER,
        "the first copy handled",
        (p) => p.mailbox_seq === first.seq
      );
      // Another writer's term marker, under an identity of ENVOY_MAILBOXES the context does not
      // hold, reaches its live subject at the sequence after the stream's tail.
      const { headers, last } = await termHeaders(OTHER, "f".repeat(32));
      const { tail } = await mailboxesState(await jetstreamManager(harness, { checkAPI: false }));
      const dropped = run.session.counters().frames.other_identity;
      harness.publish(sessionLiveSubject(OTHER.sid, OTHER.ctx), new Uint8Array(), {
        headers: msgHeaders(
          republished(headers, BigInt(tail + 1), BigInt(last), {
            mailbox: sessionMailboxSubject(OTHER.sid, OTHER.ctx),
          })
        ),
      });
      await until(
        "the marker dropped",
        () => run.session.counters().frames.other_identity === dropped + 1
      );
      await fence(harness, OTHER.sid, run.controls);
      expect((await readPosition(harness, OTHER))?.position).toEqual(before);
      expect(shown(run.host, OTHER.sid)).toEqual([first.digest]);
    });

    test("(3) a live copy whose Envoy-Mailbox-Predecessor does not parse is dropped and counted before any catch-up read, reaches no host and moves no position; a copy with no such header is then taken", async () => {
      const run = await accountedActivation(UNPARSED);
      const first = await storeCopy(cluster, harness, UNPARSED, { label: "first" });
      const before = await positionWhen(
        harness,
        UNPARSED,
        "the first copy handled",
        (p) => p.mailbox_seq === first.seq
      );
      const readsBefore = service.requestsOf("catchup", UNPARSED).length;
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { tail } = await mailboxesState(jsm);
      const mailbox = sessionMailboxSubject(UNPARSED.sid, UNPARSED.ctx);
      const { headers } = await copyHeaders(cluster, UNPARSED, { label: "unparsed" });
      const live: NativeHeaders = republished(
        [...headers, [MAILBOX_PREDECESSOR_HEADER, `${first.seq}`]],
        BigInt(tail + 1),
        BigInt(first.seq),
        { mailbox }
      );
      const dropped = run.session.counters().frames.invalid_header;
      harness.publish(
        sessionLiveSubject(UNPARSED.sid, UNPARSED.ctx),
        copyEnvelope(agentSubject(PROJECT, UNPARSED.sid), "unparsed"),
        { headers: msgHeaders(live) }
      );
      await until(
        "the copy dropped",
        () => run.session.counters().frames.invalid_header === dropped + 1
      );
      await fence(harness, UNPARSED.sid, run.controls);
      expect(service.requestsOf("catchup", UNPARSED)).toHaveLength(readsBefore);
      expect((await readPosition(harness, UNPARSED))?.position).toEqual(before);
      expect(shown(run.host, UNPARSED.sid)).toEqual([first.digest]);
      const next = await storeCopy(cluster, harness, UNPARSED, { label: "with no header" });
      await positionWhen(
        harness,
        UNPARSED,
        "the next copy handled",
        (p) => p.mailbox_seq === next.seq
      );
      expect(shown(run.host, UNPARSED.sid)).toEqual([first.digest, next.digest]);
    });

    /** Case (4)'s run of `user`'s session under PREDECESSOR_TOKEN, once its context passed its
     *  activation point and its requests were answered, with a host stand-in on `directory`,
     *  whose record outlives the run, behind a host that closes the session from inside the
     *  stand-in's `applied` to a report of `mailbox`'s gap once `stop.onApplied` is set, and
     *  answers each such report `unopened` while `unopened.answered` is set. */
    async function gapItemRun(
      user: NativeSessionUser,
      directory: string,
      mailbox: string
    ): Promise<GapItemRun> {
      const clock = drivenClock(START_MS);
      const stand = hostStandIn({ directory, now: () => clock.now() });
      const stop = { onApplied: false };
      const unopened = { answered: false, reports: [] as NativeGapReport[] };
      let session: NativeSession | undefined;
      const host: NativeHost & Minter = {
        handle: (copy) => stand.handle(copy),
        async reportGap(gap) {
          const ofMailbox = gap.mailbox === "session" && gap.subject === mailbox;
          if (unopened.answered && ofMailbox) {
            unopened.reports.push(gap);
            // The word ends a copy alone, so the host's type has none such for a gap.
            return "unopened" as unknown as GapOutcome;
          }
          const outcome = await stand.reportGap(gap);
          if (stop.onApplied && ofMailbox && outcome === "applied") void session?.close();
          return outcome;
        },
        contextIsNew: (sid, ctx, seen) => stand.contextIsNew(sid, ctx, seen),
        waitsForNewerReader: (copy) => stand.waitsForNewerReader(copy),
        claimRoles: (context) => stand.claimRoles(context),
        savedSourcePlace: (sid, ctx, place) => stand.savedSourcePlace(sid, ctx, place),
        withheldCopies: (sid, ctx, count) => stand.withheldCopies(sid, ctx, count),
        follows: () => stand.follows(),
        mint: (sid) => stand.mint(sid),
      };
      session = await startSession({
        cluster,
        user,
        clock,
        host,
        periods: GAP_ITEM_PERIODS,
        token: PREDECESSOR_TOKEN,
      });
      sessions.push(session);
      await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
      await requestsAnswered(clock, GAP_ITEM_PERIODS);
      return { clock, stand, session, stop, unopened };
    }

    /** Case (4)'s mailbox of `predecessor`, whose chain names it gone for `user` from now on:
     *  copy 30, `user`'s, then 31 and 32, which are not, 32's `Envoy-Mailbox-Predecessor` naming 31
     *  with time 0, each stored before the link's end an hour on. The first inherited read hands
     *  the host copy 30, and the next tail check has catch-up store the progress at 30. That check
     *  can also start an inherited read, which ends before this returns: a read still running when
     *  the row deletes copy 31 would tell the gap item before the row's next heartbeat. */
    async function gapItemMailbox(
      run: GapItemRun,
      user: NativeSessionUser,
      predecessor: NativeSessionUser
    ) {
      const c30 = await storeCopy(cluster, harness, predecessor, { label: `${user.sid}-30` });
      const c31 = await storeCopy(cluster, harness, predecessor, {
        label: `${user.sid}-31`,
        originSubject: NOT_FOR_SUCCESSOR,
      });
      const c32 = await storeCopy(cluster, harness, predecessor, {
        label: `${user.sid}-32`,
        originSubject: NOT_FOR_SUCCESSOR,
        predecessor: { seq: BigInt(c31.seq), unixMs: 0n },
      });
      await service.chains.set(user.sid, [
        {
          Successor: user.sid,
          Predecessor: predecessor.sid,
          EffectiveEnd: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
          State: "gone",
        },
      ]);
      heartbeat(run.clock);
      await until("copy 30 shown", () => shown(run.stand, user.sid).includes(c30.digest));
      await requestsAnswered(run.clock, GAP_ITEM_PERIODS);
      heartbeat(run.clock);
      await until(
        "the progress at copy 30 stored",
        async () =>
          (await predecessorProgressOf(harness, user, predecessor.sid))?.progress.progress ===
          c30.seq
      );
      await requestsAnswered(run.clock, GAP_ITEM_PERIODS);
      return { c30, c31, c32 };
    }

    /** The retention gap report of the gap item at `seq` of `predecessor`'s mailbox. */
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

    /** The reports of `predecessor`'s mailbox's gaps `stand` was called with, in order. */
    function told(stand: HostStandIn, predecessor: NativeSessionUser): NativeGapReport[] {
      const mailbox = sessionMailboxSubject(predecessor.sid, predecessor.ctx);
      return stand.reports().filter((gap) => gap.mailbox === "session" && gap.subject === mailbox);
    }

    /** The progress of `predecessor` that `user`'s tail checks and inherited reads reported. */
    function reportedOf(log: RequestLog, predecessor: NativeSessionUser): bigint[] {
      return progressReports(log)
        .flat()
        .filter(({ session }) => session === predecessor.sid)
        .map(({ last_seq }) => last_seq);
    }

    test("(4) the item at 32 in the place of copy 32, after copy 31 left the mailbox, is told once as a retention gap of the predecessor's mailbox, answered wait and then applied; the read inside the wait sends it again and gets no second report, and the progress passes 32 only after applied", async () => {
      const { sid } = SUCCESSOR;
      const mailbox = sessionMailboxSubject(PRED_SUCCESSOR.sid, PRED_SUCCESSOR.ctx);
      const log = await requestLog(cluster, harness, SUCCESSOR);
      try {
        const run = await gapItemRun(SUCCESSOR, hostDirectory(), mailbox);
        const { c30, c31, c32 } = await gapItemMailbox(run, SUCCESSOR, PRED_SUCCESSOR);
        const item = await gapItemReport(SUCCESSOR, PRED_SUCCESSOR, c32.seq);
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, c31.seq);
        run.stand.answerReports(["wait"]);
        await requestsAnswered(run.clock, GAP_ITEM_PERIODS);
        heartbeat(run.clock);
        await until("the gap item told", () => told(run.stand, PRED_SUCCESSOR).length === 1);
        expect(told(run.stand, PRED_SUCCESSOR)).toEqual([item]);
        expect(answered(run.stand, sid, item.recordKey)).toEqual(["wait"]);
        await until("the host's retry armed", () =>
          run.clock.pending().some((timer) => timer.ms === GAP_ITEM_PERIODS.hostRetryMs)
        );

        // Inside the wait: the tail check still offers the gap, and the next inherited read
        // sends the item again.
        await requestsAnswered(run.clock, GAP_ITEM_PERIODS);
        heartbeat(run.clock);
        const reads = () =>
          service.requestsOf("inherited", SUCCESSOR).filter((read) => read.answer !== undefined);
        await until("the item sent again inside the wait", () => reads().length === 3);
        expect(decodeCatchup("CatchupInheritedAnswer", reads()[2]?.answer as string)).toMatchObject(
          { result: { covered: [{ session: PRED_SUCCESSOR.sid, last_seq: BigInt(c32.seq) }] } }
        );
        const inside = await until(
          "the tail check inside the wait answered on the service's observer",
          () => service.requestsOf("tail", SUCCESSOR).at(-1)?.answer
        );
        expect(decodeCatchup("CatchupTailAnswer", inside)).toMatchObject({
          result: { predecessor_mail: true },
        });
        expect(
          (await predecessorProgressOf(harness, SUCCESSOR, PRED_SUCCESSOR.sid))?.progress.progress
        ).toBe(c30.seq);
        expect(told(run.stand, PRED_SUCCESSOR)).toHaveLength(1);

        const retry = run.clock
          .pending()
          .find((timer) => timer.ms === GAP_ITEM_PERIODS.hostRetryMs);
        if (retry === undefined) throw new Error("the host's retry is not armed");
        run.clock.advance(retry.dueAt - run.clock.now());
        await until(
          "the retry answered",
          () => answered(run.stand, sid, item.recordKey).length === 2
        );
        await requestsAnswered(run.clock, GAP_ITEM_PERIODS);
        heartbeat(run.clock);
        await until(
          "the progress past 32 stored",
          async () =>
            (await predecessorProgressOf(harness, SUCCESSOR, PRED_SUCCESSOR.sid))?.progress
              .progress === c32.seq
        );
        expect(answered(run.stand, sid, item.recordKey)).toEqual(["wait", "applied"]);
        expect(told(run.stand, PRED_SUCCESSOR)).toEqual([item, item]);
        expect(shown(run.stand, sid)).toEqual([c30.digest]);
        expect(reportedOf(log, PRED_SUCCESSOR)).toEqual([BigInt(c30.seq), BigInt(c32.seq)]);
      } finally {
        log.stop();
      }
    });

    test("(4) restarted: the library stopped from inside the host's applied to the item at 32 leaves catch-up's stored progress at 30; the session's new run tells the gap again with the same fields, the host answers already-applied and shows nothing new, and the progress then passes 32", async () => {
      const { sid } = RESTARTED;
      const mailbox = sessionMailboxSubject(PRED_RESTARTED.sid, PRED_RESTARTED.ctx);
      const directory = hostDirectory();
      const log = await requestLog(cluster, harness, RESTARTED);
      try {
        const first = await gapItemRun(RESTARTED, directory, mailbox);
        const { c30, c31, c32 } = await gapItemMailbox(first, RESTARTED, PRED_RESTARTED);
        const item = await gapItemReport(RESTARTED, PRED_RESTARTED, c32.seq);
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, c31.seq);
        first.stop.onApplied = true;
        await requestsAnswered(first.clock, GAP_ITEM_PERIODS);
        heartbeat(first.clock);
        const end = await settled(
          "the first run closed from inside the host's applied",
          first.session.ended
        );
        expect(end.reason).toBe("closed");
        sessions.splice(sessions.indexOf(first.session), 1);
        expect(told(first.stand, PRED_RESTARTED)).toEqual([item]);
        expect(answered(first.stand, sid, item.recordKey)).toEqual(["applied"]);
        expect(
          (await predecessorProgressOf(harness, RESTARTED, PRED_RESTARTED.sid))?.progress.progress
        ).toBe(c30.seq);
        expect(reportedOf(log, PRED_RESTARTED)).toEqual([BigInt(c30.seq)]);

        const second = await gapItemRun(RESTARTED, directory, mailbox);
        await until(
          "the new run's report answered",
          () => answered(second.stand, sid, item.recordKey).length === 2
        );
        expect(told(second.stand, PRED_RESTARTED)).toEqual([item]);
        expect(answered(second.stand, sid, item.recordKey)).toEqual(["applied", "already-applied"]);
        expect(
          second.stand
            .events()
            .filter((event) => event.key === item.recordKey && event.step === "effect")
        ).toHaveLength(1);
        expect(shown(second.stand, sid)).toEqual([c30.digest]);
        await requestsAnswered(second.clock, GAP_ITEM_PERIODS);
        heartbeat(second.clock);
        await until(
          "the progress past 32 stored",
          async () =>
            (await predecessorProgressOf(harness, RESTARTED, PRED_RESTARTED.sid))?.progress
              .progress === c32.seq
        );
        expect(reportedOf(log, PRED_RESTARTED).at(-1)).toBe(BigInt(c32.seq));
      } finally {
        log.stop();
      }
    });

    test("(unopened d) a report of the predecessor's gap item that the host answers unopened is an error: the session ends, neither its position nor the predecessor's progress passes 32, and the next run tells the gap again and passes 32 after applied", async () => {
      const { sid } = UNOPENED_GAP;
      const mailbox = sessionMailboxSubject(PRED_UNOPENED_GAP.sid, PRED_UNOPENED_GAP.ctx);
      const directory = hostDirectory();
      const log = await requestLog(cluster, harness, UNOPENED_GAP);
      try {
        const first = await gapItemRun(UNOPENED_GAP, directory, mailbox);
        const { c30, c31, c32 } = await gapItemMailbox(first, UNOPENED_GAP, PRED_UNOPENED_GAP);
        const item = await gapItemReport(UNOPENED_GAP, PRED_UNOPENED_GAP, c32.seq);
        const before = (await readPosition(harness, UNOPENED_GAP))?.position;
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, c31.seq);
        first.unopened.answered = true;
        await requestsAnswered(first.clock, GAP_ITEM_PERIODS);
        heartbeat(first.clock);
        const end = await settled("the first run's end", first.session.ended);
        expect(end.reason).toBe("failed");
        sessions.splice(sessions.indexOf(first.session), 1);
        expect(first.unopened.reports).toEqual([item]);
        expect(reportedOf(log, PRED_UNOPENED_GAP)).toEqual([BigInt(c30.seq)]);
        expect(
          (await predecessorProgressOf(harness, UNOPENED_GAP, PRED_UNOPENED_GAP.sid))?.progress
            .progress
        ).toBe(c30.seq);
        const after = (await readPosition(harness, UNOPENED_GAP))?.position;
        expect([after?.mailbox_seq, after?.read_seq]).toEqual([
          before?.mailbox_seq,
          before?.read_seq,
        ]);

        const second = await gapItemRun(UNOPENED_GAP, directory, mailbox);
        await until(
          "the new run's report answered",
          () => answered(second.stand, sid, item.recordKey).length === 1
        );
        expect(told(second.stand, PRED_UNOPENED_GAP)).toEqual([item]);
        expect(answered(second.stand, sid, item.recordKey)).toEqual(["applied"]);
        await requestsAnswered(second.clock, GAP_ITEM_PERIODS);
        heartbeat(second.clock);
        await until(
          "the progress past 32 stored",
          async () =>
            (await predecessorProgressOf(harness, UNOPENED_GAP, PRED_UNOPENED_GAP.sid))?.progress
              .progress === c32.seq
        );
        expect(reportedOf(log, PRED_UNOPENED_GAP).at(-1)).toBe(BigInt(c32.seq));
      } finally {
        log.stop();
      }
    });
  }
);
