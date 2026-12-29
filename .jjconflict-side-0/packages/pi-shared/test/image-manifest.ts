import { mock } from "bun:test";
import * as fs from "node:fs";
import * as fsPromises from "node:fs/promises";

export async function withImageManifest(
  imageManifest: string,
  manifest: Readonly<Record<string, unknown>>,
  body: () => Promise<void>
): Promise<void> {
  const atImagePath = JSON.stringify(manifest);
  const realFs = { ...fs };
  const realFsPromises = { ...fsPromises };
  mock.module("node:fs", () => ({
    ...realFs,
    readFileSync: (
      file: Parameters<typeof fs.readFileSync>[0],
      options?: Parameters<typeof fs.readFileSync>[1]
    ) => (String(file) === imageManifest ? atImagePath : realFs.readFileSync(file, options)),
  }));
  mock.module("node:fs/promises", () => ({
    ...realFsPromises,
    readFile: async (
      file: Parameters<typeof fsPromises.readFile>[0],
      options?: Parameters<typeof fsPromises.readFile>[1]
    ) => (String(file) === imageManifest ? atImagePath : realFsPromises.readFile(file, options)),
  }));
  try {
    await body();
  } finally {
    mock.module("node:fs", () => realFs);
    mock.module("node:fs/promises", () => realFsPromises);
  }
}
