/** Runs the release checks on databases of this invocation's own, never the DSN's base database. */
import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { dropDatabase, sqlAt } from "./psql";

const mode = process.argv[2] ?? "";
const specs: Record<string, string[]> = {
  ordinary: ["math-unchanged.e2e.ts"],
  source: [
    "math-reference-link.e2e.ts",
    "math-source.e2e.ts",
    "math-keyboard.e2e.ts",
    "math-keyboard-selection.e2e.ts",
  ],
  staged: ["math-render.e2e.ts", "math-load.e2e.ts"],
};
if (specs[mode] === undefined)
  throw new Error("usage: bun e2e/math-acceptance.ts ordinary|source|staged");
const server = process.env.LEGION_TEST_PG_DSN;
if (!server) throw new Error("LEGION_TEST_PG_DSN must name the test PostgreSQL server");
if (
  mode === "ordinary" &&
  (!process.env.DISPATCH_MATH_BASE_SERVER_BIN || !process.env.DISPATCH_MATH_BASE_WEB_DIST)
) {
  throw new Error(
    "ordinary requires DISPATCH_MATH_BASE_SERVER_BIN and DISPATCH_MATH_BASE_WEB_DIST built from the unmodified base"
  );
}
if (mode !== "ordinary" && !process.env.DISPATCH_E2E_SERVER_WEB_DIST) {
  throw new Error(
    "source and staged require DISPATCH_E2E_SERVER_WEB_DIST built with both math test settings"
  );
}
const scratch = mode === "ordinary" ? mkdtempSync(join(tmpdir(), "math-baseline-")) : undefined;
const cwd = fileURLToPath(new URL("..", import.meta.url));
const evidence = mkdtempSync(join(tmpdir(), "math-evidence-"));
console.log(`Math acceptance evidence: ${evidence}`);
try {
  for (const variant of mode === "ordinary" ? ["base", "head"] : ["reading", "creating"]) {
    const database = `math_release_${randomUUID().replaceAll("-", "_")}`;
    const url = new URL(server);
    url.pathname = `/${database}`;
    const env: NodeJS.ProcessEnv = { ...process.env, DATABASE_URL: url.href };
    for (const name of [
      "PLAYWRIGHT_BASE_URL",
      "PLAYWRIGHT_DATABASE_URL",
      "DISPATCH_E2E_REUSE_SERVERS",
      "DISPATCH_E2E_STACKS",
      "DISPATCH_TEST_CREATE_STAGED",
      "DISPATCH_E2E_SERVER_BIN",
      "DISPATCH_E2E_SERVER_WEB_DIST",
      "DISPATCH_MATH_BASELINE",
      "DISPATCH_MATH_BASELINE_MODE",
    ])
      delete env[name];
    env.DISPATCH_E2E_TEST_HOOKS = mode === "ordinary" ? "0" : "1";
    if (mode !== "ordinary") env.DISPATCH_TEST_CREATE_STAGED = "1";
    env.DISPATCH_MATH_PAGE_CREATES = variant === "creating" ? "1" : "0";
    if (variant === "creating")
      env.DISPATCH_E2E_SERVER_WEB_DIST = process.env.DISPATCH_E2E_SERVER_WEB_DIST;
    if (scratch) {
      env.DISPATCH_MATH_BASELINE = join(scratch, "base.json");
      env.DISPATCH_MATH_BASELINE_MODE = variant;
    }
    if (variant === "base") {
      env.DISPATCH_E2E_SERVER_BIN = process.env.DISPATCH_MATH_BASE_SERVER_BIN;
      env.DISPATCH_E2E_SERVER_WEB_DIST = process.env.DISPATCH_MATH_BASE_WEB_DIST;
    }
    await sqlAt(server, [`create database ${database}`]);
    try {
      for (const spec of specs[mode]) {
        const child = spawn(
          "bunx",
          [
            "playwright",
            "test",
            "--config",
            "e2e/playwright.config.ts",
            "--project=chromium",
            "--workers=1",
            "--retries=0",
            "--trace=on",
            `--output=${join(evidence, `${variant}-${spec}`)}`,
            `e2e/${spec}`,
          ],
          { cwd, env, stdio: "inherit" }
        );
        const finished = Promise.withResolvers<number>();
        child.once("error", finished.reject);
        child.once("exit", (code) => finished.resolve(code ?? 1));
        const code = await finished.promise;
        if (code !== 0) {
          process.exitCode = code;
          break;
        }
      }
    } finally {
      try {
        await dropDatabase(server, `${database}_broker`);
      } finally {
        await dropDatabase(server, database);
      }
    }
    if (process.exitCode) break;
  }
} finally {
  if (scratch) rmSync(scratch, { recursive: true, force: true });
}
