import { afterEach, expect, jest, setSystemTime, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { createStoreHold, createStoreSilence, isStartLate } from "./record-delivery";

const down = { kind: "unavailable", reason: "the store is down" } as const;
const up = { kind: "written" } as const;
const whole = <T>(work: Promise<T>): Promise<T> => work;

afterEach(() => {
  jest.useRealTimers();
  setSystemTime();
});

function heldStore() {
  const tries: (() => void)[] = [];
  const hold = createStoreHold({
    awaitRetry: () => new Promise<void>((resolve) => tries.push(resolve)),
  });
  const asked: string[] = [];
  let answers = false;
  return {
    hold,
    asked,
    answer() {
      answers = true;
    },
    async retry() {
      tries.shift()?.();
      await turn();
    },
    ask: (name: string, until: <T>(work: Promise<T>) => Promise<T> = whole) =>
      hold.ask(async () => {
        asked.push(name);
        return answers ? up : down;
      }, until),
  };
}

test("one caller asks for all while the store does not answer, and each goes on once it does", async () => {
  const store = heldStore();
  const first = store.ask("first");
  await turn();
  const others = [store.ask("second"), store.ask("third")];
  await store.retry();
  expect({ asked: store.asked, waits: store.hold.waiting() }).toEqual({
    asked: ["first", "first"],
    waits: true,
  });
  store.answer();
  await store.retry();
  expect(await Promise.all([first, ...others])).toEqual([up, up, up]);
  expect(store.asked).toEqual(["first", "first", "first", "second", "third"]);
  expect(store.hold.waiting()).toBe(false);
});

test("another caller asks when the one that asked is aborted, and the hold stays until an answer", async () => {
  const store = heldStore();
  const ended = Promise.withResolvers<never>();
  const first = store
    .ask("first", (work) => Promise.race([work, ended.promise]))
    .catch((error: unknown) => error);
  await turn();
  const second = store.ask("second");
  await turn();
  const gone = new Error("the message left");
  ended.reject(gone);
  expect(await first).toBe(gone);
  await turn();
  expect({ asked: store.asked, waits: store.hold.waiting() }).toEqual({
    asked: ["first", "second"],
    waits: true,
  });
  store.answer();
  await store.retry();
  await store.retry();
  expect(await second).toEqual(up);
  expect(store.hold.waiting()).toBe(false);
});

test.each(["never answers", "refuses after four seconds"] as const)(
  "a call that %s counts its outage from the question",
  async (mode) => {
    jest.useFakeTimers();
    const told: string[] = [];
    const origins: number[] = [];
    const hold = createStoreHold({
      awaitRetry: () => Promise.reject(new Error("the call is still open")),
      refused: ({ reason }, silentFrom) => {
        told.push(reason);
        origins.push(silentFrom);
      },
      answered: () => told.push("answered"),
    });
    const save = Promise.withResolvers<typeof up | typeof down>();
    const asked: string[] = [];
    const ask = (name: string, answer: Promise<typeof up | typeof down>) =>
      hold.ask(() => {
        asked.push(name);
        return answer;
      }, whole);
    const began = Date.now();
    const first = ask("first", save.promise).catch(() => down);
    await turn();
    jest.advanceTimersByTime(4_000);
    setSystemTime(new Date(began + 4_000));
    expect({ told, waits: hold.waiting() }).toEqual({ told: [], waits: false });
    if (mode === "refuses after four seconds") {
      save.resolve(down);
      await first;
      expect(origins).toEqual([began]);
      return;
    }

    jest.advanceTimersByTime(56_000);
    setSystemTime(new Date(began + 60_000));
    const second = ask("second", Promise.resolve(up));
    await turn();
    expect({ asked, waits: hold.waiting() }).toEqual({ asked: ["first"], waits: true });
    expect(told).toHaveLength(12);
    expect(told.at(-1)).toBe("the store has not answered for 60 seconds");
    expect(origins).toEqual(Array.from({ length: 12 }, () => began));
    expect(hold.silentMs(began + 10_000)).toBe(50_000);

    save.resolve(up);
    expect(await Promise.all([first, second])).toEqual([up, up]);
    expect(told.slice(12)).toEqual(["answered"]);
    expect(hold.waiting()).toBe(false);
  }
);

test("silence counts from the question, and calls that overlap count once", () => {
  let at = 0;
  const silence = createStoreSilence(() => at);
  const refusedAt = (time: number, askedAt: number): number => {
    at = time;
    return silence.refused(askedAt);
  };
  expect(refusedAt(5, 1)).toBe(1);
  at = 10;
  silence.answered();
  at = 11;
  expect([silence.msSince(0), silence.msSince(4)]).toEqual([9, 6]);

  expect(refusedAt(12, 8)).toBe(1);
  expect([silence.msSince(0), silence.msSince(11)]).toEqual([11, 1]);
  at = 14;
  silence.answered();
  expect(refusedAt(25, 20)).toBe(20);
  expect([silence.msSince(0), silence.msSince(13)]).toEqual([18, 6]);
});

function clockedHold() {
  const clock = { at: 0 };
  const starts: number[] = [];
  const hold = createStoreHold({
    awaitRetry: async () => undefined,
    refused: (_, silentFrom) => starts.push(silentFrom),
    now: () => clock.at,
  });
  const answersAt = (until: number) => {
    clock.at = until;
    return up;
  };
  return {
    clock,
    starts,
    hold,
    answersAt,
    async silence(from: number, until: number) {
      let isAsked = false;
      clock.at = from;
      await hold.ask(async () => {
        if (isAsked) return answersAt(until);
        isAsked = true;
        return down;
      }, whole);
    },
  };
}

test("the silence since a time holds only what lies after that time", async () => {
  const { hold, silence } = clockedHold();
  await silence(1_000, 4_000);
  await silence(6_000, 7_000);
  expect([0, 2_000, 6_500, 8_000].map(hold.silentMs)).toEqual([4_000, 3_000, 500, 0]);
});

test("the silence is counted for a caller that tells no refusal", async () => {
  let at = 0;
  const hold = createStoreHold({ awaitRetry: async () => undefined, now: () => at });
  await hold.ask(async () => {
    if (at > 0) return up;
    at = 3_000;
    return down;
  }, whole);
  expect(hold.silentMs(0)).toBe(3_000);
});

test("a question that is refused late counts the time that it shares with an earlier silence once", async () => {
  const { clock, starts, hold, answersAt, silence } = clockedHold();
  const late = Promise.withResolvers<typeof down>();
  let isAsked = false;
  clock.at = 1_000;
  const first = hold.ask(async () => {
    if (isAsked) return answersAt(6_000);
    isAsked = true;
    return late.promise;
  }, whole);
  await silence(2_000, 3_000);
  clock.at = 5_000;
  late.resolve(down);
  await first;
  expect(starts).toEqual([2_000, 1_000]);
  expect(hold.silentMs(0)).toBe(5_000);
});

test.each([
  [0, 59_999, false],
  [0, 60_000, true],
  [30_000, 29_999, false],
  [30_000, 30_000, true],
] as const)(
  "a command that waited %d ms before, and %d ms for a silent store, is late: %p",
  async (waitedMs, silentMs, isLate) => {
    const { hold, silence } = clockedHold();
    await silence(1_000, 1_000 + silentMs);
    expect(isStartLate(hold, { since: 1_000, waitedMs })).toBe(isLate);
    expect(isStartLate(hold, { since: 1_000 + silentMs, waitedMs })).toBe(false);
  }
);

test("a caller that leaves a call the store never answers lets the next one ask", async () => {
  jest.useFakeTimers();
  const hold = createStoreHold({ awaitRetry: () => Promise.reject(new Error("no retry")) });
  const ended = Promise.withResolvers<never>();
  const gone = new Error("the message left");
  const first = hold
    .ask(
      () => new Promise<typeof up>(() => undefined),
      (work) => Promise.race([work, ended.promise])
    )
    .catch((error: unknown) => error);
  await turn();
  jest.advanceTimersByTime(5_000);
  const second = hold.ask(async () => up, whole);
  await turn();
  expect(hold.waiting()).toBe(true);

  ended.reject(gone);
  expect(await first).toBe(gone);
  expect(await second).toEqual(up);
  expect(hold.waiting()).toBe(false);
});
