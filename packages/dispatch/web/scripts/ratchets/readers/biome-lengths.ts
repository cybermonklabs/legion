/**
 * INFRA-7727 (R4): the reader of `packages/dispatch/biome-lengths.json` for INFRA-7726's `ratchets`
 * command (its R5), which runs each file of this directory over a pull request's base and head.
 *
 * The file is the baseline `web/scripts/biome-lengths.ts` writes: the 400-line cap of every file
 * of `packages/dispatch` and `packages/proof-editor`, the 1,000-line cap of their test files, then
 * one ceiling for each file over its cap. Each ceiling is one entry with no owner, keyed by the
 * file's path, with the ceiling as its size. The key holds no number, so a lowered ceiling is the
 * same entry at a smaller size, and a raised one fails the command's size rule.
 *
 * `read` reads the file under the tree it is given, never under the working directory, and
 * answers null where that tree holds no such file: where the path names nothing (`ENOENT`) or
 * runs through a file where a directory must be (`ENOTDIR`). It throws on any other error of the
 * read, where the cap of every file is above 400 lines or the cap of test files above 1,000, where
 * either cap is missing, and on a file the generator does not write: no JSON, a key beside
 * `overrides`, an override that is not the length rule at `error` and nothing else, a ceiling
 * that is not for one path, or two for one path.
 */
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";

/** The file this reader reads, from the root of the tree it reads. */
const LENGTHS_FILE = "packages/dispatch/biome-lengths.json";

/** The two packages the caps hold, from the repository root. */
const PACKAGES = ["packages/dispatch", "packages/proof-editor"];

/** A test file of a package, below the package's directory. */
const TEST_FILES = [
  "**/*.test.*",
  "**/*.spec.*",
  "**/*.e2e.*",
  "**/*fixture*.*",
  "**/*.coverage.*",
  "**/__tests__/**",
];

/** The keys from an override down to its `maxLines`. */
const MAX_LINES_AT = ["linter", "rules", "style", "noExcessiveLinesPerFile", "options", "maxLines"];

/** One entry of INFRA-7726's reader contract (R5). */
interface Entry {
  readonly rule: string;
  readonly owner: string | null;
  readonly key: string;
  readonly size?: number;
}

/** One override of the file: the paths `includes` matches, each allowed `maxLines` lines. */
interface Ceiling {
  readonly includes: readonly string[];
  readonly maxLines: number;
}

/** A cap of the file: its `includes`, and the most lines it may allow. */
interface Cap {
  readonly name: string;
  readonly includes: readonly string[];
  readonly most: number;
}

const CAPS: readonly Cap[] = [
  {
    name: "the cap of every file",
    includes: PACKAGES.map((directory) => `${directory}/**`),
    most: 400,
  },
  {
    name: "the cap of test files",
    includes: PACKAGES.flatMap((directory) => TEST_FILES.map((glob) => `${directory}/${glob}`)),
    most: 1000,
  },
];

/** Whether `value` is a JSON object: not null, and no array. */
function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** The value of `key` in `value`, or undefined where `value` is no object that holds it. */
function fieldOf(value: unknown, key: string): unknown {
  return isObject(value) && Object.hasOwn(value, key) ? value[key] : undefined;
}

/** The paths and length of `override`, or null where it is not the override the generator writes:
 *  the length rule at `error`, at a whole number of lines, and nothing else. */
function ceilingOf(override: unknown): Ceiling | null {
  const includes = fieldOf(override, "includes");
  const maxLines = MAX_LINES_AT.reduce<unknown>(fieldOf, override);
  if (
    !Array.isArray(includes) ||
    !includes.every((path): path is string => typeof path === "string")
  ) {
    return null;
  }
  if (typeof maxLines !== "number" || !Number.isInteger(maxLines) || maxLines < 1) return null;
  const written = {
    includes,
    linter: {
      rules: { style: { noExcessiveLinesPerFile: { level: "error", options: { maxLines } } } },
    },
  };
  return isDeepStrictEqual(override, written) ? { includes, maxLines } : null;
}

/** The JSON value of `text`, the text of the file at `path`; throws where it is no JSON. */
function parsed(path: string, text: string): unknown {
  try {
    return JSON.parse(text);
  } catch (error) {
    throw new Error(`${path} is no JSON`, { cause: error });
  }
}

/** One entry for each ceiling of the length file in `treeRoot`, or null where it has none. */
async function read(treeRoot: string): Promise<Entry[] | null> {
  const path = join(treeRoot, LENGTHS_FILE);
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return null;
    throw error;
  }
  const file = parsed(path, text);
  if (!isObject(file) || !Array.isArray(file.overrides) || Object.keys(file).length !== 1) {
    throw new Error(`${path} is not an object of overrides alone`);
  }
  const capsRead = new Set<Cap>();
  const keys = new Set<string>();
  const entries: Entry[] = [];
  for (const override of file.overrides) {
    const ceiling = ceilingOf(override);
    if (ceiling === null) {
      throw new Error(
        `${path} holds an override that is not the length rule at error alone: ${JSON.stringify(override)}`
      );
    }
    const { includes, maxLines } = ceiling;
    const cap = CAPS.find((one) => isDeepStrictEqual(includes, one.includes));
    if (cap !== undefined) {
      if (maxLines > cap.most) {
        throw new Error(`${path} sets ${cap.name} at ${maxLines} lines, above ${cap.most}`);
      }
      capsRead.add(cap);
      continue;
    }
    const [key] = includes;
    if (includes.length !== 1 || key.includes("*") || key.startsWith("!")) {
      throw new Error(
        `${path} holds a ceiling that is not for one path: ${JSON.stringify(includes)}`
      );
    }
    if (keys.has(key)) throw new Error(`${path} holds two ceilings for ${key}`);
    keys.add(key);
    entries.push({ rule: "biome-lengths", owner: null, key, size: maxLines });
  }
  const missing = CAPS.find((cap) => !capsRead.has(cap));
  if (missing !== undefined) throw new Error(`${path} lacks ${missing.name}`);
  return entries;
}

export default { name: "biome-lengths", read };
