import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { flexRender as libraryFlexRender } from "@tanstack/react-table";
import { DESIGN_SOURCE, sourceFiles } from "../../src/checks/design-app";
import { checkOneDefinition, createDefinitionCheck } from "../../src/checks/one-definition";
import { stripComments } from "../../src/checks/strip-comments";
import { flexRender } from "../../src/components/DataTable";
import { packageApp } from "./package-app";

const { refusals, codeRefusals, HAND_BUILT_CHIP, HAND_BUILT_CHOICE_MENU } =
  createDefinitionCheck(packageApp);

describe("no page builds a control or an address of its own", () => {
  const files = [
    ...sourceFiles([join(DESIGN_SOURCE, "shell")], true),
    join(DESIGN_SOURCE, "components/ConfirmDialog.tsx"),
  ].map((file) => [relative(DESIGN_SOURCE, file), file] as const);
  test.each(files)("%s draws the shared controls", (name, file) => {
    expect(codeRefusals(name, stripComments(readFileSync(file, "utf8"), file))).toEqual([]);
  });
  test.each(["", '\n    type="text"', "\n    type={'url'}"])(
    "a list filter using aria-controls is refused, with type prop %p",
    (type) => {
      const source = `export const Probe = () => <>
  <input
    onChange={(event) => filter(event.currentTarget.value)}
    aria-controls={listId}${type}
  />
  <div id={listId} role="listbox" />
</>;`;
      expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([
        "features/issue-page/Probe.tsx:2 writes a list filter of its own — draw `components/SearchBox.tsx` or `components/MultiSelect.tsx`",
      ]);
    }
  );
  // A menu of radio or check items, or a radio group, a page builds for itself, named wherever
  // the page names the role: its items' `role`, a role written as an expression, the selector
  // that finds the checked item, and a role read off an element.
  test.each([
    ["a menu's radio items", '<button aria-checked={on} role="menuitemradio" type="button" />'],
    ["a menu's check items", '<button aria-checked={on} role={"menuitemcheckbox"} />'],
    ["a radio group", '<div aria-label="Views" role="radiogroup" />'],
    [
      "a selector of the checked item",
      `menu.querySelector('[role="menuitemradio"][aria-checked="true"]')?.focus();`,
    ],
    ["a role read", 'const group = element.getAttribute("role") === "radiogroup";'],
  ])("%s is refused", (_what, line) => {
    const source = ["export const Probe = ({ on }: { on: boolean }) => (", `  ${line}`, ");"].join(
      "\n"
    );
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([
      `features/issue-page/Probe.tsx:2 ${HAND_BUILT_CHOICE_MENU.what}`,
    ]);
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

  test.each(['role={"combobox"}', 'aria-autocomplete="list"'])(
    "a raw input with %s is refused even without aria-controls",
    (attribute) => {
      expect(refusals("features/issue-page/Probe.tsx", `<input ${attribute} />`)).toEqual([
        "features/issue-page/Probe.tsx:1 writes a list filter of its own — draw `components/SearchBox.tsx` or `components/MultiSelect.tsx`",
      ]);
    }
  );

  test("plain text fields, non-text inputs, and shared controls are left alone", () => {
    const source = `export const Probe = () => <>
  <input aria-label="Title" />
  <input aria-controls="more" type="checkbox" />
  <SearchBox combobox={{ controls: listId, expanded: true }} />
  <div id={listId} role="listbox" />
</>;`;
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
  });

  // A chip a page builds for itself, its tag read as the list filter's is: `rounded-full` sits in
  // a class string, which may be a template literal holding another, and the tag ends at its
  // first `>`, so an arrow in a prop before the class is read past.
  test.each([
    ["a quoted string", 'className="inline-flex rounded-full border px-2"'],
    ["a template literal", `className={\`inline-flex rounded-full border \${tone}\`}`],
    [
      "a template literal nested in another",
      `className={\`inline-flex border \${on ? \`rounded-full \${tone}\` : ""}\`}`,
    ],
    [
      "a template literal after one nested in it",
      `className={\`\${on ? \`px-2\` : \`px-3\`} rounded-full border\`}`,
    ],
  ])(
    "a `<button>` with `aria-pressed` and `rounded-full` in %s is refused",
    (_where, className) => {
      const source = [
        "export const Probe = ({ on, tone }: { on: boolean; tone: string }) => (",
        "  <button",
        "    aria-pressed={on}",
        "    onClick={() => toggle(!on)}",
        `    ${className}`,
        '    type="button"',
        "  >",
        "    Mine",
        "  </button>",
        ");",
      ].join("\n");
      expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([
        `features/issue-page/Probe.tsx:2 ${HAND_BUILT_CHIP.what}`,
      ]);
    }
  );

  test("a pill with no `aria-pressed`, a toggle with no `rounded-full`, and a toggle holding a round knob are left alone", () => {
    const source = [
      "export const Probe = ({ on }: { on: boolean }) => (",
      "  <>",
      '    <button className="inline-flex rounded-full border" onClick={close} type="button">',
      "      Close",
      "    </button>",
      '    <button aria-pressed={on} className="rounded-md border px-2" onClick={toggle} type="button">',
      '      <span className="size-3 rounded-full" />',
      "      Mine",
      "    </button>",
      "  </>",
      ");",
    ].join("\n");
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
  });

  test("an `aria-pressed` on the next element is not read as the pill's", () => {
    const source = [
      "export const Probe = ({ on }: { on: boolean }) => (",
      "  <>",
      '    <button className="rounded-full border" onClick={() => close()} type="button">',
      "      Close",
      "    </button>",
      "    <span aria-pressed={on} />",
      "  </>",
      ");",
    ].join("\n");
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
  });

  test("a menu of plain items and the shared menu's radios are left alone", () => {
    const source = [
      "export const Probe = () => (",
      "  <>",
      '    <div role="menu">',
      '      <button role="menuitem" type="button">Add</button>',
      "    </div>",
      '    <DisplayMenu label="View" onOpenChange={setOpen} open={open} sections={sections} />',
      "  </>",
      ");",
    ].join("\n");
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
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

  test('a search box spelled `type={"search"}` is refused', () => {
    const source = 'export const Probe = () => <input aria-label="Search" type={"search"} />;';
    expect(refusals("features/inbox/Probe.tsx", source)).toEqual([
      'features/inbox/Probe.tsx:1 writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`',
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

  test('a box and a `<table` after `accept="image/*"` and before a doc comment are refused', () => {
    const source = [
      "export const Upload = () => (",
      "  <form>",
      '    <input accept="image/*" type="file" />',
      '    <input aria-label="Search" type="search" />',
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
      'features/inbox/Upload.tsx:4 writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`',
      "features/inbox/Upload.tsx:5 writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`",
    ]);
  });

  test('the search-box mark catches a spaced attribute, an object `type`, and `role="searchbox"`', () => {
    const what =
      'writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`';
    for (const source of [
      'export const B = () => <input type = "search" />;',
      'export const o = { type: "search" };',
      'export const B = () => <div role="searchbox" />;',
    ]) {
      expect(refusals("features/inbox/Box.tsx", source)).toEqual([
        `features/inbox/Box.tsx:1 ${what}`,
      ]);
    }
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

  test("the `data-control` mark catches `dataset.control` and the bracket form", () => {
    const what =
      "writes a `data-control` attribute by hand — a page draws the control, which carries its own name from `components/control-names.ts`";
    for (const source of [
      "export const c = node.dataset.control;",
      'export const c = node.dataset["control"];',
    ]) {
      expect(refusals("features/inbox/probe.ts", source)).toEqual([
        `features/inbox/probe.ts:1 ${what}`,
      ]);
    }
    // A longer dataset key is not this one.
    expect(
      refusals("features/inbox/probe.ts", "export const r = node.dataset.controlRow;")
    ).toEqual([]);
  });

  test("the AnchoredPanel mark catches a `.js` specifier", () => {
    const what =
      "imports `components/AnchoredPanel` — open a panel through `components/PanelTrigger.tsx`, `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`";
    expect(
      refusals(
        "features/inbox/P.tsx",
        'import { AnchoredPanel } from "../../components/AnchoredPanel.js";'
      )
    ).toEqual([`features/inbox/P.tsx:1 ${what}`]);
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
