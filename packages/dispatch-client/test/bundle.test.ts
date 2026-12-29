import { describe, expect, test } from "bun:test";
import { join } from "node:path";

function bundlePath(): string {
  const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_DISPATCH_CLI_BUNDLE: bundle } = process.env;
  if (TEST_SRCDIR && bundle) return join(TEST_SRCDIR, bundle, "dispatch.js");
  throw new Error(
    "this test runs the declared dispatch_cli_bundle: it needs TEST_SRCDIR and BUN_RUNNER_RUNFILE_ONLY_DISPATCH_CLI_BUNDLE"
  );
}

describe("the dispatch CLI bundle", () => {
  test("dispatch --help exits 0 and prints the commands", async () => {
    const child = Bun.spawn([process.execPath, bundlePath(), "--help"], {
      env: { PATH: process.env.PATH },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);

    expect(code, `stdout: ${stdout}\nstderr: ${stderr}`).toBe(0);
    expect(stdout).toContain("dispatch");
  });
});
