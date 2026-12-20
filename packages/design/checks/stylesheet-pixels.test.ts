import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { designViolations, themeTokens } from "./index";

// The spec's one-off value includes "an arbitrary pixel ... value in a class name, a fixed style or
// a style sheet, a step off a scale of the sheet", and c-census counts fixed pixel values "their
// style sheets included": a stylesheet's own spacing and type declarations are findings, as the
// same values in a class are.

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);

const ROWS: readonly [string, string, string][] = [
  ["padding.css", ".a { padding: 13px; }", "spacing"],
  ["margin.css", ".a { margin: 5px; }", "spacing"],
  ["gap.css", ".a { gap: 6px; }", "spacing"],
  ["font-size.css", ".a { font-size: 13px; }", "type"],
  ["line-height.css", ".a { line-height: 17px; }", "type"],
];

test.each(ROWS)("%s: %s is a finding of %s", async (path, text, rule) => {
  const found = await designViolations([{ path, text }], theme, STYLESHEET);
  expect(found.map((violation) => violation.rule)).toEqual([rule]);
});

test("control: the same values in a class are findings", async () => {
  const found = await designViolations(
    [{ path: "class.tsx", text: '<div className="p-[13px] text-[13px]" />;' }],
    theme,
    STYLESHEET
  );
  expect(found.map((violation) => violation.rule).sort()).toEqual(["spacing", "type"]);
});
