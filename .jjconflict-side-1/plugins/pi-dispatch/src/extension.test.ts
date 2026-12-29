import { afterEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join, resolve } from "node:path";
import piDispatchExtension, { withBinFirst } from "./extension";

const PLUGIN_BIN = resolve(import.meta.dir, "..", "bin");
const scratch: string[] = [];
const sessionPath = process.env.PATH;

afterEach(() => {
  process.env.PATH = sessionPath;
  for (const directory of scratch.splice(0)) rmSync(directory, { recursive: true, force: true });
});

function directories(...names: string[]): string[] {
  const root = realpathSync(mkdtempSync(join(tmpdir(), "pi-dispatch-path-")));
  scratch.push(root);
  return names.map((name) => {
    mkdirSync(join(root, name));
    return join(root, name);
  });
}

const path = (...entries: string[]) => entries.join(delimiter);

test("prepends bin when no entry of PATH is it", () => {
  const [bin, a, b] = directories("bin", "a", "b") as [string, string, string];
  expect(withBinFirst(path(a, b), bin)).toBe(path(bin, a, b));
});

test("moves a later entry that resolves to bin's directory to the front", () => {
  const [bin, a, b] = directories("bin", "a", "b") as [string, string, string];
  const link = join(a, "..", "link-to-bin");
  symlinkSync(bin, link);
  expect(withBinFirst(path(a, link, b, `${bin}/`), bin)).toBe(path(bin, a, b));
});

test("leaves one entry for bin when it runs twice", () => {
  const [bin, a] = directories("bin", "a") as [string, string];
  const once = withBinFirst(path(a), bin);
  expect(withBinFirst(once, bin)).toBe(path(bin, a));
});

test("keeps the other entries as they are, an empty one among them", () => {
  const [bin, a] = directories("bin", "a") as [string, string];
  const missing = join(a, "missing");
  expect(withBinFirst(path(a, "", missing), bin)).toBe(path(bin, a, "", missing));
});

test("an empty or unset PATH becomes bin alone", () => {
  const [bin] = directories("bin") as [string];
  expect(withBinFirst("", bin)).toBe(bin);
  expect(withBinFirst(undefined, bin)).toBe(bin);
});

test("the factory puts the plugin's own bin first on the process's PATH, once", () => {
  const [a] = directories("a") as [string];
  process.env.PATH = path(a, PLUGIN_BIN);
  piDispatchExtension();
  piDispatchExtension();
  expect(process.env.PATH).toBe(path(PLUGIN_BIN, a));
});
