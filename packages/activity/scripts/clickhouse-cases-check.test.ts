import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const temporary = temporaryDirectories("activity-cases-check", { root: memoryRoot() });
const check = join(import.meta.dir, "clickhouse-cases-check.py");
const plain = 'test("reads the store", () => {\n  expect(1).toBe(1);\n});\n';

// The check runs from the target's copy of the package, over the store test files under it. Each
// file here has one case in the report that ran and asserted.
function run(sources: Readonly<Record<string, string>>, ci: string | undefined) {
  const dir = temporary();
  mkdirSync(join(dir, "server"));
  const suites = Object.entries(sources).map(([name, source]) => {
    const file = `server/${name}.clickhouse.test.ts`;
    writeFileSync(join(dir, file), source);
    return `<testsuite name="${file}" file="${file}" tests="1" assertions="1" failures="0" skipped="0"><testcase name="reads the store" classname="" file="${file}" assertions="1" /></testsuite>`;
  });
  writeFileSync(
    join(dir, "report.xml"),
    `<?xml version="1.0" encoding="UTF-8"?>\n<testsuites skipped="0">${suites.join("")}</testsuites>\n`
  );
  const { CI: _, ...env } = process.env;
  const done = Bun.spawnSync(["python3", "-I", check, "report.xml"], {
    cwd: dir,
    env: ci === undefined ? env : { ...env, CI: ci },
  });
  return { code: done.exitCode, lines: done.stderr.toString().trimEnd().split("\n") };
}

test("store files without .only pass", () => {
  expect(run({ a: plain, b: `${plain}// test.only in a comment is no case\n` }, undefined)).toEqual(
    {
      code: 0,
      lines: [
        "clickhouse-cases-check: 2 cases ran in 2 files, each with an assertion, and none skipped",
      ],
    }
  );
});

test.each([undefined, "true", "false"])(
  "a store file that registers .only fails with CI %p",
  (ci) => {
    const left = (only: string) =>
      `${plain}// test.only in a comment is no case\n${only}("left", () => {});\n`;
    const { code, lines } = run(
      { a: plain, b: left("test.only"), c: left("describe.only"), d: left("it.only.each([[1]])") },
      ci
    );
    expect(code).toBe(1);
    expect(lines.filter((line) => line.includes("registers .only"))).toEqual(
      ["b", "c", "d"].map(
        (name) =>
          `clickhouse-cases-check: server/${name}.clickhouse.test.ts:5 registers .only, which leaves the file's other cases out`
      )
    );
  }
);
