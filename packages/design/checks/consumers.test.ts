import { expect, test } from "bun:test";
import { dirname, join, relative } from "node:path";
import { consumerScripts, typedRuleConsumers } from "./consumers";
import { typedDesignViolations } from "./design-rules";
import type { SourceFile } from "./source";

const root = join(import.meta.dir, "../../..");

/** A fault of each typed rule, placed beside a consumer's components so it reads their libraries. */
function planted(directory: string): SourceFile[] {
  return [
    {
      path: join(root, directory, "planted-free-element.tsx"),
      text: `import type { ReactNode } from "react";
export function PlantedRow({ badge }: { badge: ReactNode }) {
  return <div>{badge}</div>;
}
`,
    },
    {
      path: join(root, directory, "planted-hand-header.tsx"),
      text: `import { IssueLink, Priority } from "@legion/design/forms";
export function PlantedHeader() {
  return (
    <header>
      <h3>Planted</h3>
      <IssueLink href="/issues/CORE-1" issueKey="CORE-1" title="Planted" />
      <Priority value={{ level: 1 }} />
    </header>
  );
}
`,
    },
  ];
}

const shown = (found: readonly { file: string; line: number; rule: string; text: string }[]) =>
  found.map(({ file, line, rule, text }) => `${relative(root, file)}:${line} ${rule} ${text}`);

test("every consumer's components keep to the typed design rules in one program, and the same run reports planted faults", async () => {
  const scripts = consumerScripts(root);
  for (const directory of typedRuleConsumers) {
    expect([
      directory,
      scripts.some(({ path }) => dirname(path) === join(root, directory)),
    ]).toEqual([directory, true]);
  }
  const found = shown(
    await typedDesignViolations(
      [...scripts, ...typedRuleConsumers.flatMap((directory) => planted(directory))],
      root
    )
  );
  expect(found).toEqual(
    typedRuleConsumers.flatMap((directory) => [
      `${directory}/planted-free-element.tsx:2 freeElement badge`,
      `${directory}/planted-hand-header.tsx:4 handHeader card header drawn by hand`,
    ])
  );
});

test("an import the program cannot resolve stops the typed rules, since the checker would read it as any", async () => {
  const [directory] = typedRuleConsumers;
  const gone: SourceFile = {
    path: join(root, directory ?? ".", "planted-gone.tsx"),
    text: `import type { Gone } from "./no-such-module";
export function PlantedGone(_: { badge: Gone }) {
  return null;
}
`,
  };
  await expect(typedDesignViolations([gone], root)).rejects.toThrow(
    "the typed design rules cannot resolve ./no-such-module"
  );
});
