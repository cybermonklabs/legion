import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { type DesignViolation, designViolations, themeTokens } from "./index";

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
const CHOICE = { path: "choice.ts", text: 'el.style.height = wide ? "13px" : "15px";\n' };

// One scan reads every row's file; each row reads the findings of its own file.
let found: DesignViolation[] = [];
beforeAll(async () => {
  found = await designViolations(
    [...MEASURED.map(([path, text]) => ({ path, text })), CHOICE],
    theme,
    STYLESHEET
  );
});

const findingsIn = (path: string) => found.filter((violation) => violation.file === path);

test.each(MEASURED)("%s: a height measured at runtime is not counted", (path) => {
  expect(findingsIn(path).map((violation) => `${violation.rule} ${violation.text}`)).toEqual([]);
});

test("control: a runtime choice between two pixel values is counted", () => {
  expect(findingsIn(CHOICE.path).length).toBeGreaterThan(0);
});
