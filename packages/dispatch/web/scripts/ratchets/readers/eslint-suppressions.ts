/**
 * INFRA-7727 (R4): the reader of `packages/dispatch/eslint-suppressions.json` for INFRA-7726's
 * `ratchets` command (its R5), which runs each file of this directory over a pull request's base
 * and head.
 *
 * The file is ESLint's bulk suppressions, which `web/scripts/lint-eslint.ts --suppress-all`
 * writes: each path from the repository root, then each rule id, then `{ "count": n }`, the number
 * of that rule's breaches ESLint lets the file keep. Each breach is one entry, keyed
 * `<path>::<rule id>#<i>` for `i` from 1 to the count, so one more breach is both a larger count
 * and a new entry.
 *
 * An entry's owner is the issue that takes its breach away. A hook rule (`react-hooks/`) or
 * `@typescript-eslint/switch-exhaustiveness-check` is INFRA-7736's, but for two kinds of breach:
 * `react-hooks/refs` in a production file of `features/issue-page/` is INFRA-7106's, and either
 * in `features/doc/ProofDocument.tsx` is INFRA-7133's. Any other rule, such as
 * `sonarjs/cognitive-complexity`, has no owner.
 *
 * `read` reads the file under the tree it is given, never under the working directory, and
 * answers null where that tree holds no such file: where the path names nothing (`ENOENT`) or
 * runs through a file where a directory must be (`ENOTDIR`). It throws on any other error of the
 * read, and on a file ESLint does not write: no JSON, or a path, rule or count that is not an
 * object of rule ids, an object with a `count`, or a whole number of breaches.
 */
import { readFile } from "node:fs/promises";
import { join, posix } from "node:path";

/** The file this reader reads, from the root of the tree it reads. */
const SUPPRESSIONS_FILE = "packages/dispatch/eslint-suppressions.json";

const HOOK_RULES = "react-hooks/";
const REFS_RULE = "react-hooks/refs";
const SWITCH_RULE = "@typescript-eslint/switch-exhaustiveness-check";

/** The directory of the issue page, whose production files' ref breaches are INFRA-7106's. */
const ISSUE_PAGE = "packages/dispatch/web/src/features/issue-page/";

/** The file whose hook and `switch` breaches are INFRA-7133's. */
const PROOF_DOCUMENT = "packages/dispatch/web/src/features/doc/ProofDocument.tsx";

/** The words a test file's name may hold; a test file may stand under `__tests__` instead. */
const TEST_WORDS = [".test.", ".spec.", ".e2e.", "fixture", ".coverage."];

/** One entry of INFRA-7726's reader contract (R5). */
interface Entry {
  readonly rule: string;
  readonly owner: string | null;
  readonly key: string;
  readonly size?: number;
}

/** Whether `value` is a JSON object: not null, and no array. */
function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** The JSON value of `text`, the text of the file at `path`; throws where it is no JSON. */
function parsed(path: string, text: string): unknown {
  try {
    return JSON.parse(text);
  } catch (error) {
    throw new Error(`${path} is no JSON`, { cause: error });
  }
}

/** The issue that takes away the breaches of `rule` in `path`, or null where none does. */
function ownerOf(path: string, rule: string): string | null {
  if (rule === REFS_RULE && path.startsWith(ISSUE_PAGE)) {
    const name = posix.basename(path);
    const isTest = path.includes("/__tests__/") || TEST_WORDS.some((word) => name.includes(word));
    if (!isTest) return "INFRA-7106";
  }
  if (!rule.startsWith(HOOK_RULES) && rule !== SWITCH_RULE) return null;
  return path === PROOF_DOCUMENT ? "INFRA-7133" : "INFRA-7736";
}

/** One entry for each breach the suppressions file in `treeRoot` counts, or null where it has
 *  none. */
async function read(treeRoot: string): Promise<Entry[] | null> {
  const path = join(treeRoot, SUPPRESSIONS_FILE);
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return null;
    throw error;
  }
  const suppressions = parsed(path, text);
  if (!isObject(suppressions)) throw new Error(`${path} is not an object of paths`);
  const entries: Entry[] = [];
  for (const [file, rules] of Object.entries(suppressions)) {
    if (!isObject(rules)) throw new Error(`${path} gives ${file} no object of rule ids`);
    for (const [rule, suppressed] of Object.entries(rules)) {
      const count = isObject(suppressed) ? suppressed.count : undefined;
      if (typeof count !== "number" || !Number.isInteger(count) || count < 0) {
        throw new Error(`${path} gives ${rule} in ${file} no whole count of breaches`);
      }
      const owner = ownerOf(file, rule);
      for (let breach = 1; breach <= count; breach += 1) {
        entries.push({ rule, owner, key: `${file}::${rule}#${breach}` });
      }
    }
  }
  return entries;
}

export default { name: "eslint-suppressions", read };
