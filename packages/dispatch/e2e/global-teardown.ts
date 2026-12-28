import { removeChromiumNetlinkLibrary } from "./chromium-network";
import { supervisedStackVariable } from "./cross-build-channel";
import { closeBrowserStackStarts } from "./global-setup";
import { stacksVariable } from "./harness-ports";
import { runPassed } from "./run-outcome";

export default async function globalTeardown(): Promise<void> {
  if (!process.env[supervisedStackVariable]) {
    await closeBrowserStackStarts();
    const { stopStacks } = await import("./harness-pool");
    await stopStacks(!runPassed() || process.env.DISPATCH_E2E_KEEP_LOGS === "1");
  }
  delete process.env[stacksVariable];
  removeChromiumNetlinkLibrary();
}
