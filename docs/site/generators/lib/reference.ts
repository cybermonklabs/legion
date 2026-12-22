// Shared by the generators that read a reference table from a binary on PATH.
import { inline } from "./markdown.ts";

/** The vocabulary a table row's `required` is written in, the Dispatch settings table's
 *  (`setting` in packages/envoy/cmd/dispatch/settings.go, whose rows each feature declares in its
 *  settings_<feature>.go), which Legion's keytable.go holds itself to as well. */
export const REQUIRED = /^(yes|no|when .+)$/;

export function capitalized(text: string, cell = false): string {
  return inline(
    text.replace(/^./, (first) => first.toUpperCase()),
    cell
  );
}

export function readTable(
  binary: string,
  args: readonly string[],
  rows: string,
  fields: readonly string[]
): Record<string, unknown>[] {
  const path = Bun.which(binary);
  if (path === null) {
    throw new Error(
      `${binary} is not on PATH: run bun run generate in docs/site to use the Bazel-built binaries`
    );
  }
  const command = `${binary} ${args.join(" ")}`;
  const run = Bun.spawnSync([path, ...args], { stdout: "pipe", stderr: "pipe" });
  if (run.exitCode !== 0) {
    throw new Error(`${command} exited ${run.exitCode}:\n${run.stderr.toString()}`);
  }
  const printed = JSON.parse(run.stdout.toString()) as unknown;
  const table = Array.isArray(printed) ? printed : (printed as Record<string, unknown>)[rows];
  if (!Array.isArray(table) || table.length === 0) {
    throw new Error(`${command} printed no ${rows}`);
  }
  for (const row of table) {
    for (const field of fields) {
      if (typeof row?.[field] !== "string" || row[field] === "") {
        throw new Error(`${command}: ${JSON.stringify(row)} has no ${field}`);
      }
    }
  }
  return table;
}
