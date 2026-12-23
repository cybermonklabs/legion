import { removeChromiumNetlinkLibrary } from "./chromium-network";
import { stopStacks } from "./harness-pool";
import { stacksVariable } from "./harness-ports";
import { runPassed } from "./run-outcome";

export default async function globalTeardown(): Promise<void> {
  await stopStacks(!runPassed() || process.env.DISPATCH_E2E_KEEP_LOGS === "1");
  delete process.env[stacksVariable];
  removeChromiumNetlinkLibrary();
}
