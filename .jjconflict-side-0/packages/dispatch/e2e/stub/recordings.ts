import { existsSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import type { TestInfo } from "@playwright/test";

export const recordingsDirectoryVariable = "DISPATCH_E2E_STUB_RECORDINGS";

export const committedRecordings = fileURLToPath(new URL("../__recordings__", import.meta.url));

export function recordingsDirectory(env: NodeJS.ProcessEnv = process.env): string {
  const named = (env[recordingsDirectoryVariable] ?? "").trim();
  return named === "" ? committedRecordings : named.replace(/\/+$/, "");
}

export function familyOf(file: string): string {
  return file.replace(/\.stub\.e2e\.ts$/, "");
}

function recordingName(title: string): string {
  return title
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "")
    .slice(0, 120);
}

export function recordingFor(
  row: { project: string; file: string; title: string },
  extension: string
): string {
  return join(row.project, familyOf(row.file), `${recordingName(row.title)}${extension}`);
}

export function recordingPath(test: TestInfo, extension: string): string {
  return join(
    recordingsDirectory(),
    recordingFor(
      {
        file: test.titlePath[0],
        project: test.project.name,
        title: test.titlePath.slice(1).join(" "),
      },
      extension
    )
  );
}

export function recordingFamily(path: string): string {
  return path.split("/")[1] ?? "";
}

export function recordingsUnder(root: string): string[] {
  const found: string[] = [];
  const walk = (directory: string): void => {
    for (const name of readdirSync(directory)) {
      const path = join(directory, name);
      if (statSync(path).isDirectory()) walk(path);
      else if (name.endsWith(".har")) found.push(relative(root, path));
    }
  };
  try {
    walk(root);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT" && !existsSync(root)) return [];
    throw error;
  }
  return found.sort();
}
