import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import ts from "typescript";
import { memberName, parseSource, visitSource } from "../../web/src/__tests__/clock-movers";
import { selectListings, warmListings } from "../tools/warm-listings";
import { harnessListings, listings, runtimeListingExceptions } from "./harness-listings";
import { listingKey } from "./listing-cache";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const scratch = temporaryDirectories("harness-listings");

function unregisteredCalls(file: string, text: string): string[] {
  if (file === "e2e/__tests__/harness-listings.ts") return [];
  const source = parseSource(file, text);
  const names = new Set(["listing"]);
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier)) {
      continue;
    }
    if (!/(?:^|\/)playwright-listing(?:\.ts)?$/.test(statement.moduleSpecifier.text)) continue;
    const bindings = statement.importClause?.namedBindings;
    if (!bindings || !ts.isNamedImports(bindings)) continue;
    for (const specifier of bindings.elements) {
      if (specifier.propertyName?.text === "listing") names.add(specifier.name.text);
    }
  }
  const faults: string[] = [];
  // Each exception allows one call of its file whose config argument reads as it names.
  const allowed = runtimeListingExceptions
    .filter((exception) => exception.file === file)
    .map((exception) => exception.config as string);
  visitSource(source, (node) => {
    if (!ts.isCallExpression(node) || !names.has(memberName(node.expression) ?? "")) return;
    const config = node.arguments[1]?.getText(source);
    const at = config === undefined ? -1 : allowed.indexOf(config);
    if (at !== -1) {
      allowed.splice(at, 1);
      return;
    }
    const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
    faults.push(`${file}:${line + 1}: add this Playwright listing to harness-listings.ts`);
  });
  return faults;
}

function requireRegisteredCalls(root: string, files: readonly string[]): void {
  const faults = files.flatMap((file) =>
    unregisteredCalls(file, readFileSync(join(root, file), "utf8"))
  );
  if (faults.length > 0) throw new Error(faults.join("\n"));
}

test("harness rows and tools take their Playwright listings from the table", () => {
  const files = ["e2e/__tests__", "e2e/tools"].flatMap((directory) =>
    readdirSync(join(dispatchPackage, directory), { withFileTypes: true })
      .filter((entry) => entry.isFile() && entry.name.endsWith(".ts"))
      .map((entry) => `${directory}/${entry.name}`)
      .sort()
  );
  requireRegisteredCalls(dispatchPackage, files);
});

test("a raw listing planted in a scratch copy fails the inventory at its file and line", async () => {
  const root = scratch();
  const [{ file }] = runtimeListingExceptions;
  const source = readFileSync(join(dispatchPackage, file), "utf8");
  const target = Bun.file(join(root, file));
  const planted = 'listing(import.meta.url, "e2e/playwright.config.ts", {});\n';
  await Bun.write(target, planted + source);
  expect(() => requireRegisteredCalls(root, [file])).toThrow(
    `${file}:1: add this Playwright listing to harness-listings.ts`
  );
});

test("listing names and cache keys are unique, and every listing has a reader", () => {
  const names = new Set(harnessListings.map((spec) => spec.name));
  const keys = new Set(
    harnessListings.map((spec) =>
      listingKey(
        {
          configPath: spec.configPath,
          cwd: dispatchPackage,
          env: spec.environment,
          extra: spec.extra,
          reporters: spec.reporters,
        },
        "same digest"
      )
    )
  );
  expect(names.size).toBe(harnessListings.length);
  expect(keys.size).toBe(harnessListings.length);
  for (const spec of harnessListings) {
    expect(spec.readers.length, spec.name).toBeGreaterThan(0);
  }
});

test("file paths select their listings, and Bun option values do not select files", () => {
  const file = "e2e/__tests__/pull-request-lane.test.ts";
  const other = "e2e/__tests__/no-browser-rows.test.ts";
  const select = (args: readonly string[]) => selectListings(harnessListings, args);
  expect(
    select([
      "--randomize",
      join(dispatchPackage, file),
      "--seed=42",
      "--rerun-each",
      "2",
      "-t",
      other,
      "--reporter=junit",
      "--reporter-outfile",
      other,
      "--preload",
      other,
    ])
  ).toEqual([listings.pullRequest, listings.full, listings.askCard]);
  expect(select(["e2e/__tests__/harness-listings.test.ts"])).toEqual([]);
  expect(select(["./e2e/__tests__/row-map.test.ts"])).toEqual([
    listings.default,
    listings.clockAndBus,
  ]);
  expect(select(["e2e/tools/row-map.ts"])).toEqual([listings.default, listings.clockAndBus]);
  expect(select(["--seed", "42"]).length).toBe(harnessListings.length);
  expect(select([file, "e2e/__tests__/"]).length).toBe(harnessListings.length);
});

test("the first listing runs alone and no more than two run together after it", async () => {
  const specs = harnessListings.slice(0, 5);
  const first = Promise.withResolvers<void>();
  const started: string[] = [];
  let active = 0;
  let peak = 0;
  const done = warmListings(specs, async (spec) => {
    started.push(spec.name);
    peak = Math.max(peak, ++active);
    if (spec === specs[0]) await first.promise;
    else await Promise.resolve();
    active -= 1;
  });
  const startedAlone = [...started];
  first.resolve();
  await done;
  expect(startedAlone).toEqual([specs[0].name]);
  expect(started).toEqual(specs.map((spec) => spec.name));
  expect(peak).toBe(2);
});

test("a failed listing is named and the warm step starts no further listings", async () => {
  const started: string[] = [];
  const specs = harnessListings.slice(0, 4);
  const done = warmListings(specs, async (spec) => {
    started.push(spec.name);
    if (spec === specs[1]) throw new Error("planted listing failure");
  });
  await expect(done).rejects.toThrow(`warm listings: ${specs[1].name} failed`);
  expect(started).toEqual(specs.slice(0, 3).map((spec) => spec.name));
});
