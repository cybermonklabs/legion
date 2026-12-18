/** Exact AST exceptions, fault de-duplication and the diagnostic text reported by list-parts. */
import ts from "typescript";
import type { CensusHit } from "../census";
import { normal, walk, within } from "./syntax";
import type { Table } from "./table";

export type Fault = { file: string; node: ts.Node; part: string; rule: string; detail: string };
export type FaultSink = (fault: Fault) => void;
export interface ReportContext {
  faults: Fault[];
  exceptions: Table["exceptions"];
  sources: Map<string, ts.SourceFile>;
  hits: CensusHit[];
}

export function reportFaults({ faults, exceptions, sources, hits }: ReportContext): number {
  const excused = new Set<Fault>();
  let used = 0;
  for (const exception of exceptions) {
    const source = sources.get(exception.file);
    let valid = true;
    const matchesOf: ts.Node[] = [];
    for (const element of exception.elements) {
      const kind = ts.SyntaxKind[element.kind as keyof typeof ts.SyntaxKind];
      const text = normal(element.text);
      const matches: ts.Node[] = [];
      if (source)
        walk(source, (node) => {
          if (
            node.kind === kind &&
            normal(node.getText(source)) === text &&
            (!element.within || within(node, element.within))
          )
            matches.push(node);
        });
      if (matches.length !== 1) {
        valid = false;
        hits.push({
          path: exception.file,
          detail: `stale-exception ${exception.part}: ${element.kind} ${element.text}; ${matches.length} matches (${exception.reason})`,
        });
      } else matchesOf.push(matches[0]);
    }
    if (!valid) continue;
    let applied = false;
    for (const fault of faults)
      if (
        fault.file === exception.file &&
        fault.part === exception.part &&
        fault.rule === exception.rule &&
        matchesOf.some(
          (node) => fault.node.getStart() >= node.getStart() && fault.node.end <= node.end
        )
      ) {
        excused.add(fault);
        applied = true;
      }
    if (applied) used++;
    else
      hits.push({
        path: exception.file,
        detail: `stale-exception ${exception.part}: elements no longer match ${exception.rule} (${exception.reason})`,
      });
  }
  const shown = new Set<string>();
  for (const fault of faults) {
    if (excused.has(fault)) continue;
    const path = `${fault.file}:${fault.node.getSourceFile().getLineAndCharacterOfPosition(fault.node.getStart()).line + 1}`;
    const detail = `${fault.rule} ${fault.part}: ${fault.detail}`;
    const key = `${path} ${detail}`;
    if (!shown.has(key)) {
      shown.add(key);
      hits.push({ path, detail });
    }
  }
  return used;
}
