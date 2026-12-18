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
import type { CensusFile, Item, Reading, Rule } from "../rule";

const specName = /\.e2e\.ts$/;

export const rule: Rule = {
  id: "spec-choices",
  summary: "a browser spec file with no @stack choice, or a choice with no text",
  reads: ["e2e"],
  find(files: readonly CensusFile[]): readonly Item[] {
    const items: Item[] = [];
    for (const file of files) {
      if (!specName.test(file.path)) continue;
      const read = stackDeclaration(file.path, file.text);
      if ("fault" in read) items.push({ file: file.path, content: read.fault });
    }
    return items;
  },
  listing(files: readonly CensusFile[]): readonly Reading[] {
    const readings: Reading[] = [];
    for (const file of files) {
      if (!specName.test(file.path)) continue;
      const read = stackDeclaration(file.path, file.text);
      readings.push({
        file: file.path,
        reading:
          "fault" in read ? `no choice: ${read.fault}` : `@stack ${read.choice} ${read.text}`,
      });
    }
    return readings;
  },
};
