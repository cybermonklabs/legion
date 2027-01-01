// The reader of the size-limit list of the Dispatch web app, lint/biome-limits/dispatch-web.json
// (web/scripts/check-limits.ts, with the rules in the root biome.limits.jsonc): for each file of
// web/src, each Biome limit rule it breaks at adoption, as { count } or, for the file length, as
// { count, lines }, where lines is the file's ceiling. A file-length entry gives one entry keyed
// by the file, with its ceiling as its size; any other gives count entries keyed <file>#<i>, so
// one more breach is both a larger count and a new entry. No entry has an owner. A tree that holds
// no list gives null.
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import type { RatchetEntry, RatchetReader } from "../ratchets";

const LIST = "lint/biome-limits/dispatch-web.json";

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

const isCount = (value: unknown): value is number =>
  typeof value === "number" && Number.isInteger(value) && value >= 0;

export default {
  name: "biome-limits",
  async read(treeRoot) {
    let text: string;
    try {
      text = await readFile(join(treeRoot, LIST), "utf8");
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code;
      if (code === "ENOENT" || code === "ENOTDIR") return null;
      throw error;
    }
    const list: unknown = JSON.parse(text);
    if (!isObject(list)) throw new Error(`${LIST} is not an object of files`);
    const entries: RatchetEntry[] = [];
    for (const [file, rules] of Object.entries(list)) {
      if (!isObject(rules)) throw new Error(`${LIST} gives ${file} no object of rules`);
      for (const [rule, limit] of Object.entries(rules)) {
        const count = isObject(limit) ? limit.count : undefined;
        const lines = isObject(limit) ? limit.lines : undefined;
        if (!isCount(count) || (lines !== undefined && !isCount(lines))) {
          throw new Error(`${LIST} gives ${rule} in ${file} no whole count and ceiling`);
        }
        if (lines !== undefined) {
          entries.push({ rule, owner: null, key: file, size: lines });
          continue;
        }
        for (let breach = 1; breach <= count; breach += 1) {
          entries.push({ rule, owner: null, key: `${file}#${breach}` });
        }
      }
    }
    return entries;
  },
} satisfies RatchetReader;
