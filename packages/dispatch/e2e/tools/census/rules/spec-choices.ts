/** Job: neither Playwright nor bun test says which browser spec files declare where their rows
 *  run, so this census rule reads every spec file's `@stack` declaration and prints its choice.
 *
 *  An item is a spec file whose declaration the one reader (`e2e/stub/stack-declaration.ts`)
 *  refuses: no declaration, a `@stack real` or `@stack stub` with no text, two tags, a choice
 *  that is neither, or a choice the file's name does not agree with. A code file whose name holds
 *  `.e2e.` and does not end `.e2e.ts` is an item too: Playwright's `testMatch` and this rule both
 *  read only that ending, so such a file would be a spec nobody runs or reads. The baseline is
 *  empty, so each such file fails the census and is named with what to write.
 *
 *  The listing is every spec file with its choice and, for a real-stack choice, the server
 *  behaviour it names; a run that read no spec file prints UNKNOWN, since a silent empty set and
 *  a clean tree read the same.
 */

import { type StackDeclaration, stackDeclaration } from "../../../stub/stack-declaration";
import type { CensusFile, Item, Reading, Rule } from "../rule";

const specName = /\.e2e\.ts$/;
const specLikeName = /\.e2e\.[^/]*$/;
const misnamed =
  "Name a browser spec `<name>.e2e.ts`: Playwright's testMatch and the census read no other name, so this file would run in no project.";

/** Each spec file's declaration, read once in a run whatever reads it: the census hands `find` and
 *  `listing` the same file objects, so a file is known by its object. */
type Declared = StackDeclaration | { readonly fault: string };
const declarations = new WeakMap<CensusFile, Declared>();

function declarationOf(file: CensusFile): Declared {
  let read = declarations.get(file);
  if (read === undefined) {
    read = stackDeclaration(file.path, file.text);
    declarations.set(file, read);
  }
  return read;
}

export const rule: Rule = {
  id: "spec-choices",
  summary: "a browser spec file with no @stack choice, or a choice with no text",
  reads: ["e2e"],
  find(files: readonly CensusFile[]): readonly Item[] {
    const items: Item[] = [];
    for (const file of files) {
      if (!specName.test(file.path)) {
        if (specLikeName.test(file.path)) items.push({ file: file.path, content: misnamed });
        continue;
      }
      const read = declarationOf(file);
      if ("fault" in read) items.push({ file: file.path, content: read.fault });
    }
    return items;
  },
  listing(files: readonly CensusFile[]): readonly Reading[] {
    const readings: Reading[] = [];
    for (const file of files) {
      if (!specName.test(file.path)) continue;
      const read = declarationOf(file);
      readings.push({
        file: file.path,
        reading:
          "fault" in read ? `no choice: ${read.fault}` : `@stack ${read.choice} ${read.text}`,
      });
    }
    return readings;
  },
};
