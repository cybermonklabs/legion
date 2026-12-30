import { afterAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const RULE_DIR = import.meta.dir;
const FIXTURES_NM = join(RULE_DIR, "..", "node_modules");

const RULE_FILES = ["check-package.ts", "list.ts", "no-test-sleep.grit", "plugin.json"];

type CheckResult = { exitCode: number; stdout: string; stderr: string };

function makeTree(name: string): string {
  const dir = mkdtempSync(join(tmpdir(), `sleep-rule-regression-${name}-`));
  mkdirSync(join(dir, "packages", "test-fixtures", "sleep-rule"), { recursive: true });
  for (const file of RULE_FILES) {
    writeFileSync(
      join(dir, "packages", "test-fixtures", "sleep-rule", file),
      readFileSync(join(RULE_DIR, file))
    );
  }
  symlinkSync(FIXTURES_NM, join(dir, "node_modules"));
  return dir;
}

function writeTestFile(tree: string, pkg: string, name: string, content: string): string {
  const rel = `packages/${pkg}/tests/${name}`;
  mkdirSync(join(tree, `packages/${pkg}/tests`), { recursive: true });
  writeFileSync(join(tree, rel), content);
  return rel;
}

function writeInputs(tree: string, files: string[], listed: string[]): void {
  writeFileSync(join(tree, "files"), files.join("\n") + (files.length > 0 ? "\n" : ""));
  writeFileSync(join(tree, "listed"), listed.join("\n") + (listed.length > 0 ? "\n" : ""));
}

function patchPluginJson(tree: string, mutate: (cfg: Record<string, unknown>) => void): void {
  const path = join(tree, "packages", "test-fixtures", "sleep-rule", "plugin.json");
  const cfg = JSON.parse(readFileSync(path, "utf8"));
  mutate(cfg);
  writeFileSync(path, JSON.stringify(cfg, null, 2));
}

function runChecker(tree: string): CheckResult {
  const result = Bun.spawnSync(
    ["bun", "run", "packages/test-fixtures/sleep-rule/check-package.ts"],
    {
      cwd: tree,
      env: {
        ...process.env,
        TEST_SRCDIR: tree,
        SLEEP_RULE_FILES: "files",
        SLEEP_RULE_LISTED: "listed",
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    },
  );
  const stdout = result.stdout.toString();
  const stderr = result.stderr.toString();
  if (result.exitCode === 2 || (result.exitCode !== 0 && result.exitCode !== 1)) {
    throw new Error(
      `check-package.ts exited ${result.exitCode}\nstdout: ${stdout}\nstderr: ${stderr}`,
    );
  }
  return { exitCode: result.exitCode, stdout, stderr };
}

const trees: string[] = [];

function tree(name: string): string {
  const t = makeTree(name);
  trees.push(t);
  return t;
}

afterAll(() => {
  for (const t of trees) rmSync(t, { recursive: true, force: true });
});

describe("no-needle pre-filter regressions", () => {
  test("no-plugin: canary fails (empty filter set)", () => {
    const t = tree("no-plugin");
    const f = writeTestFile(t, "r", "clean.test.ts", "export const x = 1;\n");
    writeInputs(t, [f], []);
    patchPluginJson(t, (cfg) => {
      delete cfg["plugins"];
    });
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("the plugin did not report its canary");
  });

  test("parse error in a clean file (no needles)", () => {
    const t = tree("parse-error");
    const f = writeTestFile(t, "r", "broken.test.ts", "export const x = ;\n");
    writeInputs(t, [f], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("Biome reported parse:");
    expect(result.stdout).toContain("broken.test.ts");
  });

  test("debugger in a clean file: no false positive", () => {
    const t = tree("debugger");
    const f = writeTestFile(t, "r", "dbg.test.ts", "debugger;\n");
    writeInputs(t, [f], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("the plugin reported its canary");
  });

  test("custom configured lint rule fires on a clean file", () => {
    const t = tree("custom-rule");
    const f = writeTestFile(t, "r", "negzero.test.ts", "let a = 0;\nif (a === -0) a++;\n");
    writeInputs(t, [f], []);
    patchPluginJson(t, (cfg) => {
      (cfg["linter"] as Record<string, unknown>)["rules"] = {
        preset: "none",
        suspicious: { noCompareNegZero: "error" },
      };
    });
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("noCompareNegZero");
  });

  test("mixed batch: clean, broken and sleep file", () => {
    const t = tree("mixed");
    const clean = writeTestFile(t, "r", "ok.test.ts", "export const a = 1;\n");
    const broken = writeTestFile(t, "r", "bad.test.ts", "export const b = ;\n");
    const sleepy = writeTestFile(t, "r", "nap.test.ts", "await Bun.sleep(1);\n");
    writeInputs(t, [clean, broken, sleepy], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("bad.test.ts");
    expect(result.stdout).toContain("Biome reported parse:");
    expect(result.stdout).toContain("nap.test.ts");
    expect(result.stdout).toContain("no-test-sleep:");
    expect(result.stdout).not.toContain("ok.test.ts:");
  });
});

describe("equivalence with active list", () => {
  test("healthy run exits 0 with correct listed data", () => {
    const t = tree("healthy-listed");
    const listed = writeTestFile(
      t,
      "r",
      "allowed.test.ts",
      'import { test } from "bun:test";\ntest("x", async () => { await Bun.sleep(1); });\n',
    );
    const clean = writeTestFile(t, "r", "other.test.ts", "export const x = 1;\n");
    writeInputs(t, [listed, clean], [listed]);
    const result = runChecker(t);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("2 test file(s) in scope, 1 listed");
    expect(result.stdout).toContain("the plugin reported its canary");
  });

  test("listed file without a sleep call is a problem", () => {
    const t = tree("stale-list");
    const f = writeTestFile(t, "r", "stale.test.ts", "export const x = 1;\n");
    writeInputs(t, [f], [f]);
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("listed, but the rule reports no sleep in it");
  });
});

describe("suppression detection", () => {
  test("biome-ignore suppression of the sleep rule", () => {
    const t = tree("suppression");
    const f = writeTestFile(
      t,
      "r",
      "suppressed.test.ts",
      "// biome-ignore lint/plugin/no-test-sleep: testing\nawait Bun.sleep(1);\n",
    );
    writeInputs(t, [f], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("a comment that suppresses the rule no-test-sleep");
  });
});

describe("stealthy needle spellings", () => {
  test("'sleepiness' (contains 'sleep') goes to plugin batch", () => {
    const t = tree("stealthy-sleep");
    const f = writeTestFile(t, "r", "sleepy.test.ts", 'const x = "sleepiness";\n');
    writeInputs(t, [f], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("the plugin reported its canary");
  });

  test("setTimeout in a comment goes to plugin batch", () => {
    const t = tree("stealthy-timeout");
    const f = writeTestFile(
      t,
      "r",
      "cmt.test.ts",
      "// uses setTimeout\nexport const x = 1;\n",
    );
    writeInputs(t, [f], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toContain("the plugin reported its canary");
  });

  test("file with no needle goes to clean batch", () => {
    const t = tree("stealthy-clean");
    const f = writeTestFile(t, "r", "pure.test.ts", "export const x = ;\n");
    writeInputs(t, [f], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("Biome reported parse:");
  });
});

describe("per-file discovery", () => {
  test("discovery runs on all files including clean ones", () => {
    const t = tree("discovery");
    const withNeedle = writeTestFile(t, "r", "has.test.ts", "await Bun.sleep(1);\n");
    const noNeedle = writeTestFile(t, "r", "clean.test.ts", "export const x = 1;\n");
    writeInputs(t, [withNeedle, noNeedle], []);
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("no-test-sleep:");
    expect(result.stdout).not.toContain("Biome does not read this test file");
  });

  test("config that excludes a clean file is caught by discovery", () => {
    const t = tree("discovery-exclude");
    const withNeedle = writeTestFile(t, "r", "has.test.ts", "await Bun.sleep(1);\n");
    const noNeedle = writeTestFile(t, "r", "clean.test.ts", "export const x = 1;\n");
    writeInputs(t, [withNeedle, noNeedle], []);
    patchPluginJson(t, (cfg) => {
      (cfg["files"] as Record<string, unknown>)["includes"] = [
        "**/*.test.ts",
        "!**/clean.test.ts",
      ];
    });
    const result = runChecker(t);
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain("packages/r/tests/clean.test.ts");
    expect(result.stdout).toContain(
      "Biome does not read this test file",
    );
  });
});
