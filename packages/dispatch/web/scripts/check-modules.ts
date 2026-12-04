import { extname } from "node:path";
import { fileURLToPath } from "node:url";

import { trackedFiles } from "./tree-files";

export const SCRIPT_EXTENSIONS: Readonly<Record<string, true>> = {
  ".ts": true,
  ".tsx": true,
  ".mts": true,
  ".cts": true,
  ".js": true,
  ".jsx": true,
  ".mjs": true,
  ".cjs": true,
};

export const DEPENDENCY_CRUISER = fileURLToPath(
  new URL("../../bin/dependency-cruiser.mjs", import.meta.resolve("dependency-cruiser"))
);

export async function cruiseRoots(root: string): Promise<string[]> {
  const files = await trackedFiles(root, ["packages/dispatch", "packages/proof-editor"]);
  return files.filter((path) => Object.hasOwn(SCRIPT_EXTENSIONS, extname(path)));
}

export function cruiseArguments(roots: readonly string[]): string[] {
  return [
    "--config",
    ".dependency-cruiser.json",
    "--exclude",
    "^$", // Replaces the configuration's exclude with one that matches no path.
    "--output-type",
    "json",
    ...roots, // A generated file no source imports is not a node of the graph.
  ];
}
