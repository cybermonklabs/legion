import { removeChromiumNetlinkLibrary } from "./chromium-network";
import { supervisedStackVariable } from "./cross-build-channel";
import { stacksVariable } from "./harness-ports";
import { runPassed } from "./run-outcome";

export default async function globalTeardown(): Promise<void> {
  try {
    if (!process.env[supervisedStackVariable]) {
      const { stopStacks } = await import("./harness-pool");
      // A stack that does not stop cleanly fails the run.
      await stopStacks(!runPassed() || process.env.DISPATCH_E2E_KEEP_LOGS === "1");
    }
  } finally {
    delete process.env[stacksVariable];
    removeChromiumNetlinkLibrary();
  }
}
