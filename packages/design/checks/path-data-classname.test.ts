import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { designViolations, themeTokens } from "./index";

// packages/design/checks/: inert-text.ts treats a string as SVG path data when it matches
// /^\s*[Mm][\s,]*[-+.\d][MmZzLlHhVvCcSsQqTtAaEe\d\s,.+-]*$/, and the class scan then skips every
// candidate in it. A class string that starts with `m-<n>` and holds only such characters matches,
// so its off-scale classes go unread.

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);

const CASES: [string, string, string[]][] = [
  ['className="m-5"', '<div className="m-5" />;\n', ["spacing"]],
  ['className="m-5 h-10 z-50"', '<div className="m-5 h-10 z-50" />;\n', ["layer", "spacing"]],
  ['className="m-1.5"', '<div className="m-1.5" />;\n', ["spacing"]],
  ['control: className="mt-5" (not path-like)', '<div className="mt-5" />;\n', ["spacing"]],
  ['control: SVG path d="M3 12h18"', '<path d="M3 12h18" />;\n', []],
];

test.each(CASES)(
  "%s",
  async (_name, text, rules) => {
    const found = await designViolations([{ path: "a.tsx", text }], theme, STYLESHEET, []);
    expect(found.map((violation) => violation.rule).sort()).toEqual(rules);
  },
  60_000
);
