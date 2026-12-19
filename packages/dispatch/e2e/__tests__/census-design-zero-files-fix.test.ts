import { expect, test } from "bun:test";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

// A census run that reads 0 files fails as UNKNOWN. A --paths prefix outside the roots the group
// reads (packages/dispatch/web/src, packages/proof-editor/src) is the usual cause, so the output
// names those roots.

const script = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const dispatch = fileURLToPath(new URL("../..", import.meta.url));

test(
  "a run that reads 0 files names the roots a --paths prefix must be under",
  async () => {
    const { code, stdout } = await runBounded({
      argv: [process.execPath, script, "--group", "design", "--paths", "packages/daemon/"],
      bound: "toolRun",
      cwd: join(dispatch),
      from: import.meta.url,
    });
    expect(code).toBe(1);
    expect(stdout).toContain("UNKNOWN: group design read 0 files");
    expect(stdout).toContain("packages/dispatch/web/src");
    expect(stdout).toContain("packages/proof-editor/src");
  },
  rowLimit("toolRun")
);
