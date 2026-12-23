import { afterEach, describe, expect, test } from "bun:test";
import {
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  decodeCatchup,
  decodeEnvoyPresence,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_PRESENCE_BUCKET,
  encodeCatchup,
  envoyPresenceKey,
  formatNatsTimeStamp,
  sessionMailboxSubject,
  sessionReplyPrefix,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  type CatchupPlan,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  mailboxesState,
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { drivenClock } from "../../test/native/driven-clock";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import { hostStandIn, shown } from "../../test/native/host-stand-in";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  CATCHUP_START_MS,
  clusterHooks,
  fence,
  PRESENCE,
  positionWhen,
  readPosition,
  requestsAnswered,
  SOURCE_STREAM,
  START_MS,
  type StoredCopy,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  watchPosition,
} from "../../test/native/session-harness";
import { rowDrivesRetries } from "../../test/native/unavailable-retries";
import { holdQueueSubject, pauseQueue, queuedRequest } from "../../test/native/work-queue";
import { startStallProxy } from "../../test/stall-proxy";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativePresenceMetadata } from "../native/presence";
import type { AgentStreamControl, NativeSession } from "../native/session";

// The native session's periods on a clock the test drives, so no row waits on a real period, on
// the three-server cluster with the catch-up service (test/native/catchup-service.ts): the
// heartbeat's tail check and the presence put each at its own period, a catch-up answer counted
// lost only once R has passed, and the recovery on a reconnect. The catch-up attempt cases: each
// attempt takes one result, the first answer of the expected type that names its request id; an
// answer withheld counts as lost only after R; after `unavailable`, a lost answer and a broken
// chain the next attempt goes from the durable cursor under a new request id; and an answer naming
// an ended attempt's id, arriving after a new attempt, changes nothing. The service answers every
// request itself: a row that needs an answer or a frame held or lost on its way holds or loses it
// on the session's connection (test/native/connection-gate.ts), and one that needs a read answered
// `unavailable` holds the context's subject of the service's work queue
// (test/native/work-queue.ts). The watermark a fully accounted read writes at most once an hour,
// at the time the catch-up service returned, and the retention gap a read's answer carries run on
// the catch-up stand-in, whose clock a row moves. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-clocks.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const BEAT = sessionUser("sess-clocks-beat");
const MISSING = sessionUser("sess-clocks-missing");
const ANSWER = sessionUser("sess-clocks-answer");
const RECONNECT = sessionUser("sess-clocks-reconnect");
const WATERMARK = sessionUser("sess-clocks-watermark");
const GAP = sessionUser("sess-clocks-gap");
const LATE = sessionUser("sess-clocks-late");
const BROKEN = sessionUser("sess-clocks-broken");
/** A mailbox no session reads, whose copies only move the stream's tail. */
const FILLER = sessionUser("sess-clocks-filler");

