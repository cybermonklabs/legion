import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";
import {
  colorRoles,
  rolesReadIn,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks";

const DESIGN_SRC = join(import.meta.dir, "../../../../design/src");
const THEME_CSS = readFileSync(join(DESIGN_SRC, "theme.css"), "utf8");
const STYLES_CSS = readFileSync(join(import.meta.dir, "../styles.css"), "utf8");

const MARKED = '[data-palette="page"]';
const STAYS_THE_APPS = ["callout-danger-line", "callout-success-line", "focus", "success"];
const BY_SURFACE = ["inline-ink", "inline-link", "inline-link-hover", "inline-muted"];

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

function rolesSetBy(prelude: string): string[] {
  const block = topLevelBlocks(withoutComments(STYLES_CSS)).find(
    (rule) => rule.prelude === prelude
  );
  if (block === undefined) throw new Error(`styles.css has no rule ${prelude}`);
  return ruleDeclarations(block.body).map(({ property }) => property.replace("--color-", ""));
}

test("every colour role that a part with the palette's mark reads has a colour of the issue page, or is named here as the app's or as one the part picks by its surface", () => {
  const sources = packageSources();
  const files = filesOfMarkedParts(sources);
  expect([...files]).toEqual(expect.arrayContaining(["Button.tsx", "control-size.ts"]));
  const roles = colorRoles(THEME_CSS);
  const read = new Set([...files].flatMap((file) => rolesReadIn(sources.get(file) ?? "", roles)));
  const mapped = rolesSetBy(MARKED);
  expect([...read].filter((role) => !mapped.includes(role)).sort()).toEqual(
    [...STAYS_THE_APPS, ...BY_SURFACE].sort()
  );
  expect(
    mapped.filter((role) => !read.has(role)),
    "roles mapped that no part reads"
  ).toEqual([]);
});

test("each role the palette sets goes back to the app's colour where the mark ends", () => {
  expect(rolesSetBy(`${MARKED} > :not(${MARKED})`)).toEqual(rolesSetBy(MARKED));
});

test("each role a marked part picks by its surface has its colour on the page's root", () => {
  const rooted = topLevelBlocks(withoutComments(STYLES_CSS))
    .filter((rule) => rule.prelude === ":root")
    .flatMap((rule) =>
      ruleDeclarations(rule.body).map(({ property }) => property.replace("--color-", ""))
    );
  expect(BY_SURFACE.filter((role) => !rooted.includes(role))).toEqual([]);
});
