import { readFileSync } from "node:fs";
import { join } from "node:path";

const subsetSh = readFileSync(join(import.meta.dir, "subset.sh"), "utf8");

export function subsetScriptValue(name: string): string {
  const match = new RegExp(`^${name}=(\\S+)$`, "m").exec(subsetSh);
  if (match === null) {
    throw new Error(`subset.sh has no ${name}= line`);
  }
  return match[1];
}

export function subsetRanges(): (readonly [first: number, last: number])[] {
  return subsetScriptValue("UNICODES")
    .split(",")
    .map((entry) => {
      const match = /^U\+([0-9A-F]{1,6})(?:-([0-9A-F]{1,6}))?$/i.exec(entry.trim());
      if (match === null) {
        throw new Error(`subset.sh's UNICODES has an entry this reads no range from: ${entry}`);
      }
      const first = Number.parseInt(match[1], 16);
      return [first, match[2] === undefined ? first : Number.parseInt(match[2], 16)] as const;
    });
}
