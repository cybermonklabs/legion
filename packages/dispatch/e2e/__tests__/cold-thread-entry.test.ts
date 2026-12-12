import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { rowLimit, runBounded } from "./bounded-subprocess";

const PACKAGE_DIR = resolve(import.meta.dir, "../..");

test(
  "a cold new-page ThreadRecord draws text and controls in its first commit without Dashboard",
  async () => {
    // Each invocation, including --rerun-each, gets a new module registry. Reuse the real web
    // lane's DOM, network and act-rule preloads, with the load observer installed before them.
    const manifest = JSON.parse(readFileSync(resolve(PACKAGE_DIR, "package.json"), "utf8")) as {
      scripts: { "test:web": string };
    };
    const [runner, command, ...args] = manifest.scripts["test:web"].split(" ");
    expect(runner).toBe("bun");
    expect(command).toBe("test");
    const { FORCE_COLOR: _forced, ...env } = process.env;
    const run = await runBounded({
      argv: [
        process.execPath,
        "test",
        "--preload",
        "./web/src/__tests__/row-entry-loads.ts",
        ...args,
        "./web/src/features/issue-page/threads/ThreadRecord.cold.fixture.tsx",
      ],
      bound: "short",
      cwd: PACKAGE_DIR,
      env: { ...env, NO_COLOR: "1" },
      from: import.meta.url,
    });
    const output = `${run.stdout}${run.stderr}`;
    expect(run.code, output).toBe(0);
    expect(output).toContain("1 pass");
    expect(output).toContain("0 fail");
  },
  rowLimit("short")
);
