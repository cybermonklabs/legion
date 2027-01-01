// The census group `lists`: the hand lists that the contribution index retires
// (web/scripts/contributions). Each file of ../lists is a count file whose default export is a
// CensusGroup named after the file: it counts the lists of one area that a kind of the index
// replaces, and reports each one it finds as a hit. This group runs every count file, in the order
// of the file names, and adds up what they read. It prints each count as `<file>: <what it
// counts>`, so a new count file is one new file. A count file that cannot read a file it names
// throws, and the runner reports the group UNKNOWN.
import { readdirSync } from "node:fs";
import { basename, join } from "node:path";
import { fileURLToPath } from "node:url";
import type { CensusGroup, CensusHit } from "../census";

const LISTS = fileURLToPath(new URL("../lists", import.meta.url));

function isCountFile(value: unknown, name: string): value is CensusGroup {
  return (
    typeof value === "object" &&
    value !== null &&
    "name" in value &&
    value.name === name &&
    "run" in value &&
    typeof value.run === "function"
  );
}

export default {
  name: "lists",
  async run(repoRoot) {
    const files = readdirSync(LISTS)
      .filter((file) => file.endsWith(".ts") && !file.endsWith(".test.ts"))
      .sort();
    if (files.length === 0) throw new Error(`${LISTS} holds no count file`);
    let filesRead = 0;
    const hits: CensusHit[] = [];
    const notes: CensusHit[] = [];
    const counts: Record<string, number> = {};
    for (const file of files) {
      const name = basename(file, ".ts");
      // The count files are the files the directory holds at run time, so no static import names them.
      const loaded: unknown = (await import(join(LISTS, file))).default;
      if (!isCountFile(loaded, name)) {
        throw new Error(`lists/${file} exports no count file named ${name}`);
      }
      const result = await loaded.run(repoRoot);
      filesRead += result.filesRead;
      hits.push(...result.hits);
      notes.push(...(result.notes ?? []));
      for (const [kind, count] of Object.entries(result.counts)) counts[`${name}: ${kind}`] = count;
    }
    return { counts, filesRead, hits, notes };
  },
} satisfies CensusGroup;
