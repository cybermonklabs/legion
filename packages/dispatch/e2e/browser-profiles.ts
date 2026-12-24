import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { BrowserType } from "@playwright/test";

const FIREFOX_PROFILE_NEED = 4 * 64 * 2 ** 20;

export function launchFirefoxInMemory(firefox: BrowserType): () => void {
  const launch = firefox.launch;
  let warned = false;
  firefox.launch = async (options) => {
    const before = process.env.TMPDIR;
    const memory = memoryRoot({ need: FIREFOX_PROFILE_NEED });
    if (memory !== "/dev/shm" && !warned) {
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
