import { expect, test } from "bun:test";
import { setImmediate as turn } from "node:timers/promises";
import { until } from "@legion/test-fixtures/wait";
import { manualClock } from "./manual-clock";

const clockAtZero = () => manualClock({ start: 0 });

test("an advance lets a full microtask chain arm an earlier timer before firing", async () => {
  const clock = clockAtZero();
  const times: number[] = [];
  clock.setTimer(10, () => times.push(clock.now()));
  const armed = (async () => {
    for (let n = 0; n < 50; n += 1) await null;
    clock.setTimer(0, () => times.push(clock.now()));
  })();
  await clock.advance(10);
  await armed;
  expect(times).toEqual([0, 10]);
});

test("a timer armed by a real step wakes an owned drive", async () => {
  const clock = clockAtZero();
  let ended = false;
  const driven = clock.advanceUntil("the owner to settle", () => ended, {
    within: 1000,
    owner: "a",
  });
  await until("the owned drive to wait", () => clock.waiting().includes("owner a"));
  setTimeout(
    () =>
      clock.setTimer(
        200,
        () => {
          ended = true;
        },
        { name: "step", owner: "a" }
      ),
    30
  );
  const armed = await clock.armed("step", { owner: "a", due: 200 });
  await driven;
  expect(clock.now()).toBe(200);
  expect(armed.owner).toBe("a");
});

test("an owned drive holds time through the owner's real step", async () => {
  const clock = clockAtZero();
  const times: number[] = [];
  let done = false;
  clock.setTimer(
    1000,
    () => {
      times.push(clock.now());
      setTimeout(
        () =>
          clock.setTimer(
            2000,
            () => {
              times.push(clock.now());
              done = true;
            },
            { owner: "answer" }
          ),
        30
      );
    },
    { owner: "answer" }
  );
  clock.setTimer(2500, () => times.push(clock.now()));
  await clock.advance(10_000, { owner: "answer", done: () => done });
  expect(times).toEqual([1000, 2500, 3000]);
});

test("an advance waits for the store and a second driver cannot move the clock", async () => {
  let open = true;
  const clock = manualClock({ start: 0, storeCalls: () => (open ? ["append"] : []) });
  const first = clock.advance(100, { what: "the first drive" });
  await until("the advance to wait for the append", () => clock.waiting().includes("append"));
  expect(clock.now()).toBe(0);
  await expect(clock.advance(200)).rejects.toThrow(
    "the row already drives the clock: the first drive"
  );
  expect(clock.since(clock.mark())).toEqual({ armed: [], fired: [] });
  open = false;
  await first;
  expect(clock.now()).toBe(100);
});

test("owner and arming acknowledgements distinguish two sessions with the same timer name", async () => {
  const clock = clockAtZero();
  const first = clock.scope("s1");
  const second = clock.scope("s2");
  let closedFirst = false;
  const mark = clock.mark();
  second.setTimer(
    9000,
    () => {
      throw new Error("s2 closed before its drive");
    },
    { name: "late answers", owner: "late close" }
  );
  first.setTimer(
    5000,
    () => {
      closedFirst = true;
    },
    { name: "late answers", owner: "late close" }
  );
  expect(await clock.armed("late answers", { owner: "s1/late close" })).toMatchObject({
    due: 5000,
  });
  await clock.advanceUntil("s1 to close", () => closedFirst, {
    within: 9000,
    owner: "s1/late close",
  });
  expect(clock.now()).toBe(5000);
  expect(clock.pending().map(({ owner }) => owner)).toEqual(["s2/late close"]);
  expect(clock.since(mark).armed.map(({ due }) => due)).toEqual([9000, 5000]);
  expect(clock.since(mark).fired.map(({ due }) => due)).toEqual([5000]);
});

test("a store context violation remains visible after its throw is caught", async () => {
  let current: string | undefined = "append";
  const clock = manualClock({ start: 0, storeCall: () => current });
  expect(() => clock.setTimer(5, () => undefined, { name: "retry" })).toThrow(
    "append armed retry (5 ms)"
  );
  current = undefined;
  expect(clock.pending()).toEqual([]);
  expect(clock.violations()).toHaveLength(1);
  await expect(clock.advance(100)).rejects.toThrow("append armed retry (5 ms)");
});

test("a deadline with a later owned timer ends the drive and names its unmet fact", async () => {
  const clock = clockAtZero();
  clock.setTimer(
    10,
    () => {
      throw new Error("a timer beyond the target fired");
    },
    { owner: "stop" }
  );
  await expect(
    clock.advanceUntil("the session to end", () => false, { within: 9, owner: "stop" })
  ).rejects.toThrow("the session to end");
  await turn();
  expect(clock.now()).toBe(9);
});
