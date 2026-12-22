import { readFileSync } from "node:fs";
import { join } from "node:path";

/**
 * The font hash and character ranges pinned by subset.sh. The font and its CSS declaration are
 * checked here; Dispatch also checks the text its issue page draws against those ranges.
 */

const subsetSh = readFileSync(join(import.meta.dir, "subset.sh"), "utf8");

/** The value of subset.sh's `name=` line. */
export function subsetScriptValue(name: string): string {
  const value = new RegExp(`^${name}=(\\S+)$`, "m").exec(subsetSh)?.[1];
  if (value === undefined) throw new Error(`subset.sh has no ${name}= line`);
  return value;
}

/** The code points UNICODES keeps, as each entry's first and last: an entry is `U+XXXX` or
 *  `U+XXXX-YYYY`, and one of any other form, such as a wildcard, is refused rather than read as
 *  something it does not say. */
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
