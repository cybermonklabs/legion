/** Job: bun test lets a row, hook or file set a timeout longer than its command's guard, so this
 *  file reads the web/src tests, the harness files that stay in the lane and each lane's command,
 *  and refuses any guard they set of their own or any `--timeout` above the 60 s guard. */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import ts from "typescript";
import { bazelSteps } from "../../web/scripts/census/bazel-steps";
import {
  collectedDirectory,
  collectedTestFile,
  sourceFiles,
} from "../../web/src/__tests__/source-files";
import { staysHarnessFiles } from "../harness-lane-files";
import { type CensusFile, calleeName, forEachNode, parseCode } from "../tools/census/rule";
import { rule as rowGuard } from "../tools/census/rules/row-guard";

const dispatchDir = resolve(import.meta.dir, "../..");

const hooks = new Set(["beforeAll", "afterAll", "beforeEach", "afterEach", "onTestFinished"]);

/** Each guard the files set: a row's own timeout or a `rowLimit` call outside one, as the census's
 *  `row-guard` rule names them, and the hook and file guards that rule leaves out: a hook's
 *  timeout after its function, and `setDefaultTimeout` or `jest.setTimeout`. */
async function guardSites(files: readonly CensusFile[]): Promise<string[]> {
  const sites = (await rowGuard.find(files)).map(({ file, content }) => `${file} row ${content}`);
  for (const file of files) {
    const source = parseCode(file);
    forEachNode(source, (node) => {
      if (!ts.isCallExpression(node)) return;
      const name = calleeName(node);
      const callee = node.expression.getText(source);
      let limit: ts.Expression | undefined;
      let kind: string;
      if (name !== undefined && hooks.has(name)) {
        limit = node.arguments[1];
        kind = "hook";
      } else if (name === "setDefaultTimeout" || callee === "jest.setTimeout") {
        limit = node.arguments[0];
        kind = "file";
      } else return;
      if (limit === undefined) return;
      const line = source.getLineAndCharacterOfPosition(limit.getStart(source)).line + 1;
      sites.push(`${file.path}:${line} ${kind} ${callee}: ${limit.getText(source)}`);
    });
  }
  return sites.sort();
}

async function assertNoOwnGuards(files: readonly string[]): Promise<void> {
  if (files.length === 0) throw new Error("UNKNOWN: read no files for row guards");
  // The census names a file by its path from the repository root, and its `row-guard` rule
  // chooses the files it reads by that path.
  const sites = await guardSites(
    files.map((file) => ({
      path: `packages/dispatch/${file}`,
      // census: checks how source is written: each lane file's text goes to the row-guard rule and the hook and file guard scan
      text: readFileSync(join(dispatchDir, file), "utf8"),
    }))
  );
  if (sites.length > 0) throw new Error(`Found row, hook or file guards:\n${sites.join("\n")}`);
}

test("no web/src test file sets a row, hook or file guard of its own", async () => {
  const files = sourceFiles(join(dispatchDir, "web/src"), {
    directory: collectedDirectory,
    file: (name) => collectedTestFile.test(name),
  });
  await assertNoOwnGuards(files.map((file) => `web/src/${file}`));
});

test("no STAYS file of e2e/__tests__ sets a row, hook or file guard of its own", async () => {
  const files = staysHarnessFiles(dispatchDir);
  expect(files).toContain("e2e/__tests__/harness-up-interrupt.test.ts");
  expect(files).toContain("e2e/__tests__/signal-ignores.test.ts");
  await assertNoOwnGuards(files.filter((file) => !file.startsWith("e2e/__tests__/fixtures/")));
});

