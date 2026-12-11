import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { flexRender as libraryFlexRender } from "@tanstack/react-table";
import { DESIGN_SOURCE, sourceFiles } from "../../src/checks/design-app";
import { checkOneDefinition, createDefinitionCheck } from "../../src/checks/one-definition";
import { stripComments } from "../../src/checks/strip-comments";
import { flexRender } from "../../src/components/DataTable";
import { packageApp } from "./package-app";

const { refusals, codeRefusals } = createDefinitionCheck(packageApp);

describe("no page builds a control or an address of its own", () => {
  const files = [
    ...sourceFiles([join(DESIGN_SOURCE, "shell")], true),
    join(DESIGN_SOURCE, "components/ConfirmDialog.tsx"),
  ].map((file) => [relative(DESIGN_SOURCE, file), file] as const);
  test.each(files)("%s draws the shared controls", (name, file) => {
    expect(codeRefusals(name, stripComments(readFileSync(file, "utf8"), file))).toEqual([]);
  });
  test("a `declare module` of the table library that adds anything but `ColumnMeta` is refused", () => {
    const declaring = (body: string) =>
      [
        'import type { RowData } from "@tanstack/react-table";',
        "",
        `declare module "@tanstack/react-table" {${body}}`,
      ].join("\n");
    const refusal =
      "features/inbox/probe-table.ts:3 declares `@tanstack/react-table` with more than the one `ColumnMeta` it may add — the one table is `components/DataTable.tsx`, which re-exports `flexRender`";
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        declaring("\n  interface TableMeta<TData extends RowData> {\n    rows: TData[];\n  }\n")
      )
    ).toEqual([refusal]);
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        declaring(
          "\n  interface ColumnMeta<TData extends RowData, TValue> {\n    show?: (value: TValue) => string;\n  }\n  export function useReactTable(): TData;\n"
        )
      )
    ).toEqual([refusal]);
    // The one augmentation a page may write: `ColumnMeta` alone, its body holding braces of its
    // own, as the project List's columns write it.
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        declaring(
          "\n  interface ColumnMeta<TData extends RowData, TValue> {\n    show?: (value: string) => string;\n    order?: { first: TData; then: TValue };\n  }\n"
        )
      )
    ).toEqual([]);
  });

  test("a `<table` the formatter leaves alone at the end of its line is refused", () => {
    const source = [
      "export const Probe = () => (",
      "  <table",
      '    aria-label="A table whose attributes are long enough to go one to a line"',
      '    className="w-full"',
      "  >",
      "    <tbody />",
      "  </table>",
      ");",
    ].join("\n");
    expect(refusals("features/inbox/Probe.tsx", source)).toEqual([
      "features/inbox/Probe.tsx:2 writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`",
    ]);
  });

  test("a value re-export of the table library after an `import type` is refused", () => {
    const source = [
      'import type { ColumnDef } from "@tanstack/react-table";',
      'export { useReactTable } from "@tanstack/react-table";',
    ].join("\n");
    expect(refusals("features/inbox/probe-table.ts", source)).toEqual([
      "features/inbox/probe-table.ts:2 imports `@tanstack/react-table` as a value — the one table is `components/DataTable.tsx`, which re-exports `flexRender`",
    ]);
    // A re-export of the library's types names types, as the `import type` does.
    const types = [
      'import type { ColumnDef } from "@tanstack/react-table";',
      'export type { Row } from "@tanstack/react-table";',
    ].join("\n");
    expect(refusals("features/inbox/probe-table.ts", types)).toEqual([]);
  });

  test('a `<table` after `accept="image/*"` and before a doc comment is refused', () => {
    const source = [
      "export const Upload = () => (",
      "  <form>",
      '    <input accept="image/*" type="file" />',
      "    <table>",
      "      <tbody />",
      "    </table>",
      "  </form>",
      ");",
      "",
      "/** A later doc comment, whose close is where the old strip's comment ended. */",
      "export const after = 1;",
    ].join("\n");
    expect(refusals("features/inbox/Upload.tsx", source)).toEqual([
      "features/inbox/Upload.tsx:4 writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`",
    ]);
  });

  test('the table mark catches `createElement("table")` and a div table\'s role', () => {
    const what =
      "writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`";
    for (const source of [
      'export const T = () => createElement("table");',
      'export const T = () => <div role="table" />;',
      'export const T = () => <div role="grid" />;',
    ]) {
      expect(refusals("features/inbox/T.tsx", source)).toEqual([`features/inbox/T.tsx:1 ${what}`]);
    }
  });

  test("a value import of the table core, or a subpath of the table library, is refused", () => {
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        'import { createTable } from "@tanstack/table-core";'
      )
    ).toEqual([
      "features/inbox/probe-table.ts:1 imports `@tanstack/table-core` as a value — the one table is `components/DataTable.tsx`, which re-exports `flexRender`",
    ]);
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        'import { useReactTable } from "@tanstack/react-table/build";'
      )
    ).toEqual([
      "features/inbox/probe-table.ts:1 imports `@tanstack/react-table/build` as a value — the one table is `components/DataTable.tsx`, which re-exports `flexRender`",
    ]);
    // A type-only import of the core is a page naming its types, left alone.
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        'import type { Table } from "@tanstack/table-core";'
      )
    ).toEqual([]);
  });
});
test("a consumer page cannot define a second table", () => {
  expect(refusals("page.tsx", "export function Table(){return <table/>;}")).toHaveLength(1);
});
test("the package defines each control once with its own data-control mark", () => {
  expect(checkOneDefinition(packageApp)).toEqual([]);
});
describe("the shared controls are defined once, under components/", () => {
  test("the one table re-exports the library's own `flexRender`, which a page draws its cells with", () => {
    expect(flexRender).toBe(libraryFlexRender);
  });
});
