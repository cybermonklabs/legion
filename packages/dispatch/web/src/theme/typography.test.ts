import { expect, test } from "bun:test";
import { createRequire } from "node:module";
import { dirname } from "node:path";
import { compile } from "tailwindcss";
import tailwindCss from "tailwindcss/index.css" with { type: "text" };

test("typography excludes not-prose without restyling descendants on unrelated class changes", async () => {
  const require = createRequire(import.meta.url);
  const compiler = await compile('@import "tailwindcss"; @plugin "@tailwindcss/typography";', {
    base: import.meta.dir,
    async loadModule(id) {
      if (id !== "@tailwindcss/typography") throw new Error(`Unexpected Tailwind plugin: ${id}`);
      const path = require.resolve("@tailwindcss/typography");
      return { base: dirname(path), module: require("@tailwindcss/typography"), path };
    },
    async loadStylesheet(id) {
      if (id !== "tailwindcss") throw new Error(`Unexpected Tailwind stylesheet: ${id}`);
      const path = require.resolve("tailwindcss/index.css");
      return { base: dirname(path), content: tailwindCss, path };
    },
  });
  const css = compiler.build(["prose"]);

  expect(/\[class\s*~=\s*["']?not-prose["']?\s*\]/.test(css), "attribute exclusion emitted").toBe(
    false
  );
  expect(css).toContain(".prose {");
  expect(/:where\(p\):not\(:where\(\.not-prose,\s*\.not-prose \*\)\)/.test(css)).toBe(true);
});
