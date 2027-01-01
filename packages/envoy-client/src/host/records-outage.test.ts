import { afterEach, expect, jest, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { manualClock } from "../../test/manual-clock";
import { createStoreHold } from "./record-delivery";
import type { Unavailable } from "./records";
import { recordsOutage } from "./records-outage";

const PLACE = "/state/records.jsonl";
const DOWN = { kind: "unavailable", reason: "the disk is full" } as const;
const UP = { kind: "found" } as const;
const DAMAGED = { ...DOWN, damaged: true } as const;
const LOST = { ...DOWN, lost: true } as const;
const MINUTE = 60_000;
const UNAVAILABLE = expect.stringContaining("Envoy inbound unavailable");
const RESTORED = expect.stringContaining("Envoy inbound restored");

afterEach(() => {
  jest.useRealTimers();
});

function tellerOnClock() {
  let clock = 0;
  let isStopping = false;
  const told: string[] = [];
  const outage = recordsOutage({
    show: (text) => told.push(text),
    stopping: () => isStopping,
    now: () => clock,
  });
  return {
    outage,
    told,
    refusedAt(ms: number, askedAt?: number, answer: Unavailable = DOWN): number {
      clock = ms;
      outage.refused(answer, PLACE, askedAt);
      return told.length;
    },
    openRefusedAt(ms: number): number {
      clock = ms;
      outage.openRefused(DOWN, PLACE);
      return told.length;
    },
    messageAt(ms: number) {
      clock = ms;
      const message = Promise.withResolvers<void>();
      outage.waits(message.promise);
      return message;
    },
    stop(stopping = true) {
      isStopping = stopping;
    },
  };
}

test("the record outage notice appears one millisecond after a minute on its own clock", async () => {
  const clock = manualClock({ start: 100 });
  const notices: string[] = [];
  const outage = recordsOutage({
    stopping: () => false,
    show: (text) => notices.push(text),
    clock,
    owner: "outage:test",
  });
  outage.openRefused(DOWN, PLACE);
  expect(clock.pending()).toContainEqual(
    expect.objectContaining({
      name: "records outage",
      owner: "outage:test",
      due: 60_101,
    })
  );
  try {
    await clock.advance(60_100);
    expect(notices).toEqual([]);
    await clock.advance(60_101);
    expect(notices).toEqual([UNAVAILABLE]);
  } finally {
    outage.close();
  }
});

test("what to do about an outage is told again once it changes, and not while it stays the same", () => {
  const teller = tellerOnClock();
  teller.messageAt(0);
  teller.refusedAt(0);
  expect(teller.refusedAt(MINUTE + 1, undefined, DAMAGED)).toBe(1);
  expect(teller.refusedAt(2 * MINUTE, undefined, DAMAGED)).toBe(1);
  expect(teller.refusedAt(3 * MINUTE, undefined, LOST)).toBe(2);
  expect(teller.refusedAt(4 * MINUTE)).toBe(2);
  expect(teller.refusedAt(5 * MINUTE, undefined, LOST)).toBe(2);
});

test.each([
  ["of a damaged file says to repair or remove it, and what a removal loses", true],
  ["of another refusal names no file to remove", false],
])("the notice %s", (_, isDamaged) => {
  const told: string[] = [];
  let clock = 0;
  const outage = recordsOutage({
    show: (text) => told.push(text),
    stopping: () => false,
    removalLoses: "the list of threads",
    now: () => clock,
  });
  const answer = isDamaged ? DAMAGED : DOWN;
  outage.openRefused(answer, PLACE);
  clock = MINUTE + 1;
  outage.openRefused(answer, PLACE);
  expect(told).toEqual([expect.stringContaining(PLACE)]);
  expect(told[0]?.includes("Repair it, or remove it")).toBe(isDamaged);
  expect(told[0]?.includes("A removal loses")).toBe(isDamaged);
  expect(told[0]?.includes("It also loses the list of threads.")).toBe(isDamaged);
});

test("an outage is told once a message has waited more than a minute in it, and never without one", () => {
  const teller = tellerOnClock();
  expect(teller.refusedAt(0)).toBe(0);
  expect(teller.refusedAt(10 * MINUTE)).toBe(0);
  teller.messageAt(11 * MINUTE);
  expect(teller.refusedAt(12 * MINUTE)).toBe(0);
  expect(teller.refusedAt(12 * MINUTE + 1)).toBe(1);
  expect(teller.refusedAt(30 * MINUTE)).toBe(1);
});

test("a message that was open before the outage waits from the outage on, and one that ended waits no more", async () => {
  const teller = tellerOnClock();
  const message = teller.messageAt(0);
  expect(teller.refusedAt(5 * MINUTE)).toBe(0);
  expect(teller.refusedAt(6 * MINUTE)).toBe(0);
  message.reject(new Error("the relay closed"));
  await turn();
  expect(teller.refusedAt(7 * MINUTE)).toBe(0);
});

test("each outage that is told is told as over once, and the next one has a minute of its own", () => {
  const teller = tellerOnClock();
  teller.messageAt(0);
  teller.refusedAt(0);
  teller.outage.answered();
  expect(teller.refusedAt(MINUTE + 1)).toBe(0);
  expect(teller.refusedAt(2 * MINUTE + 2)).toBe(1);
  teller.outage.answered();
  teller.outage.answered();
  expect(teller.told).toHaveLength(2);
  expect(teller.refusedAt(3 * MINUTE)).toBe(2);
  expect(teller.refusedAt(4 * MINUTE + 1)).toBe(3);
});

test("a session that is taken up again is told again of an outage that goes on, and of its end where only an earlier visit was told", () => {
  const goesOn = tellerOnClock();
  goesOn.messageAt(0);
  goesOn.refusedAt(0);
  expect(goesOn.refusedAt(2 * MINUTE)).toBe(1);
  goesOn.outage.sessionChanged();
  expect(goesOn.refusedAt(3 * MINUTE)).toBe(2);
  expect(goesOn.refusedAt(4 * MINUTE)).toBe(2);

  const isOver = tellerOnClock();
  isOver.messageAt(0);
  isOver.refusedAt(0);
  isOver.refusedAt(2 * MINUTE);
  isOver.outage.sessionChanged();
  isOver.outage.answered();
  expect(isOver.told).toEqual([UNAVAILABLE, RESTORED]);
});

test("each line names its outage by the time at which it began, also when it is told again after a return, and so does the end", () => {
  let clock = 0;
  const lines: { readonly isOver: boolean; readonly outage: number }[] = [];
  const outage = recordsOutage({
    show: (_, isOver, number) => lines.push({ isOver, outage: number }),
    stopping: () => false,
    now: () => clock,
  });
  const failAt = (ms: number, answer: Unavailable = DOWN): void => {
    clock = ms;
    outage.openRefused(answer, PLACE);
  };
  failAt(0);
  failAt(2 * MINUTE);
  failAt(3 * MINUTE, DAMAGED);
  outage.sessionChanged();
  failAt(4 * MINUTE, DAMAGED);
  outage.answered();
  failAt(5 * MINUTE);
  failAt(7 * MINUTE);
  outage.answered();
  expect(lines).toEqual([
    { isOver: false, outage: 0 },
    { isOver: false, outage: 0 },
    { isOver: false, outage: 0 },
    { isOver: true, outage: 0 },
    { isOver: false, outage: 5 * MINUTE },
    { isOver: true, outage: 5 * MINUTE },
  ]);
});

test("a start that fails for more than a minute is told without a message", () => {
  const teller = tellerOnClock();
  expect(teller.openRefusedAt(0)).toBe(0);
  expect(teller.openRefusedAt(MINUTE)).toBe(0);
  expect(teller.openRefusedAt(MINUTE + 1)).toBe(1);
  expect(teller.openRefusedAt(9 * MINUTE)).toBe(1);
});

test("a session that is not open is told neither of an outage nor of its end, and of the end once it is open again", () => {
  const early = tellerOnClock();
  early.openRefusedAt(0);
  early.stop();
  expect(early.openRefusedAt(2 * MINUTE)).toBe(0);
  const late = tellerOnClock();
  late.openRefusedAt(0);
  expect(late.openRefusedAt(2 * MINUTE)).toBe(1);
  late.stop();
  late.outage.answered();
  expect(late.told).toHaveLength(1);
  late.stop(false);
  late.outage.answered();
  expect(late.told).toHaveLength(2);
  expect(late.told[1]).toContain("Envoy inbound restored");
});

test.each([4_000, 5_000])(
  "a first refusal after %d ms counts from the unanswered question",
  (delay) => {
    const teller = tellerOnClock();
    teller.messageAt(0);
    expect(teller.refusedAt(delay, 0)).toBe(0);
    expect(teller.refusedAt(MINUTE, 0)).toBe(0);
    expect(teller.refusedAt(MINUTE + 1, 0)).toBe(1);
  }
);

test("a successful open restores an outage after its failed opening runtime closed", () => {
  const { openRefusedAt, outage, told } = tellerOnClock();
  openRefusedAt(0);
  expect(openRefusedAt(MINUTE + 1)).toBe(1);
  outage.close();
  outage.answered();
  expect(told).toHaveLength(2);
  expect(told[1]).toContain("Envoy inbound restored");
  outage.answered();
  expect(told).toHaveLength(2);
  outage.close();
});

test.each([
  ["runs on", false],
  ["was left at the close", true],
] as const)(
  "a failed start that closed before the minute and had no later try, in a session that %s",
  (_label, leaves) => {
    jest.useFakeTimers();
    const told: string[] = [];
    let clock = 0;
    let isStopping = false;
    const outage = recordsOutage({
      show: (text) => told.push(text),
      stopping: () => isStopping,
      now: () => clock,
    });
    const advance = (ms: number): void => {
      clock += ms;
      jest.advanceTimersByTime(ms);
    };
    try {
      outage.openRefused(DOWN, PLACE);
      advance(45_000);
      outage.openRefused(DOWN, PLACE);
      isStopping = leaves;
      outage.close();
      isStopping = false;
      advance(15_001);
      outage.answered();
      const notices = leaves ? [] : ["Envoy inbound unavailable", "Envoy inbound restored"];
      expect(told).toEqual(notices.map((notice) => expect.stringContaining(notice)));
    } finally {
      outage.close();
      jest.useRealTimers();
    }
  }
);

test("one unanswered save tells the held conversation after a minute without another refusal", async () => {
  jest.useFakeTimers();
  const told: string[] = [];
  const waiting = Promise.withResolvers<void>();
  let clock = 0;
  const outage = recordsOutage({
    show: (text) => told.push(text),
    stopping: () => false,
    now: () => clock,
  });
  try {
    outage.waits(waiting.promise);
    outage.refused(DOWN, PLACE);
    clock = MINUTE;
    jest.advanceTimersByTime(MINUTE);
    expect(told).toEqual([]);
    clock += 1;
    jest.advanceTimersByTime(1);
    expect(told).toHaveLength(1);
    expect(told[0]).toContain("Envoy inbound unavailable");
    jest.advanceTimersByTime(MINUTE);
    expect(told).toHaveLength(1);
    outage.answered();
    expect(told).toHaveLength(2);
    expect(told[1]).toContain("Envoy inbound restored");
    waiting.resolve();
    await turn();
  } finally {
    outage.close();
    jest.useRealTimers();
  }
});

const seconds = (count: number): void => {
  for (let passed = 0; passed < count; passed += 1) jest.advanceTimersByTime(1_000);
};

async function outageEndedBesideOpenQuestion() {
  jest.useFakeTimers();
  const told: string[] = [];
  const outage = recordsOutage({ show: (text) => told.push(text), stopping: () => false });
  const hold = createStoreHold({
    awaitRetry: async () => undefined,
    refused: (answer, askedAt) => outage.refused(answer, PLACE, askedAt),
    answered: outage.answered,
  });
  const ask = () => {
    const first = Promise.withResolvers<typeof UP | typeof DOWN>();
    const answers = [first.promise];
    const question = (): Promise<typeof UP | typeof DOWN> => answers.shift() ?? Promise.resolve(UP);
    return { answer: first.resolve, done: hold.ask(question, (work) => work) };
  };
  outage.waits(Promise.withResolvers<void>().promise);
  const ended = ask();
  const open = ask();
  seconds(61);
  ended.answer(UP);
  await ended.done;
  return { told, open };
}

test.each([
  ["is answered ten seconds later", 10, UP],
  ["is refused at once and answered at its next try", 0, DOWN],
] as const)(
  "a question that was open when an outage ended and %s does not tell it again",
  async (_label, later, answer) => {
    const { told, open } = await outageEndedBesideOpenQuestion();
    seconds(later);
    open.answer(answer);
    await open.done;
    expect(told).toEqual([UNAVAILABLE, RESTORED]);
  }
);

test("a question that stays open after an outage ended is told a minute after that end", async () => {
  const { told, open } = await outageEndedBesideOpenQuestion();
  seconds(60);
  expect(told).toEqual([UNAVAILABLE, RESTORED]);
  seconds(1);
  expect(told).toEqual([UNAVAILABLE, RESTORED, UNAVAILABLE]);
  open.answer(UP);
  await open.done;
  expect(told).toEqual([UNAVAILABLE, RESTORED, UNAVAILABLE, RESTORED]);
});
