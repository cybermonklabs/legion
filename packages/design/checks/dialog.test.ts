import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { designViolations, themeTokens } from "./index";

const stylesheet = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(stylesheet, "utf8")
);
const path = "packages/dispatch/web/src/features/design-probe/Probe.tsx";

const faults = [
  ["<dialog open />", "Dialog"],
  ['window.confirm("Remove?")', "AlertDialog"],
  ['window["alert"]("Removed")', "Dialog"],
  ['<div role="menu" />', "Menu"],
  ['<div role={"menuitem"} />', "Menu"],
  ['<div role="menuitemcheckbox" />', "Menu"],
  ['<div role="menuitemradio" />', "Menu"],
  ['<div role="listbox" />', "Select, Combobox or Listbox"],
  ['<div role="option" />', "Select, Combobox or Listbox"],
  ['<div role="dialog" />', "Dialog"],
  ['<div role="alertdialog" />', "AlertDialog"],
  ['<div role="tooltip" />', "Tooltip"],
  ['<div role="tab" />', "Tabs"],
  ['<div role="tablist" />', "Tabs"],
  ['<div role="tabpanel" />', "Tabs"],
  ['<div role="combobox" />', "Combobox or ListboxSearch"],
  ['<div popover="auto" />', "Popover"],
  ['document.createElement("dialog")', "Dialog"],
  ['React.createElement("div", { role: "menu" })', "Menu"],
  ['node.setAttribute("role", "menu")', "Menu"],
  ['node.setAttribute("popover", "manual")', "Popover"],
  ['node.role = "menu"', "Menu"],
] as const;

test("dialog findings name the replacement in a new feature file", async () => {
  const text = faults.map(([source]) => `${source};`).join("\n");
  const findings = await designViolations([{ path, text }], theme, stylesheet);
  expect(
    findings.map(({ file, line, rule, text }) => [file, line, rule, text.split(": use ")[1]])
  ).toEqual(faults.map(([, control], index) => [path, index + 1, "dialog", control]));
});

test("dialog ignores unrelated markup and text and honors a reasoned exception", async () => {
  const text = [
    'import { Menu, MenuPopup } from "@legion/design/ui";',
    '<Menu><MenuPopup aria-label="Actions" /></Menu>;',
    '<nav role="navigation" data-popover="details" />;',
    '<div data-role="menu" />;',
    'const words = "role=menu / window.confirm / popover";',
    'other.confirm("Remove?");',
    "// design-allow dialog: the editor owns this focus surface",
    '<div role="menu" />;',
  ].join("\n");
  expect(await designViolations([{ path, text }], theme, stylesheet)).toEqual([]);
});
