import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { designViolations, themeTokens } from "./index";

// A `// design-allow <rule>: <reason>` comment on the line above silences one finding of that
// rule, not every one on the line.

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);
const LINE = '<div className="p-[13px] m-[5px] gap-1.5" />;\n';

test("one reasoned mark silences one finding of its rule, not every one on the line", async () => {
  const found = await designViolations(
    [
      {
        path: "marked.tsx",
        text: `// design-allow spacing: the old row keeps its minimum\n${LINE}`,
      },
    ],
    theme,
    STYLESHEET
  );
  expect(found.filter((violation) => violation.rule === "spacing")).toHaveLength(2);
});

test("control: with no mark the line has three spacing findings", async () => {
  const found = await designViolations([{ path: "plain.tsx", text: LINE }], theme, STYLESHEET);
  expect(found.filter((violation) => violation.rule === "spacing")).toHaveLength(3);
});
