import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  decodeEnvoyPresence,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_PRESENCE_BUCKET,
  envoyPresenceKey,
  parseCanonicalTime,
  sessionMailboxSubject,
  sessionReplyPrefix,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  mailboxesState,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import {
  PRESENCE,
  readPosition,
  requestsAnswered,
  SOURCE_STREAM,
  sessionUser,
  startSession,
  storeCopy,
  watchPosition,
} from "../../test/native/session-harness";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline } from "../../test/nats-server";
import { startStallProxy } from "../../test/stall-proxy";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativePresenceMetadata } from "../native/presence";
import type { AgentStreamControl, NativeSession } from "../native/session";

// libs-v-handler-clocks' heartbeat, presence, catch-up and reconnect cases, and the watermark
// cases of this slice, every period on a clock the test drives: no row waits on a real period.
// Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-clocks.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");

const BEAT = sessionUser("sess-clocks-beat");
const MISSING = sessionUser("sess-clocks-missing");
const ANSWER = sessionUser("sess-clocks-answer");
const RECONNECT = sessionUser("sess-clocks-reconnect");
const WATERMARK = sessionUser("sess-clocks-watermark");
const GAP = sessionUser("sess-clocks-gap");
/** A mailbox no session reads, whose copies only move the stream's tail. */
const FILLER = sessionUser("sess-clocks-filler");

const CLOSE_MS = 5_000;
const START_MS = 1_800_000_000_000;

function shown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "copy" && event.step === "effect")
    .map((event) => event.key);
}