test("a planted named-constant guard, options guard, hook guard and file guard are each found", async () => {
  const path = "packages/dispatch/e2e/__tests__/planted.test.ts";
  const text = `
    import { beforeAll, jest, setDefaultTimeout, test } from "bun:test";
    const explorationTimeout = 60_000;
    test.skipIf(false)("named", () => {}, explorationTimeout);
    test.each([1])("options", { timeout: 60_000 }, () => {});
    beforeAll(
      () => {},
      60_000,
    );
    beforeAll(() => {});
    setDefaultTimeout(30_000);
    jest.setTimeout(20_000);
    test("no guard", () => {});
    function wrap(fn: () => void): () => void { return fn; }
    test("a callback factory is not a guard", wrap(() => {}));
  `;
  expect(await guardSites([{ path, text }])).toEqual([
    `${path} row named`,
    `${path} row options`,
    `${path}:11 file setDefaultTimeout: 30_000`,
    `${path}:12 file jest.setTimeout: 20_000`,
    `${path}:8 hook beforeAll: 60_000`,
  ]);
});

type Manifest = { scripts: Record<string, string>; "//"?: string[] };

function readManifest(directory: string): Manifest {
  return JSON.parse(readFileSync(join(directory, "package.json"), "utf8")) as Manifest;
}

function timeoutFlags(command: string): number[] {
  return [...command.matchAll(/(?:^|\s)--timeout(?:=|\s+)["']?(\d+)/g)].map((match) =>
    Number(match[1])
  );
}

test("package.json's test scripts and BUILD.bazel's lanes hold no --timeout above 60000, and the lanes run the test script's commands", () => {
  const { scripts } = readManifest(dispatchDir);
  // Each lane's `before` (`same_test_script`) fails where package.json's `test` is not
  // `_TEST_SCRIPT`, so the lanes below run the script's commands only while the two agree.
  const build = readFileSync(join(dispatchDir, "BUILD.bazel"), "utf8");
  expect(/^_TEST_SCRIPT = "([^"]*)"$/m.exec(build)?.[1]).toBe(scripts.test);
  const lanes = bazelSteps(resolve(dispatchDir, "../.."))
    .steps.filter(
      ({ label, words }) =>
        label.startsWith("//packages/dispatch:") &&
        words[1] === "run" &&
        words[2].startsWith("test")
    )
    .map(({ label, words }) => [label, words.join(" ")] as const);
  const [contracts, ...commands] = scripts.test.split(" && ");
  expect(contracts).toBe("bun run build:contracts");
  expect(lanes.map(([, command]) => command).sort()).toEqual(commands.sort());
  const targets = [...build.matchAll(/^bun_test\(\n([\s\S]*?)^\)/gm)].map((match) => match[1]);
  const harness = targets.find((target) => /^\s*name = "bun_test_harness",$/m.test(target));
  expect(harness?.match(/^\s*before = (.+),$/m)?.[1]).toContain(
    "cd packages/dispatch && bun run build:contracts\\n"
  );
  const checked = [
    ...Object.entries(scripts).filter(([name]) => name === "test" || name.startsWith("test:")),
    ...lanes,
  ];
  const above = checked.flatMap(([name, command]) =>
    timeoutFlags(command)
      .filter((ms) => ms > 60_000)
      .map((ms) => `${name}: --timeout ${ms}`)
  );
  if (above.length > 0) throw new Error(`Guards above 60000 ms:\n${above.join("\n")}`);
});

test("proof-editor's default --timeout is at most twice the slowest loaded reading its package.json records", () => {
  const manifest = readManifest(resolve(dispatchDir, "../proof-editor"));
  const guard = timeoutFlags(manifest.scripts.test).at(-1);
  const reading = manifest["//"]
    ?.join("\n")
    .match(
      /slowest loaded (?:row or hook|row|hook) without a guard of its own:\s*([\d,.]+)\s*ms/i
    )?.[1];
  const loadedMs = Number(reading?.replaceAll(",", ""));
  if (guard === undefined || guard === 0 || !Number.isFinite(loadedMs) || loadedMs <= 0) {
    throw new Error(
      `proof-editor/package.json (--timeout ${guard}) must record the slowest loaded row or hook without a guard of its own: <reading> ms`
    );
  }
  if (guard > loadedMs * 2) {
    throw new Error(
      `proof-editor/package.json --timeout ${guard} is above twice the slowest loaded unguarded reading (${loadedMs} ms)`
    );
  }
});
