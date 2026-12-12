import { expect, test } from "bun:test";
import { DISPATCH_SETTINGS } from "@legion/contracts";
import { configCommand } from "../dispatch-commands/config";
import type { CommandContext } from "../dispatch-commands/context";

test("config list starts every independent read concurrently, shares paths, and keeps declaration order", async () => {
  // The fixture adds temporary declarations to the in-process registry.
  const registry = DISPATCH_SETTINGS as Record<
    string,
    { scope: string; read: string; shape: string }
  >;
  const names = Array.from({ length: 10 }, (_, index) => `concurrency-probe-${index}`);
  for (const name of names) {
    expect(registry[name]).toBeUndefined();
    registry[name] = { scope: "deployment", read: `/settings/${name}`, shape: "string" };
  }
  const { promise: gate, resolve: release } = Promise.withResolvers<void>();
  let active = 0;
  let peak = 0;
  const paths: string[] = [];
  const client = {
    async readRoute(path: string) {
      paths.push(path);
      active++;
      peak = Math.max(peak, active);
      await gate;
      active--;
      if (path.endsWith("concurrency-probe-5")) throw new Error("probe refused");
      return { status: 200, payload: path };
    },
  };
  try {
    const expectedOrder = Object.keys(registry);
    const pending = configCommand({
      args: { action: "list", project: "CORE" },
      client,
    } as unknown as CommandContext);
    const started = active;
    release();
    const result = await pending;
    const rows = JSON.parse(result.text) as { setting: string; value?: unknown; error?: string }[];
    const expectedPaths = new Set(
      Object.values(registry).map((entry) => `/api/v1${entry.read}`.replace("{key}", "CORE"))
    );
    expect(expectedPaths.size).toBeGreaterThan(8);
    expect(started).toBe(expectedPaths.size);
    expect(peak).toBe(expectedPaths.size);
    expect(new Set(paths)).toEqual(expectedPaths);
    expect(paths).toHaveLength(expectedPaths.size);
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
