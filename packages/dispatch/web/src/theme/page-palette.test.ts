import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";
import { colorRoles, rolesReadIn } from "@legion/design/checks";
import { Button } from "@legion/design/ui";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";

import { PAGE_PALETTE, rolesSetBy } from "./page-palette-fixture";

const DESIGN_SRC = join(import.meta.dir, "../../../../design/src");
const THEME_CSS = readFileSync(join(DESIGN_SRC, "theme.css"), "utf8");

const STAYS_THE_APPS = ["callout-danger-line", "callout-success-line", "focus", "success"];

function packageSources(): Map<string, string> {
  const files = readdirSync(join(DESIGN_SRC, "ui")).filter((file) =>
    /(?<!\.test)\.tsx?$/.test(file)
  );
  return new Map(files.map((file) => [file, readFileSync(join(DESIGN_SRC, "ui", file), "utf8")]));
}

function importsOf(file: string, source: string, sources: ReadonlyMap<string, string>): string[] {
  return [...source.matchAll(/from "(\.[^"]+)"/g)].flatMap(([, path = ""]) => {
    const module = normalize(join(dirname(file), path));
    return [`${module}.ts`, `${module}.tsx`].filter((name) => sources.has(name));
  });
}

function filesOfMarkedParts(sources: ReadonlyMap<string, string>): Set<string> {
  const found = new Set(
    [...sources].filter(([, source]) => source.includes("usePaletteMark()")).map(([file]) => file)
  );
  for (const file of found) {
    for (const name of importsOf(file, sources.get(file) ?? "", sources)) found.add(name);
  }
  return found;
}

test("every colour role that a part with the palette's mark reads has a colour of the issue page, or is named here as the app's", () => {
  const sources = packageSources();
  const files = filesOfMarkedParts(sources);
  expect([...files]).toEqual(expect.arrayContaining(["Button.tsx", "control-size.ts"]));
  const roles = colorRoles(THEME_CSS);
  const read = new Set([...files].flatMap((file) => rolesReadIn(sources.get(file) ?? "", roles)));
  const mapped = rolesSetBy(PAGE_PALETTE);
  expect([...read].filter((role) => !mapped.includes(role)).sort()).toEqual(STAYS_THE_APPS);
  expect(
    mapped.filter((role) => !read.has(role)),
    "roles mapped that no part reads"
  ).toEqual([]);
});

test("each role the palette sets goes back to the app's colour where the mark ends", () => {
  expect(rolesSetBy(`${PAGE_PALETTE} > :not(${PAGE_PALETTE})`)).toEqual(rolesSetBy(PAGE_PALETTE));
});

test("a decision's Keep and Change take each colour they read from the decision's palette", () => {
  const drawn = (["primary", "secondary"] as const)
    .map((variant) => renderToStaticMarkup(createElement(Button, { children: "Keep", variant })))
    .join();
  const read = rolesReadIn(drawn, colorRoles(THEME_CSS));
  const mapped = rolesSetBy('[data-palette="page-decision"]');
  expect(read.filter((role) => !mapped.includes(role))).toEqual(["focus"]);
  expect(
    mapped.filter((role) => !read.includes(role)),
    "roles mapped that neither button reads"
  ).toEqual([]);
});