describe.skipIf(!nativeClusterEnabled)("the native session on the injected clock", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [BEAT, MISSING, ANSWER, RECONNECT, WATERMARK, GAP],
  });
  const open: NatsConnection[] = [];
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  const STOP_HOOK_MS = CLOSE_MS + NATS_STOP_HOOK_MS;

  beforeAll(async () => {
    const deadline = natsHookDeadline(NATS_START_HOOK_MS);
    await cluster.start(deadline);
    const store = async (user: "harness" | "catchup") => {
      const connection = await cluster.connectStore(user, {
        timeout: Math.max(1, deadline - performance.now()),
      });
      open.push(connection);
      return connection;
    };
    harness = await store("harness");
    catchup = await catchupStandIn({ connection: await store("catchup") });
  }, NATS_START_HOOK_MS);

  afterEach(async () => {
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  afterAll(async () => {
    const deadline = natsHookDeadline(STOP_HOOK_MS);
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await catchup?.close().catch(() => {});
    await Promise.all(open.map((connection) => connection.close().catch(() => {})));
    await cluster.stop(deadline);
  }, STOP_HOOK_MS);

  async function begin(
    user: NativeSessionUser,
    options: {
      readonly periods: NativePeriods;
      readonly presence?: NativePresenceMetadata;
      readonly servers?: readonly string[];
      readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
    }
  ) {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const controls: AgentStreamControl[] = [];
    const session = await startSession({ cluster, user, clock, host, controls, ...options });
    sessions.push(session);
    return { clock, host, session, controls };
  }

  function requests(verb: string, user: NativeSessionUser) {
    return catchup.requests.filter(
      (record) => record.verb === verb && record.sid === user.sid && record.ctx === user.ctx
    );
  }

  /** Waits until the session has taken every message sent to it before a `watch` sent now. */
  async function fence(user: NativeSessionUser, controls: AgentStreamControl[]): Promise<void> {
    const before = controls.length;
    harness.publish(
      agentStreamControlSubject(user.sid),
      JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "watch" })
    );
    await until("the fence's watch", () => controls.length > before);
  }

  /** The presence entry of `user` under `instance`, its revision and value. */
  async function presence(user: NativeSessionUser, instance: string) {
    const kv = await new Kvm(jetstream(harness)).open(ENVOY_PRESENCE_BUCKET);
    const entry = await kv.get(envoyPresenceKey(user.sid, instance));
    return entry === null
      ? undefined
      : { revision: entry.revision, value: decodeEnvoyPresence(entry.string()) };
  }

  test("the heartbeat's tail check and the presence put come at their own periods of the injected clock and at no other time", async () => {
    const periods = nativePeriods({ heartbeatMs: 60_000, presenceMs: 45_000 });
    const { clock, controls } = await begin(BEAT, { periods });
    const first = await until("the presence put at the start", () => presence(BEAT, "instance-1"));
    expect(first.value).toMatchObject({
      session_id: BEAT.sid,
      instance_missing: false,
      client_instance_id: "instance-1",
    });
    await until("the start's tail check", () => requests("tail", BEAT).length === 1);
    clock.advance(periods.presenceMs - 1);
    await fence(BEAT, controls);
    expect(requests("tail", BEAT)).toHaveLength(1);
    expect((await presence(BEAT, "instance-1"))?.revision).toBe(first.revision);
    clock.advance(1);
    await until(
      "the second presence put",
      async () => ((await presence(BEAT, "instance-1"))?.revision ?? 0) > first.revision
    );
    expect(requests("tail", BEAT)).toHaveLength(1);
    clock.advance(periods.heartbeatMs - periods.presenceMs);
    await until("the heartbeat's tail check", () => requests("tail", BEAT).length === 2);
    expect(clock.now()).toBe(START_MS + periods.heartbeatMs);
  });

  test("a client with no instance id puts its presence under the missing key, and no id is made up for it", async () => {
    const periods = nativePeriods();
    const { clientInstanceId: _dropped, ...noInstance } = PRESENCE;
    await begin(MISSING, { periods, presence: noInstance });
    const entry = await until("the presence put", () => presence(MISSING, ""));
    expect(entry.value).toMatchObject({ instance_missing: true, client_instance_id: "" });
    expect(envoyPresenceKey(MISSING.sid, "")).toBe(`${MISSING.sid}._`);
  });

  test("a catch-up answer counts as lost only once R has passed, and the next attempt goes from the durable cursor under a new id; an unavailable read is sent again after its interval", async () => {
    const answerWaitMs = nativePeriods().catchupAnswerWaitMs;
    const periods = nativePeriods({ heartbeatMs: 2 * answerWaitMs, presenceMs: 2 * answerWaitMs });
    const copy = await storeCopy(cluster, harness, ANSWER, { label: "read" });
    catchup.dropAnswer("catchup");
    const { clock, host, controls } = await begin(ANSWER, { periods });
    await until("the copy handled", () => shown(host, ANSWER.sid).length === 1);
    await until(
      "the copy's position",
      async () => (await readPosition(harness, ANSWER))?.position.mailbox_seq === copy.seq
    );
    expect(requests("catchup", ANSWER)).toHaveLength(1);
    clock.advance(answerWaitMs - 1);
    await fence(ANSWER, controls);
    expect(requests("catchup", ANSWER)).toHaveLength(1);
    catchup.refuse("catchup", { code: "unavailable", retry_after_ms: 1_000 });
    clock.advance(1);
    await until("the next attempt", () => requests("catchup", ANSWER).length === 2);
    const [lost, next] = requests("catchup", ANSWER).map((record) => record.request);
    expect(next?.request_id).not.toBe(lost?.request_id);
    expect(next).toMatchObject({ mailbox_seq: copy.seq });
    clock.advance(999);
    await fence(ANSWER, controls);
    expect(requests("catchup", ANSWER)).toHaveLength(2);
    clock.advance(1);
    await until("the attempt after the interval", () => requests("catchup", ANSWER).length === 3);
    expect(requests("catchup", ANSWER)[2]?.request).toMatchObject({ mailbox_seq: copy.seq });
    expect(shown(host, ANSWER.sid)).toEqual([copy.digest]);
  });

  test("on a reconnect the session confirms its subscriptions and asks a new tail answer at once, with no move of its clock, and dials with the periods' redial wait and the context inbox", async () => {
    const periods = nativePeriods({ reconnectMs: 250 });
    const urls = cluster.urls;
    // A cut connection, through a proxy to server 0, from which nats.js redials server 1.
    const proxy = await startStallProxy((urls[0] as string).replace(/^nats:\/\//, ""));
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
    // write, say) is waited for on the injected clock, which this row never moves, and the host
    // gets its next copy only after that write.
    await requestsAnswered(clock, periods);
    const tails = requests("tail", RECONNECT).length;
    await proxy.close();
    await until(
      "the tail check after the reconnect",
      () => requests("tail", RECONNECT).length === tails + 1
    );
    const after = await storeCopy(cluster, harness, RECONNECT, { label: "after" });
    await until(
      "the copy after the reconnect handled",
      () => shown(host, RECONNECT.sid).length === 2
    );
    expect(shown(host, RECONNECT.sid)).toEqual([before.digest, after.digest]);
    expect(clock.now()).toBe(START_MS);
    // The recovery ran on the connection's own events, the injected clock never moved, and no
    // module of the library arms a timer of its own (native-clock.test.ts reads their sources).
  });

  // libs-v-merged-view-ts watermark cases on the injected clock (libs-v-handler-clocks): "a fully
  // accounted read ... sets accounted_seq to L and accounted_at to the returned time", a write of
  // its own whose outcome is accounted, and "two fully accounted reads within an hour write the
  // watermark once"; accounted_at is the catch-up service's clock, never the host's.
  test("a fully accounted read writes its tail and the time the catch-up service returned as the watermark, outcome accounted, keeping the position and the source; a second within an hour of the injected clock writes none, and one an hour on writes it again", async () => {
    const periods = nativePeriods();
    const copy = await storeCopy(cluster, harness, WATERMARK, { label: "first" });
    const watch = await watchPosition(harness, WATERMARK);
    try {
      const { clock } = await begin(WATERMARK, { periods });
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
        mailbox_seq: copy.seq,
        source_stream_id: SOURCE_STREAM,
        source_seq: 1,
      });
      // The catch-up service's own clock, not the injected one the session and its host read.
      const accountedNs = parseCanonicalTime(first.accounted_at ?? "") ?? 0n;
      expect(Number(accountedNs / 1_000_000n)).toBeLessThan(START_MS - 24 * 60 * 60 * 1000);
      // The stream's tail moves; the heartbeat's read accounts for it within the hour and writes
      // no watermark, so the next copy's write still holds the first read's.
      await requestsAnswered(clock, periods);
      const filler = await storeCopy(cluster, harness, FILLER, { label: "tail" });
      const reads = requests("catchup", WATERMARK).length;
      clock.advance(periods.heartbeatMs);
      await until(
        "the heartbeat's read",
        () => requests("catchup", WATERMARK).length === reads + 1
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
      // An hour on, a fully accounted read writes the watermark again, by itself.
      await requestsAnswered(clock, periods);
      const before = requests("catchup", WATERMARK).length;
      clock.advance(periods.watermarkMinIntervalMs);
      await until("the read an hour on", () => requests("catchup", WATERMARK).length > before);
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
      expect(moved.accounted_at).not.toBe(first.accounted_at);
    } finally {
      watch.stop();
    }
  });

  test("a read that returns no copy above the watermark reports the gap its answer carries, first_seq L + 1, and moves no mailbox_seq", async () => {
    const periods = nativePeriods();
    const copy = await storeCopy(cluster, harness, GAP, { label: "first" });
    const { clock, host } = await begin(GAP, { periods });
    await until(
      "the copy's position",
      async () => (await readPosition(harness, GAP))?.position.mailbox_seq === copy.seq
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
    expect(position.mailbox_seq).toBe(copy.seq);
  });
});
