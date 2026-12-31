import { readFileSync } from "node:fs";
import { join } from "node:path";

const subsetSh = readFileSync(join(import.meta.dir, "subset.sh"), "utf8");

export function subsetScriptValue(name: string): string {
  const value = new RegExp(`^${name}=(\\S+)$`, "m").exec(subsetSh)?.[1];
  if (value === undefined) throw new Error(`subset.sh has no ${name}= line`);
  return value;
}
