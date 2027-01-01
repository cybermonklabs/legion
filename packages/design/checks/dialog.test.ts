import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type DesignViolation, designViolations, themeTokens } from "./index";

const stylesheet = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(stylesheet, "utf8")
);
const path = "packages/dispatch/web/src/features/design-probe/Probe.tsx";
const unrelatedPath = "packages/dispatch/web/src/features/design-probe/Unrelated.tsx";

const faults = [
  "<dialog open />",
  'window.confirm("Remove?")',
  'window["alert"]("Removed")',
  '<div role="menu" />',
  '<div role={"menuitem"} />',
  '<div role="menuitemcheckbox" />',
  '<div role="menuitemradio" />',
  '<div role="listbox" />',
  '<div role="option" />',
  '<div role="dialog" />',
  '<div role="alertdialog" />',
  '<div role="tooltip" />',
  '<div role="tab" />',
  '<div role="tablist" />',
  '<div role="tabpanel" />',
  '<div role="combobox" />',
  '<div popover="auto" />',
  'document.createElement("dialog")',
  'React.createElement("div", { role: "menu" })',
  'node.setAttribute("role", "menu")',
  'node.setAttribute("popover", "manual")',
  'node.role = "menu"',
] as const;

const unrelated = [
  'import { Menu, MenuPopup } from "@legion/design/ui";',
  '<Menu><MenuPopup aria-label="Actions" /></Menu>;',
  '<nav role="navigation" data-popover="details" />;',
  '<div data-role="menu" />;',
  'const words = "role=menu / window.confirm / popover";',
  'other.confirm("Remove?");',
  "// design-allow dialog: the editor owns this focus surface",
  '<div role="menu" />;',
].join("\n");

// One scan reads the faults and the unrelated markup, each in a file of its own.
let found: DesignViolation[] = [];
beforeAll(async () => {
  found = await designViolations(
    [
      { path, text: faults.map((source) => `${source};`).join("\n") },
      { path: unrelatedPath, text: unrelated },
    ],
    theme,
    stylesheet
  );
});

test("dialog findings name the replacement in a new feature file", async () => {
  const findings = found.filter(({ file }) => file === path);
  expect(findings.map(({ file, line, rule }) => [file, line, rule])).toEqual(
    faults.map((_, index) => [path, index + 1, "dialog"])
  );
  // Each finding's replacements go in a file of their own, named for the finding's line, and one
  // scan reads every file, so a replacement that the rules refuse is reported under its finding.
  const replacements = findings.map((finding) => {
    const controls = finding.text.split(": use ")[1]?.split(/, | or /u) ?? [];
    expect(controls.length).toBeGreaterThan(0);
    return {
      path: path.replace(/\.tsx$/u, `${finding.line}.tsx`),
      text: controls.map((control) => `<${control} />;`).join("\n"),
    };
  });
  expect(await designViolations(replacements, theme, stylesheet)).toEqual([]);
});

test("dialog ignores unrelated markup and text and honors a reasoned exception", () => {
  expect(found.filter(({ file }) => file === unrelatedPath)).toEqual([]);
});
