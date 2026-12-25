import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import typography from "@tailwindcss/typography";
import { compile } from "tailwindcss";

test("typography excludes not-prose without restyling descendants on unrelated class changes", async () => {
  const compiler = await compile('@import "tailwindcss"; @plugin "@tailwindcss/typography";', {
    base: import.meta.dir,
    async loadModule(id, base) {
      if (id !== "@tailwindcss/typography") throw new Error(`no module loader for ${id}`);
      const path = createRequire(join(base, "package.json")).resolve(id);
      return { base: dirname(path), module: typography, path };
    },
    async loadStylesheet(id, base) {
      const require = createRequire(join(base, "package.json"));
      const path = require.resolve(id === "tailwindcss" ? "tailwindcss/index.css" : id);
      return { base: dirname(path), content: readFileSync(path, "utf8"), path };
    },
  });
  const css = compiler.build(["prose"]);

  expect(/\[class\s*~=\s*["']?not-prose["']?\s*\]/.test(css), "attribute exclusion emitted").toBe(
    false
  );
  expect(css).toContain(".prose {");
  expect(/:where\(p\):not\(:where\(\.not-prose,\s*\.not-prose \*\)\)/.test(css)).toBe(true);
});
