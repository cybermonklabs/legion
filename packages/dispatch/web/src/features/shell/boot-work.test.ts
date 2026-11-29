import { afterEach, expect, jest, test } from "bun:test";

import { realClock, tick } from "../../__tests__/fake-clock";
import {
  BOOT_WORK_HOLD_MS,
  deferBootWork,
  firstScreenPainted,
  holdBootWork,
  laterShellWorkHeld,
  onLaterShellWork,
  releaseBootWork,
} from "./boot-work";

// The page's boot work (the headless Markdown renderer's chunks, `DeploymentResilience`) runs on
// the turn after it is asked for, unless a route whose first paint ends after the shell's holds it
// (the Evals tab's, dispatch://INFRA-2918, T33): then once the last hold goes, or a hold's time is
// out. The shell's later work, which the same hold holds, goes on sooner: once the holder says its
// first screen has painted.

afterEach(() => {
  for (const holder of ["tab", "other"]) releaseBootWork(holder);
  realClock();
});

test("with no hold the work runs on the next turn, and a cancel before then stops it", async () => {
  jest.useFakeTimers();
  const ran: string[] = [];
  deferBootWork(() => ran.push("warm"));
  const cancel = deferBootWork(() => ran.push("cancelled"));
  cancel();
  expect(ran).toEqual([]);
  await tick(0);
  expect(ran).toEqual(["warm"]);
});

test("a hold keeps the work until its holder lets go, and two holders until both have", async () => {
  jest.useFakeTimers();
  const ran: string[] = [];
  holdBootWork("tab");
  const other = holdBootWork("other");
  deferBootWork(() => ran.push("warm"));
  await tick(BOOT_WORK_HOLD_MS - 100);
  expect(ran).toEqual([]);

  releaseBootWork("tab");
  await tick(0);
  expect(ran).toEqual([]);
  other();
  await tick(0);
  expect(ran).toEqual(["warm"]);
  // Run once: a release with nothing held runs nothing again.
  releaseBootWork("tab");
  await tick(0);
  expect(ran).toEqual(["warm"]);
});

test("a hold its holder never lets go ends BOOT_WORK_HOLD_MS after it was taken", async () => {
  jest.useFakeTimers();
  const ran: string[] = [];
  holdBootWork("tab");
  await tick(500);
  // Holding again keeps the first hold's time.
  holdBootWork("tab");
  deferBootWork(() => ran.push("warm"));
  await tick(BOOT_WORK_HOLD_MS - 500 - 50);
  expect(ran).toEqual([]);
  await tick(100);
  expect(ran).toEqual(["warm"]);
});

test("work cancelled while held does not run when the hold goes", async () => {
  jest.useFakeTimers();
  const ran: string[] = [];
  holdBootWork("tab");
  const cancel = deferBootWork(() => ran.push("warm"));
  await tick(0);
  cancel();
  releaseBootWork("tab");
  await tick(0);
  expect(ran).toEqual([]);
});

test("a hold holds the shell's later work until its holder's first screen has painted, the rest of the boot work until it lets go", async () => {
  jest.useFakeTimers();
  const ran: string[] = [];
  const heard: boolean[] = [];
  const stop = onLaterShellWork(() => heard.push(laterShellWorkHeld()));
  expect(laterShellWorkHeld()).toBe(false);
  holdBootWork("tab");
  expect(laterShellWorkHeld()).toBe(true);
  expect(heard).toEqual([true]);
  deferBootWork(() => ran.push("warm"));

  // The first screen has painted: the shell's later work goes on, the Markdown chunks wait.
  firstScreenPainted("tab");
  expect(laterShellWorkHeld()).toBe(false);
  expect(heard).toEqual([true, false]);
  await tick(0);
  expect(ran).toEqual([]);
  // Said again, it tells nobody.
  firstScreenPainted("tab");
  expect(heard).toEqual([true, false]);

  releaseBootWork("tab");
  await tick(0);
  expect(ran).toEqual(["warm"]);
  expect(heard).toEqual([true, false]);
  stop();
});

test("a holder that lets go before its first screen has painted lets the shell's later work go too, and so does its hold's time running out", async () => {
  jest.useFakeTimers();
  const heard: boolean[] = [];
  const stop = onLaterShellWork(() => heard.push(laterShellWorkHeld()));
  holdBootWork("tab");
  releaseBootWork("tab");
  expect(heard).toEqual([true, false]);

  holdBootWork("other");
  await tick(BOOT_WORK_HOLD_MS - 50);
  expect(laterShellWorkHeld()).toBe(true);
  await tick(100);
  expect(laterShellWorkHeld()).toBe(false);
  expect(heard).toEqual([true, false, true, false]);
  stop();
});

test("with two holders the shell's later work waits for both first screens", () => {
  jest.useFakeTimers();
  holdBootWork("tab");
  holdBootWork("other");
  firstScreenPainted("tab");
  expect(laterShellWorkHeld()).toBe(true);
  firstScreenPainted("other");
  expect(laterShellWorkHeld()).toBe(false);
});
