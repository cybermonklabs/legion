// The reader of the size-limit lists under lint/biome-limits/, each a JSON file there such as
// dispatch-web.json, the list of the Dispatch web app (web/scripts/check-limits.ts, with the rules
// in the root biome.limits.jsonc): for each file, each Biome limit rule it breaks at adoption, as
// { count } or, for the file length, as { count, lines }, where lines is the file's ceiling. A
// file-length entry gives one entry keyed by the list and the file, with its ceiling as its size;
// any other gives count entries keyed <list>:<file>#<i>, so one more breach is both a larger count
// and a new entry. No entry has an owner. A tree that holds no list gives null.
import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import type { RatchetEntry, RatchetReader } from "../ratchets";

const DIRECTORY = "lint/biome-limits";

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

const isCount = (value: unknown): value is number =>
  typeof value === "number" && Number.isInteger(value) && value >= 0;

async function listsOf(treeRoot: string): Promise<string[]> {
  try {
    const names = await readdir(join(treeRoot, DIRECTORY), { withFileTypes: true });
    return names
      .filter((entry) => entry.isFile() && entry.name.endsWith(".json"))
      .map((entry) => `${DIRECTORY}/${entry.name}`)
      .sort();
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR") return [];
    throw error;
  }
}

export default {
  name: "biome-limits",
  async read(treeRoot) {
    const lists = await listsOf(treeRoot);
    if (lists.length === 0) return null;
    const entries: RatchetEntry[] = [];
    for (const path of lists) {
      const list: unknown = JSON.parse(await readFile(join(treeRoot, path), "utf8"));
      if (!isObject(list)) throw new Error(`${path} is not an object of files`);
      for (const [file, rules] of Object.entries(list)) {
        if (!isObject(rules)) throw new Error(`${path} gives ${file} no object of rules`);
        for (const [rule, limit] of Object.entries(rules)) {
          const count = isObject(limit) ? limit.count : undefined;
          const lines = isObject(limit) ? limit.lines : undefined;
          if (!isCount(count) || (lines !== undefined && !isCount(lines))) {
            throw new Error(`${path} gives ${rule} in ${file} no whole count and ceiling`);
          }
          const key = `${path}:${file}`;
          if (lines !== undefined) {
            entries.push({
              rule,
              owner: null,
              key,
              place: { files: [file], rest: path },
              size: lines,
            });
            continue;
          }
          for (let breach = 1; breach <= count; breach += 1) {
            entries.push({
              rule,
              owner: null,
              key: `${key}#${breach}`,
              place: { files: [file], rest: `${path}#${breach}` },
            });
          }
        }
      }
    }
    return entries;
  },
} satisfies RatchetReader;
