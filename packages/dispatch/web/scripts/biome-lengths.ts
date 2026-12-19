/**
 * Writes `packages/dispatch/biome-lengths.json`, the baseline of Biome's
 * `style/noExcessiveLinesPerFile` over `packages/dispatch` and `packages/proof-editor`.
 *
 * `bun packages/dispatch/web/scripts/biome-lengths.ts [--root <dir>] [--caps-only]` writes the file
 * in the tree at `<dir>`, this checkout's root by default. The file is a Biome configuration that
 * the root `biome.json` extends, and it holds only `overrides`, in this order:
 *
 * (1) the 400-line cap for every file of the two packages;
 * (2) the 1,000-line cap for each test file of either: a file whose name holds `.test.`, `.spec.`,
 *     `.e2e.`, `fixture` or `.coverage.`, or that stands under a `__tests__` directory;
 * (3) with no `--caps-only`, one ceiling for each file over its cap, at its length as Biome counts
 *     it, sorted by path from the repository root. A ceiling may only come down: a file that grows
 *     past it fails the lint, and the `ratchets` command fails a ceiling that goes up.
 *
 * It writes the caps alone first, so that no ceiling of the file it replaces hides a file's
 * length, then runs the tree's Biome (this checkout's where the tree has none) at the tree's root
 * with the length rule alone and reads each length from Biome's JSON report. It formats the file
 * with the same Biome, under the tree's own `biome.json`.
 *
 * It exits 1 naming what it could not read: a report that is no JSON, or a diagnostic that is not
 * a length.
 */
import { existsSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

/** This checkout's root: this file is `packages/dispatch/web/scripts/biome-lengths.ts`. */
const CHECKOUT = resolve(import.meta.dir, "..", "..", "..", "..");

/** The file this script writes, and the ratchets reader `biome-lengths` reads, from the
 *  repository root. The reader imports this format from here, so this module imports nothing
 *  but Node's, since the ratchets rows copy it alone into their fixture repositories. */
export const LENGTHS_FILE = "packages/dispatch/biome-lengths.json";

/** The two packages the caps hold, from the repository root. */
const PACKAGES = ["packages/dispatch", "packages/proof-editor"];

const PRODUCTION_CAP = 400;
const TEST_CAP = 1000;

/** A test file of a package, below the package's directory. */
const TEST_FILES = [
  "**/*.test.*",
  "**/*.spec.*",
  "**/*.e2e.*",
  "**/*fixture*.*",
  "**/*.coverage.*",
  "**/__tests__/**",
];

/** The category of the length rule's diagnostics in Biome's report. */
const LENGTH_CATEGORY = "lint/style/noExcessiveLinesPerFile";

/** The words of a length diagnostic: the file's length, then the cap it breaks. */
const LENGTH_MESSAGE = /^This file has too many lines \((\d+)\)\. Maximum allowed is \d+\.$/;

const USAGE =
  "usage: bun packages/dispatch/web/scripts/biome-lengths.ts [--root <dir>] [--caps-only]";

/** One override of the file: the length rule at `maxLines` for each path `includes` matches. */
export interface LengthOverride {
  readonly includes: readonly string[];
  readonly linter: {
    readonly rules: {
      readonly style: {
        readonly noExcessiveLinesPerFile: {
          readonly level: "error";
          readonly options: { readonly maxLines: number };
        };
      };
    };
  };
}

interface Options {
  readonly root: string;
  readonly capsOnly: boolean;
}

export function lengthOverride(includes: readonly string[], maxLines: number): LengthOverride {
  return {
    includes,
    linter: {
      rules: { style: { noExcessiveLinesPerFile: { level: "error", options: { maxLines } } } },
    },
  };
}

/** The two caps the file starts with, each with the name the ratchets reader gives it. */
export const CAPS: readonly { readonly name: string; readonly override: LengthOverride }[] = [
  {
    name: "the cap of every file",
    override: lengthOverride(
      PACKAGES.map((directory) => `${directory}/**`),
      PRODUCTION_CAP
    ),
  },
  {
    name: "the cap of test files",
    override: lengthOverride(
      PACKAGES.flatMap((directory) => TEST_FILES.map((glob) => `${directory}/${glob}`)),
      TEST_CAP
    ),
  },
];

/** The options of a run, or null where `args` are not this script's. */
function parseOptions(args: readonly string[]): Options | null {
  const rest = [...args];
  let root = CHECKOUT;
  let capsOnly = false;
  for (let arg = rest.shift(); arg !== undefined; arg = rest.shift()) {
    if (arg === "--caps-only") {
      capsOnly = true;
      continue;
    }
    const directory = arg === "--root" ? rest.shift() : undefined;
    if (directory === undefined) return null;
    root = resolve(directory);
  }
  return { root, capsOnly };
}

/** The tree's own Biome, else this checkout's. */
function biomeOf(root: string): string {
  const own = join(root, "node_modules/.bin/biome");
  return existsSync(own) ? own : join(CHECKOUT, "node_modules/.bin/biome");
}

function writeOverrides(root: string, overrides: readonly LengthOverride[]): void {
  writeFileSync(join(root, LENGTHS_FILE), `${JSON.stringify({ overrides }, null, 2)}\n`);
}

/** The diagnostics of Biome's JSON report, or null where `stdout` is no such report. */
function diagnosticsOf(stdout: string): unknown[] | null {
  let report: unknown;
  try {
    report = JSON.parse(stdout);
  } catch {
    return null;
  }
  if (typeof report !== "object" || report === null || !("diagnostics" in report)) return null;
  return Array.isArray(report.diagnostics) ? report.diagnostics : null;
}

/** The path and length a diagnostic of the length rule names, or null where it names none. */
function lengthOf(diagnostic: unknown): [string, number] | null {
  if (typeof diagnostic !== "object" || diagnostic === null) return null;
  if (!("category" in diagnostic) || diagnostic.category !== LENGTH_CATEGORY) return null;
  const words =
    "message" in diagnostic && typeof diagnostic.message === "string"
      ? LENGTH_MESSAGE.exec(diagnostic.message)
      : null;
  const location = "location" in diagnostic ? diagnostic.location : null;
  const path =
    typeof location === "object" && location !== null && "path" in location ? location.path : null;
  return words !== null && typeof path === "string" ? [path, Number(words[1])] : null;
}

/** The path and length of each file of the two packages that is over its cap, by path. */
function overCap(root: string, biome: string): [string, number][] {
  const argv = [
    biome,
    "lint",
    "--only=style/noExcessiveLinesPerFile",
    "--reporter=json",
    "--max-diagnostics=none",
    ...PACKAGES,
  ];
  // Biome exits 1 when it reports a file over its cap: the report, not the status, says what it found.
  const run = Bun.spawnSync(argv, { cwd: root, stdout: "pipe", stderr: "pipe" });
  const diagnostics = diagnosticsOf(run.stdout.toString());
  if (diagnostics === null) {
    throw new Error(
      `${argv.join(" ")} printed no JSON report (exit ${run.exitCode}):\n${run.stdout}${run.stderr}`
    );
  }
  const lengths: [string, number][] = [];
  for (const diagnostic of diagnostics) {
    const length = lengthOf(diagnostic);
    if (length === null) {
      throw new Error(`Biome reported what is not a length: ${JSON.stringify(diagnostic)}`);
    }
    lengths.push(length);
  }
  return lengths.sort(([one], [other]) => (one < other ? -1 : one > other ? 1 : 0));
}

function main({ root, capsOnly }: Options): number {
  const biome = biomeOf(root);
  const caps = CAPS.map(({ override }) => override);
  writeOverrides(root, caps);
  if (!capsOnly) {
    const ceilings = overCap(root, biome).map(([path, lines]) => lengthOverride([path], lines));
    writeOverrides(root, [...caps, ...ceilings]);
  }
  const formatted = Bun.spawnSync([biome, "format", "--write", LENGTHS_FILE], {
    cwd: root,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (formatted.exitCode !== 0) {
    console.error(`biome format --write ${LENGTHS_FILE} exited ${formatted.exitCode}:`);
    console.error(`${formatted.stdout}${formatted.stderr}`);
    return 1;
  }
  return 0;
}

if (import.meta.main) {
  const options = parseOptions(process.argv.slice(2));
  if (options === null) {
    console.error(USAGE);
    process.exit(2);
  }
  try {
    process.exit(main(options));
  } catch (error) {
    console.error(`biome-lengths: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
