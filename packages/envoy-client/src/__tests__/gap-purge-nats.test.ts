/**
 * JetStream purge integration test for retention gap detection.
 *
 * Uses a real NATS server with JetStream to verify that stream purge
 * produces consumer_start values that trigger gap detection in
 * consumer-delivery.  The consumer-delivery itself is exercised with
 * real JetStream-derived values, not mocks.
 *
 * Run conditions:
 *   TESTNATS_SERVER_2_10_29  — path to a native nats-server ≥ 2.10
 *   or docker available on PATH
 *
 * The test is skipped when neither is available.
 */
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { connect, type JetStreamManager, type NatsConnection } from "nats";
import { createConsumerDelivery, deliverSubject } from "../consumer-delivery";
import type { ConsumerDeliverySnapshot, ConsumerGapNotice } from "../consumer-delivery";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "../../test/nats-server";

const SESSION = "ses_gap_purge_test";
const STREAM = "GAP_PURGE_TEST";
const SUBJECT = "gap.purge.>";

const directory = useNatsServerDirectory();
const server = natsServer(directory);

const canRun =
  !!process.env["TESTNATS_SERVER_2_10_29"] ||
  !!Bun.which("docker");

describe.skipIf(!canRun)("retention gap after real JetStream purge", () => {
  let nc: NatsConnection;
  let jsm: JetStreamManager;

  beforeAll(async () => {
    await server.start(natsHookDeadline(NATS_START_HOOK_MS));
    nc = await connect({ servers: [server.url], name: "gap-purge-test" });
    jsm = await nc.jetstreamManager();
    await jsm.streams.add({
      name: STREAM,
      subjects: [SUBJECT],
      retention: "limits" as never,
      storage: "memory" as never,
    });
  }, NATS_START_HOOK_MS);

  afterAll(async () => {
    await nc?.drain().catch(() => undefined);
    await server.stop(natsHookDeadline(NATS_STOP_HOOK_MS));
  }, NATS_STOP_HOOK_MS);

  test("purge sets first_seq above resume — gap told, restart retells until gapDisplayed", async () => {
    // Publish 10 messages so the stream has seq 1–10
    const js = nc.jetstream();
    for (let i = 0; i < 10; i++) {
      await js.publish("gap.purge.msg", new TextEncoder().encode(`msg-${i}`));
    }

    // Verify stream state before purge
    const infoBefore = await jsm.streams.info(STREAM);
    expect(infoBefore.state.messages).toBe(10);
    expect(infoBefore.state.first_seq).toBe(1);
    expect(infoBefore.state.last_seq).toBe(10);

    // Session's last-seen resume was seq 5
    const resumeSeq = 5;

    // Purge: remove all messages up to and including seq 8
    await jsm.streams.purge(STREAM, { seq: 9 }); // keeps seq 9+

    // Verify stream state after purge
    const infoAfter = await jsm.streams.info(STREAM);
    expect(infoAfter.state.first_seq).toBe(9);
    expect(infoAfter.state.messages).toBe(2); // seq 9 and 10

    // The listener would create a consumer starting at first_seq (9).
    // consumer_start = first_seq = 9, so floor = consumer_start - 1 = 8.
    // Session resume was at seq 5, which is below the floor.
    // This is the gap: messages 6, 7, 8 were purged.
    const consumerStart = infoAfter.state.first_seq;

    // --- Feed these real values into consumer-delivery ---

    const gaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];
    const resolvers: Array<{ resolve: () => void; reject: (e: unknown) => void }> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          const r = Promise.withResolvers<void>();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snap) => {
        persisted.push(snap);
        return true;
      },
      now: () => Date.now(),
    });

    // Restore with the session's last-seen resume
    delivery.restore({
      resume: { stream_id: STREAM, seq: resumeSeq },
      follows: {},
    });

    // Registration + answer with real JetStream purge values
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: consumerStart,
    });

    // Gap told: retention_gap
    expect(gaps).toHaveLength(1);
    expect(gaps[0]!.kind).toBe("retention_gap");
    expect(gaps[0]!.message).toContain("may be missing");
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined(); // not set until host ack

    // Host ack: sets gap_floor but gap_pending survives
    resolvers[0]!.resolve();
    await Promise.resolve();
    const floor = consumerStart - 1; // 8
    expect(delivery.snapshot().gap_floor).toBe(floor);
    expect(delivery.snapshot().gap_pending).toBe(true);

    // --- Restart BEFORE display: gap retold ---
    const snap1 = delivery.snapshot();
    expect(snap1.gap_pending).toBe(true);
    expect(snap1.gap_floor).toBe(floor);

    const r1Gaps: ConsumerGapNotice[] = [];
    const restart1 = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          r1Gaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => Date.now(),
    });
    restart1.restore(snap1);
    restart1.registration();
    restart1.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: consumerStart,
    });
    expect(r1Gaps).toHaveLength(1);
    expect(r1Gaps[0]!.kind).toBe("retention_gap");

    // --- Confirm display, then restart: gap NOT retold ---
    delivery.gapDisplayed();
    const snap2 = delivery.snapshot();
    expect(snap2.gap_pending).toBeUndefined();
    expect(snap2.gap_floor).toBe(floor);

    const r2Gaps: ConsumerGapNotice[] = [];
    const restart2 = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          r2Gaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => Date.now(),
    });
    restart2.restore(snap2);
    restart2.registration();
    restart2.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: consumerStart,
    });
    // Same floor, gap_pending was false → no retell
    expect(r2Gaps).toHaveLength(0);
  });

  test("full purge (all messages) with higher resume triggers gap", async () => {
    // Create a separate stream for this test
    const streamName = "GAP_PURGE_FULL";
    const subject = "gap.full.>";
    await jsm.streams.add({
      name: streamName,
      subjects: [subject],
      retention: "limits" as never,
      storage: "memory" as never,
    });

    // Publish 5 messages
    const js = nc.jetstream();
    for (let i = 0; i < 5; i++) {
      await js.publish("gap.full.msg", new TextEncoder().encode(`msg-${i}`));
    }

    // Session resume at seq 3
    const resumeSeq = 3;

    // Full purge: remove all messages
    await jsm.streams.purge(streamName);

    const info = await jsm.streams.info(streamName);
    // After full purge, first_seq = last_seq + 1 = 6
    expect(info.state.messages).toBe(0);
    const consumerStart = info.state.first_seq; // 6

    // Feed into consumer-delivery
    const gaps: ConsumerGapNotice[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => Date.now(),
    });

    delivery.restore({
      resume: { stream_id: streamName, seq: resumeSeq },
      follows: {},
    });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: streamName,
      gap: true,
      consumer_start: consumerStart,
    });

    // Gap told: floor = consumerStart - 1 = 5
    expect(gaps).toHaveLength(1);
    expect(gaps[0]!.kind).toBe("retention_gap");
    expect(delivery.snapshot().gap_floor).toBe(consumerStart - 1);
  });

  test("no gap when resume is at or above stream floor", async () => {
    const streamName = "GAP_PURGE_NO_GAP";
    const subject = "gap.nogap.>";
    await jsm.streams.add({
      name: streamName,
      subjects: [subject],
      retention: "limits" as never,
      storage: "memory" as never,
    });

    const js = nc.jetstream();
    for (let i = 0; i < 5; i++) {
      await js.publish("gap.nogap.msg", new TextEncoder().encode(`msg-${i}`));
    }

    // Purge up to seq 3
    await jsm.streams.purge(streamName, { seq: 4 });
    const info = await jsm.streams.info(streamName);
    expect(info.state.first_seq).toBe(4);
    const consumerStart = info.state.first_seq; // 4

    // Session resume at seq 4 (at the floor, no gap)
    const gaps: ConsumerGapNotice[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => Date.now(),
    });

    delivery.restore({
      resume: { stream_id: streamName, seq: consumerStart - 1 },
      follows: {},
    });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: streamName,
      gap: false,
      consumer_start: consumerStart,
    });

    // No gap when resume is at floor
    expect(gaps).toHaveLength(0);
    expect(delivery.snapshot().gap_pending).toBeUndefined();
  });
});
