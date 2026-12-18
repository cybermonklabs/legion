/** Job: neither Playwright nor bun test says which browser spec files declare where their rows
 *  run, so this census rule reads every spec file's `@stack` declaration and prints its choice.
 *
 *  An item is a spec file whose declaration the one reader (`e2e/stub/stack-declaration.ts`)
 *  refuses: no declaration, a `@stack real` or `@stack stub` with no text, two tags, a choice
 *  that is neither, or a choice the file's name does not agree with. The baseline is empty, so
 *  each such file fails the census and is named with what to write.
 *
 *  The listing is every spec file with its choice and, for a real-stack choice, the server
 *  behaviour it names; a run that read no spec file prints UNKNOWN, since a silent empty set and
 *  a clean tree read the same.
 */

import { stackDeclaration } from "../../../stub/stack-declaration";
import type { CensusFile, Item, Rule } from "../rule";

const specName = /\.e2e\.ts$/;

/** The spec's path below `packages/dispatch`, as `git ls-files 'e2e/*.e2e.ts'` names it. */
function specPath(file: CensusFile): string {
  return file.path.replace(/^packages\/dispatch\//, "");
}

export const rule: Rule = {
  id: "spec-choices",
  summary: "a browser spec file with no @stack choice, or a choice with no text",
  reads: ["e2e"],
  find(files: readonly CensusFile[]): readonly Item[] {
    const items: Item[] = [];
    for (const file of files) {
      if (!specName.test(file.path)) continue;
      const read = stackDeclaration(specPath(file), file.text);
      if ("fault" in read) items.push({ file: file.path, content: read.fault });
    }
    return items;
  },
  listing(files: readonly CensusFile[]): readonly string[] {
    const lines: string[] = [];
    for (const file of files) {
      if (!specName.test(file.path)) continue;
      const read = stackDeclaration(specPath(file), file.text);
      lines.push(
        "fault" in read
          ? `${specPath(file)}: no choice: ${read.fault}`
          : `${specPath(file)}: @stack ${read.choice} ${read.text}`
      );
    }
    return lines;
  },
};
