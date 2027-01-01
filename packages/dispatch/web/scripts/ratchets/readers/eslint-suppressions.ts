// The reader of ESLint's bulk suppressions, packages/dispatch/eslint-suppressions.json, which
// `eslint --suppress-all` writes: each path from the repository root, then each rule id, then
// { "count": n }, the breaches of that rule ESLint lets the file keep. Each breach is one entry,
// keyed <path>::<rule>#<i> for i from 1 to the count, so one more breach is both a larger count
// and a new entry. A tree that holds no such file gives null.
//
// An entry's owner is the issue that takes its breach away: react-hooks/refs in a production file
// of features/issue-page/ is INFRA-7106's; any other react-hooks/ rule, and
// @typescript-eslint/switch-exhaustiveness-check, is INFRA-7133's in features/doc/ProofDocument.tsx
// and INFRA-7736's elsewhere; any other rule has no owner.
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { TEST_FILE } from "../../tree-files";
import type { RatchetEntry, RatchetReader } from "../ratchets";

const SUPPRESSIONS = "packages/dispatch/eslint-suppressions.json";
const ISSUE_PAGE = "packages/dispatch/web/src/features/issue-page/";
const PROOF_DOCUMENT = "packages/dispatch/web/src/features/doc/ProofDocument.tsx";

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

function ownerOf(path: string, rule: string): string | null {
  if (rule === "react-hooks/refs" && path.startsWith(ISSUE_PAGE) && !TEST_FILE.test(path)) {
    return "INFRA-7106";
  }
  if (
    !rule.startsWith("react-hooks/") &&
    rule !== "@typescript-eslint/switch-exhaustiveness-check"
  ) {
    return null;
  }
  return path === PROOF_DOCUMENT ? "INFRA-7133" : "INFRA-7736";
}

export default {
  name: "eslint-suppressions",
  async read(treeRoot) {
    let text: string;
    try {
      text = await readFile(join(treeRoot, SUPPRESSIONS), "utf8");
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code;
      if (code === "ENOENT" || code === "ENOTDIR") return null;
      throw error;
    }
    const suppressions: unknown = JSON.parse(text);
    if (!isObject(suppressions)) throw new Error(`${SUPPRESSIONS} is not an object of paths`);
    const entries: RatchetEntry[] = [];
    for (const [file, rules] of Object.entries(suppressions)) {
      if (!isObject(rules)) throw new Error(`${SUPPRESSIONS} gives ${file} no object of rule ids`);
      for (const [rule, suppressed] of Object.entries(rules)) {
        const count = isObject(suppressed) ? suppressed.count : undefined;
        if (typeof count !== "number" || !Number.isInteger(count) || count < 0) {
          throw new Error(`${SUPPRESSIONS} gives ${rule} in ${file} no whole count of breaches`);
        }
        const owner = ownerOf(file, rule);
        for (let breach = 1; breach <= count; breach += 1) {
          entries.push({
            rule,
            owner,
            key: `${file}::${rule}#${breach}`,
            place: { files: [file], rest: `#${breach}` },
          });
        }
      }
    }
    return entries;
  },
} satisfies RatchetReader;
