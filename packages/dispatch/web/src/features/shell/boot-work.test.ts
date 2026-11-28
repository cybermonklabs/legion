import { afterEach, expect, jest, test } from "bun:test";

import { realClock, tick } from "../../__tests__/fake-clock";
import { BOOT_WORK_HOLD_MS, deferBootWork, holdBootWork, releaseBootWork } from "./boot-work";

// The page's boot work (the headless Markdown renderer's chunks, `DeploymentResilience`) runs on
// the turn after it is asked for, unless a route whose first paint ends after the shell's holds it
// (the Evals tab's, dispatch://INFRA-2918, T33): then once the last hold goes, or a hold's time is
// out.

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
