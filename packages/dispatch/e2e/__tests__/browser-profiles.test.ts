import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import type { Browser, BrowserType, LaunchOptions } from "@playwright/test";

import { launchFirefoxInMemory } from "../browser-profiles";

restoreEnvironment(["TMPDIR"]);

// The spy is made and taken down around each row, never in the module body, which a run that
// selects no row of this file still evaluates (docs/testing/bun-tests.md).
let warn: Mock<typeof console.warn>;
beforeEach(() => {
  warn = spyOn(console, "warn").mockImplementation(() => {});
});
afterEach(() => warn.mockRestore());

/** A browser type whose launch records the `TMPDIR` it ran under and then does what `settle`
 *  says, which is all `launchFirefoxInMemory` reads of a real one. */
function recordingType(settle: () => Promise<void> = async () => {}) {
  const seen: (string | undefined)[] = [];
  const passed: (LaunchOptions | undefined)[] = [];
  const type = {
    async launch(options?: LaunchOptions) {
      seen.push(process.env.TMPDIR);
      passed.push(options);
      await settle();
      return {} as Browser;
    },
  };
  return { passed, seen, type: type as unknown as BrowserType };
}

test("a Firefox launch runs under the memory root and puts TMPDIR back after it", async () => {
  process.env.TMPDIR = "/disk/tmp";
  const { passed, seen, type } = recordingType();
  launchFirefoxInMemory(type, () => "/dev/shm");
  await type.launch({ headless: true });
  expect({ passed, seen, after: process.env.TMPDIR, warnings: warn.mock.calls.length }).toEqual({
    passed: [{ headless: true }],
    seen: ["/dev/shm"],
    after: "/disk/tmp",
    warnings: 0,
  });
});

test("a launch with no TMPDIR before it leaves none after it", async () => {
  delete process.env.TMPDIR;
  const { seen, type } = recordingType();
  launchFirefoxInMemory(type, () => "/dev/shm");
  await type.launch();
  expect({ seen, after: process.env.TMPDIR }).toEqual({ seen: ["/dev/shm"], after: undefined });
});

test("a launch that fails puts TMPDIR back too", async () => {
  process.env.TMPDIR = "/disk/tmp";
  const { type } = recordingType(async () => {
    throw new Error("the browser did not start");
  });
  launchFirefoxInMemory(type, () => "/dev/shm");
  await expect(type.launch()).rejects.toThrow("the browser did not start");
  expect(process.env.TMPDIR).toBe("/disk/tmp");
});

test("with no memory root the profile stays in TMPDIR, and the first launch says so once", async () => {
  process.env.TMPDIR = "/disk/tmp";
  const { seen, type } = recordingType();
  launchFirefoxInMemory(type, () => "/disk/tmp");
  await type.launch();
  await type.launch();
  expect({ seen, warnings: warn.mock.calls.map(([line]) => String(line)) }).toEqual({
    seen: ["/disk/tmp", "/disk/tmp"],
    warnings: [
      "e2e/browser-profiles.ts: /dev/shm is no writable tmpfs with 256 MiB free here, so Firefox's profile stays in /disk/tmp, where a stalled disk can hold its pages",
    ],
  });
});

test("a TMPDIR that is already /dev/shm draws no warning", async () => {
  process.env.TMPDIR = "/dev/shm";
  const { seen, type } = recordingType();
  launchFirefoxInMemory(type, () => "/dev/shm");
  await type.launch();
  expect({ seen, warnings: warn.mock.calls.length }).toEqual({ seen: ["/dev/shm"], warnings: 0 });
});

test("the undo gives the browser type its own launch back", async () => {
  process.env.TMPDIR = "/disk/tmp";
  const { seen, type } = recordingType();
  const undo = launchFirefoxInMemory(type, () => "/dev/shm");
  undo();
  await type.launch();
  expect(seen).toEqual(["/disk/tmp"]);
});
