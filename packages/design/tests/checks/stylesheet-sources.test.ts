import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { ruleDeclarations, topLevelBlocks } from "../../src/checks/css-source";
import { stylesheetSources } from "../../src/checks/stylesheet-sources";

const scratch = temporaryDirectories("design-stylesheets");
function write(root: string, file: string, text: string): string {
  const path = join(root, file);
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, text);
  return path;
}

test("the sources of an entry stylesheet follow each package import in order", () => {
  const root = scratch();
  write(
    root,
    "node_modules/@legion/design/package.json",
    JSON.stringify({
      name: "@legion/design",
      exports: { "./css/tokens.css": "./css/tokens.css" },
    })
  );
  write(
    root,
    "node_modules/@legion/design/css/tokens.css",
    '@import "./nested.css";\n.package { order: 3; }'
  );
  write(root, "node_modules/@legion/design/css/nested.css", ".nested { order: 2; }");
  write(root, "local.css", ".local { order: 1; }");
  const entry = write(
    root,
    "entry.css",
    '.before { order: 0; }\n@import "./local.css";\n@import "@legion/design/css/tokens.css";\n.after { order: 4; }'
  );
  const sources = stylesheetSources(entry);
  expect(sources.map(({ path }) => path)).toEqual([
    entry,
    join(root, "local.css"),
    join(root, "node_modules/@legion/design/css/nested.css"),
    join(root, "node_modules/@legion/design/css/tokens.css"),
    entry,
  ]);
  expect(
    sources
      .flatMap(({ text }) => topLevelBlocks(text))
      .flatMap(({ body }) => ruleDeclarations(body))
      .filter(({ property }) => property === "order")
      .map(({ value }) => value)
  ).toEqual(["0", "1", "2", "3", "4"]);
});

test("an import of tailwindcss is not followed", () => {
  const root = scratch();
  const entry = write(root, "entry.css", '@import "tailwindcss";\n.local { order: 7; }');
  expect(
    stylesheetSources(entry).map(({ path, text }) => ({
      path,
      declarations: topLevelBlocks(text)
        .flatMap(({ body }) => ruleDeclarations(body))
        .map(({ property, value }) => [property, value]),
    }))
  ).toEqual([{ path: entry, declarations: [["order", "7"]] }]);
});

test("an import that names no file fails by its name", () => {
  const root = scratch();
  const entry = write(root, "entry.css", '@import "./missing.css";');
  expect(() => stylesheetSources(entry)).toThrow("missing.css");
});
