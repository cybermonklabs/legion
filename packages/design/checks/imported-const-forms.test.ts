import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { designViolations, themeTokens } from "./index";

// packages/design/checks/: at 17fe1ad6 a design value follows a named import (`import { PAD }`),
// but not a namespace import (`import * as T` then `T.PAD`) or a default import of a const, so a
// style write through either is no finding. The app imports local modules by namespace in six
// files today (for example features/issue-page/page-words-parts.ts).

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);
const use = (imports: string, value: string) =>
  `${imports}\nexport const A = () => <div style={{ padding: ${value} }} />;\n`;

const CASES: [string, Record<string, string>, string[]][] = [
  [
    "namespace import",
    {
      "consts.ts": "export const PAD = 13;\n",
      "use.tsx": use('import * as T from "./consts";', "T.PAD"),
    },
    ["style"],
  ],
  [
    "default import",
    {
      "consts.ts": "const PAD = 13;\nexport default PAD;\n",
      "use.tsx": use('import PAD from "./consts";', "PAD"),
    },
    ["style"],
  ],
  [
    "control: named import",
    {
      "consts.ts": "export const PAD = 13;\n",
      "use.tsx": use('import { PAD } from "./consts";', "PAD"),
    },
    ["style"],
  ],
];

test.each(CASES)(
  "%s of a const design value is a finding",
  async (_name, files, rules) => {
    const found = await designViolations(
      Object.entries(files).map(([path, text]) => ({ path, text })),
      theme,
      STYLESHEET,
      []
    );
    expect(
      found.filter((violation) => violation.file === "use.tsx").map((violation) => violation.rule)
    ).toEqual(rules);
  },
  60_000
);
