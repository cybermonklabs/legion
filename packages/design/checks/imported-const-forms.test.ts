import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { type DesignViolation, designViolations, themeTokens } from "./index";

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
];

// Each case's files go in a directory of their own, and one scan reads every case.
const directory = (name: string) => name.replaceAll(" ", "-");
let found: DesignViolation[] = [];
beforeAll(async () => {
  found = await designViolations(
    CASES.flatMap(([name, files]) =>
      Object.entries(files).map(([path, text]) => ({ path: `${directory(name)}/${path}`, text }))
    ),
    theme,
    STYLESHEET,
    []
  );
});

test.each(CASES)("%s of a const design value is a finding", (name, _files, rules) => {
  expect(
    found
      .filter((violation) => violation.file === `${directory(name)}/use.tsx`)
      .map((violation) => violation.rule)
  ).toEqual(rules);
});
