import { readFileSync } from "node:fs";
import { join } from "node:path";

const subsetSh = readFileSync(join(import.meta.dir, "subset.sh"), "utf8");

export function subsetScriptValue(name: string): string {
  const value = new RegExp(`^${name}=(\\S+)$`, "m").exec(subsetSh)?.[1];
  if (value === undefined) throw new Error(`subset.sh has no ${name}= line`);
  return value;
}

export function subsetRanges(): (readonly [first: number, last: number])[] {
  return subsetScriptValue("UNICODES")
    .split(",")
    .map((entry) => {
      const match = /^U\+([0-9A-F]{1,6})(?:-([0-9A-F]{1,6}))?$/i.exec(entry.trim());
      const start = match?.[1];
      const end = match?.[2];
      if (start === undefined) {
        throw new Error(`subset.sh's UNICODES has an entry this reads no range from: ${entry}`);
      }
      const first = Number.parseInt(start, 16);
      return [first, end === undefined ? first : Number.parseInt(end, 16)] as const;
    });
}
