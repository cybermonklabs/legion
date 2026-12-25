import { dlopen, FFIType, ptr } from "bun:ffi";
import { closeSync, fstatSync, openSync } from "node:fs";
import type { OverdueReason } from "./http";

// mincore(2) reports which pages of a mapping are in the page cache. The mapping reads nothing.
const symbols = {
  mmap: {
    args: [FFIType.ptr, FFIType.u64, FFIType.i32, FFIType.i32, FFIType.i32, FFIType.i64],
    returns: FFIType.ptr,
  },
  munmap: { args: [FFIType.ptr, FFIType.u64], returns: FFIType.i32 },
  mincore: { args: [FFIType.ptr, FFIType.u64, FFIType.ptr], returns: FFIType.i32 },
  posix_fadvise: {
    args: [FFIType.i32, FFIType.i64, FFIType.i64, FFIType.i32],
    returns: FFIType.i32,
  },
} as const;
const PROT_READ = 1;
const MAP_SHARED = 1;
const POSIX_FADV_DONTNEED = 4;
const pageBytes = 4096;

let libc: ReturnType<typeof dlopen<typeof symbols>> | null | undefined;
function load() {
  if (libc === undefined) {
    try {
      libc = process.platform === "linux" ? dlopen("libc.so.6", symbols) : null;
    } catch {
      libc = null;
    }
  }
  return libc;
}

/**
 * The share of `path`'s pages that are in the page cache, from 0 to 1, or null where the system
 * cannot say (not Linux, or no libc).
 */
export function fileResidency(path: string): number | null {
  const c = load();
  if (!c) return null;
  const fd = openSync(path, "r");
  try {
    const size = fstatSync(fd).size;
    if (size === 0) return 1;
    const address = c.symbols.mmap(null, size, PROT_READ, MAP_SHARED, fd, 0);
    if (address === null || Number(address) === -1) return null;
    try {
      const pages = Math.ceil(size / pageBytes);
      const vector = new Uint8Array(pages);
      if (c.symbols.mincore(address, size, ptr(vector)) !== 0) return null;
      let resident = 0;
      // An indexed loop: about 3 ms for the 610,000 pages of a 2.5 GB file.
      for (let i = 0; i < vector.length; i++) resident += (vector[i] as number) & 1;
      return resident / pages;
    } finally {
      c.symbols.munmap(address, size);
    }
  } finally {
    closeSync(fd);
  }
}

/** Drops `path`'s clean pages from the page cache, as memory pressure does. For tests and probes. */
export function evictFile(path: string): void {
  const c = load();
  if (!c) throw new Error("This system cannot evict a file from the page cache.");
  const fd = openSync(path, "r");
  try {
    if (c.symbols.posix_fadvise(fd, 0, 0, POSIX_FADV_DONTNEED) !== 0)
      throw new Error("posix_fadvise failed.");
  } finally {
    closeSync(fd);
  }
}

// Below this share of its pages in the page cache, a read of the read model that passes its
// deadline starts a re-read; below the second, the periodic check starts one on its own. A read
// needs only the pages it touches (the all-projects day reads about 6 % of the file), and the
// kernel keeps hot pages, so a partly evicted file is no reason by itself.
const residentShare = 0.9;
const evictedShare = 0.25;
const firstShortWaitMs = 10 * 60_000;
const longestShortWaitMs = 60 * 60_000;

export type ResidencyState =
  | { state: "resident" }
  | { state: "rereading"; progress: number }
  | { state: "short"; resident: number };

/**
 * Keeps the read model in the page cache. `residency` reads the resident share (null where the
 * system cannot say); `warm` reads the file in order; `now` is the clock (`performance.now`
 * unless a test drives it). A re-read runs in the background while the service serves. When a
 * re-read cannot bring the file above 90 %, the memory limit is too small: that outcome holds
 * until a later re-read reaches 90 %, no read past its deadline starts a re-read meanwhile, and
 * the next re-read runs when the back-off ends (10 minutes, doubling to an hour), whatever the
 * residency then.
 */
