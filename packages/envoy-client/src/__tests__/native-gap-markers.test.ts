import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  decodeCatchup,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyNativePosition,
  encodeEnvoyNativePosition,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  gapLossRecordKey,
  sessionMailboxSubject,
  storedReadPageBudgetBytes,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { Kvm } from "@nats-io/kv";
import type { NatsConnection } from "@nats-io/nats-core";
import { predecessorProgressOf } from "../../test/native/catchup-records";
import {
  type ChainRow,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  nativeCluster,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { loseHead, retireHead } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import {
  answered,
  called,
  contextRecordKey,
  type HostStandIn,
  hostStandIn,
  sessionRecordKey,
  shown,
  sourceKey,
  sourcesTold,
} from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  type CopyOptions,
  clusterHooks,
  copyEnvelope,
  PROJECT,
  positionWhen,
  readPosition,
  replaceMailboxesSettled,
  requestsAnswered,
  SOURCE_STREAM,
  START_MS,
  type StoredCopy,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { HandleOutcome, NativeGapReport, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";

// What a context's own mailbox holds that the host has finished with, on the three-server cluster
// with the catch-up service: a gap marker the host answered is passed, so a page of markers is read
// once; a view that starts again passes each item at or below the saved `mailbox_seq` with no host
// call; and a start tells the host the saved source place, by which a host whose conversation was
// put back to an older one knows it. A gap a copy's frame carries passes nothing. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 src/__tests__/native-gap-markers.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-gap-markers-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const HOUR_MS = 60 * 60 * 1000;
/** No heartbeat or presence put falls inside a row's moves of the clock unless it means one. */
const periods = nativePeriods({ heartbeatMs: 24 * HOUR_MS, presenceMs: 24 * HOUR_MS });
/** The source admission limit, which sets a merged read's page: small, so a few dozen small items
 *  fill one. */
const SOURCE_LIMIT = 4096;
const PAGE_BYTES = storedReadPageBudgetBytes(SOURCE_LIMIT);

const SEED = "notifications.dispatch.issue.QA.*.comment.created";
const OTHER_TOPIC = "notifications.dispatch.issue.QA.*.updated";
/** The token of the rows' contexts, and of another context of their session whose mail it
 *  permits. */
const NAMED: TokenAnswer = { ...TOKEN, scope: "named", projects: [PROJECT, "QA"] };
const SIBLING: TokenAnswer = { ...TOKEN, scope: "named", projects: ["QA"] };

function contextOf(token: TokenAnswer, sid: string): NativeSessionUser {
  return { sid, ctx: tokenAnswerContextId(token, sid) };
}

const MARKERS = contextOf(NAMED, "sess-finished-markers");
const ANSWER = contextOf(NAMED, "sess-finished-answer");
const FRAME_GAP = contextOf(NAMED, "sess-finished-frame-gap");
const AGAIN = contextOf(NAMED, "sess-finished-view-again");
const AGAIN_SIBLING = contextOf(SIBLING, AGAIN.sid);
const REPLACED = contextOf(NAMED, "sess-finished-stream-replaced");
const NEW_CONTEXT = contextOf(NAMED, "sess-finished-new-context");
const MARKER_ALONE = contextOf(NAMED, "sess-finished-marker-alone");
const RESTORED = (["resumed", "view again"] as const).map((view) => ({
  view,
  user: contextOf(NAMED, `sess-finished-restored-${view.replace(" ", "-")}`),
}));
const ORDINARY = (
  ["registration marker", "marker", "refused", "withheld", "sent again"] as const
).map((last) => ({
  last,
  user: contextOf(NAMED, `sess-finished-ordinary-${last.replaceAll(" ", "-")}`),
}));

/** A context of an earlier access of `sid`, and the one its session has now, whose view holds the
 *  mail and the gap markers of the earlier one's mailbox. */
function changed(sid: string) {
  return { earlier: contextOf(TOKEN, sid), now: contextOf(NAMED, sid) };
}
const KINDS = changed("sess-markers-kinds");
const PAGE = changed("sess-markers-page");
const WAITED = changed("sess-markers-waited");
const ITSELF = (["registered", "challenged"] as const).map((answer) => ({
  answer,
  ...changed(`sess-markers-itself-${answer}`),
}));
/** A session and the ended one whose mail it inherits. */
const SUCCEEDED = (["a copy follows", "no copy follows", "the host waits"] as const).map(
  (run, index) => ({
    run,
    user: contextOf(NAMED, `sess-markers-successor-${index}`),
    ended: contextOf(NAMED, `sess-markers-ended-${index}`),
  })
);

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "finished mail of a context's own mailbox, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      catchup: service,
      notificationsMaxMsgSize: SOURCE_LIMIT,
      sessions: [
        MARKERS,
        ANSWER,
        FRAME_GAP,
        AGAIN,
        REPLACED,
        NEW_CONTEXT,
        MARKER_ALONE,
        ...RESTORED.map(({ user }) => user),
        ...ORDINARY.map(({ user }) => user),
        ...[KINDS, PAGE, WAITED, ...ITSELF].flatMap(({ earlier, now }) => [earlier, now]),
        ...SUCCEEDED.map(({ user }) => user),
      ],
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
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

    /** `user`'s session on a host on `directory`, whose calls go through `handed` where given. */
    async function begin(
      user: NativeSessionUser,
      directory: string,
      options: {
        readonly follows?: readonly string[];
        readonly handed?: (host: HostStandIn) => NativeHost;
        readonly prepare?: (host: HostStandIn) => void;
        readonly token?: TokenAnswer;
        readonly gate?: ConnectionGate;
      } = {}
    ) {
      const clock = drivenClock(origin);
      const host = hostStandIn({
        directory,
        now: () => clock.now(),
        follows: options.follows ?? [SEED],
      });
      host.mint(user.sid);
      options.prepare?.(host);
      const session = await startSession({
        cluster,
        user,
        token: options.token ?? NAMED,
        clock,
        host: options.handed?.(host) ?? host,
        minter: host,
        periods,
        ...(options.gate === undefined ? {} : { connect: options.gate.connect }),
      });
      sessions.push(session);
      return { clock, host, session };
    }

    /** `user`'s context activated, its reads answered. */
    async function activated(user: NativeSessionUser, clock: DrivenClock) {
      const position = await positionWhen(
        harness,
        user,
        "the context activated",
        (p) => p.activated === true
      );
      await requestsAnswered(clock, periods);
      return position;
    }

    async function stopAll(): Promise<void> {
      for (const session of sessions.splice(0)) await session.close();
    }

    /** Stores in `user`'s mailbox the gap marker fan-out writes for a source gap at `firstSeq`. */
    function storeGap(user: NativeSessionUser, firstSeq: number): Promise<number> {
      return storeFanoutMarker(harness, {
        kind: "retention",
        mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
        gapStreamId: SOURCE_STREAM,
        gapFirstSeq: BigInt(firstSeq),
      });
    }

    /** Stores a copy of source `source` in `user`'s mailbox, its body padded with `pad` bytes. */
    function store(
      user: NativeSessionUser,
      label: string,
      source: number,
      extra: Partial<CopyOptions> & { readonly pad?: number } = {}
    ): Promise<StoredCopy> {
      const { pad, ...options } = extra;
      const plain = copyEnvelope(agentSubject(PROJECT, user.sid), label);
      const envelope =
        pad === undefined
          ? plain
          : new TextEncoder().encode(
              JSON.stringify({
                ...JSON.parse(new TextDecoder().decode(plain)),
                payload: "p".repeat(pad),
              })
            );
      return storeCopy(cluster, harness, user, {
        label,
        sourceSeq: BigInt(source),
        envelope,
        ...options,
      });
    }

    /** The mailbox reads `user`'s context sent, by the cursor each named. */
    function cursors(user: NativeSessionUser): (number | undefined)[] {
      return service.requestsOf("catchup", user).map((request) => {
        const body = request.body as { readonly read_seq?: number; readonly mailbox_seq?: number };
        return body.read_seq ?? body.mailbox_seq;
      });
    }

    function gapsOf(host: HostStandIn): NativeGapReport[] {
      return host.reports().filter((report) => report.mailbox === "session");
    }

    test("more gap markers than a merged page holds: the host is told of each once, the position passes each with outcome gap and keeps its source, no page is read twice, and the copy behind them comes", async () => {
      const markers: number[] = [];
      while (markers.length * 400 <= 2 * PAGE_BYTES) {
        markers.push(await storeGap(MARKERS, markers.length + 1));
      }
      const copy = await store(MARKERS, "behind the markers", 1);
      const watch = await watchPosition(harness, MARKERS);
      try {
        const { host, clock } = await begin(MARKERS, hostDirectory());
        await until("the copy behind the markers", () =>
          shown(host, MARKERS.sid).includes(copy.digest)
        );
        await activated(MARKERS, clock);
        expect(
          gapsOf(host).map((report) => Number("firstSeq" in report && report.firstSeq))
        ).toEqual(markers);
        const read = cursors(MARKERS);
        expect(read.length).toBeGreaterThan(2);
        expect(new Set(read).size).toBe(read.length);
        const passed = watch.writes.filter((write) => write.outcome === "gap");
        expect(passed.map((write) => write.read_seq)).toEqual(markers);
        expect(passed.map((write) => write.mailbox_seq)).toEqual(markers);
        for (const write of passed) expect(write.source_seq).toBe(0);
      } finally {
        watch.stop();
      }
    });

    test("a gap report answered neither applied, already-applied nor wait ends the session with an error, and the position does not pass the marker: the next run is told of it", async () => {
      const directory = hostDirectory();
      const marker = await storeGap(ANSWER, 1);
      const { session } = await begin(ANSWER, directory, {
        handed: (host) => ({
          ...host,
          reportGap: () => Promise.resolve("expired" as unknown as HandleOutcome),
        }),
      });
      const end = await settled("the session's end", session.ended);
      expect(end.reason).toBe("failed");
      expect((await readPosition(harness, ANSWER))?.position.read_seq).toBeLessThan(marker);
      const { host } = await begin(ANSWER, directory);
      await until("the marker told", () => gapsOf(host).length === 1);
      expect(gapsOf(host)[0]).toMatchObject({ kind: "retention", firstSeq: BigInt(marker) });
    });

    test("a retention gap that a copy's frame carries passes nothing: a run killed after the host answered the report and before it handled the copy leaves the copy to the next run", async () => {
      const directory = hostDirectory();
      const first = await begin(FRAME_GAP, directory);
      await activated(FRAME_GAP, first.clock);
      await stopAll();
      const stored = await readPosition(harness, FRAME_GAP);
      if (stored === undefined) throw new Error("the context stored no position");
      const aged = formatNatsTimeStamp(BigInt(Date.now() - 80 * HOUR_MS) * 1_000_000n);
      await (await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET)).update(
        envoyNativePositionKey(FRAME_GAP.sid, FRAME_GAP.ctx),
        encodeEnvoyNativePosition({ ...stored.position, accounted_at: aged }),
        stored.revision
      );
      const copy = await store(FRAME_GAP, "behind the gap", 1);
      const killed = await begin(FRAME_GAP, directory, {
        prepare: (host) => host.holdCalls(true),
      });
      await until("the copy's call", () => killed.host.heldCalls().includes(copy.digest));
      expect(gapsOf(killed.host)).toEqual([
        expect.objectContaining({ kind: "retention", firstSeq: BigInt(copy.seq) }),
      ]);
      await stopAll();
      const held = (await readPosition(harness, FRAME_GAP))?.position;
      expect(held?.mailbox_seq).toBeLessThan(copy.seq);
      expect(shown(killed.host, FRAME_GAP.sid)).toEqual([]);
      const { host } = await begin(FRAME_GAP, directory);
      await until("the copy", () => shown(host, FRAME_GAP.sid).includes(copy.digest));
    });

    test("the view starts again while the host has a marker of the earlier view: the new view passes a first page of the context's finished mail with no call, gets the older copy the earlier view left out, and the late answer to the old marker passes nothing", async () => {
      const { sid } = AGAIN;
      const { host, clock } = await begin(AGAIN, hostDirectory());
      await activated(AGAIN, clock);
      const finished: StoredCopy[] = [];
      while (finished.length * 3_000 <= 2 * PAGE_BYTES) {
        const source = finished.length + 1;
        finished.push(await store(AGAIN, `finished ${source}`, source, { pad: 3_000 }));
      }
      await positionWhen(
        harness,
        AGAIN,
        "the finished mail handled",
        (p) => p.mailbox_seq === finished.at(-1)?.seq
      );
      const older = await store(AGAIN_SIBLING, "the older copy of the sibling", 90, {
        originSubject: agentSubject(PROJECT, sid),
      });
      const marker = finished.length + 100;
      const identity = await cluster.mailboxStreamId();
      host.holdCalls([]);
      const held = Promise.withResolvers<void>();
      let seq = 0;
      const report = host.reportGap;
      host.reportGap = async (gap) => {
        if (seq === 0) {
          seq = Number("firstSeq" in gap ? gap.firstSeq : 0n);
          await held.promise;
        }
        return report(gap);
      };
      await storeGap(AGAIN, marker);
      await until("the old view's report of the marker", () => seq !== 0);
      await retireHead(harness, AGAIN);
      const beat = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
      if (beat === undefined) throw new Error("no heartbeat is armed");
      clock.advance(beat.dueAt - clock.now());
      await positionWhen(
        harness,
        AGAIN,
        "the view's start again",
        (p) => p.activated !== true && p.read_seq === 0
      );
      await requestsAnswered(clock, periods);
      held.resolve();
      const later = await store(AGAIN, "after the view's start again", 200);
      await until("the later copy", () => shown(host, sid).includes(later.digest));
      expect(called(host, sid)).toEqual([...finished, older, later].map((copy) => copy.digest));
      const own = sessionMailboxSubject(sid, AGAIN.ctx);
      const recordKey = sessionRecordKey(own, identity, "retention", seq);
      expect(answered(host, sid, recordKey)).toEqual(["applied", "already-applied"]);
    });

    test("a replaced stream's report that the host answers wait is told again under the same record key, which names the new identity", async () => {
      const { host, clock } = await begin(REPLACED, hostDirectory());
      await activated(REPLACED, clock);
      host.answerReports(["wait"]);
      const identity = await replaceMailboxesSettled(cluster, clock, periods);
      const beat = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
      if (beat === undefined) throw new Error("no heartbeat is armed");
      clock.advance(beat.dueAt - clock.now());
      const replaced = () => host.reports().filter((gap) => gap.mailbox === "stream");
      await until("the report", () => replaced().length === 1);
      await until("the wait before the next", () =>
        clock.pending().some((timer) => timer.ms === periods.hostRetryMs)
      );
      clock.advance(periods.hostRetryMs);
      await until("the report again", () => replaced().length === 2);
      const own = sessionMailboxSubject(REPLACED.sid, REPLACED.ctx);
      const recordKey = `stream ${own} ${identity} stream_replaced`;
      expect(replaced().map((gap) => gap.recordKey)).toEqual([recordKey, recordKey]);
      expect(Object.keys(host.record().sessions[REPLACED.sid]?.gaps ?? {})).toContain(recordKey);
    });

    test("a new context tells its host that there is no saved source place before its first handle call", async () => {
      const directory = hostDirectory();
      const first = await store(NEW_CONTEXT, "first mail", 1);
      const { host, clock } = await begin(NEW_CONTEXT, directory);
      await until("the first copy handled", () =>
        shown(host, NEW_CONTEXT.sid).includes(first.digest)
      );
      await activated(NEW_CONTEXT, clock);
      const events = host.events();
      const told = events.findIndex((event) => event.item === "source");
      const firstCall = events.findIndex((event) => event.item === "copy");
      expect(told).toBeGreaterThanOrEqual(0);
      expect(events[told]).toMatchObject({ step: "told", key: NEW_CONTEXT.ctx });
      expect(events[told]?.source).toBeUndefined();
      expect(told).toBeLessThan(firstCall);
    });

    test("a restart after the context passed only its registration marker tells its host, before its first handle call, that there is no saved source place", async () => {
      const directory = hostDirectory();
      const first = await begin(MARKER_ALONE, directory);
      await activated(MARKER_ALONE, first.clock);
      const marker = service.markersOf(MARKER_ALONE).at(-1) ?? 0;
      await positionWhen(harness, MARKER_ALONE, "the registration marker passed", (p) => {
        return marker > 0 && p.mailbox_seq === marker;
      });
      await stopAll();
      const from = first.host.events().length;
      const { host, clock } = await begin(MARKER_ALONE, directory);
      await activated(MARKER_ALONE, clock);
      const mail = await store(MARKER_ALONE, "first mail", 1);
      await until("the first mail", () => shown(host, MARKER_ALONE.sid).includes(mail.digest));
      const events = host.events().slice(from);
      const told = events.filter((event) => event.item === "source");
      expect(told).toEqual([expect.objectContaining({ step: "told", key: MARKER_ALONE.ctx })]);
      expect(told[0]?.source).toBeUndefined();
      expect(events.findIndex((event) => event.item === "source")).toBeLessThan(
        events.findIndex((event) => event.item === "copy")
      );
    });

    for (const { view, user } of RESTORED) {
      test(`a restored conversation (${view}): the host handled 100 messages and its record lost the later half, and the next start tells it, before its first call, the source place of the last, which its record does not hold; it gets no call for any of the 100, and a new message comes`, async () => {
        const directory = hostDirectory();
        const first = await begin(user, directory);
        await activated(user, first.clock);
        expect(sourcesTold(first.host, user.sid)).toEqual([
          expect.objectContaining({ step: "told", key: user.ctx }),
        ]);
        expect(sourcesTold(first.host, user.sid)[0]?.source).toBeUndefined();
        const handled: StoredCopy[] = [];
        for (let source = 1; source <= 100; source += 1) {
          handled.push(await store(user, `handled ${source}`, source));
        }
        await positionWhen(
          harness,
          user,
          "the 100 messages handled",
          (p) => p.mailbox_seq === handled.at(-1)?.seq
        );
        await stopAll();
        first.host.restoreConversation(user.sid, 50);
        const from = first.host.events().length;
        const again = await begin(user, directory, {
          follows: view === "resumed" ? [SEED] : [SEED, OTHER_TOPIC],
        });
        await activated(user, again.clock);
        const fresh = await store(user, "new", 101);
        await until("the new message", () => shown(again.host, user.sid).includes(fresh.digest));
        expect(called(again.host, user.sid, from)).toEqual([fresh.digest]);
        const events = again.host.events().slice(from);
        const told = events.findIndex((event) => event.item === "source");
        expect(events[told]).toMatchObject({
          source: sourceKey({ streamId: SOURCE_STREAM, sequence: 100n }),
          recorded: false,
        });
        expect(told).toBeLessThan(events.findIndex((event) => event.item === "copy"));
      });
    }

    for (const { last, user } of ORDINARY) {
      const label =
        last === "sent again"
          ? "a message that was sent again"
          : last === "marker" || last === "registration marker"
            ? `a ${last}`
            : `a ${last} copy`;
      test(`an ordinary restart after ${label}: the source place the start tells is one the host's record holds`, async () => {
        const directory = hostDirectory();
        const publicationId = randomId128();
        let handled: StoredCopy;
        let end: number;
        let source = 1n;
        if (last === "registration marker") {
          // Stored before the first registration so the registration marker passes after it.
          handled = await store(user, "handled", 1, { publicationId });
          const first = await begin(user, directory);
          await activated(user, first.clock);
          const marker = service.markersOf(user).at(-1) ?? 0;
          expect(marker).toBeGreaterThan(handled.seq);
          end = marker;
        } else {
          const first = await begin(user, directory);
          await activated(user, first.clock);
          handled = await store(user, "handled", 1, { publicationId });
          end = handled.seq;
          if (last === "marker") {
            end = await storeGap(user, 1);
          } else if (last === "refused") {
            const envelope = new TextEncoder().encode("no envelope");
            end = (await store(user, "refused", 2, { envelope })).seq;
          } else if (last === "withheld") {
            // Only a catch-up read withholds, so the copy is stored while no session takes it live.
            await positionWhen(
              harness,
              user,
              "the first copy",
              (p) => p.mailbox_seq === handled.seq
            );
            await stopAll();
            end = (
              await store(user, "withheld", 2, {
                originProject: "OPS",
                originSubject: "notifications.dispatch.issue.OPS.OPS-1.comment.created",
              })
            ).seq;
            await begin(user, directory);
          } else {
            source = 7n;
            end = (await store(user, "handled", 7, { publicationId, nonce: randomId128() })).seq;
          }
        }
        await positionWhen(harness, user, "the last item passed", (p) => p.mailbox_seq === end);
        await stopAll();
        const again = await begin(user, directory);
        await activated(user, again.clock);
        expect(sourcesTold(again.host, user.sid).at(-1)).toMatchObject({
          source: sourceKey({ streamId: SOURCE_STREAM, sequence: source }),
          recorded: true,
        });
        expect(shown(again.host, user.sid)).toEqual([handled.digest]);
      });
    }

    const LOSS = "1".repeat(64);

    /** How many registrations of `user`'s context catch-up committed, each once however often it
     *  was answered; a new context's first request is answered with a challenge. */
    function commits(user: NativeSessionUser): number {
      const changes = new Set<string>();
      for (const { answer } of service.requestsOf("register", user)) {
        if (answer === undefined) continue;
        try {
          changes.add(decodeCatchup("CatchupRegisterResult", answer).commit.change);
        } catch {
          // Any other answer commits nothing.
        }
      }
      return changes.size;
    }

    /** Stores in `user`'s mailbox one gap marker of each kind, as fan-out writes them, the
     *  `context_unknown` one of context `lost`, and returns their sequences. */
    async function storeEachKind(user: NativeSessionUser, lost: string): Promise<number[]> {
      const mailboxSubject = sessionMailboxSubject(user.sid, user.ctx);
      const stored: number[] = [];
      for (const kind of ["retention", "repository_withheld", "stream_replaced"] as const) {
        stored.push(
          await storeFanoutMarker(harness, {
            kind,
            mailboxSubject,
            gapStreamId: SOURCE_STREAM,
            gapFirstSeq: 1n,
          })
        );
      }
      stored.push(await storeLoss(user, lost));
      return stored;
    }

    /** Stores in `user`'s mailbox the marker of the lost registration of context `lost`. */
    function storeLoss(user: NativeSessionUser, lost: string): Promise<number> {
      return storeFanoutMarker(harness, {
        kind: "context_unknown",
        mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
        gapContext: lost,
        gapLoss: LOSS,
      });
    }

    /** The reports of `storeEachKind`'s markers, at `stored` of `user`'s mailbox, that session
     *  `sid`'s host is given. */
    async function kindReports(
      sid: string,
      user: NativeSessionUser,
      lost: string,
      stored: readonly number[]
    ) {
      const mailboxStreamId = await cluster.mailboxStreamId();
      return stored.map((seq, index) =>
        expect.objectContaining(
          index === 3
            ? {
                session: sid,
                mailbox: "context",
                kind: "context_unknown",
                ctx: lost,
                recordKey: contextRecordKey(lost, gapLossRecordKey(LOSS)),
              }
            : {
                session: sid,
                mailbox: "session",
                kind: ["retention", "repository_withheld", "stream_replaced"][index],
                subject: sessionMailboxSubject(user.sid, user.ctx),
                mailboxStreamId,
                firstSeq: BigInt(seq),
              }
        )
      );
    }

    /** The earlier context of a change, activated and stopped, on `directory`. */
    async function leftBehind(earlier: NativeSessionUser, directory: string): Promise<void> {
      const first = await begin(earlier, directory, { token: TOKEN });
      await activated(earlier, first.clock);
      await stopAll();
    }

    const { ctx: STRANGER } = contextOf({ ...TOKEN, projects: ["GONE"] }, KINDS.now.sid);

    test("after a change of access the host is told once of an unread gap marker of each kind in the earlier context's mailbox, read_seq passes each with outcome gap, and nothing else of the position moves: not the stream identity, the registration, mailbox_seq or the source; the copy behind them comes after them", async () => {
      const { earlier, now } = KINDS;
      const directory = hostDirectory();
      await leftBehind(earlier, directory);
      const stored = await storeEachKind(earlier, STRANGER);
      const copy = await store(earlier, "behind the markers", 5);
      const watch = await watchPosition(harness, now);
      try {
        const { host, clock } = await begin(now, directory);
        const activation = await activated(now, clock);
        expect(host.reports()).toEqual(await kindReports(now.sid, earlier, STRANGER, stored));
        expect(shown(host, now.sid)).toEqual([copy.digest]);
        const events = host.events().filter((event) => event.step === "called");
        expect(events.at(-1)?.key).toBe(copy.digest);
        const passed = watch.writes.filter((write) => write.outcome === "gap");
        expect(passed.map((write) => write.read_seq)).toEqual(stored);
        for (const write of passed) {
          expect(write).toMatchObject({
            mailbox_stream_id: activation.mailbox_stream_id,
            registration_seq: activation.registration_seq,
            registration_stream: activation.registration_stream,
            mailbox_seq: 0,
            source_stream_id: "",
            source_seq: 0,
          } satisfies Partial<EnvoyNativePosition>);
        }
        expect(commits(now)).toBe(1);
      } finally {
        watch.stop();
      }
    });

    test("after a change of access, more gap markers in the earlier context's mailbox than a merged page holds are each told once and passed, the earlier context's position record does not change, and the copy on the next page comes", async () => {
      const { earlier, now } = PAGE;
      const directory = hostDirectory();
      await leftBehind(earlier, directory);
      const markers: number[] = [];
      while (markers.length * 400 <= 2 * PAGE_BYTES) {
        markers.push(await storeGap(earlier, markers.length + 1));
      }
      const copy = await store(earlier, "on the next page", 1);
      const before = await readPosition(harness, earlier);
      const { host, clock } = await begin(now, directory);
      await until("the copy on the next page", () => shown(host, now.sid).includes(copy.digest));
      await activated(now, clock);
      expect(gapsOf(host).map((report) => Number("firstSeq" in report && report.firstSeq))).toEqual(
        markers
      );
      const read = cursors(now);
      expect(read.length).toBeGreaterThan(2);
      expect(new Set(read).size).toBe(read.length);
      expect(await readPosition(harness, earlier)).toEqual(before as NonNullable<typeof before>);
    });

    test("after a change of access the host first answers wait to a marker of the earlier context's mailbox: read_seq does not pass it, the host is asked again, and after applied the copy behind it comes", async () => {
      const { earlier, now } = WAITED;
      const directory = hostDirectory();
      await leftBehind(earlier, directory);
      const marker = await storeGap(earlier, 1);
      const copy = await store(earlier, "behind the marker", 1);
      const { host, clock } = await begin(now, directory, {
        prepare: (stand) => stand.answerReports(["wait"]),
      });
      const retry = await until("the host's retry armed", () =>
        clock.pending().find((timer) => timer.ms === periods.hostRetryMs)
      );
      await requestsAnswered(clock, periods);
      expect((await readPosition(harness, now))?.position.read_seq).toBeLessThan(marker);
      expect(shown(host, now.sid)).toEqual([]);
      clock.advance(retry.dueAt - clock.now());
      await until("the copy behind the marker", () => shown(host, now.sid).includes(copy.digest));
      await activated(now, clock);
      expect(host.reports()).toHaveLength(2);
    });

    for (const { answer, earlier, now } of ITSELF) {
      test(`a context_unknown marker in the earlier context's mailbox that names the reading context itself holds the copy behind it until a tail check is answered (${answer}): ${answer === "registered" ? "the context goes on with no new registration" : "the host is told of the challenge, the context registers again, and the copy comes once"}`, async () => {
        const directory = hostDirectory();
        await leftBehind(earlier, directory);
        const marker = await storeLoss(earlier, now.ctx);
        const copy = await store(earlier, "behind the marker", 1);
        const gate = connectionGate();
        let armed = true;
        const { host, clock } = await begin(now, directory, {
          gate,
          handed: (stand) => ({
            ...stand,
            async reportGap(gap) {
              if (armed) {
                armed = false;
                if (answer === "challenged") await loseHead(harness, now, "kept");
                gate.hold("tail");
              }
              return stand.reportGap(gap);
            },
          }),
        });
        await until("the tail check behind the marker", () => gate.held("tail").length === 1);
        expect(called(host, now.sid)).toEqual([]);
        expect(host.reports()).toHaveLength(1);
        gate.release("tail");
        await until("the copy", () => shown(host, now.sid).includes(copy.digest));
        await activated(now, clock);
        expect(called(host, now.sid)).toEqual([copy.digest]);
        expect((await readPosition(harness, now))?.position.read_seq).toBeGreaterThan(marker);
        if (answer === "registered") {
          expect(commits(now)).toBe(1);
          expect(host.reports()).toHaveLength(1);
        } else {
          expect(commits(now)).toBe(2);
          const key = `context ${now.ctx} ${gapLossRecordKey(LOSS)}`;
          expect(answered(host, now.sid, key)).toEqual(["applied", "already-applied"]);
          expect(
            host
              .reports()
              .filter((report) => report.kind === "context_unknown" && report.recordKey !== key)
          ).toHaveLength(1);
        }
      });
    }

    for (const { run, user, ended } of SUCCEEDED) {
      test(`a successor is told of each unread gap marker of the session it follows, of every kind, and its progress passes a marker only after the host's answer, while its own mail goes on (${run})`, async () => {
        const gate = connectionGate();
        let waiting = run === "the host waits";
        const { host, clock } = await begin(user, hostDirectory(), {
          gate,
          handed: (stand) => ({
            ...stand,
            async reportGap(gap) {
              if (
                gap.mailbox === "session" &&
                gap.subject === sessionMailboxSubject(ended.sid, ended.ctx)
              ) {
                if (waiting) stand.answerReports(["wait"]);
              } else if (gap.kind === "context_unknown") {
                gate.hold("tail");
              }
              return stand.reportGap(gap);
            },
          }),
        });
        await activated(user, clock);
        const stored = await storeEachKind(ended, user.ctx);
        const copy =
          run === "no copy follows" ? undefined : await store(ended, "behind the markers", 5);
        const row: ChainRow = {
          Successor: user.sid,
          Predecessor: ended.sid,
          EffectiveEnd: new Date(Date.now() + HOUR_MS).toISOString(),
          State: "gone",
        };
        await service.chains.set(user.sid, [row]);
        const beat = () => {
          const due = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
          if (due === undefined) throw new Error("no heartbeat is armed");
          clock.advance(due.dueAt - clock.now());
        };
        // A quiet heartbeat's tail check may move the watermark's time alone.
        const place = async () => {
          const read = await readPosition(harness, user);
          const { accounted_at: _at, outcome: _outcome, ...kept } = read?.position ?? {};
          return kept;
        };
        const before = await place();
        beat();
        let waited = 0;
        if (run === "the host waits") {
          await until("the host's retry armed", () =>
            clock.pending().find((timer) => timer.ms === periods.hostRetryMs)
          );
          await requestsAnswered(clock, periods);
          const tails = service.requestsOf("tail", user).length;
          beat();
          await until(
            "the heartbeat while the host waits answered",
            () => service.requestsOf("tail", user)[tails]?.answer !== undefined
          );
          await requestsAnswered(clock, periods);
          const progress = [
            ...service
              .requestsOf("tail", user)
              .flatMap(
                ({ body }) =>
                  decodeCatchup("CatchupTailRequest", JSON.stringify(body)).progress ?? []
              ),
            ...service
              .requestsOf("inherited", user)
              .flatMap(
                ({ body }) =>
                  decodeCatchup("CatchupInheritedRequest", JSON.stringify(body)).progress
              ),
          ];
          for (const reported of progress) {
            if (reported.session === ended.sid) {
              expect(reported.last_seq).toBeLessThan(BigInt(stored[0] ?? 0));
            }
          }
          const kept = await predecessorProgressOf(harness, user, ended.sid);
          expect(kept?.progress.progress ?? 0).toBeLessThan(stored[0] ?? 0);
          waited = host.reports().length;
          waiting = false;
          const retry = clock.pending().find((timer) => timer.ms === periods.hostRetryMs);
          if (retry === undefined) throw new Error("no host retry is armed");
          clock.advance(retry.dueAt - clock.now());
        }
        const reports = await kindReports(user.sid, ended, user.ctx, stored);
        await until("each marker told", () => host.reports().length === waited + 4);
        expect(host.reports()).toEqual([
          ...Array.from({ length: waited }, () => reports[0]),
          ...reports,
        ]);
        await requestsAnswered(clock, periods, 1);
        const tails = service.requestsOf("tail", user).length;
        expect(await place()).toEqual(before);
        const own = await store(user, "the successor's own mail", 9);
        expect(gate.held("tail")).toEqual([]);
        await until("the successor's own mail", () => shown(host, user.sid).includes(own.digest));
        expect(service.requestsOf("tail", user)).toHaveLength(tails);
        await until("the copy behind them", () =>
          copy === undefined ? true : shown(host, user.sid).includes(copy.digest)
        );
        await requestsAnswered(clock, periods);
        gate.release("tail");
        beat();
        await until("the progress past them", async () => {
          const kept = await predecessorProgressOf(harness, user, ended.sid);
          return kept?.progress.progress === (copy?.seq ?? stored[3]);
        });
      });
    }
  }
);
