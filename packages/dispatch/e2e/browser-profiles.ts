/** Firefox's profile and temporary files in memory, not on the runner's disk.
 *
 *  Firefox keeps every context's storage in its profile on disk, where Chromium's and WebKit's
 *  contexts keep theirs in memory, and it flushes that storage the first time a page reaches it:
 *  the quota manager's `storage.sqlite` (`PRAGMA synchronous = EXTRA`), the origin's localStorage
 *  database (`FULL`) and its IndexedDB files. A fresh context's first `localStorage` read, or its
 *  first IndexedDB open, waits for those flushes. So a runner's disk that stops answering stops a
 *  Firefox page where it first reaches its storage, while the other engines' pages go on.
 *
 *  Playwright makes a browser's profile in `os.tmpdir()` while it launches the browser, refuses a
 *  `-profile` argument, and starts the browser with the same `TMPDIR`. So a Firefox launch sets
 *  `TMPDIR` to the memory root (`memoryRoot`, `/dev/shm` where it is a writable tmpfs with room)
 *  for that launch alone, as e2e/harness-postgres.ts turns Postgres's flushes off for the same
 *  disk. Nothing else a worker writes moves: `TMPDIR` is back before the launch returns, and
 *  e2e/legacy-web-dist.ts's build, for one, stays where every worker finds it. Where the host has
 *  no such tmpfs, the profile stays in `TMPDIR` on the disk, as before, and the worker says so
 *  once, since a stalled disk can then hold Firefox's pages again. */
import { tmpdir } from "node:os";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { BrowserType } from "@playwright/test";

/** The room the memory root must have free for a Firefox launch to use it: one profile of at
 *  most 64 MiB (the largest the suite's offline-edits and phone rows made was under 50 MiB) for
 *  each of the four workers a CI target runs on one host. */
const FIREFOX_PROFILE_NEED = 4 * 64 * 2 ** 20;

/** Makes each `firefox.launch` make its profile, and give the browser its `TMPDIR`, under
 *  `root()`, and puts `TMPDIR` back as it was once the launch settles. When `root()` answers the
 *  `TMPDIR` already in force, there is no memory root, and the first such launch warns. Returns
 *  what undoes it. */
export function launchFirefoxInMemory(
  firefox: BrowserType,
  root: () => string = () => memoryRoot({ need: FIREFOX_PROFILE_NEED })
): () => void {
  const launch = firefox.launch;
  let warned = false;
  firefox.launch = async (options) => {
    const before = process.env.TMPDIR;
    const memory = root();
    if (memory === tmpdir() && !warned) {
      warned = true;
      console.warn(
        `e2e/browser-profiles.ts: /dev/shm is no writable tmpfs with ${FIREFOX_PROFILE_NEED / 2 ** 20} MiB free here, so Firefox's profile stays in ${memory}, where a stalled disk can hold its pages`
      );
    }
    process.env.TMPDIR = memory;
    try {
      return await launch.call(firefox, options);
    } finally {
      if (before === undefined) delete process.env.TMPDIR;
      else process.env.TMPDIR = before;
    }
  };
  return () => {
    firefox.launch = launch;
  };
}
