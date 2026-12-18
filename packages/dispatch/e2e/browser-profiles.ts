/** Firefox's profile and temporary files in memory, not on the runner's disk.
 *
 *  Firefox keeps every context's storage in its profile on disk, where Chromium's and WebKit's
 *  contexts keep theirs in memory, and it flushes that storage the first time a page reaches it:
 *  the quota manager's `storage.sqlite` (`PRAGMA synchronous = EXTRA`), the origin's localStorage
 *  database (`FULL`) and its IndexedDB files. A fresh context's first `localStorage` read, or its
 *  first IndexedDB open, waits for those flushes. So a runner's disk that stops answering stops a
 *  Firefox page where it first reaches its storage, while the other engines' pages go on: in
 *  merge-group run 50180379759 four Firefox rows sat on the loading shell for 18 to 29 s after
 *  `/auth/whoami` had answered in 5 ms. With every flush to the disk held 90 s of every 2 minutes,
 *  the three offline-edits rows failed 11 of 60 times in Firefox with the profile on the disk and
 *  none with it on tmpfs; Chromium and WebKit failed none either way.
 *
 *  Playwright makes a browser's profile in `os.tmpdir()` while it launches the browser, and the
 *  browser takes the same `TMPDIR` for its own temporary files. So a Firefox launch sets `TMPDIR`
 *  to the memory root for that launch alone, as e2e/harness-postgres.ts turns Postgres's flushes
 *  off for the same disk. Nothing else a worker writes moves: `TMPDIR` is back before the launch
 *  returns, and e2e/legacy-web-dist.ts's build, for one, stays where every worker finds it. Where
 *  the host has no tmpfs with room, `memoryRoot` answers `tmpdir()` and the launch is as before. */
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { BrowserType } from "@playwright/test";

/** The room the memory root must have free for a Firefox launch to use it: the most one
 *  Firefox's profile held at once over 80 runs of the offline-edits and phone rows, 47 MiB read
 *  every 10 s, rounded up to 64 MiB, times the four workers a CI target runs on one host. */
export const FIREFOX_PROFILE_NEED = 4 * 64 * 2 ** 20;

/** Makes each `firefox.launch` make its profile, and give the browser its `TMPDIR`, under
 *  `root()`, and puts `TMPDIR` back as it was once the launch settles. Returns what undoes it. */
export function launchFirefoxInMemory(
  firefox: BrowserType,
  root: () => string = () => memoryRoot({ need: FIREFOX_PROFILE_NEED })
): () => void {
  const launch = firefox.launch;
  firefox.launch = async (options) => {
    const before = process.env.TMPDIR;
    process.env.TMPDIR = root();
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
