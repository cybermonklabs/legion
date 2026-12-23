import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  collectClassTokens,
  type FunctionBranches,
  missingBuiltClasses,
  missingBuiltColorTokens,
  readBuiltStyles,
  sourceTokenNames,
} from "@legion/design/checks";

import * as classes from "./classes";
import * as shellClasses from "./shell-classes";

// Both strings are visible to Tailwind, but walking the exports cannot call the function.
export const SHELL_CLASS_FUNCTION_BRANCHES: FunctionBranches = {
  inputClasses: [
    ["true", shellClasses.inputClasses(true)],
    ["false", shellClasses.inputClasses(false)],
  ],
};

export const DISPATCH_CLASS_MODULES = [
  [classes],
  [shellClasses, SHELL_CLASS_FUNCTION_BRANCHES],
] as const;

if (import.meta.main) {
  const { css, hrefs } = readBuiltStyles(
    process.argv[2] ?? join(import.meta.dir, "..", "..", "dist"),
    ' Run "bun run build:web" before "bun run check:classes".'
  );

  // An attribute selector for this class invalidates the editor subtree on unrelated class
  // changes, including the focus class ProseMirror removes when the comment box takes focus.
  assert.ok(
    !/\[class~=["']?not-prose["']?\]/.test(css),
    "Typography must not invalidate descendants on unrelated class changes."
  );
  assert.ok(
    /\.prose :where\(p\):not\(:where\(\.not-prose,\s*\.not-prose \*\)\)/.test(css),
    "Typography must still exclude content inside not-prose."
  );

  const tokens = [...collectClassTokens(...DISPATCH_CLASS_MODULES)].sort();
  assert.ok(
    tokens.length > 50,
    "Expected classes.ts and shell-classes.ts to expose more than 50 class tokens."
  );
  const [missingClass] = missingBuiltClasses(css, tokens);
  assert.ok(missingClass === undefined, `"${missingClass}" has no rule in the built stylesheet.`);

  const source = sourceTokenNames(readFileSync(join(import.meta.dir, "..", "styles.css"), "utf8"));
  const missing = missingBuiltColorTokens(css, source);
  assert.deepEqual(
    missing,
    [],
    `The built stylesheet lacks colour tokens styles.css declares; a @theme token no class or var() reads is kept only under @theme static:\n${missing.join("\n")}`
  );
  console.log(
    `Checked ${tokens.length} class tokens, ${source.light.size} light and ${source.dark.size} dark colour tokens across ${hrefs.length} linked stylesheet(s).`
  );
}
