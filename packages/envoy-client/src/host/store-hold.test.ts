import { afterEach, expect, jest, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { createStoreHold } from "./record-delivery";

const down = { kind: "unavailable", reason: "the store is down" } as const;
const up = { kind: "written" } as const;
const whole = <T>(work: Promise<T>): Promise<T> => work;

afterEach(() => void jest.useRealTimers());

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

test("a call that the store leaves open is an outage, and its answer ends it", async () => {
  jest.useFakeTimers();
  const told: string[] = [];
  const hold = createStoreHold({
    awaitRetry: () => Promise.reject(new Error("the call is still open")),
    refused: ({ reason }) => told.push(reason),
    answered: () => told.push("answered"),
  });
  const save = Promise.withResolvers<typeof up>();
  const asked: string[] = [];
  const ask = (name: string, answer: Promise<typeof up>) =>
    hold.ask(() => {
      asked.push(name);
      return answer;
    }, whole);
  const first = ask("first", save.promise);
  await turn();
  jest.advanceTimersByTime(4_000);
  expect({ told, waits: hold.waiting() }).toEqual({ told: [], waits: false });

  jest.advanceTimersByTime(56_000);
  const second = ask("second", Promise.resolve(up));
  await turn();
  expect({ asked, waits: hold.waiting() }).toEqual({ asked: ["first"], waits: true });
  expect(told).toHaveLength(12);
  expect(told.at(-1)).toBe("the store has not answered for 60 seconds");

  save.resolve(up);
  expect(await Promise.all([first, second])).toEqual([up, up]);
  expect(told.slice(12)).toEqual(["answered"]);
  expect(hold.waiting()).toBe(false);
});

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
