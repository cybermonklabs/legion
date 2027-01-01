import { removeChromiumNetlinkLibrary } from "./chromium-network";
import { supervisedStackVariable } from "./cross-build-channel";
import { stacksVariable } from "./harness-ports";
import { runPassed } from "./run-outcome";
import { tearDown } from "./teardown-errors";

// The suite's teardown: the stop of its stacks, then the removal of what the suite made. Each step
// runs also after another failed, and each failure is thrown, the stop's first.
export async function tearDownSuite(
  stop: () => Promise<void>,
  removeLibrary: () => void = removeChromiumNetlinkLibrary
): Promise<void> {
  await tearDown(
    undefined,
    [
      ["the stop of the Dispatch test stacks", stop],
      [
        `the reset of ${stacksVariable}`,
        () => {
          delete process.env[stacksVariable];
        },
      ],
      ["the removal of the Chromium netlink library", removeLibrary],
    ],
    "the browser suite's teardown"
  );
}

export default async function globalTeardown(): Promise<void> {
  await tearDownSuite(async () => {
    // e2e/cross-build-driver.ts stops the stack it supervises, and fails the run if it cannot.
    if (process.env[supervisedStackVariable]) return;
    // Loaded only here, so a supervised run never loads the pool's module graph (#13644).
    const { stopStacks } = await import("./harness-pool");
    await stopStacks(!runPassed() || process.env.DISPATCH_E2E_KEEP_LOGS === "1");
  });
}
