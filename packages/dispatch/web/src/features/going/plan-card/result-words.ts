import type { ChangePlan, PlanRow, UndoAnswer } from "./run-api";

export type Reversal = "kept" | "undone" | "unknown" | undefined;

export function reversalOf(row: PlanRow, plan: ChangePlan, undo: UndoAnswer | undefined): Reversal {
  if (undo === undefined || row.state !== "done") return undefined;
  if (row.class === "send") return "kept";
  const line = (undo.lines ?? []).find((one) => one.plan === plan.plan && one.row === row.row);
  const fields = line?.fields ?? [];
  if (fields.length === 0) return "unknown";
  return fields.every((field) => field.ok) ? "undone" : "kept";
}

export type UndoState = "all" | "part" | "none" | "unread";

export function undoStateOf(
  rows: readonly PlanRow[],
  plan: ChangePlan,
  undo: UndoAnswer
): UndoState {
  const reversals = rows
    .filter((row) => row.state === "done")
    .map((row) => reversalOf(row, plan, undo));
  const undone = reversals.filter((reversal) => reversal === "undone").length;
  if (undone > 0) return undone === reversals.length ? "all" : "part";
  return reversals.some((reversal) => reversal === "kept") ? "none" : "unread";
}

export function madeCounts(rows: readonly PlanRow[]): {
  readonly asked: number;
  readonly made: number;
} {
  return {
    asked: rows.filter(
      (row) => row.state !== "waiting" && (row.state !== "skipped" || row.reason !== undefined)
    ).length,
    made: rows.filter((row) => row.state === "done").length,
  };
}

function madeWords(rows: readonly PlanRow[]): string {
  const { asked, made } = madeCounts(rows);
  const noun = asked === 1 ? "change" : "changes";
  return made === asked ? `Made ${made} ${noun}` : `Made ${made} of ${asked} ${noun}`;
}

export function resultWords(plan: ChangePlan): string {
  return madeWords(plan.rows ?? []);
}

export function undoneWords(rows: readonly PlanRow[], plan: ChangePlan, undo: UndoAnswer): string {
  switch (undoStateOf(rows, plan, undo)) {
    case "all":
      return "Undone";
    case "none":
      return "Nothing undone";
    case "unread":
      return "Undo sent. Dispatch did not say what it reversed.";
    case "part": {
      const done = rows.filter((row) => row.state === "done");
      const undone = done.filter((row) => reversalOf(row, plan, undo) === "undone").length;
      return `Undone ${undone} of ${done.length} ${done.length === 1 ? "change" : "changes"}`;
    }
  }
}
