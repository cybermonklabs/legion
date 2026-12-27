import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  ENVOY_POSITIONS_BUCKET,
  encodeEnvoyNativePosition,
  envoyNativePositionKey,
  formatNatsTimeStamp,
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
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  nativeCluster,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { retireHead } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import {
  answered,
  called,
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
import type { GapOutcome, NativeGapReport, NativeHost } from "../native/host";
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
const RESTORED = (["resumed", "view again"] as const).map((view) => ({
  view,
  user: contextOf(NAMED, `sess-finished-restored-${view.replace(" ", "-")}`),
}));
const ORDINARY = (["marker", "refused", "withheld", "sent again"] as const).map((last) => ({
  last,
  user: contextOf(NAMED, `sess-finished-ordinary-${last.replace(" ", "-")}`),
}));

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
        ...RESTORED.map(({ user }) => user),
        ...ORDINARY.map(({ user }) => user),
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
        token: NAMED,
        clock,
        host: options.handed?.(host) ?? host,
        minter: host,
        periods,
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
          reportGap: () => Promise.resolve("unopened" as unknown as GapOutcome),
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
      const identity = await cluster.replaceMailboxes();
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
      test(`an ordinary restart after ${last === "sent again" ? "a message that was sent again" : `a ${last}${last === "marker" ? "" : " copy"}`}: the source place the start tells is one the host's record holds`, async () => {
        const directory = hostDirectory();
        const first = await begin(user, directory);
        await activated(user, first.clock);
        const publicationId = randomId128();
        const handled = await store(user, "handled", 1, { publicationId });
        let end = handled.seq;
        let source = 1n;
        if (last === "marker") {
          end = await storeGap(user, 1);
        } else if (last === "refused") {
          const envelope = new TextEncoder().encode("no envelope");
          end = (await store(user, "refused", 2, { envelope })).seq;
        } else if (last === "withheld") {
          // Only a catch-up read withholds, so the copy is stored while no session takes it live.
          await positionWhen(harness, user, "the first copy", (p) => p.mailbox_seq === handled.seq);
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
  }
);
