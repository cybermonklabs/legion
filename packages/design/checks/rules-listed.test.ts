import { expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { basename, join } from "node:path";

import { designRuleNames } from "./design-rules";

test("the design rules are the files of rules/, each under the name of its file", () => {
  const files = readdirSync(join(import.meta.dir, "rules"))
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".d.ts"))
    .map((file) => basename(file, ".ts"))
    .sort();
  expect(designRuleNames()).toEqual(files);
});
