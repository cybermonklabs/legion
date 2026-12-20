import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { designViolations, themeTokens } from "./index";

// The spec's Design says "A runtime measurement is no design value: use-keyboard-overlay.ts
// writes the viewport's height ... The rules tell the two apart by where the value comes from",
// and c-census says "A runtime measurement, or a value derived from real geometry or from a
// document's content, is not counted; a choice between values that are not tokens, made on a
// runtime condition, is counted."

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);

const MEASURED: readonly [string, string][] = [
  [
    "viewport.ts",
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the row's text is source that writes a template.
    "const viewport = window.visualViewport!;\nel.style.height = `${viewport.height}px`;\n",
  ],
  [
    "rect.tsx",
    "const rect = el.getBoundingClientRect();\nexport const Box = () => <div style={{ height: rect.height }} />;\n",
  ],
];

test.each(MEASURED)("%s: a height measured at runtime is not counted", async (path, text) => {
  const found = await designViolations([{ path, text }], theme, STYLESHEET);
  expect(found.map((violation) => `${violation.rule} ${violation.text}`)).toEqual([]);
});

test("control: a runtime choice between two pixel values is counted", async () => {
  const found = await designViolations(
    [{ path: "choice.ts", text: 'el.style.height = wide ? "13px" : "15px";\n' }],
    theme,
    STYLESHEET
  );
  expect(found.length).toBeGreaterThan(0);
});
