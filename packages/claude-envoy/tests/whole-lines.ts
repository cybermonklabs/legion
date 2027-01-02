import { readFile } from "node:fs/promises"

export async function wholeLines(path: string): Promise<readonly string[]> {
  return (await readFile(path, "utf8")).split("\n").slice(0, -1)
}
