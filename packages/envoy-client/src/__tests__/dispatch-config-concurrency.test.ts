import { expect, test } from "bun:test";
import { DISPATCH_SETTINGS } from "@legion/contracts";
import { configCommand } from "../dispatch-commands/config";
import type { CommandContext } from "../dispatch-commands/context";

test("config list starts independent reads concurrently, at most eight, in declaration order", async () => {
  const registry = DISPATCH_SETTINGS as unknown as Record<string, unknown>;
  const names = Array.from({ length: 10 }, (_, index) => `concurrency-probe-${index}`);
  for (const name of names) {
    expect(registry[name]).toBeUndefined();
    registry[name] = { scope: "deployment", read: `/settings/${name}`, shape: "string" };
  }
  const { promise: gate, resolve: release } = Promise.withResolvers<void>();
  let active = 0;
  let peak = 0;
  const client = {
    async readRoute(path: string) {
      active++;
      peak = Math.max(peak, active);
      await gate;
      active--;
      if (path.endsWith("concurrency-probe-5")) throw new Error("probe refused");
      return { payload: path };
    },
  };
  try {
    const expectedOrder = Object.keys(registry);
    const pending = configCommand({
      args: { action: "list" },
      client,
    } as unknown as CommandContext);
    const started = active;
    release();
    const result = await pending;
    const rows = JSON.parse(result.text) as { setting: string; value?: unknown; error?: string }[];
    expect(started).toBe(8);
    expect(peak).toBe(8);
    expect(rows.map((row) => row.setting)).toEqual(expectedOrder);
    expect(rows.find((row) => row.setting === "concurrency-probe-5")?.error).toBe("probe refused");
    expect(rows.find((row) => row.setting === "concurrency-probe-9")?.value).toBe(
      "/api/v1/settings/concurrency-probe-9"
    );
  } finally {
    release();
    for (const name of names) delete registry[name];
  }
});
