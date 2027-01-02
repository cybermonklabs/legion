import { actorLabelText } from "../../refs/AgentName";
import { isRemoved, type TreeRow } from "../assemble";
import type { Line } from "../tree-lines";
import { storedRowId } from "../tree-lines";
import { TREE_WORDS } from "../tree-words";

const WRITTEN_IN: ReadonlySet<string> = new Set(["ask", "comment", "message"]);

export interface CriterionGate {
  readonly issueKey: string;
  readonly mayWrite: boolean;
  readonly mayWriteCriteria: boolean;
}

export function takesCriterion(row: TreeRow, gate: CriterionGate): boolean {
  const { node } = row;
  return (
    gate.mayWrite &&
    gate.mayWriteCriteria &&
    row.kind !== "answer" &&
    row.analysis === undefined &&
    WRITTEN_IN.has(node.kind) &&
    (node.issue === undefined || node.issue === gate.issueKey) &&
    !isRemoved(row.state)
  );
}

export function criterionLabel(row: TreeRow | undefined): string {
  if (row === undefined) return TREE_WORDS.fieldLabel;
  const author = row.by === undefined ? "" : actorLabelText(row.by);
  return TREE_WORDS.criterionLabel(TREE_WORDS.kinds[row.kind], author);
}

export interface Landing {
  readonly row: string;
  readonly stayed: readonly string[];
}

export function criterionLanding(line: Line, parent: string | null): Landing | undefined {
  if (line.kind !== "criterion" || line.stored === undefined) return undefined;
  const row = storedRowId(line.stored);
  return { row, stayed: [line.key, row, ...(parent === null ? [] : [parent])] };
}

export function readerStayed(stayed: readonly string[], attribute: string): boolean {
  const now = document.activeElement;
  if (now === null || now === document.body) return true;
  const at = now.closest(`[${attribute}]`)?.getAttribute(attribute);
  return at !== null && at !== undefined && stayed.includes(at);
}
