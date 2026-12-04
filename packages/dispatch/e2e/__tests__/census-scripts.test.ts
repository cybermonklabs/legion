/** The `scripts` census group (`web/scripts/census/groups/scripts.ts`) must credit a `bun run`
 *  invocation in a placed shell script that starts at the repository root and runs `cd` into its
 *  package before calling `bun run <name>`, as `e2e/tools/forced-bounded-diagnostic.sh` does for
 *  `test:harness`.
 *
 *  At 0259f65ac, `ran()` checks only `here[0]` (resolved from the file's package directory) and
 *  ignores `here[1]` (resolved from the repository root), so `cd packages/dispatch` resolves to
 *  `packages/dispatch/packages/dispatch`, omitting `forced-bounded-diagnostic.sh` from the places
 *  of `test:harness` and failing with `has no place` when such a script is the sole caller of a
 *  package script.
 */

import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import scriptsGroup from "../../web/scripts/census/groups/scripts";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

test(
  "forced-bounded-diagnostic.sh is printed as a kind 2 place of test:harness",
  async () => {
    const { code, stderr, stdout } = await runBounded({
      argv: ["bun", "web/scripts/census/census.ts", "--group", "scripts"],
      bound: "short",
      cwd: dispatchPackage,
      env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
      from: import.meta.url,
    });
    expect(code, `census scripts exited ${code}:\n${stderr}`).toBe(0);
    const line = stdout
      .split("\n")
      .find((entry) => entry.startsWith("packages/dispatch/package.json script test:harness: "));
    expect(line, "missing test:harness line in census output").toBeDefined();
    expect(line).toContain("kind 2: packages/dispatch/e2e/tools/forced-bounded-diagnostic.sh");
  },
  rowLimit("short")
);

test(
  "a root-invoked shell script that cds into its package places the package script it runs",
  async () => {
    const repo = mkdtempSync(join(tmpdir(), "census-scripts-"));
    try {
      const files: Record<string, string> = {
        "docs/testing.md": "",
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({
          scripts: { "root-called": "bun scripts/target.ts" },
        }),
        "packages/dispatch/scripts/target.ts": "export const ok = true;\n",
        "packages/dispatch/e2e/tools/root-caller.sh":
          "#!/usr/bin/env bash\ncd packages/dispatch || exit 2\nbun run root-called\n",
        "packages/dispatch/e2e/README.md":
          "Run from the repository root: `bash packages/dispatch/e2e/tools/root-caller.sh`.\n",
      };
      for (const [relative, content] of Object.entries(files)) {
        const target = join(repo, relative);
        mkdirSync(dirname(target), { recursive: true });
        writeFileSync(target, content);
      }
      const init = await runBounded({
        argv: ["git", "init", "-q"],
        bound: "short",
        cwd: repo,
        env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
        from: import.meta.url,
      });
      expect(init.code, `git init failed:\n${init.stderr}`).toBe(0);
      const add = await runBounded({
        argv: ["git", "add", "-A"],
        bound: "short",
        cwd: repo,
        env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
        from: import.meta.url,
      });
      expect(add.code, `git add failed:\n${add.stderr}`).toBe(0);

      const result = await scriptsGroup.run(repo);
      expect(result.hits).toEqual([]);
      expect(result.counts).toEqual({ items: 3, placed: 3, unplaced: 0 });
    } finally {
      rmSync(repo, { recursive: true, force: true });
    }
  },
  rowLimit("short", "short")
);
