import { resolve } from "node:path";

export const surfaceDirectory = resolve(import.meta.dir, "surfaces");
const entries = new Bun.Glob("*/index.ts");

export function surfacePaths(directory: string): string[] {
  return Array.from(entries.scanSync({ cwd: directory, absolute: true }), String).sort();
}
