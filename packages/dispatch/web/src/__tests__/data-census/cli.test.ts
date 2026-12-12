import { describe, expect, type Mock, spyOn, test } from "bun:test";
import * as fs from "node:fs";
import { mkdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { FETCH_URL_NOT_READ, kindsForGroup, runCensus } from "../../../scripts/data-census/kinds";
import { formatReport, parseCliArgs, runCli, USAGE } from "../../../scripts/data-census/main";
import { quietConsoleError } from "../act-warnings";
import { createVirtualTree } from "./virtual-tree";

const scratch = temporaryDirectories("data-census-cli");

/** The line the plain report prints right after the count of files it read. */
const BREACH_LINE =
  "breach: a place where the web app reads server data in a way that INFRA-7103 removes";

function printedText(spy: Mock<typeof console.log>): string {
  return spy.mock.calls.map((call) => call.join(" ")).join("\n");
}

/** Runs the command and returns its exit code with what it printed to stdout. */
function runPrinting(
  argv: readonly string[],
  packageDir: string
): { readonly code: number; readonly out: string } {
  const printed = spyOn(console, "log").mockImplementation(() => {});
  try {
    const code = runCli(argv, packageDir);
    return { code, out: printedText(printed) };
  } finally {
    printed.mockRestore();
  }
}

/** Writes a package of one production file at `root/packages/dispatch`, beside a
 *  `packages/contracts/schemas` holding the OpenAPI entry files `openapi` names by their path
 *  under it, and returns the package's directory. */
function writePackage(root: string, openapi: Readonly<Record<string, string>>): string {
  const packageDir = join(root, "packages/dispatch");
  mkdirSync(join(packageDir, "web/src"), { recursive: true });
  writeFileSync(
    join(packageDir, "tsconfig.json"),
    JSON.stringify({ compilerOptions: { noLib: true, types: [] }, include: ["web/src"] })
  );
  writeFileSync(join(packageDir, "web/src/main.tsx"), "export const ok = 1;\n");
  const schemas = join(root, "packages/contracts/schemas");
  for (const [name, text] of Object.entries(openapi)) {
    mkdirSync(dirname(join(schemas, name)), { recursive: true });
    writeFileSync(join(schemas, name), text);
  }
  return packageDir;
}

/** The OpenAPI entry files of both documents, each read as a document with no path. */
const EMPTY_OPENAPI = {
  "dispatch-openapi-v2/metadata.json": "{}",
  "dispatch-openapi/metadata.json": "{}",
};

describe("data census CLI arguments and formatting", () => {
  test("parseCliArgs requires --group wire|reads and refuses unknown flags or groups, which runCli prints with the usage and exits 2", () => {
    expect(parseCliArgs(["--group", "wire"])).toEqual({
      ok: true,
      options: { group: "wire", json: false },
    });
    expect(parseCliArgs(["--group=reads", "--json"])).toEqual({
      ok: true,
      options: { group: "reads", json: true },
    });

    const missing = parseCliArgs([]);
    expect(missing.ok).toBe(false);
    const badGroup = parseCliArgs(["--group", "other"]);
    expect(badGroup.ok).toBe(false);
    const badFlag = parseCliArgs(["--group", "wire", "--bogus"]);
    expect(badFlag.ok).toBe(false);

    const errors = quietConsoleError();
    expect(runCli(["--group", "other"])).toBe(2);
    const printed = printedText(errors);
    expect(printed).toContain('error: invalid --group "other"');
    expect(printed).toContain(USAGE);
  });

  test("an unknown flag, alone or in its = form, is a usage error: runCli names it, prints the usage and no report, and exits 2", () => {
    const packageDir = scratch();
    const errors = quietConsoleError();
    for (const flag of ["--bogus", "--bogus=1"]) {
      errors.mockClear();
      const { code, out } = runPrinting(["--group", "wire", flag], packageDir);
      const printed = printedText(errors);

      expect({ code, flag, out }).toEqual({ code: 2, flag, out: "" });
      expect(printed).toStartWith(`error: unknown argument "${flag}"`);
      expect(printed).toContain(USAGE);
    }
  });

  test("formatReport prints the files read, then what a breach is, then each hit with its file, line and symbol, then the count lines and the inventory, and exits 1 when a breach is above 0", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function bad(x: unknown, url: string) {
            const a = x as string;
            const b = fetch(url);
            return [a, b];
          }
        `,
      },
    });
    const census = runCensus(tree, "wire");
    const report = formatReport(census, { json: false });

    expect(report.exitCode).toBe(1);
    expect(report.lines.slice(0, 3)).toEqual([
      "files read: 1 (1 production, 1 package)",
      BREACH_LINE,
      "assertion-of-any-or-unknown web/src/main.tsx:3 x as string",
    ]);
    expect(report.lines).toContain("count zod-import 0: A production import of zod or zod/*.");
    const inventory = report.lines.findIndex((line) =>
      line.startsWith("inventory fetch-url-not-read (1): ")
    );
    expect(inventory).toBeGreaterThan(-1);
    expect(report.lines[inventory + 1]).toBe("  web/src/main.tsx:4 fetch(url)");
  });

  test("each count line and each inventory header of the plain report says, after its count, in its kind's sentence what it counts", () => {
    const tree = createVirtualTree({ files: { "web/src/main.tsx": "export const ok = 1;\n" } });
    for (const group of ["wire", "reads"] as const) {
      const { lines } = formatReport(runCensus(tree, group), { json: false });
      const kinds = kindsForGroup(group);
      const inventories = [
        ...kinds.filter((kind) => kind.role === "inventory"),
        ...(group === "wire" ? [FETCH_URL_NOT_READ] : []),
      ];

      expect(lines[1]).toBe(BREACH_LINE);
      expect(lines.filter((line) => line.startsWith("count "))).toEqual(
        kinds.map((kind) => `count ${kind.id} 0: ${kind.description}`)
      );
      expect(lines.filter((line) => line.startsWith("inventory "))).toEqual(
        inventories.map((inventory) => `inventory ${inventory.id} (0): ${inventory.description}`)
      );
    }
  });

  test("the --json report says what a breach is and gives each kind of the group its role, sentence and count", () => {
    const tree = createVirtualTree({
      files: { "web/src/main.tsx": `export const route = "/api/v1/issues";\n` },
    });
    const report = formatReport(runCensus(tree, "wire"), { json: true });
    const parsed = JSON.parse(report.lines.join("\n")) as Record<string, unknown>;

    expect(report.exitCode).toBe(1);
    expect(parsed.breach).toBe(BREACH_LINE.slice("breach: ".length));
    expect(parsed.kinds).toEqual(
      kindsForGroup("wire").map((kind) => ({
        count: kind.id === "api-path-literal" ? 1 : 0,
        description: kind.description,
        id: kind.id,
        role: kind.role,
      }))
    );
  });

  test("formatReport lists a timer read alone under its inventory and exits 0, since no breach kind is above 0", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          export function poll(queryClient: { fetchQuery: () => void }) {
            return setInterval(() => queryClient.fetchQuery(), 15_000);
          }
        `,
      },
    });
    const census = runCensus(tree, "reads");
    const report = formatReport(census, { json: false });
    expect(census.counts["timer-read"]).toBe(1);
    expect(report.exitCode).toBe(0);
    const inventory = report.lines.findIndex((line) =>
      line.startsWith("inventory timer-read (1): ")
    );
    expect(inventory).toBeGreaterThan(-1);
    expect(report.lines[inventory + 1]).toStartWith("  web/src/main.tsx:3 setInterval");
  });

  test("formatReport prints UNKNOWN and exits 2 when no files were read or an import is unresolved", () => {
    const emptyTree = createVirtualTree({ files: {} });
    const emptyReport = formatReport(runCensus(emptyTree, "wire"), { json: false });
    expect(emptyReport.exitCode).toBe(2);
    expect(emptyReport.lines.join("\n")).toContain("UNKNOWN");

    const brokenTree = createVirtualTree({
      files: {
        "web/src/main.tsx": `import { x } from "./missing"; export const y = x;`,
      },
    });
    const brokenReport = formatReport(runCensus(brokenTree, "wire"), { json: false });
    expect(brokenReport.exitCode).toBe(2);
    expect(brokenReport.lines.join("\n")).toContain("UNKNOWN");
  });

  test("runCli prints UNKNOWN and exits 2 where it reads no file", () => {
    const { code, out } = runPrinting(["--group", "reads"], scratch());

    expect(code).toBe(2);
    expect(out).toContain("UNKNOWN: data census (reads) could not complete");
    expect(out).toContain("census read 0 files");
  });

  test("runCli prints UNKNOWN and exits 2 when an OpenAPI document's entries are missing, do not parse or hold a path that is not an object, rather than counting hand-written-wire-type 0", () => {
    const unread = runPrinting(
      ["--group", "wire"],
      writePackage(scratch(), { "dispatch-openapi/paths/%2Fapi%2Fv1%2Fx.json": "{ not json" })
    );
    expect(unread.code).toBe(2);
    expect(unread.out).toContain("UNKNOWN: data census (wire) could not complete");
    expect(unread.out).toMatch(/cannot read OpenAPI entries \S*\/dispatch-openapi: /);
    expect(unread.out).toMatch(/OpenAPI entry \S*\/paths\/%2Fapi%2Fv1%2Fx\.json does not parse: /);
    expect(unread.out).toMatch(/cannot read OpenAPI entries \S*\/dispatch-openapi-v2: /);
    expect(unread.out).not.toContain("count hand-written-wire-type");

    const notObject = runPrinting(
      ["--group", "wire"],
      writePackage(scratch(), {
        "dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fx.json": "null",
        "dispatch-openapi/metadata.json": "{}",
      })
    );
    expect(notObject.code).toBe(2);
    expect(notObject.out).toMatch(
      /OpenAPI path \/api\/v2\/x of \S*\/dispatch-openapi-v2 is not a JSON object/
    );

    const read = runPrinting(["--group", "wire"], writePackage(scratch(), EMPTY_OPENAPI));
    expect(read.code).toBe(0);
    expect(read.out).toContain("count hand-written-wire-type 0: ");
  });

  test("runCli prints UNKNOWN and exits 2 where web/src/main.tsx is missing, rather than counting the files it reaches as 0", () => {
    const packageDir = writePackage(scratch(), EMPTY_OPENAPI);
    rmSync(join(packageDir, "web/src/main.tsx"));
    writeFileSync(join(packageDir, "web/src/other.ts"), "export const other = 1;\n");

    const { code, out } = runPrinting(["--group", "wire"], packageDir);
    expect(code).toBe(2);
    expect(out).toContain("UNKNOWN: data census (wire) could not complete");
    expect(out).toContain(
      `entry point ${join(packageDir, "web/src/main.tsx")} is missing or cannot be read`
    );
  });

  test("runCli prints UNKNOWN and exits 2 where it cannot list a directory of the package, and skips one that is gone when it lists it", () => {
    const packageDir = writePackage(scratch(), EMPTY_OPENAPI);
    const gone = join(packageDir, "web/src/gone");
    const locked = join(packageDir, "web/src/locked");
    mkdirSync(gone);
    mkdirSync(locked);
    const refusals: Readonly<Record<string, string>> = { [gone]: "ENOENT", [locked]: "EACCES" };
    const realReaddir = fs.readdirSync;
    const listing = spyOn(fs, "readdirSync").mockImplementation(((
      ...args: Parameters<typeof fs.readdirSync>
    ) => {
      const refusal = refusals[String(args[0])];
      if (refusal !== undefined) throw Object.assign(new Error(refusal), { code: refusal });
      return realReaddir(...args);
    }) as typeof fs.readdirSync);
    try {
      const { code, out } = runPrinting(["--group", "wire"], packageDir);
      expect(code).toBe(2);
      expect(out).toContain(`cannot list ${locked}: EACCES`);
      expect(out).not.toContain(gone);
    } finally {
      listing.mockRestore();
    }
  });

  test("runCli prints UNKNOWN and exits 2 where a link in the package names itself, and skips a link that names nothing", () => {
    const packageDir = writePackage(scratch(), EMPTY_OPENAPI);
    const loop = join(packageDir, "web/src/loop");
    symlinkSync("loop", loop);
    symlinkSync("missing.ts", join(packageDir, "web/src/gone.ts"));

    const { code, out } = runPrinting(["--group", "wire"], packageDir);
    expect(code).toBe(2);
    expect(out).toContain(`cannot follow the link ${loop}: `);
    expect(out).not.toContain("gone.ts");
  });
});