const HOUR_MS = 60 * 60 * 1000;

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the native session on the injected clock, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [BEAT, MISSING, ANSWER, RECONNECT, LATE, BROKEN],
      catchup: service,
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let plan: CatchupPlan;
    /** Where each row's driven clock starts, so the host that mints the row's session id answers
     *  a new context's challenge `new`. */
    let start: number;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        ({ plan } = await service.layout());
        start = mintingStart(await writeGenerationKey(harness));
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /**
     * Starts `user`'s session through `gate` on the harness's server, so a fence through the
     * harness follows every frame the session was sent before, and lets its first tail answer
     * through once the rig stored its registration's marker, so the context's first read finds the
     * marker.
     */
    async function beginAfterMarker(
      user: NativeSessionUser,
      gate: ConnectionGate,
      periods: NativePeriods
    ) {
      gate.holdAnswer("tail");
      const started = await begin(user, {
        periods,
        servers: [serverOf(harness)],
        connect: gate.connect,
      });
      await until("the registration's marker", () => service.markersOf(user).length > 0);
      await until("the held tail answer", () => gate.heldAnswers("tail") === 1);
      gate.releaseAnswers("tail");
      return started;
    }

    async function begin(
      user: NativeSessionUser,
      options: {
        readonly periods: NativePeriods;
        readonly presence?: NativePresenceMetadata;
        readonly servers?: readonly string[];
        readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
      }
    ) {
      const clock = drivenClock(start);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const controls: AgentStreamControl[] = [];
      const session = await startSession({ cluster, user, clock, host, controls, ...options });
      sessions.push(session);
      return { clock, host, session, controls };
    }

    /** The presence entry of `user` under `instance`, its revision and value. */
    async function presence(user: NativeSessionUser, instance: string) {
      const kv = await new Kvm(harness).open(ENVOY_PRESENCE_BUCKET);
      const entry = await kv.get(envoyPresenceKey(user.sid, instance));
      return entry === null
        ? undefined
        : { revision: entry.revision, value: decodeEnvoyPresence(entry.string()) };
    }

    test("the heartbeat's tail check and the presence put come at their own periods of the injected clock and at no other time", async () => {
      const periods = nativePeriods({ heartbeatMs: 60_000, presenceMs: 45_000 });
      const { clock, controls } = await begin(BEAT, { periods });
      const first = await until("the presence put at the start", () =>
        presence(BEAT, "instance-1")
      );
      expect(first.value).toMatchObject({
        session_id: BEAT.sid,
        instance_missing: false,
        client_instance_id: "instance-1",
      });
      await until("the start's tail check", () => service.requestsOf("tail", BEAT).length === 1);
      clock.advance(periods.presenceMs - 1);
      await fence(harness, BEAT.sid, controls);
      expect(service.requestsOf("tail", BEAT)).toHaveLength(1);
      expect((await presence(BEAT, "instance-1"))?.revision).toBe(first.revision);
      clock.advance(1);
      await until(
        "the second presence put",
        async () => ((await presence(BEAT, "instance-1"))?.revision ?? 0) > first.revision
      );
      expect(service.requestsOf("tail", BEAT)).toHaveLength(1);
      clock.advance(periods.heartbeatMs - periods.presenceMs);
      await until(
        "the heartbeat's tail check",
        () => service.requestsOf("tail", BEAT).length === 2
      );
      expect(clock.now()).toBe(start + periods.heartbeatMs);
    });

    test("a client with no instance id puts its presence under the missing key, and no id is made up for it", async () => {
      const periods = nativePeriods();
      const { clientInstanceId: _dropped, ...noInstance } = PRESENCE;
      await begin(MISSING, { periods, presence: noInstance });
      const entry = await until("the presence put", () => presence(MISSING, ""));
      expect(entry.value).toMatchObject({ instance_missing: true, client_instance_id: "" });
      expect(envoyPresenceKey(MISSING.sid, "")).toBe(`${MISSING.sid}._`);
    });

    test("a catch-up answer counts as lost only once R has passed, and the next attempt goes from the durable cursor under a new id; an unavailable read is sent again after the interval it names on the injected clock, from the durable cursor under a new id", async () => {
      const answerWaitMs = nativePeriods().catchupAnswerWaitMs;
      // The interval the service's `unavailable` names. Neither the session's own unavailable
      // interval nor any other of its periods, so the read is sent again after the interval the
      // refusal names, and a wait of it on the clock is the retry's.
      const retryAfterMs = CATCHUP_UNAVAILABLE_RETRY_AFTER_MS;
      const periods = nativePeriods({
        heartbeatMs: 2 * answerWaitMs,
        presenceMs: 2 * answerWaitMs,
        unavailableRetryMs: 3 * retryAfterMs,
        hostRetryMs: 3 * retryAfterMs,
      });
      const copy = await storeCopy(cluster, harness, ANSWER, { label: "read" });
      // The first read's answer is lost on its way.
      const gate = connectionGate();
      gate.dropAnswer("catchup");
      const { clock, host, controls } = await beginAfterMarker(ANSWER, gate, periods);
      // The row times the retry of the `unavailable` it makes the service answer.
      rowDrivesRetries(clock);
      await until("the copy handled", () => shown(host, ANSWER.sid).length === 1);
      // The registration's marker, stored after the copy, is the activation point: passing it
      // moves mailbox_seq past the copy.
      const active = await positionWhen(
        harness,
        ANSWER,
        "the activation's position",
        (p) => p.mailbox_seq > copy.seq
      );
      await until("the read's answer lost", () => gate.droppedAnswers("catchup") === 1);
      expect(service.requestsOf("catchup", ANSWER)).toHaveLength(1);
      clock.advance(answerWaitMs - 1);
      await fence(harness, ANSWER.sid, controls);
      expect(service.requestsOf("catchup", ANSWER)).toHaveLength(1);
      // A read of the context's own that no replica takes holds the context's subject of the work
      // queue, so the service answers the next read `unavailable`.
      const outstanding = await holdQueueSubject(harness, plan, ANSWER);
      clock.advance(1);
      await until("the next attempt", () => service.requestsOf("catchup", ANSWER).length === 2);
      const [lost, next] = service.requestsOf("catchup", ANSWER);
      expect(next?.requestId).not.toBe(lost?.requestId);
      expect(next?.body).toMatchObject({ mailbox_seq: active.mailbox_seq });
      await until("the retry armed on the injected clock", () =>
        clock.pending().some((timer) => timer.ms === retryAfterMs)
      );
      expect(clock.pending()).toContainEqual({
        dueAt: clock.now() + retryAfterMs,
        ms: retryAfterMs,
      });
      expect(decodeCatchup("CatchupCatchupAnswer", next?.answer ?? "")).toMatchObject({
        request_id: next?.requestId,
        refusal: { code: "unavailable", retry_after_ms: retryAfterMs },
      });
      await outstanding.release();
      clock.advance(retryAfterMs - 1);
      await fence(harness, ANSWER.sid, controls);
      expect(service.requestsOf("catchup", ANSWER)).toHaveLength(2);
      clock.advance(1);
      await until(
        "the attempt after the interval",
        () => service.requestsOf("catchup", ANSWER).length === 3
      );
      const third = service.requestsOf("catchup", ANSWER)[2];
      expect(third?.body).toMatchObject({ mailbox_seq: active.mailbox_seq });
      expect([lost?.requestId, next?.requestId]).not.toContain(third?.requestId);
      expect(shown(host, ANSWER.sid)).toEqual([copy.digest]);
    });

    test("an answer naming an ended attempt's request id changes nothing, on that attempt's own reply or on the pending attempt's, and the first answer of the expected type naming the pending attempt's id ends it", async () => {
      const answerWaitMs = nativePeriods().catchupAnswerWaitMs;
      // No heartbeat or presence put falls due while the row moves the clock by R three times.
      const periods = nativePeriods({
        heartbeatMs: 10 * answerWaitMs,
        presenceMs: 10 * answerWaitMs,
      });
      const copy = await storeCopy(cluster, harness, LATE, { label: "late" });
      // The first attempt's answer is held on its way, and the service serves a later read
      // meanwhile.
      const gate = connectionGate();
      gate.holdAnswer("catchup");
      const { clock, host, session, controls } = await beginAfterMarker(LATE, gate, periods);
      await until("the copy handled", () => shown(host, LATE.sid).length === 1);
      // The first read's frames brought the copy and the registration's marker after it, which
      // activates the context and moves mailbox_seq to it.
      await positionWhen(harness, LATE, "the marker passed", (p) => p.mailbox_seq > copy.seq);
      await until("the first attempt's answer held", () => gate.heldAnswers("catchup") === 1);
      const first = service.requestsOf("catchup", LATE)[0];
      const identity = await cluster.mailboxStreamId();
      // No replica takes the next attempt's read meanwhile, so the service has not answered it.
      const paused = await pauseQueue(harness, plan);
      clock.advance(answerWaitMs);
      await until("the next attempt", () => service.requestsOf("catchup", LATE).length === 2);
      const second = service.requestsOf("catchup", LATE)[1];
      // The export takes one answer per request: one published on the reply the service stored
      // with the next attempt's read is the answer the session gets for that attempt.
      const queued = await until("the next attempt's read queued", async () => {
        const request = await queuedRequest(harness, plan, LATE);
        return request?.request?.request_id === second?.requestId && request;
      });
      harness.publish(
        queued.reply_subject,
        encodeCatchup("CatchupCatchupAnswer", {
          request_id: first?.requestId ?? "",
          result: {
            mailbox_stream_id: identity,
            tail_seq: copy.seq,
            tail_at: formatNatsTimeStamp(BigInt(CATCHUP_START_MS) * 1_000_000n),
            last_frame_seq: copy.seq,
            gap: null,
            bound_ended: false,
          },
        })
      );
      await until(
        "the answer naming the first attempt dropped",
        () => session.counters().inbox.wrong_request_id === 1
      );
      // The next attempt goes from the durable cursor, the marker, so it reads nothing again.
      const position = await readPosition(harness, LATE);
      const unpending = session.counters().inbox.no_pending_request;
      // The first attempt's own answer reaches its reply, on which no request waits any more.
      gate.releaseAnswers("catchup");
      await until(
        "the first attempt's late answer dropped",
        () => session.counters().inbox.no_pending_request === unpending + 1
      );
      // The service runs the next attempt's read, whose answer finds that reply answered.
      await paused.resume();
      await until(
        "the next attempt's read run",
        async () => (await queuedRequest(harness, plan, LATE)) === undefined
      );
      await fence(harness, LATE.sid, controls);
      expect(service.requestsOf("catchup", LATE)).toHaveLength(2);
      expect(shown(host, LATE.sid)).toEqual([copy.digest]);
      expect(await readPosition(harness, LATE)).toEqual(position);
      // Neither answer ended the pending attempt: it counts as lost only once R has passed.
      clock.advance(answerWaitMs - 1);
      await fence(harness, LATE.sid, controls);
      expect(service.requestsOf("catchup", LATE)).toHaveLength(2);
      clock.advance(1);
      await until("the third attempt", () => service.requestsOf("catchup", LATE).length === 3);
      const third = service.requestsOf("catchup", LATE)[2];
      expect(new Set([first, second, third].map((request) => request?.requestId)).size).toBe(3);
      expect(second?.body).toMatchObject({ mailbox_seq: position?.position.mailbox_seq });
      expect(third?.body).toMatchObject({ mailbox_seq: position?.position.mailbox_seq });
      // The third attempt is answered once: that answer ends it, and R on no attempt follows.
      await requestsAnswered(clock, periods);
      clock.advance(answerWaitMs);
      await fence(harness, LATE.sid, controls);
      expect(service.requestsOf("catchup", LATE)).toHaveLength(3);
      expect(shown(host, LATE.sid)).toEqual([copy.digest]);
    });

    test("an attempt whose frame chain breaks ends there: the next goes from the durable cursor under a new id, and the broken attempt's answer, arriving after it, changes nothing", async () => {
      const periods = nativePeriods();
      const gate = connectionGate();
      const { clock, host, session, controls } = await beginAfterMarker(BROKEN, gate, periods);
      await until("the first read", () => service.requestsOf("catchup", BROKEN).length === 1);
      await requestsAnswered(clock, periods);
      const before = await positionWhen(harness, BROKEN, "the activation", (p) => p.read_seq > 0);
      // Two copies whose republish is lost, so that only a read brings them.
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
      const stored: StoredCopy[] = [];
      try {
        stored.push(await storeCopy(cluster, harness, BROKEN, { label: "first" }));
        stored.push(await storeCopy(cluster, harness, BROKEN, { label: "second" }));
      } finally {
        await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
      }
      // The heartbeat's read loses its first frame on its way, so its next frame breaks the chain;
      // its answer is held on its way while the service serves the next read. The frame that
      // breaks the chain is held too, until the replica that ran the read has acknowledged it: the
      // service's queue holds one read of a context until then, and answers a read that meets it
      // `unavailable`.
      gate.dropFrame(stored[0]?.seq ?? 0);
      gate.holdFrame(stored[1]?.seq ?? 0);
      gate.holdAnswer("catchup");
      clock.advance(periods.heartbeatMs);
      await until("the broken read's answer held", () => gate.heldAnswers("catchup") === 1);
      await until(
        "the broken read acknowledged",
        async () => (await queuedRequest(harness, plan, BROKEN)) === undefined
      );
      expect(gate.releaseFrames()).toBe(1);
      await until("both copies handled", () => shown(host, BROKEN.sid).length === 2);
      expect(shown(host, BROKEN.sid)).toEqual(stored.map((copy) => copy.digest));
      expect(gate.droppedFrames).toEqual([stored[0]?.seq]);
      const reads = service.requestsOf("catchup", BROKEN);
      expect(reads).toHaveLength(3);
      const [, broken, next] = reads;
      expect(session.counters().frames.broken_chain).toBe(1);
      expect(next?.requestId).not.toBe(broken?.requestId);
      expect(broken?.body).toMatchObject({ mailbox_seq: before.mailbox_seq });
      expect(next?.body).toMatchObject({ mailbox_seq: before.mailbox_seq });
      // The next attempt is answered and every write is made: only the broken attempt's wait is on
      // the clock.
      await until(
        "the next attempt answered",
        () =>
          clock.pending().filter((timer) => timer.ms === periods.catchupAnswerWaitMs).length ===
            1 && !clock.pending().some((timer) => timer.ms === periods.requestTimeoutMs)
      );
      const last = stored[1]?.seq;
      await positionWhen(
        harness,
        BROKEN,
        "the second copy's position",
        (p) => p.mailbox_seq === last
      );
      const counters = session.counters();
      const position = await readPosition(harness, BROKEN);
      // The broken attempt's answer reaches its reply, which waits until R: once it is taken, no
      // request waits on the clock.
      expect(gate.releaseAnswers("catchup")).toBe(1);
      await requestsAnswered(clock, periods);
      await fence(harness, BROKEN.sid, controls);
      expect(session.counters()).toEqual(counters);
      expect(await readPosition(harness, BROKEN)).toEqual(position);
      expect(service.requestsOf("catchup", BROKEN)).toHaveLength(3);
      expect(shown(host, BROKEN.sid)).toEqual(stored.map((copy) => copy.digest));
    });

    test("on a reconnect the session confirms its subscriptions and asks a new tail answer at once, with no move of its clock, and dials with the periods' redial wait and the context inbox", async () => {
      const periods = nativePeriods({ reconnectMs: 250 });
      const urls = cluster.urls;
      // A cut connection, through a proxy to server 0, from which nats.js redials server 1.
      const proxy = await startStallProxy((urls[0] as string).replace(/^nats:\/\//, ""));
      try {
        const dialed: ConnectionOptions[] = [];
        const { clock, host } = await begin(RECONNECT, {
          periods,
          servers: [proxy.url, urls[1] as string],
          connect: (options) => {
            dialed.push(options);
            return connect(options);
          },
        });
        expect(dialed[0]).toMatchObject({
          reconnectTimeWait: periods.reconnectMs,
          inboxPrefix: sessionReplyPrefix(RECONNECT.sid, RECONNECT.ctx),
        });
        const before = await storeCopy(cluster, harness, RECONNECT, { label: "before" });
        await until("the first copy handled", () => shown(host, RECONNECT.sid).length === 1);
        // The cut comes once no request is out: an answer the cut loses (the first copy's position
        // write, say) is waited for on the injected clock, which this row never moves from the
        // cut on, and the host gets its next copy only after that write. The replica that ran the
        // last read has acknowledged it too, so the read after the reconnect meets no read of the
        // context on the service's queue.
        await requestsAnswered(clock, periods);
        await until(
          "the last read acknowledged",
          async () => (await queuedRequest(harness, plan, RECONNECT)) === undefined
        );
        rowDrivesRetries(clock);
        const cutAt = clock.now();
        const tails = service.requestsOf("tail", RECONNECT).length;
        await proxy.close();
        await until(
          "the tail check after the reconnect",
          () => service.requestsOf("tail", RECONNECT).length === tails + 1
        );
        const after = await storeCopy(cluster, harness, RECONNECT, { label: "after" });
        await until(
          "the copy after the reconnect handled",
          () => shown(host, RECONNECT.sid).length === 2
        );
        expect(shown(host, RECONNECT.sid)).toEqual([before.digest, after.digest]);
        expect(clock.now()).toBe(cutAt);
        // The recovery ran on the connection's own events, the injected clock never moved, and no
        // module of the library arms a timer of its own (native-clock.test.ts reads their
        // sources).
      } finally {
        await proxy.close();
      }
    });
  }
);

