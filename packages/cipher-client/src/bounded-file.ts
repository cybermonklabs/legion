import type { Stats } from "node:fs";
import { readFile, stat } from "node:fs/promises";

const systemFiles = new Map<string, { readonly status: string; readonly text: string }>();

export async function readSystemFile(file: string): Promise<string | null> {
  let info: Stats;
  try {
    info = await stat(file);
  } catch {
    return null;
  }
  const status = [info.dev, info.ino, info.size, info.mtimeMs, info.ctimeMs].join(":");
  const kept = systemFiles.get(file);
  if (kept?.status === status) return kept.text;
  const text = await readFile(file, "utf8").catch(() => null);
  if (text === null) systemFiles.delete(file);
  else systemFiles.set(file, { status, text });
  return text;
}
