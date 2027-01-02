import { readdirSync } from "node:fs";
import { join } from "node:path";

export type FileFilter = {
  readonly directory: (name: string) => boolean;
  readonly file: (name: string) => boolean;
};

export function sourceFiles(directory: string, filter: FileFilter): string[] {
  const files: string[] = [];
  const walk = (relative: string): void => {
    for (const entry of readdirSync(join(directory, relative), { withFileTypes: true })) {
      const path = relative === "" ? entry.name : `${relative}/${entry.name}`;
      if (entry.isDirectory()) {
        if (filter.directory(entry.name)) walk(path);
      } else if (entry.isFile() && filter.file(entry.name)) {
        files.push(path);
      }
    }
  };
  walk("");
  return files.sort();
}