export function residencyWatch(options: {
  residency: () => number | null;
  warm: (onProgress: (fraction: number) => void, signal: AbortSignal) => Promise<void>;
  signal: AbortSignal;
  now?: () => number;
}) {
  const now = options.now ?? (() => performance.now());
  let rereading: { done: Promise<void>; progress: number } | undefined;
  let short: { resident: number; retryAt: number; waitMs: number } | undefined;
  // The last re-read failed (it threw): no re-read starts before `retryAt`. It says nothing about
  // the memory limit, so the state does not become short.
  let failed: { retryAt: number; waitMs: number } | undefined;

  // The wait after `last`: 10 minutes, doubling to an hour.
  const nextWaitMs = (last?: { waitMs: number }) =>
    last ? Math.min(last.waitMs * 2, longestShortWaitMs) : firstShortWaitMs;

  // The last re-read could not bring the file to 90 %: hold that outcome and wait before the next.
  function backOff(resident: number) {
    const waitMs = nextWaitMs(short);
    short = { resident, retryAt: now() + waitMs, waitMs };
    return waitMs;
  }

  function reread(share: number) {
    console.warn(
      `Activity read model left the page cache (${Math.floor(share * 100)}% resident); reading it again`
    );
    const started = now();
    const current = { progress: 0, done: Promise.resolve() };
    rereading = current;
    current.done = options
      .warm((fraction) => {
        current.progress = fraction;
      }, options.signal)
      .then(() => {
        failed = undefined;
        const after = options.residency() ?? 1;
        console.log(
          `Activity read model read into memory again in ${Math.round(now() - started)} ms (${Math.floor(after * 100)}% resident)`
        );
        if (after >= residentShare) {
          short = undefined;
          return;
        }
        const waitMs = backOff(after);
        console.warn(
          `Activity read model stays ${Math.floor(after * 100)}% resident after a read: the memory limit is too small to hold it; next try in ${waitMs / 60_000} min`
        );
      })
      .catch((cause: unknown) => {
        if (options.signal.aborted) return;
        // A re-read that failed waits like one that stayed short, so it does not read the file
        // again at every check. In the short state that is the short back-off; otherwise a
        // back-off of its own, which says nothing about memory.
        let waitMs: number;
        if (short) waitMs = backOff(short.resident);
        else {
          waitMs = nextWaitMs(failed);
          failed = { retryAt: now() + waitMs, waitMs };
        }
        console.error(
          `Activity could not read its model again; next try in ${waitMs / 60_000} min.`,
          cause
        );
      })
      .finally(() => {
        rereading = undefined;
      });
  }

  /**
   * Reads the resident share and starts a re-read when one is needed. `afterTimeout`: a read of
   * the read model passed its deadline.
   */
  function check(afterTimeout = false) {
    if (options.signal.aborted || rereading) return;
    if (failed && now() < failed.retryAt) return;
    const share = options.residency();
    if (short) {
      if (share !== null) short.resident = share;
      // A failed re-read's outcome holds; only the end of the back-off starts the next one.
      if (now() >= short.retryAt) reread(share ?? short.resident);
      return;
    }
    if (share === null) return;
    if (share < (afterTimeout ? residentShare : evictedShare)) reread(share);
  }

  function state(): ResidencyState {
    // The last re-read's outcome holds while a later one runs, until one reaches 90 %.
    if (short) return { state: "short", resident: short.resident };
    if (rereading) return { state: "rereading", progress: rereading.progress };
    return { state: "resident" };
  }

  return {
    check,
    state,
    /**
     * Why a read of the read model passed its deadline: `unavailable` while the memory cannot
     * keep the file, `warming` while a re-read runs or this deadline started one, else `busy`
     * (the file is resident, or a failed re-read's back-off holds the next one).
     */
    overdue(): OverdueReason {
      check(true);
      const current = state();
      return current.state === "short"
        ? "unavailable"
        : current.state === "rereading"
          ? "warming"
          : "busy";
    },
    /** The running re-read, so a stop can wait for it. */
    settled: () => rereading?.done,
  };
}
