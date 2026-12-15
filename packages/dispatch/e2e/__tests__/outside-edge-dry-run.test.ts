/** The outside driver (`e2e/acceptance/outside-edge.ts`) run with no target: no input but an empty
 *  OUTSIDE_EDGE_STATE, as a workflow's dry run starts it. Each command must read UNKNOWN, exit 2,
 *  name what it lacks and leave the state as it found it: a command that passed or failed on
 *  nothing would read as a verdict on an edge nobody asked.
 */

import { expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const states = temporaryDirectories("outside-edge-dry-run");

/** Each command, and what its output must name as the input it lacks. */
const lacking = [
  ["run", "OUTSIDE_INVITE_URL is not set"],
  ["revoke", "OUTSIDE_EDGE_STATE holds no origin"],
  ["grants", "OUTSIDE_EDGE_STATE holds no origin"],
  ["t5", "OUTSIDE_T5_TSV is not set"],
  ["hold", "OUTSIDE_LISTENER_URL is not set"],
  ["release", "no session is held"],
] as const;

for (const [command, lacks] of lacking) {
  test(
    `${command} with no target reads UNKNOWN, exits 2 and names what it lacks`,
    async () => {
      const state = states();
      const { code, stdout, stderr } = await runBounded({
        argv: [process.execPath, "e2e/acceptance/outside-edge.ts", command],
        bound: "short",
        cwd: dispatchPackage,
        env: {
          HOME: process.env.HOME ?? "",
          PATH: process.env.PATH ?? "",
          OUTSIDE_EDGE_STATE: state,
        },
        from: import.meta.url,
      });
      const lines = stdout.trimEnd().split("\n");
      expect(
        { code, last: lines.at(-1)?.split(":")[0], named: stdout.includes(lacks) },
        `${command} with nothing to run against must end UNKNOWN (exit 2) naming "${lacks}"; stdout: ${stdout}; stderr: ${stderr}`
      ).toEqual({ code: 2, last: "UNKNOWN", named: true });
      expect(lines.filter((line) => /\t(PASS|FAIL)$|^(PASS|FAIL)\b/.test(line))).toEqual([]);
      expect(readdirSync(state)).toEqual([]);
    },
    rowLimit("short")
  );
}
