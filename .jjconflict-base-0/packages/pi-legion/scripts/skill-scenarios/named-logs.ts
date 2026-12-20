import { readFileSync } from "node:fs";

/** The lines of each named log a failure keeps: enough for a service's start and its exit. */
const KEPT_LINES = 200;

/**
 * A rig run that fails names the log of the service that stopped it (`see <path>.log`: lib/rig.sh's
 * `await_start`, and the rig's own `fail` calls). That log is under the row's temporary directory,
 * which the file removes once its rows end, so a failure that only names it leaves nothing to read.
 * This adds each log the output names, once, after the output: its last `kept` lines, or the reason
 * it could not be read.
 */
export function withNamedLogs(output: string, kept = KEPT_LINES): string {
  const logs = new Set(
    Array.from(output.matchAll(/\bsee (\/\S+?\.log)(?=[\s;:,)]|$)/g), (m) => m[1])
  );
  let added = output;
  for (const log of logs) {
    let text: string;
    try {
      text = readFileSync(log, "utf8");
    } catch (error) {
      added += `--- ${log}: ${error instanceof Error ? error.message : String(error)} ---\n`;
      continue;
    }
    const lines = text.split("\n");
    if (lines.at(-1) === "") lines.pop();
    const tail = lines.slice(-kept);
    const count = lines.length === 1 ? "1 line" : `${lines.length} lines`;
    const heading = tail.length < lines.length ? `the last ${kept} of ${count}` : count;
    added += `--- ${log} (${heading}) ---\n${tail.map((line) => `${line}\n`).join("")}`;
  }
  return added;
}
