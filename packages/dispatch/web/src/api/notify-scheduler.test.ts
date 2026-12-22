import { expect, test } from "bun:test";

import { oneTaskNotifications } from "./notify-scheduler";

/** A scheduler whose runs wait in `runs` until the row starts one, and which keeps each error a
 *  notification threw in `reported`. */
function heldScheduler() {
  const runs: (() => void)[] = [];
  const reported: unknown[] = [];
  const schedule = oneTaskNotifications(
    (run) => {
      runs.push(run);
    },
    (error) => {
      reported.push(error);
    }
  );
  return { reported, runs, schedule };
}

test("notifications queued together ask for one run, which tells them all in queue order", () => {
  const { runs, schedule } = heldScheduler();
  const told: string[] = [];
  schedule(() => told.push("first"));
  schedule(() => told.push("second"));
  schedule(() => told.push("third"));
  expect(runs).toHaveLength(1);
  expect(told).toEqual([]);

  runs[0]();
  expect(told).toEqual(["first", "second", "third"]);
  expect(runs).toHaveLength(1);
});

// The test build's activity reading counts this (`api/query-activity.ts`): a notification queued
// and not yet told can still start a read.
test("queued counts the notifications waiting for a run, and a run that tells them leaves none", () => {
  const { runs, schedule } = heldScheduler();
  expect(schedule.queued()).toBe(0);
  schedule(() => undefined);
  schedule(() => undefined);
  expect(schedule.queued()).toBe(2);

  runs[0]();
  expect(schedule.queued()).toBe(0);
});

// The notification queued by the first one is queued before the run tells the second, and still
// waits for a run of its own.
test("a notification queued while a run tells is not told by it, and asks for a second run that tells it", () => {
  const { runs, schedule } = heldScheduler();
  const told: string[] = [];
  schedule(() => {
    told.push("first");
    schedule(() => told.push("queued while telling"));
  });
  schedule(() => told.push("second"));
  expect(runs).toHaveLength(1);

  runs[0]();
  expect(told).toEqual(["first", "second"]);
  expect(runs).toHaveLength(2);

  runs[1]();
  expect(told).toEqual(["first", "second", "queued while telling"]);
});

test("a notification that throws is reported, and the ones after it in its run are still told", () => {
  const { reported, runs, schedule } = heldScheduler();
  const told: string[] = [];
  const failure = new Error("an observer failed");
  schedule(() => told.push("before"));
  schedule(() => {
    throw failure;
  });
  schedule(() => told.push("after"));

  runs[0]();
  expect(told).toEqual(["before", "after"]);
  expect(reported).toHaveLength(1);
  expect(reported[0]).toBe(failure);
});

// The row reads the real event loop, since what it proves is where the default `later` puts a
// run: in a task of its own after the queuing one. The zero-delay timer it waits for was set after
// the run's, so it fires after it, and the row waits for no time to pass.
test("with the default timer, notifications are told in a later task, not in the queuing task or its microtasks", async () => {
  const told: string[] = [];
  const schedule = oneTaskNotifications();
  schedule(() => told.push("first"));
  schedule(() => told.push("second"));
  expect(told).toEqual([]);

  await Promise.resolve();
  expect(told).toEqual([]);

  const nextTask = Promise.withResolvers<void>();
  setTimeout(nextTask.resolve, 0);
  await nextTask.promise;
  expect(told).toEqual(["first", "second"]);
});
