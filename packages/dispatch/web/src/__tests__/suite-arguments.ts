import { expect } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

/** Where the suite's own command runs and where the child reads bunfig.toml. */
export const packageDirectory = join(import.meta.dir, "..", "..", "..");

/** The `test:web` script's words after its leading `bun`, with an optional row timeout. */
export function suiteArguments(timeout?: number): string[] {
  const manifest = JSON.parse(readFileSync(join(packageDirectory, "package.json"), "utf8")) as {
    scripts: { "test:web": string };
  };
  const [runner, ...args] = manifest.scripts["test:web"].split(" ");
  expect(runner).toBe("bun");
  if (timeout !== undefined) {
    const index = args.findIndex((word) => word === "--timeout" || word.startsWith("--timeout="));
    if (index === -1) throw new Error("test:web has no --timeout to override");
    if (args[index] === "--timeout") args[index + 1] = String(timeout);
    else args[index] = `--timeout=${timeout}`;
  }
  return args;
}
