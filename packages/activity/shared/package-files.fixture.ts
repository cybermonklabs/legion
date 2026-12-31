import { readdirSync, statSync } from "node:fs";
import { join, resolve } from "node:path";

export const root = resolve(import.meta.dir, "..");
// The names `bun test` runs, in any case, outside hidden folders and node_modules: Bun 1.4.4's
// TEST_NAME_SUFFIXES and JavaScript-like loaders (src/runtime/cli/test/Scanner.rs). bun_tests.bzl
// lists the same forms and extensions to give each such file one target.
export const bunTestForms = [".test", "_test", ".spec", "_spec"];
export const bunTestExtensions = ["js", "jsx", "mjs", "cjs", "ts", "tsx", "mts", "cts"];
const bunTestName = new RegExp(
  `(?:${bunTestForms.map((form) => form.replace(".", "\\.")).join("|")})\\.(?:${bunTestExtensions.join("|")})$`,
  "i"
);
export const runByBun = (path: string) => bunTestName.test(path) && !/(?:^|\/)\.[^/]*\//.test(path);
export const outputs = new Set(["preview", ".preview-bundle", "dist", "web/dist", ".codegraph"]);
const codeFile = /\.(?:[cm]?[jt]sx?|html)$/;
const configFile = /\.(?:json|toml)$/;
export const isCode = (path: string) => codeFile.test(path) || configFile.test(path);
export const otherKinds = new Map<string, string>([
  [".md", "prose"],
  [".sh", "shell scripts"],
  [".css", "style sheets, which page-markers-css.test.ts checks against each class export"],
  [".py", "test oracles in Python"],
  [".service", "a systemd unit"],
  [".timer", "a systemd unit"],
  [".slice", "a systemd unit"],
  [".bazel", "the build"],
  [".bzl", "the build"],
  [".gitignore", "the files Git leaves out"],
]);

const target = process.env.TEST_TARGET;
const launcher = target === undefined ? undefined : target.slice(target.lastIndexOf(":") + 1);
export const runnerFile = (name: string) =>
  launcher !== undefined &&
  (name === launcher ||
    name === "MANIFEST" ||
    name.endsWith(".runfiles") ||
    name.endsWith(".runfiles_manifest"));

export function entries(directory: string): { folders: string[]; files: string[] } {
  const folders: string[] = [];
  const files: string[] = [];
  for (const entry of readdirSync(join(root, directory), { withFileTypes: true })) {
    if (directory === "." && runnerFile(entry.name)) continue;
    const path = directory === "." ? entry.name : `${directory}/${entry.name}`;
    const kind = entry.isSymbolicLink()
      ? statSync(join(root, path), { throwIfNoEntry: false })
      : entry;
    if (kind?.isDirectory()) {
      if (entry.name !== "node_modules" && !outputs.has(path)) folders.push(path);
    } else if (kind?.isFile()) {
      files.push(path);
    }
  }
  return { folders: folders.sort(), files: files.sort() };
}

export function everyFile(): string[] {
  const found: string[] = [];
  const pending = ["."];
  for (let directory = pending.pop(); directory !== undefined; directory = pending.pop()) {
    const { folders, files } = entries(directory);
    pending.push(...folders);
    found.push(...files);
  }
  return found.sort();
}

export function kindOf(path: string): string {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  return dot <= 0 ? name : name.slice(dot);
}
