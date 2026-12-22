/** Part-name declarations, required definitions and duplicate-definition reporting. */
import type ts from "typescript";
import type { CensusHit } from "../census";
import type { FaultSink } from "./reporting";
import { declared } from "./syntax";
import { type Part, tablePath } from "./table";

export interface DefinitionContext {
  parts: Part[];
  add: FaultSink;
}
export interface DefinitionReport {
  sources: Map<string, ts.SourceFile>;
  hits: CensusHit[];
}
export interface DefinitionRules {
  visit(file: string, node: ts.Node): void;
  report(context: DefinitionReport): number;
}

export function definitionRules({ parts, add }: DefinitionContext): DefinitionRules {
  const declarations = new Map<string, { file: string; node: ts.Node }[]>();
  const nameParts = new Map(
    parts.flatMap((part) =>
      [...part.names, ...part.retiredNames].map((name) => [name, part] as const)
    )
  );
  return {
    visit(file, node) {
      const name = declared(node);
      if (name) {
        const part = nameParts.get(name);
        if (part) {
          const found = declarations.get(name) ?? [];
          found.push({ file, node });
          declarations.set(name, found);
          if (!part.files.includes(file) || part.retiredNames.includes(name))
            add({ file, node, rule: "second-definition", part: part.part, detail: name });
        }
      }
    },
    report({ sources, hits }) {
      let defined = 0;
      for (const part of parts) {
        const missingFiles = part.files.filter((file) => !sources.has(file));
        const missingNames = part.names.filter(
          (name) => !(declarations.get(name) ?? []).some((decl) => part.files.includes(decl.file))
        );
        console.log(
          `definition ${part.part}: ${part.files.join(", ")} (${[...part.names, ...part.retiredNames].join(", ")})`
        );
        if (missingFiles.length || missingNames.length)
          hits.push({
            path: tablePath,
            detail: `missing-part ${part.part}: files [${missingFiles.join(", ")}]; names [${missingNames.join(", ")}]`,
          });
        else defined++;
        for (const name of [...part.names, ...part.retiredNames]) {
          const found = (declarations.get(name) ?? []).filter((decl) =>
            part.files.includes(decl.file)
          );
          if (new Set(found.map((decl) => decl.file)).size > 1)
            hits.push({
              path: tablePath,
              detail: `duplicate-definition ${part.part}: ${name} in ${found.map((decl) => decl.file).join(", ")}`,
            });
        }
      }
      return defined;
    },
  };
}
