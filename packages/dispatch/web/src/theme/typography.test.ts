import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import typography from "@tailwindcss/typography";
import { compile } from "tailwindcss";

async function proseCss(): Promise<string> {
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
  return compiler.build(["prose"]);
}

test("typography excludes not-prose without restyling descendants on unrelated class changes", async () => {
  const css = await proseCss();

  expect(/\[class\s*~=\s*["']?not-prose["']?\s*\]/.test(css), "attribute exclusion emitted").toBe(
    false
  );
  expect(css).toContain(".prose {");
  expect(/:where\(p\):not\(:where\(\.not-prose,\s*\.not-prose \*\)\)/.test(css)).toBe(true);
});

test("typography spaces a marked editable's block after a rule or a heading by the editor's mark, and finds a quote before a paragraph's place among its siblings", async () => {
  const css = (await proseCss()).replace(/\s+/g, " ");

  for (const tag of ["hr", "h2", "h3", "h4"]) {
    expect(css).not.toContain(`:where(${tag} + *)`);
    expect(css).toContain(
      `:where(${tag} + :not([data-prose-marks-followers] > *), [data-prose-marks-followers] > ${tag} + [data-prose-follower])`
    );
  }
  expect(css).not.toMatch(/blockquote p:(?:first|last)-of-type/);
  expect(css).toContain(":where(blockquote p:not([data-prose-marks-followers] > *):first-of-type)");
  expect(css).toContain(":where(blockquote p:not([data-prose-marks-followers] > *):last-of-type)");
});
