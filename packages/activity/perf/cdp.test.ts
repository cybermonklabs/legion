import { expect, test } from "bun:test";
import { ContextRefused, openTab } from "./cdp";

/**
 * A browser that answers each DevTools call, refuses the call named `refuse`, and lists the calls
 * it got with the target or context they name.
 */
function browser(refuse?: string) {
  const calls: string[] = [];
  const answers: Record<string, Record<string, string>> = {
    "Target.createBrowserContext": { browserContextId: "context-1" },
    "Target.createTarget": { targetId: "target-1" },
    "Target.attachToTarget": { sessionId: "session-1" },
  };
  return {
    calls,
    async send<T>(method: string, params: Record<string, unknown> = {}, sessionId?: string) {
      const named = [params.targetId, params.browserContextId, sessionId].filter(Boolean);
      calls.push([method, ...named].join(" "));
      if (method === refuse) throw new Error(`${method} refused`);
      return (answers[method] ?? {}) as T;
    },
  };
}

test("a tab that opens is closed with its context only by its caller", async () => {
  const cdp = browser();
  const tab = await openTab(cdp, true);
  expect(tab.sessionId).toBe("session-1");
  expect(cdp.calls).toEqual([
    "Target.createBrowserContext",
    "Target.createTarget context-1",
    "Target.attachToTarget target-1",
  ]);
  await tab.close();
  expect(cdp.calls.slice(3)).toEqual([
    "Target.closeTarget target-1",
    "Target.disposeBrowserContext context-1",
  ]);
});

test("a refused context is reported as such, with nothing to close", async () => {
  const cdp = browser("Target.createBrowserContext");
  const error = await openTab(cdp, true).catch((caught: unknown) => caught);
  expect(error).toBeInstanceOf(ContextRefused);
  expect(cdp.calls).toEqual(["Target.createBrowserContext"]);
});

// Each row fails one step after the context: openTab closes what it opened, and reports the
// failure as what it is, not as a refused context.
test.each([
  {
    step: "Target.createTarget",
    fresh: true,
    closes: ["Target.disposeBrowserContext context-1"],
  },
  {
    step: "Target.attachToTarget",
    fresh: true,
    closes: ["Target.closeTarget target-1", "Target.disposeBrowserContext context-1"],
  },
  {
    step: "Page.enable",
    fresh: true,
    closes: ["Target.closeTarget target-1", "Target.disposeBrowserContext context-1"],
  },
  {
    step: "Target.attachToTarget",
    fresh: false,
    closes: ["Target.closeTarget target-1"],
  },
])(
  "a failed $step (new context: $fresh) closes what openTab opened",
  async ({ step, fresh, closes }) => {
    const cdp = browser(step);
    const error = await openTab(cdp, fresh, async (send) => {
      await send("Page.enable");
      await send("Network.enable");
    }).catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(Error);
    expect(error).not.toBeInstanceOf(ContextRefused);
    expect(error instanceof Error && error.message).toBe(`${step} refused`);
    const failed = cdp.calls.findIndex((call) => call.startsWith(step));
    expect(cdp.calls.slice(failed + 1)).toEqual([...closes]);
  }
);

test("the set-up steps run in the new tab's session before the tab reaches its caller", async () => {
  const cdp = browser();
  await openTab(cdp, true, async (send) => {
    await send("Page.enable");
    await send("Emulation.setTouchEmulationEnabled", { enabled: true });
  });
  expect(cdp.calls.slice(3)).toEqual([
    "Page.enable session-1",
    "Emulation.setTouchEmulationEnabled session-1",
  ]);
});
