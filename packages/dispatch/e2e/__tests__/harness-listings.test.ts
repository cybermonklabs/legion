/** Job: neither Bun nor Playwright checks the harness's shared listing inventory or whether
 * a file's preload warms its readers before the rows start and reports their failures.
 */
import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import ts from "typescript";
import { memberName, parseSource, visitSource } from "../../web/src/__tests__/clock-movers";
import { selectListings, warmListings } from "../tools/warm-listings";
import { runBounded } from "./bounded-subprocess";
import {
  type HarnessListing,
  harnessListings,
  listings,
  runtimeListingExceptions,
} from "./harness-listings";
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
  const faults = files.flatMap((file) => {
    // census: checks how source is written: each Playwright listing call must come from the table.
    const text = readFileSync(join(root, file), "utf8");
    return unregisteredCalls(file, text);
  });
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
  // census: checks how source is written: a planted raw listing must fail the inventory.
  const source = readFileSync(join(dispatchPackage, file), "utf8");
  const planted = 'listing(import.meta.url, "e2e/playwright.config.ts", {});\n';
  await Bun.write(join(root, file), planted + source);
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
      "--reporter=dots",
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

const warmModule = fileURLToPath(new URL("../tools/warm-listings.ts", import.meta.url));

const plantedPreload = String.raw`import { appendFileSync } from "node:fs";
import { basename } from "node:path";
import { warmBeforeFile } from ${JSON.stringify(warmModule)};
import { listing } from ${JSON.stringify(fileURLToPath(new URL("./playwright-listing.ts", import.meta.url)))};
import planted from "./warm.json";

await warmBeforeFile(process.argv, {
  ...planted.options,
  read: async (spec) => {
    appendFileSync(planted.log, spec.name + " " + basename(Bun.main) + "\n");
    // The real listing child under its own bound, outside the shared cache and its run slots.
    if (planted.realRead) {
      const { configPath, environment, extra, reporters, bound, name } = spec;
      return listing(import.meta.url, configPath, environment, extra, reporters, bound, { cache: false, name });
    }
    if (spec.name.startsWith("failing")) {
      throw new Error("listing " + spec.name + " exited 1: planted stderr");
    }
  },
});
`;

/** Runs `files` as `test:harness` runs its lane, one `bun test --parallel=8` with a preload, so
 *  each file's warm reads the argv Bun gives that file and its failure reaches Bun as that file's. */
async function preloadedRun(
  cwd: string,
  files: readonly string[],
  options: {
    root?: string;
    specs?: readonly HarnessListing[];
    realRead?: boolean;
    bypass?: boolean;
  } = {}
) {
  const log = join(cwd, "started.log");
  const { realRead = false, bypass = false, ...warmOptions } = options;
  await Bun.write(
    join(cwd, "warm.json"),
    JSON.stringify({ log, realRead, options: { ...warmOptions, bypass } })
  );
  await Bun.write(join(cwd, "warm.ts"), plantedPreload);
  for (const file of files) {
    await Bun.write(join(cwd, file), `import { test } from "bun:test";\ntest("row", () => {});\n`);
  }
  const run = await runBounded({
    argv: [process.execPath, "test", "--parallel=8", "--preload", "./warm.ts", ...files],
    bound: realRead ? "generation" : "harnessChild",
    cwd,
    from: import.meta.url,
  });
  const started = existsSync(log) ? readFileSync(log, "utf8").trim().split("\n").sort() : [];
  return { ...run, said: `${run.named}\n${run.stderr}\n${run.stdout}`, started };
}

test("a preload whose argv names no test file warms every listing of the lane", async () => {
  // The file is outside the package, so the argv Bun gives the preload names no file of it.
  const { code, said, started } = await preloadedRun(scratch(), ["outside.test.ts"]);
  expect(code, said).toBe(0);
  expect(started).toEqual(harnessListings.map((spec) => `${spec.name} outside.test.ts`).sort());
});

test("a warm that fails fails that file with the listing's own error, and the others run", async () => {
  const root = scratch();
  const specs = [{ ...listings.reading, name: "failing-a", readers: ["a.test.ts"] }];
  const { code, said, started, stderr } = await preloadedRun(root, ["a.test.ts", "b.test.ts"], {
    root,
    specs,
  });
  expect(code, said).toBe(1);
  expect(stderr).toContain("warm listings: failing-a failed");
  expect(stderr).toContain("listing failing-a exited 1: planted stderr");
  expect(stderr).toMatch(/^ 1 pass$/m);
  expect(stderr).toMatch(/^ 1 fail$/m);
  expect(started).toEqual(["failing-a a.test.ts"]);
});

test("a warm past its listing's bound fails that file with the bounded listing's error", async () => {
  const root = scratch();
  const configPath = join(root, "stuck.config.mjs");
  await Bun.write(
    configPath,
    "Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0);\nexport default {};\n"
  );
  const specs: HarnessListing[] = [
    {
      ...listings.reading,
      name: "bounded-a",
      readers: ["a.test.ts"],
      configPath,
      extra: [],
      bound: "stuckOnPurpose",
    },
  ];
  const { code, said, stderr, started } = await preloadedRun(root, ["a.test.ts", "b.test.ts"], {
    root,
    specs,
    realRead: true,
  });
  expect(code, said).toBe(1);
  expect(stderr).toContain("warm listings: bounded-a failed");
  expect(stderr).toContain("did not end inside the stuckOnPurpose bound of 5000 ms");
  expect(stderr).toContain(configPath);
  expect(stderr).toMatch(/^ 1 pass$/m);
  expect(stderr).toMatch(/^ 1 fail$/m);
  expect(started).toEqual(["bounded-a a.test.ts"]);
});

test("the listing-cache bypass starts no preload listing", async () => {
  const { code, said, started } = await preloadedRun(scratch(), ["outside.test.ts"], {
    bypass: true,
  });
  expect(code, said).toBe(0);
  expect(started).toEqual([]);
});

test("a file whose readers need no listing starts no listing", async () => {
  const root = scratch();
  const specs = [{ ...listings.reading, name: "planted-a", readers: ["a.test.ts"] }];
  const { code, said, started } = await preloadedRun(root, ["a.test.ts", "none.test.ts"], {
    root,
    specs,
  });
  expect(code, said).toBe(0);
  expect(started).toEqual(["planted-a a.test.ts"]);
});
