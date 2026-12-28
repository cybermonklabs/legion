import { expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { createStoreHold } from "./record-delivery";

const down = { kind: "unavailable", reason: "the store is down" } as const;
const up = { kind: "written" } as const;
const whole = <T>(work: Promise<T>): Promise<T> => work;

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
