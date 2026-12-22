import { expect, test } from "bun:test";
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

function check(...files: SourceFile[]) {
  return designViolations(files, theme, STYLESHEET);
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

test("finds both a separate card row and an inline React node", async () => {
  const file = fixture("CardAndInline.tsx");
  expect(await check(file)).toEqual([
    finding(file.path, 4, "extraRow"),
    finding(file.path, 17, "badge"),
  ]);
});

test("resolves React props through imported aliases, inheritance, callbacks and unions", async () => {
  const file = fixture("TypedProps.tsx");
  expect(await check(file, fixture("prop-types.ts"))).toEqual([
    finding(file.path, 8, "detail"),
    finding(file.path, 12, "heading"),
    finding(file.path, 13, "decoration"),
    finding(file.path, 14, "disclosure"),
    finding(file.path, 15, "renderLabel"),
    finding(file.path, 16, "renderHint"),
    finding(file.path, 41, "emphasis"),
  ]);
});

test("reports imported element props on the held component, not the pending type", async () => {
  const pending = "packages/dispatch/web/src/features/inbox";
  // The Dispatch census already marks this directory pending.
  const props = fixture("ImportedProps.ts", pending);
  const held = {
    path: `${HELD}/Held.tsx`,
    text: `import type { GoodProps, NodeProps } from "../inbox/ImportedProps";
export const First = (_: NodeProps) => <div />;
export const Second = (_: NodeProps) => <div />;
export const Valid = (_: GoodProps) => <div />;
`,
  };
  expect(await check(held, props)).toEqual([
    finding(held.path, 2, "badge"),
    finding(held.path, 3, "badge"),
  ]);
});

test("reads an imported declaration in a scoped scan without reporting that file", async () => {
  const directory = join(import.meta.dir, "fixtures/free-element");
  const held = fixture("ImportsExternalProps.tsx", ".");
  const result = await designViolations([held], theme, STYLESHEET, [], directory);
  expect(result).toEqual([finding(held.path, 3, "badge")]);
});

test("allows children, data props, normal callbacks, and node types outside component props", async () => {
  expect(await check(fixture("Permitted.tsx"))).toEqual([]);
});

test("allows the same element props in the design package source", async () => {
  expect(await check(fixture("CardAndInline.tsx", "packages/design/src"))).toEqual([]);
});

test("a mark for an unchanged header does not allow its free element prop", async () => {
  const file = fixture("UnchangedHeader.tsx");
  expect(await check(file)).toEqual([finding(file.path, 4, "attribution")]);
});
