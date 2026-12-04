import { readFile } from "node:fs/promises";
import { join } from "node:path";
import type { RatchetEntry, RatchetReader } from "../ratchets";

const VIOLATIONS = ".dependency-cruiser-known-violations.json";
const FEATURE_CYCLES = ".dependency-cruiser-known-feature-cycles.json";

interface KnownEntry {
  owner?: string;
  rule?: { name: string };
}

function sortedJson(value: unknown): string {
  return JSON.stringify(value, (_key, item: unknown) => {
    if (typeof item !== "object" || item === null || Array.isArray(item)) return item;
    const fields = item as Record<string, unknown>;
    return Object.fromEntries(
      Object.keys(fields)
        .sort()
        .map((key) => [key, fields[key]])
    );
  });
}

async function readEntries(
  root: string,
  file: string,
  ruleName?: string
): Promise<RatchetEntry[] | null> {
  try {
    const parsed: unknown = JSON.parse(await readFile(join(root, file), "utf8"));
    if (!Array.isArray(parsed)) throw new Error("expected a JSON array");
    return (parsed as KnownEntry[]).map(({ owner, ...entry }) => {
      const rule = ruleName ?? entry.rule?.name;
      if (typeof rule !== "string") throw new Error("expected an entry with rule.name");
      return { rule, owner: owner ?? null, key: sortedJson(entry) };
    });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return null;
    throw new Error(`${file}: ${error instanceof Error ? error.message : error}`, { cause: error });
  }
}

export default {
  name: "known-violations",
  async read(treeRoot) {
    const violations = await readEntries(treeRoot, VIOLATIONS);
    const cycles = await readEntries(treeRoot, FEATURE_CYCLES, "no-feature-cycle");
    if (violations === null) return cycles;
    if (cycles === null) return violations;
    return violations.concat(cycles);
  },
} satisfies RatchetReader;
