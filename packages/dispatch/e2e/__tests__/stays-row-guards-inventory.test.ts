import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import ts from "typescript";
import {
  collectedTestFile,
  memberName,
  parseSource,
  staysHarnessFiles,
  visitSource,
} from "../../web/src/__tests__/clock-movers";
import { limitsOfFiles } from "../row-limits";
import { sourceFiles } from "../source-files";

const dispatchDir = resolve(import.meta.dir, "../..");
const temporary = temporaryDirectories("dispatch-guard-inventory");

function guardSites(directory: string, files: readonly string[]): string[] {
  const limits = limitsOfFiles(directory, files);
  const sites = new Map<string, string>();
  for (const limit of limits) {
    if (limit.stated) {
      const at = `${limit.file}:${limit.line} ${limit.stated.text}`;
      sites.set(
        at,
        `${limit.file}:${limit.line} ${limit.kind} ${limit.title}: ${limit.stated.text}`
      );
    }
  }
  for (const file of files) {
    const source = parseSource(file, readFileSync(join(directory, file), "utf8"));
    const callbackFactories = new Set<string>();
    visitSource(source, (node) => {
      if (
        ts.isFunctionDeclaration(node) &&
        node.name &&
        node.type &&
        ts.isFunctionTypeNode(node.type)
      ) {
        callbackFactories.add(node.name.text);
      }
    });
    visitSource(source, (node) => {
      if (!ts.isCallExpression(node)) return;
      const line = source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
      const at = `${file}:${line} ${node.getText(source)}`;
      const name = memberName(node.expression);
      if (name === "rowLimit" && !sites.has(at)) sites.set(at, at);
      // The legacy scan treats some callback factories as guard expressions.
      if (name && ts.isIdentifier(node.expression) && callbackFactories.has(name)) sites.delete(at);
    });
  }
  return [...sites.values()].sort();
}

function assertNoOwnGuards(files: string[]): void {
  if (files.length === 0) throw new Error("UNKNOWN: read no files for row guards");
  const sites = guardSites(dispatchDir, files);
  if (sites.length > 0) throw new Error(`Found row, hook or file guards:\n${sites.join("\n")}`);
}

test("no web/src test file sets a row, hook or file guard of its own", () => {
  const files = sourceFiles(join(dispatchDir, "web/src"), {
    directory: (name) => name !== "node_modules" && !name.startsWith("."),
    file: (name) => collectedTestFile.test(name),
  });
  assertNoOwnGuards(files.map((file) => `web/src/${file}`));
});

test("no STAYS file of e2e/__tests__ sets a row, hook or file guard of its own", () => {
  const files = staysHarnessFiles(dispatchDir);
  expect(files).toContain("e2e/__tests__/harness-up-interrupt.test.ts");
  expect(files).toContain("e2e/__tests__/signal-ignores.test.ts");
  assertNoOwnGuards(files.filter((file) => !file.startsWith("e2e/__tests__/fixtures/")));
});

test("a planted named-constant guard, options guard and hook guard are each found", () => {
  const directory = temporary();
  const name = "planted.test.ts";
  writeFileSync(
    join(directory, name),
    `
    import { beforeAll, test } from "bun:test";
    const explorationTimeout = 60_000;
    test.skipIf(false)("named", () => {}, explorationTimeout);
    test.each([1])("options", { timeout: 60_000 }, () => {});
    beforeAll(
      () => {},
      60_000,
    );
    test("no guard", () => {});
    function wrap(fn: () => void): () => void { return fn; }
    test("a callback factory is not a guard", wrap(() => {}));
  `
  );
  expect(guardSites(directory, [name])).toEqual([
    `${name}:4 row "named": explorationTimeout`,
    `${name}:5 row "options": 60_000`,
    `${name}:8 hook beforeAll: 60_000`,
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

test("package.json's test scripts and ci-job-dispatch-ui.yaml's DISPATCH_TEST_ lines hold no --timeout above 60000, and the four commands match", () => {
  const { scripts } = readManifest(dispatchDir);
  const workflow = readFileSync(
    resolve(dispatchDir, "../../.github/workflows/ci-job-dispatch-ui.yaml"),
    "utf8"
  );
  const workflowCommands = new Map(
    [...workflow.matchAll(/^ {2}(DISPATCH_TEST_\w+):\s+([^\r\n]+)$/gm)].map((match) => [
      match[1],
      match[2].trim(),
    ])
  );
  const names = [
    "DISPATCH_TEST_BUILD",
    "DISPATCH_TEST_WEB",
    "DISPATCH_TEST_SIGN_OUT",
    "DISPATCH_TEST_HARNESS",
  ];
  expect([...workflowCommands.keys()].sort()).toEqual([...names].sort());
  expect(scripts.test).toBe(
    names.map((name) => `bun run ${workflowCommands.get(name)}`).join(" && ")
  );
  const checked = [
    ...Object.entries(scripts).filter(([name]) => name === "test" || name.startsWith("test:")),
    ...workflowCommands,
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
