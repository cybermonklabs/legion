import { expect } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { agentSubject, LISTENER_CALL_TIMEOUT_MS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import {
  CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS,
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  JSON_SEQUENCE_MAX,
} from "@legion/contracts/envoy-native";
import { settled, until } from "@legion/test-fixtures/wait";
import { NOTIFICATIONS_STREAM } from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { otherDescribe as describe, otherTest as test } from "../../test/native/row-kinds";
import { envelopeBody } from "../../test/native/session-harness";
import type { CatchupClient, CatchupReply, ContextChangeReply } from "../native/catchup-client";
import {
  NATIVE_PERIOD_DEFAULTS,
  NATIVE_TIMER_MAX_MS,
  type NativePeriodName,
  nativePeriods,
  systemClock,
  WATERMARK_MIN_INTERVAL_MS,
} from "../native/clock";
import { randomId128 } from "../native/ids";
import type { ContextInbox } from "../native/inbox";
import { NativeSends } from "../native/publish";
import { retireContext } from "../native/session-end";

describe("the native periods", () => {
  test("default to the contracts' timings, R at 30 minutes and the watermark at one hour", () => {
    expect<Readonly<Record<NativePeriodName, number>>>(nativePeriods()).toEqual({
      heartbeatMs: SESSION_HEARTBEAT_MS,
      presenceMs: SESSION_HEARTBEAT_MS,
      catchupAnswerWaitMs: CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS,
      unavailableRetryMs: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
      reconnectMs: 2_000,
      requestTimeoutMs: LISTENER_CALL_TIMEOUT_MS,
      reservationWaitMs: LISTENER_CALL_TIMEOUT_MS,
      hostRetryMs: CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
      hostAnswerWaitMs: SESSION_HEARTBEAT_MS,
      watermarkMinIntervalMs: WATERMARK_MIN_INTERVAL_MS,
    });
    expect(nativePeriods().catchupAnswerWaitMs).toBe(30 * 60 * 1000);
    expect(nativePeriods().watermarkMinIntervalMs).toBe(60 * 60 * 1000);
    expect(Object.keys(NATIVE_PERIOD_DEFAULTS).sort()).toEqual(Object.keys(nativePeriods()).sort());
  });

  test("take an override and keep every other default", () => {
    const periods = nativePeriods({ heartbeatMs: 5, catchupAnswerWaitMs: 7 });
    expect(periods.heartbeatMs).toBe(5);
    expect(periods.catchupAnswerWaitMs).toBe(7);
    expect(periods.presenceMs).toBe(SESSION_HEARTBEAT_MS);
    expect(Object.isFrozen(periods)).toBe(true);
  });

  test("refuse a period that no timer can keep, a watermark under an hour and a misspelt name", () => {
    for (const ms of [0, -1, 1.5, Number.NaN, Number.POSITIVE_INFINITY, NATIVE_TIMER_MAX_MS + 1]) {
      expect(() => nativePeriods({ reconnectMs: ms })).toThrow(RangeError);
    }
    expect(() => nativePeriods({ watermarkMinIntervalMs: WATERMARK_MIN_INTERVAL_MS - 1 })).toThrow(
      /under one hour/
    );
    expect(
      nativePeriods({ watermarkMinIntervalMs: 2 * WATERMARK_MIN_INTERVAL_MS })
        .watermarkMinIntervalMs
    ).toBe(2 * WATERMARK_MIN_INTERVAL_MS);
    expect(() => nativePeriods({ heartbeat: 1 } as never)).toThrow(/no period/);
  });
});

describe("the system clock", () => {
  test("fires a timer, never fires a cancelled one, and reads a clock that does not move back", async () => {
    const fired: string[] = [];
    const cancel = systemClock.setTimer(0, () => fired.push("cancelled"));
    cancel();
    cancel();
    const { promise, resolve } = Promise.withResolvers<void>();
    systemClock.setTimer(1, () => {
      fired.push("kept");
      resolve();
    });
    await settled("the kept timer", promise);
    // setTimeout runs due timers in due order, so the cancelled one would have fired first.
    expect(fired).toEqual(["kept"]);
    const first = systemClock.now();
    expect(systemClock.now()).toBeGreaterThanOrEqual(first);
    expect(first).toBeGreaterThan(Date.UTC(2020, 0, 1));
  });

  test("refuses a wait setTimeout would cut short", () => {
    expect(() => systemClock.setTimer(NATIVE_TIMER_MAX_MS + 1, () => {})).toThrow(RangeError);
    expect(() => systemClock.setTimer(-1, () => {})).toThrow(RangeError);
  });
});

describe("the driven clock", () => {
  test("fires due waits in due order, ties in arm order, each at its own due time", () => {
    const clock = drivenClock(1_000);
    const fired: string[] = [];
    clock.setTimer(30, () => fired.push(`c@${clock.now()}`));
    clock.setTimer(10, () => fired.push(`a@${clock.now()}`));
    clock.setTimer(10, () => fired.push(`b@${clock.now()}`));
    const cancel = clock.setTimer(20, () => fired.push("cancelled"));
    cancel();
    clock.advance(25);
    expect(fired).toEqual(["a@1010", "b@1010"]);
    expect(clock.now()).toBe(1_025);
    expect(clock.pending()).toEqual([{ dueAt: 1_030, ms: 30 }]);
    clock.advance(5);
    expect(fired).toEqual(["a@1010", "b@1010", "c@1030"]);
    expect(clock.pending()).toEqual([]);
  });

  test("fires within one move a wait that a fired wait armed", () => {
    const clock = drivenClock();
    const fired: number[] = [];
    clock.setTimer(10, () => {
      fired.push(clock.now());
      clock.setTimer(10, () => fired.push(clock.now()));
    });
    clock.advance(60 * 60 * 1000);
    expect(fired).toEqual([10, 20]);
  });
});

// A retry refusal's `retry_after_ms` may run to JSON_SEQUENCE_MAX. The driven clock refuses a wait
// past NATIVE_TIMER_MAX_MS as the system clock does, so a wait armed uncut fails these rows.
describe("a wait an answer names past the longest timer", () => {
  const retry = {
    refusal: { code: "unavailable", retry_after_ms: JSON_SEQUENCE_MAX },
  } as const;

  /** Waits until `clock` holds a wait, ending at once with the error `work` rejects with. */
  async function waitArmed(clock: DrivenClock, work: Promise<unknown>): Promise<void> {
    await until("the wait before the retry", async () => {
      await Promise.race([work, Promise.resolve()]);
      return clock.pending().length > 0;
    });
  }

  test("a retirement is sent again after the longest timer", async () => {
    const clock = drivenClock();
    const change = randomId128();
    const retired = {
      change,
      seq: 7,
      registration_seq: 5,
      registration_stream: "f".repeat(64),
      watermark: { seq: 0, at: "2026-12-12T00:00:00Z" },
    };
    const refused = {
      refusal: { change, refused: "unavailable", retry_after_ms: JSON_SEQUENCE_MAX },
    } as const;
    const replies: ContextChangeReply<"retire">[] = [refused, { result: retired }];
    const retiring = retireContext(
      {
        context: "ctx",
        clock,
        newRequestId: () => randomId128(),
        newChangeId: () => change,
        retire: async () => ({ type: "answer", value: replies.shift() ?? refused }),
        recheck: async () => false,
        close: async () => {},
        suspend: async () => {},
      },
      "report"
    );
    await waitArmed(clock, retiring);
    expect(clock.pending()).toEqual([{ dueAt: NATIVE_TIMER_MAX_MS, ms: NATIVE_TIMER_MAX_MS }]);
    clock.advance(NATIVE_TIMER_MAX_MS);
    expect(await settled("the retirement", retiring)).toMatchObject({
      retired: true,
      attempts: [{ sentAt: 0 }, { sentAt: NATIVE_TIMER_MAX_MS }],
    });
  });

  test("a counted send's settle is sent again after the longest timer", async () => {
    const clock = drivenClock();
    const settles: CatchupReply<"settle">[] = [retry, { result: { refunded: false } }];
    const client = {
      newRequestId: () => randomId128(),
      send: async (verb: string) => ({
        type: "answer",
        value:
          verb === "reserve"
            ? { result: { counted: true, instance: randomId128() } }
            : (settles.shift() ?? retry),
      }),
    } as unknown as CatchupClient;
    const inbox = {
      request: async () => ({
        type: "answer",
        value: { stream: NOTIFICATIONS_STREAM, seq: 1, duplicate: false },
      }),
    } as unknown as ContextInbox;
    const sends = new NativeSends({
      inbox,
      client,
      clock,
      periods: nativePeriods(),
      random: () => {},
      senderBudget: "rated",
      open: () => true,
    });
    const subject = agentSubject("INFRA", "sess-recipient");
    const prepared = sends.prepare(subject, envelopeBody(subject, "sess-sender"));
    if (prepared.type !== "prepared") throw new Error("the send's body was refused");
    const publishing = prepared.send.publish();
    await waitArmed(clock, publishing);
    expect(clock.pending()).toEqual([{ dueAt: NATIVE_TIMER_MAX_MS, ms: NATIVE_TIMER_MAX_MS }]);
    clock.advance(NATIVE_TIMER_MAX_MS);
    expect(await settled("the publish", publishing)).toEqual({
      type: "stored",
      stream: NOTIFICATIONS_STREAM,
      seq: 1,
      budget: { type: "settled", outcome: "stored", refunded: false },
    });
  });
});

test("no module of the native library reads a clock or arms a timer but the system clock", () => {
  const nativeDir = path.join(import.meta.dir, "../native");
  const files = [
    path.join(import.meta.dir, "../native.ts"),
    ...readdirSync(nativeDir).map((name) => path.join(nativeDir, name)),
  ];
  // A read of the clock or of a timer: `Date.now`, `performance.now`, a `new Date` given no
  // time, a `Date()` call (which reads the clock whatever it is given), and the arming or
  // clearing of a timeout or an interval.
  const direct =
    /\b(?:Date\.now|performance\.now|setTimeout|setInterval|clearTimeout|clearInterval)\b|\bnew\s+Date\b(?!\s*\(\s*[^\s)])|(?<!\bnew\s+)\bDate\s*\(/;
  for (const file of files) {
    let text = readFileSync(file, "utf8");
    if (path.basename(file) === "clock.ts") {
      const start = text.indexOf("export const systemClock");
      const end = text.indexOf("\n};\n", start);
      expect(start).toBeGreaterThan(0);
      text = text.slice(0, start) + text.slice(end);
    }
    const code = text.replace(/\/\*[\s\S]*?\*\/|\/\/.*$/gm, "");
    expect({ file: path.basename(file), reads: direct.exec(code)?.[0] }).toEqual({
      file: path.basename(file),
      reads: undefined,
    });
  }
});
