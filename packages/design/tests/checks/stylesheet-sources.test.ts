import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { ruleDeclarations, topLevelBlocks } from "../../src/checks/css-source";
import { stylesheetFiles, stylesheetSources } from "../../src/checks/stylesheet-sources";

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

test("stylesheetFiles names a sheet of imports alone, and each import it does not follow", () => {
  const root = scratch();
  const rule = write(root, "parts/rule.css", ".rule { order: 1; }");
  const imports = write(
    root,
    "imports.css",
    '@import "./parts/rule.css";\n@import "other-package/sheet.css";\n'
  );
  const entry = write(
    root,
    "entry.css",
    '@import "tailwindcss";\n@import "./imports.css";\n.entry { order: 0; }'
  );
  expect(stylesheetFiles(entry)).toEqual({
    files: [entry, imports, rule],
    unfollowed: [
      { specifier: "tailwindcss", from: entry },
      { specifier: "other-package/sheet.css", from: imports },
    ],
  });
});

test("an import with conditions after its address is followed in place and listed", () => {
  const root = scratch();
  const layered = write(root, "layered.css", ".layered { order: 1; }");
  const wide = write(root, "wide.css", ".wide { order: 2; }");
  const grid = write(root, "grid.css", ".grid { order: 3; }");
  const entry = write(
    root,
    "entry.css",
    [
      '@import "tailwindcss" source(none);',
      ".before { order: 0; }",
      '@import "./layered.css" layer(base);',
      '@import url("./wide.css") screen and (min-width: 40rem);',
      '@import "./grid.css" supports(display: grid);',
      ".after { order: 4; }",
    ].join("\n")
  );
  expect(
    stylesheetSources(entry)
      .flatMap(({ text }) => topLevelBlocks(text))
      .flatMap(({ body }) => ruleDeclarations(body))
      .filter(({ property }) => property === "order")
      .map(({ value }) => value)
  ).toEqual(["0", "1", "2", "3", "4"]);
  expect(stylesheetFiles(entry)).toEqual({
    files: [entry, layered, wide, grid],
    unfollowed: [{ specifier: "tailwindcss", from: entry }],
  });
});

test("an @import this reader cannot read throws, naming it and its offset", () => {
  const root = scratch();
  const entry = write(root, "entry.css", ".before { order: 0; }\n@import ./bare.css;\n");
  const unread =
    /entry\.css: Stylesheet @import at offset 22 \(line 2\) does not parse: @import \.\/bare\.css;/;
  expect(() => stylesheetSources(entry)).toThrow(unread);
  expect(() => stylesheetFiles(entry)).toThrow(unread);
});
