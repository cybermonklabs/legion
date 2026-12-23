import { type StackDeclaration, stackDeclaration } from "../../../stub/stack-declaration";
import type { CensusFile, Item, Reading, Rule } from "../rule";

const specName = /\.e2e\.ts$/;
const specLikeName = /\.e2e\.[^/]*$/;
const misnamed =
  "Name a browser spec `<name>.e2e.ts`: Playwright's testMatch and the census read no other name, so this file would run in no project.";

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
