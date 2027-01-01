import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { type DesignViolation, designViolations, type SourceFile, themeTokens } from "./index";

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);
const HELD = "packages/dispatch/web/src/features/design-probe";

function fixture(name: string, directory = HELD): SourceFile {
  return {
    path: `${directory}/${name}`,
    text: readFileSync(join(import.meta.dir, "fixtures/free-element", name), "utf8"),
  };
}

function finding(file: string, line: number, text: string): DesignViolation {
  return {
    file,
    line,
    text,
    rule: "freeElement",
    says: "use a typed value or children instead of a free element",
  };
}

const heldImports = {
  path: `${HELD}/Held.tsx`,
  text: `import type { GoodProps, NodeProps } from "../inbox/ImportedProps";
export const First = (_: NodeProps) => <div />;
export const Second = (_: NodeProps) => <div />;
export const Valid = (_: GoodProps) => <div />;
`,
};

const cardAndInline = fixture("CardAndInline.tsx");
const typedProps = fixture("TypedProps.tsx");
const unchangedHeader = fixture("UnchangedHeader.tsx");

// The files of each row below. Every fixture is a module, so one scan of all of them reads each
// file as a scan of that row's files alone would, and each row reads the findings of its files.
const ROWS = {
  cardAndInline: [cardAndInline],
  typedProps: [typedProps, fixture("prop-types.ts")],
  importedProps: [
    heldImports,
    fixture("ImportedProps.ts", "packages/dispatch/web/src/features/inbox"),
  ],
  permitted: [fixture("Permitted.tsx")],
  designSource: [fixture("CardAndInline.tsx", "packages/design/src")],
  unchangedHeader: [unchangedHeader],
} satisfies Record<string, SourceFile[]>;

let found: DesignViolation[] = [];
beforeAll(async () => {
  found = await designViolations(Object.values(ROWS).flat(), theme, STYLESHEET);
});

function findingsOf(files: readonly SourceFile[]): DesignViolation[] {
  const paths = new Set(files.map(({ path }) => path));
  return found.filter(({ file }) => paths.has(file));
}

test("finds both a separate card row and an inline React node", () => {
  expect(findingsOf(ROWS.cardAndInline)).toEqual([
    finding(cardAndInline.path, 4, "extraRow"),
    finding(cardAndInline.path, 17, "badge"),
  ]);
});

test("resolves React props through imported aliases, inheritance, callbacks and unions", () => {
  expect(findingsOf(ROWS.typedProps)).toEqual([
    finding(typedProps.path, 8, "detail"),
    finding(typedProps.path, 12, "heading"),
    finding(typedProps.path, 13, "decoration"),
    finding(typedProps.path, 14, "disclosure"),
    finding(typedProps.path, 15, "renderLabel"),
    finding(typedProps.path, 16, "renderHint"),
    finding(typedProps.path, 41, "emphasis"),
  ]);
});

test("reports imported element props on the held component, not the pending type", () => {
  expect(findingsOf(ROWS.importedProps)).toEqual([
    finding(heldImports.path, 2, "badge"),
    finding(heldImports.path, 3, "badge"),
  ]);
});

test("reads an imported declaration in a scoped scan without reporting that file", async () => {
  const directory = join(import.meta.dir, "fixtures/free-element");
  const held = fixture("ImportsExternalProps.tsx", ".");
  const result = await designViolations([held], theme, STYLESHEET, [], directory);
  expect(result).toEqual([finding(held.path, 3, "badge")]);
});

test("allows children, data props, normal callbacks, and node types outside component props", () => {
  expect(findingsOf(ROWS.permitted)).toEqual([]);
});

test("allows the same element props in the design package source", () => {
  expect(findingsOf(ROWS.designSource)).toEqual([]);
});

test("a mark for an unchanged header does not allow its free element prop", () => {
  expect(findingsOf(ROWS.unchangedHeader)).toEqual([
    finding(unchangedHeader.path, 4, "attribution"),
  ]);
});
