// The reader of check:modules' two known lists at the repository root (web/scripts/check-modules.ts):
// each breach of a module rule, and each edge of a cycle of web/src/features folders, that the
// lists hold. Each entry's rule is the entry's rule, its owner the entry's owner, and its key the
// rule, the importer and the target. A tree that holds neither list gives null.
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { type Entry, KNOWN, KNOWN_CYCLES, key } from "../../check-modules";
import type { RatchetEntry, RatchetReader } from "../ratchets";

async function entriesOf(root: string, file: string): Promise<RatchetEntry[] | null> {
  let text: string;
  try {
    text = await readFile(join(root, file), "utf8");
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return null;
    throw error;
  }
  const parsed: unknown = JSON.parse(text);
  if (!Array.isArray(parsed)) throw new Error(`${file} is not a JSON array`);
  return parsed.map((raw: Partial<Entry>, index) => {
    const { rule, from, to, owner } = raw;
    if (typeof rule !== "string" || typeof from !== "string" || typeof to !== "string") {
      throw new Error(`${file} entry ${index} lacks a string rule, from or to`);
    }
    return {
      rule,
      owner: typeof owner === "string" ? owner : null,
      key: key({ rule, from, to }),
      place: { files: [from, to], rest: "" },
    };
  });
}

export default {
  name: "known-violations",
  async read(treeRoot) {
    const violations = await entriesOf(treeRoot, KNOWN);
    const cycles = await entriesOf(treeRoot, KNOWN_CYCLES);
    if (violations === null && cycles === null) return null;
    return [...(violations ?? []), ...(cycles ?? [])];
  },
} satisfies RatchetReader;
