import { expect, test } from "bun:test";

import { oneTaskNotifications } from "./notify-scheduler";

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

test("queued counts the notifications waiting for a run, and a run that tells them leaves none", () => {
  const { runs, schedule } = heldScheduler();
  expect(schedule.queued()).toBe(0);
  schedule(() => undefined);
  schedule(() => undefined);
  expect(schedule.queued()).toBe(2);

  runs[0]();
  expect(schedule.queued()).toBe(0);
});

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
