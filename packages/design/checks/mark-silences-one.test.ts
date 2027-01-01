import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { type DesignViolation, designViolations, themeTokens } from "./index";

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);
const LINE = '<div className="p-[13px] m-[5px] gap-1.5" />;\n';

// One scan reads the marked file and its control; each row counts the findings of its own file.
let found: DesignViolation[] = [];
beforeAll(async () => {
  found = await designViolations(
    [
      {
        path: "marked.tsx",
        text: `// design-allow spacing: the old row keeps its minimum\n${LINE}`,
      },
      { path: "plain.tsx", text: LINE },
    ],
    theme,
    STYLESHEET
  );
});

const spacingIn = (path: string) =>
  found.filter((violation) => violation.file === path && violation.rule === "spacing");

test("one reasoned mark silences one finding of its rule, not every one on the line", () => {
  expect(spacingIn("marked.tsx")).toHaveLength(2);
});

test("control: with no mark the line has three spacing findings", () => {
  expect(spacingIn("plain.tsx")).toHaveLength(3);
});
