import { afterEach, expect, test } from "bun:test";
import type { Browser, BrowserType, LaunchOptions } from "@playwright/test";

import { launchFirefoxInMemory } from "../browser-profiles";

const before = process.env.TMPDIR;
afterEach(() => {
  if (before === undefined) delete process.env.TMPDIR;
  else process.env.TMPDIR = before;
});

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
  expect({ passed, seen, after: process.env.TMPDIR }).toEqual({
    passed: [{ headless: true }],
    seen: ["/dev/shm"],
    after: "/disk/tmp",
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

test("the undo gives the browser type its own launch back", async () => {
  process.env.TMPDIR = "/disk/tmp";
  const { seen, type } = recordingType();
  const undo = launchFirefoxInMemory(type, () => "/dev/shm");
  undo();
  await type.launch();
  expect(seen).toEqual(["/disk/tmp"]);
});