// The watermark and the retention gap on the injected clock, with the catch-up stand-in, whose own
// clock a row moves: ts-v-merged-view names "a stand-in catch-up service whose tail responses carry
// its clock" for its watermark cases, and a stand-in that carries the gap for its retention gap
// cases.
describe.skipIf(!takesStandInRows)(
  "the native session's watermark and an answer's retention gap on the injected clock, on the catch-up stand-in",
  () => {
    const cluster = nativeCluster(clusterDirectory, { sessions: [WATERMARK, GAP] });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let catchup: CatchupStandIn;
    /** The catch-up stand-in's own clock, which neither a session nor a host reads. */
    let catchupNow = CATCHUP_START_MS;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        catchup = await catchupStandIn({
          connection: await store("catchup"),
          now: () => catchupNow,
        });
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
        await catchup?.close().catch(() => {});
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    async function begin(user: NativeSessionUser, periods: NativePeriods) {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const session = await startSession({ cluster, user, clock, host, periods });
      sessions.push(session);
      return { clock, host };
    }

    // A fully accounted read sets accounted_seq to its tail and accounted_at to the time the
    // catch-up service returned, in a write of its own whose outcome is accounted, and two fully
    // accounted reads within an hour write it once. accounted_at is the catch-up service's clock,
    // never the host's.
    test("a fully accounted read writes its tail and the time the catch-up service returned as the watermark, outcome accounted, keeping the position and the source; a second within an hour of the injected clock writes none, and one an hour on writes it again", async () => {
      const periods = nativePeriods();
      const at = (ms: number) => formatNatsTimeStamp(BigInt(ms) * 1_000_000n);
      const copy = await storeCopy(cluster, harness, WATERMARK, { label: "first" });
      const watch = await watchPosition(harness, WATERMARK);
      try {
        const { clock } = await begin(WATERMARK, periods);
        // The read that activates the context accounts through its registration marker, which the
        // stand-in stored after the copy.
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        const marker = await until("the registration marker", async () => {
          const last = await jsm.streams
            .getMessage(ENVOY_MAILBOXES_STREAM, {
              last_by_subj: sessionMailboxSubject(WATERMARK.sid, WATERMARK.ctx),
            })
            .catch(() => null);
          return last !== null && last.seq > copy.seq ? last.seq : undefined;
        });
        const handled = await until("the copy's write", () =>
          watch.writes.find((write) => write.mailbox_seq === copy.seq)
        );
        // The copy's write holds the registration answer's watermark, below the marker; the read's
        // own watermark comes in a write of its own after it.
        expect(handled.outcome).toBe("handled");
        expect(handled.accounted_seq).toBeLessThan(marker);
        const first = await until("the read's watermark", () =>
          watch.writes.find((write) => write.accounted_seq >= marker)
        );
        expect(first).toMatchObject({
          outcome: "accounted",
          mailbox_seq: marker,
          source_stream_id: SOURCE_STREAM,
          source_seq: 1,
        });
        // The catch-up service's own clock, not the injected one the session and its host read.
        expect(first.accounted_at).toBe(at(catchupNow));
        // The stream's tail moves; the heartbeat's read accounts for it within the hour and writes
        // no watermark, so the next copy's write still holds the first read's.
        await requestsAnswered(clock, periods);
        const filler = await storeCopy(cluster, harness, FILLER, { label: "tail" });
        const reads = catchup.requestsOf("catchup", WATERMARK).length;
        clock.advance(periods.heartbeatMs);
        await until(
          "the heartbeat's read",
          () => catchup.requestsOf("catchup", WATERMARK).length === reads + 1
        );
        await requestsAnswered(clock, periods);
        const second = await storeCopy(cluster, harness, WATERMARK, { label: "second" });
        const within = await until("the second copy's write", () =>
          watch.writes.find((write) => write.mailbox_seq === second.seq)
        );
        expect(within).toMatchObject({
          outcome: "handled",
          accounted_seq: first.accounted_seq,
          accounted_at: first.accounted_at,
        });
        expect(within.accounted_seq).toBeLessThan(filler.seq);
        // An hour on, a fully accounted read writes the watermark again, by itself, at the catch-up
        // service's time then.
        await requestsAnswered(clock, periods);
        catchupNow += HOUR_MS;
        const before = catchup.requestsOf("catchup", WATERMARK).length;
        clock.advance(periods.watermarkMinIntervalMs);
        await until(
          "the read an hour on",
          () => catchup.requestsOf("catchup", WATERMARK).length > before
        );
        const moved = await until("the watermark an hour on", () =>
          watch.writes.find((write) => write.accounted_seq >= second.seq)
        );
        expect(moved).toEqual({
          ...watch.writes[watch.writes.indexOf(moved) - 1],
          accounted_seq: moved.accounted_seq,
          accounted_at: moved.accounted_at,
          outcome: "accounted",
        });
        expect(moved).toMatchObject({ mailbox_seq: second.seq, source_seq: 1 });
        expect(moved.accounted_at).toBe(at(catchupNow));
      } finally {
        watch.stop();
      }
    });

    test("a read that returns no copy above the watermark reports the gap its answer carries, first_seq L + 1, and moves no mailbox_seq", async () => {
      const periods = nativePeriods();
      const copy = await storeCopy(cluster, harness, GAP, { label: "first" });
      const { clock, host } = await begin(GAP, periods);
      // The registration's marker, stored after the copy, activates the context and moves
      // mailbox_seq to it.
      const active = await positionWhen(
        harness,
        GAP,
        "the activation's position",
        (p) => p.mailbox_seq > copy.seq
      );
      await storeCopy(cluster, harness, FILLER, { label: "tail" });
      const { tail } = await mailboxesState(await jetstreamManager(harness, { checkAPI: false }));
      catchup.answerGap({ kind: "retention", first_seq: BigInt(tail + 1) });
      clock.advance(periods.heartbeatMs);
      const gap = await until("the answer's gap shown", () =>
        host.events().find((event) => event.item === "gap" && event.step === "effect")
      );
      expect(gap.key).toBe(
        `session ${sessionMailboxSubject(GAP.sid, GAP.ctx)} ${await cluster.mailboxStreamId()} retention ${tail + 1}`
      );
      const position = await until("the gap's position", async () => {
        const read = await readPosition(harness, GAP);
        return read?.position.outcome === "gap" ? read.position : undefined;
      });
      expect(position.mailbox_seq).toBe(active.mailbox_seq);
    });
  }
);
