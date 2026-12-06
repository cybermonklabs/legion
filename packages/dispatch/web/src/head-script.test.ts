import { expect, test } from "bun:test";
import { realpathSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Plugin } from "vite";

import { headScript } from "../vite.config";

// vite.config.ts's `headScript`, which bundles web/src/head.ts into the script index.html holds,
// run on an entry of the row's own: the dev server writes it at each page load, and never keeps a
// failed build or one a change to its modules made stale.
const directory = temporaryDirectories("head-script-");

const PAGE = "<head><script data-head-script></script></head>";

/** Writes the page `plugin` writes the head script into, as a page load of the dev server does. */
function load(plugin: Plugin): Promise<string> {
  const hook = plugin.transformIndexHtml;
  if (typeof hook !== "object" || hook === null || !("handler" in hook)) {
    throw new Error("the head script writes no page");
  }
  // headScript's handler answers the page as a string.
  return Reflect.apply(hook.handler, undefined, [PAGE, {}]) as Promise<string>;
}

/** Reports a change of `file` to `plugin`, as the dev server's watcher does. */
function change(plugin: Plugin, file: string): void {
  const hook = plugin.watchChange;
  if (typeof hook !== "function") throw new Error("the head script watches no change");
  Reflect.apply(hook, undefined, [file, { event: "update" }]);
}

test("a failed build is built again at the next page load", async () => {
  const entry = join(directory(), "entry.ts");
  writeFileSync(entry, "console.log(;\n");
  const plugin = headScript(entry);
  await expect(load(plugin)).rejects.toThrow();
  writeFileSync(entry, 'console.log("mended");\n');
  expect(await load(plugin)).toContain("mended");
});

test("a change to a module the script holds reaches the next page load", async () => {
  // The real path, as the bundle names the modules it holds.
  const root = realpathSync(directory());
  const entry = join(root, "entry.ts");
  const part = join(root, "part.ts");
  writeFileSync(entry, 'import { word } from "./part";\nconsole.log(word);\n');
  writeFileSync(part, 'export const word = "first";\n');
  const plugin = headScript(entry);
  expect(await load(plugin)).toContain("first");
  writeFileSync(part, 'export const word = "second";\n');
  // A change to a file the script does not hold keeps the script it built.
  change(plugin, join(root, "elsewhere.ts"));
  expect(await load(plugin)).toContain("first");
  change(plugin, part);
  expect(await load(plugin)).toContain("second");
});
