import { expect, spyOn, test } from "bun:test";
import { closeSync, fsyncSync, openSync, readFileSync, statfsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { evictFile, fileResidency, residencyWatch } from "./residency";

// A disk directory: pages of a memory file system (tmpfs) cannot leave memory, so there the
// eviction test cannot see anything and is skipped.
const temp = temporaryDirectories("activity-residency");
const tmpfsMagic = 0x01021994;
const onDisk = process.platform === "linux" && statfsSync(tmpdir()).type !== tmpfsMagic;

test.skipIf(!onDisk)(
  "reads how much of a file is in the page cache, before and after an eviction",
  async () => {
    const path = join(await temp(), "model.sqlite");
    await Bun.write(path, new Uint8Array(4 * 1024 * 1024).fill(3));
    const fd = openSync(path, "r");
    fsyncSync(fd);
    closeSync(fd);
    readFileSync(path);
    expect(fileResidency(path)).toBe(1);
    evictFile(path);
    expect(fileResidency(path)).toBeLessThan(0.5);
    readFileSync(path);
    expect(fileResidency(path)).toBe(1);
  }
);

test.skipIf(process.platform !== "linux")("an empty file counts as resident", async () => {
  const path = join(await temp(), "empty.sqlite");
  await Bun.write(path, "");
  expect(fileResidency(path)).toBe(1);
});

/** A watch on a fake clock whose file has `share` resident, and whose re-reads the test ends. */
function watched(share: number) {
  const file = { share, now: 0, warms: 0, gate: Promise.withResolvers<void>(), after: share };
  const watch = residencyWatch({
    residency: () => file.share,
    async warm() {
      file.warms++;
      await file.gate.promise;
      file.share = file.after;
    },
    signal: new AbortController().signal,
    now: () => file.now,
  });
  /** Ends the running re-read with `after` resident. */
  async function finish(after: number) {
    file.after = after;
    file.gate.resolve();
    await watch.settled();
    file.gate = Promise.withResolvers<void>();
  }
  /** Ends the running re-read with an error. */
  async function fail() {
    file.gate.reject(new Error("The read failed."));
    await watch.settled();
    file.gate = Promise.withResolvers<void>();
  }
  return { file, watch, finish, fail };
}

test("a re-read that fails backs off instead of reading again at once, and does not say the memory is too small", async () => {
  const quiet = [spyOn(console, "warn"), spyOn(console, "log"), spyOn(console, "error")].map(
    (spy) => spy.mockImplementation(() => undefined)
  );
  try {
    const { file, watch, finish, fail } = watched(0.1);
    const minute = 60_000;
    watch.check();
    await fail();
    // A failed read says nothing about the memory limit: no short state, no `unavailable`.
    expect([watch.state(), watch.overdue()]).toEqual([{ state: "resident" }, "busy"]);
    watch.check();
    watch.check(true);
    expect(file.warms).toBe(1);
    file.now = 10 * minute;
    watch.check();
    expect(file.warms).toBe(2);
    await fail();
    // The next back-off is twice as long.
    file.now = 30 * minute - 1;
    watch.check();
    expect(file.warms).toBe(2);
    file.now = 30 * minute;
    watch.check();
    expect(file.warms).toBe(3);
    // A re-read that stays below 90 % is short; one that then fails keeps that outcome and
    // backs off again.
    await finish(0.5);
    expect(watch.state()).toEqual({ state: "short", resident: 0.5 });
    file.now = 40 * minute;
    watch.check();
    expect(file.warms).toBe(4);
    await fail();
    expect([watch.state(), watch.overdue()]).toEqual([
      { state: "short", resident: 0.5 },
      "unavailable",
    ]);
    file.now = 60 * minute - 1;
    watch.check();
    expect(file.warms).toBe(4);
    file.now = 60 * minute;
    watch.check();
    expect(file.warms).toBe(5);
    await finish(0.95);
    expect(watch.state()).toEqual({ state: "resident" });
  } finally {
    for (const spy of quiet) spy.mockRestore();
  }
});

test("after a re-read that cannot reach 90 %, its outcome holds, no deadline re-reads during the back-off, and the next re-read runs when the back-off ends whatever the residency", async () => {
  const quiet = [spyOn(console, "warn"), spyOn(console, "log")].map((spy) =>
    spy.mockImplementation(() => undefined)
  );
  try {
    const { file, watch, finish } = watched(0.1);
    const minute = 60_000;
    watch.check();
    expect([file.warms, watch.state()]).toEqual([1, { state: "rereading", progress: 0 }]);
    expect(watch.overdue()).toBe("warming");
    await finish(0.5);
    expect(watch.state()).toEqual({ state: "short", resident: 0.5 });

    // The file comes back above 90 % on its own: the failed outcome still holds until a re-read
    // reaches 90 %, and nothing re-reads before the back-off ends.
    file.share = 0.95;
    watch.check();
    watch.check(true);
    expect([watch.state(), watch.overdue(), file.warms]).toEqual([
      { state: "short", resident: 0.95 },
      "unavailable",
      1,
    ]);
    file.share = 0.5;

    // During the ten-minute back-off neither the timer nor a read past its deadline re-reads.
    file.now = 10 * minute - 1;
    watch.check();
    watch.check(true);
    expect([file.warms, watch.overdue()]).toEqual([1, "unavailable"]);

    // At its end the timer re-reads, although 50 % is above the 25 % that starts one otherwise.
    file.now = 10 * minute;
    watch.check();
    expect(file.warms).toBe(2);
    // While it runs, the last outcome holds.
    expect([watch.state(), watch.overdue()]).toEqual([
      { state: "short", resident: 0.5 },
      "unavailable",
    ]);
    await finish(0.5);
    // The next back-off is twice as long.
    file.now = 30 * minute - 1;
    watch.check();
    expect(file.warms).toBe(2);
    file.now = 30 * minute;
    watch.check();
    expect(file.warms).toBe(3);
    await finish(0.95);
    expect(watch.state()).toEqual({ state: "resident" });
  } finally {
    for (const spy of quiet) spy.mockRestore();
  }
});

test("a read past its deadline is busy when the file is resident, and warming when it starts a re-read", async () => {
  const quiet = [spyOn(console, "warn"), spyOn(console, "log")].map((spy) =>
    spy.mockImplementation(() => undefined)
  );
  try {
    const resident = watched(0.95);
    expect([resident.watch.overdue(), resident.file.warms]).toEqual(["busy", 0]);
    // Above 25 % the timer leaves the file alone, but a read past its deadline re-reads it.
    const evicted = watched(0.5);
    evicted.watch.check();
    expect(evicted.file.warms).toBe(0);
    expect([evicted.watch.overdue(), evicted.file.warms]).toEqual(["warming", 1]);
    await evicted.finish(1);
    expect(evicted.watch.overdue()).toBe("busy");
  } finally {
    for (const spy of quiet) spy.mockRestore();
  }
});
