import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const packageRoot = join(import.meta.dir, "../../..");
test("Dispatch's preload fails a row whose update is outside act", async () => {
  const manifest = JSON.parse(readFileSync(join(packageRoot, "package.json"), "utf8")) as {
    scripts: { "test:web": string };
  };
  const [runner, ...args] = manifest.scripts["test:web"].split(" ");
  expect(runner).toBe("bun");
  const { FORCE_COLOR: _forced, ...env } = process.env;
  const child = Bun.spawn(
    [
      process.execPath,
      ...args,
      "./../design/tests/testing/act-rule.fixture.tsx",
      "-t",
      "^a state set outside act fails its row$",
    ],
    {
      cwd: packageRoot,
      env: { ...env, NO_COLOR: "1" },
      stdout: "ignore",
      stderr: "pipe",
      timeout: 30_000,
    }
  );
  const [output, exit] = await Promise.all([new Response(child.stderr).text(), child.exited]);
  expect(exit, output).toBe(1);
  expect(output).toContain("(fail) a state set outside act fails its row");
  expect(output).toContain("update outside act in CountSetOutsideAct");
  expect(output).toContain("React printed 1 act message(s) in or before this row:");
});
