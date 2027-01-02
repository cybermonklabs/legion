import { isMessage, partsText, rowView } from "./plan-rows";
import type { ChangePlan, PlanRow, UndoAnswer, UndoLine } from "./run-api";

export const READING_AGAIN = "Dispatch is reading the plan again.";

export const PRESSED_EARLY = "New changes came into view. Press Approve again.";

export const APPROVAL_KEPT =
  "Your approval is kept. Dispatch makes the changes when changes are on again.";

const UNDO_UNREAD = "Undo sent. Dispatch did not say what it reversed.";

export type Reversal = "kept" | "part" | "undone" | "unknown" | undefined;

export function ownFields(line: UndoLine | undefined): NonNullable<UndoLine["fields"]> {
  return (line?.fields ?? []).filter((field) => field.beside !== true);
}

export function madeChange(row: PlanRow): boolean {
  return row.state === "done" && row.unchanged !== true;
}

// mayHaveBeenMade is a row whose write Dispatch cannot say it made ("unknown") and that an Undo
// names: the Undo counts it among the changes, as one it did not undo.
function mayHaveBeenMade(row: PlanRow, plan: ChangePlan, undo: UndoAnswer | undefined): boolean {
  return (
    row.state === "unknown" &&
    (undo?.lines ?? []).some((line) => line.plan === plan.plan && line.row === row.row)
  );
}

export function reversalOf(row: PlanRow, plan: ChangePlan, undo: UndoAnswer | undefined): Reversal {
  if (undo === undefined || !(madeChange(row) || mayHaveBeenMade(row, plan, undo)))
    return undefined;
  if (isMessage(row)) return "kept";
  const fields = ownFields(
    (undo.lines ?? []).find((one) => one.plan === plan.plan && one.row === row.row)
  );
  if (fields.length === 0) return "unknown";
  const undone = fields.filter((field) => field.ok).length;
  if (undone === fields.length) return "undone";
  return undone === 0 ? "kept" : "part";
}

export type UndoState = "all" | "part" | "none" | "unread";

export function undoStateOf(
  rows: readonly PlanRow[],
  plan: ChangePlan,
  undo: UndoAnswer
): UndoState {
  const reversals = rows
    .filter((row) => madeChange(row) || mayHaveBeenMade(row, plan, undo))
    .map((row) => reversalOf(row, plan, undo));
  const undone = reversals.filter((reversal) => reversal === "undone").length;
  if (undone > 0 || reversals.includes("part")) {
    return undone === reversals.length ? "all" : "part";
  }
  return reversals.some((reversal) => reversal === "kept") ? "none" : "unread";
}

export function madeCounts(rows: readonly PlanRow[]): {
  readonly already: number;
  readonly asked: number;
  readonly made: number;
} {
  const already = rows.filter((row) => row.state === "done" && row.unchanged === true).length;
  return {
    already,
    asked:
      rows.filter(
        (row) => row.state !== "waiting" && (row.state !== "skipped" || row.reason !== undefined)
      ).length - already,
    made: rows.filter(madeChange).length,
  };
}

function madeWords(rows: readonly PlanRow[]): string {
  const { already, asked, made } = madeCounts(rows);
  const noun = asked === 1 ? "change" : "changes";
  const words = made === asked ? `Made ${made} ${noun}` : `Made ${made} of ${asked} ${noun}`;
  return already === 0
    ? words
    : `${words}. ${already} already ${already === 1 ? "was" : "were"} so`;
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
      return UNDO_UNREAD;
    case "part": {
      const reversals = rows
        .filter((row) => madeChange(row) || mayHaveBeenMade(row, plan, undo))
        .map((row) => reversalOf(row, plan, undo));
      const whole = reversals.filter((reversal) => reversal === "undone").length;
      const some = reversals.filter((reversal) => reversal === "part").length;
      const all = reversals.length;
      if (some === 0) return `Undone ${whole} of ${all} ${all === 1 ? "change" : "changes"}`;
      if (whole === 0)
        return some === all ? "Undone in part" : `Undone ${some} of ${all} changes in part`;
      return `Undone ${whole} of ${all} changes, and ${some} more in part`;
    }
  }
}

function lineUndone(line: UndoLine): boolean {
  const fields = ownFields(line);
  return fields.length > 0 && fields.every((field) => field.ok);
}

export function hiddenUndoneWords(undo: UndoAnswer): string {
  const lines = undo.lines ?? [];
  if (lines.length === 0) return UNDO_UNREAD;
  const undone = lines.filter(lineUndone).length;
  if (undone === lines.length) return "Undone";
  if (undone === 0) return "Nothing undone";
  return `Undone ${undone} of ${lines.length} ${lines.length === 1 ? "change" : "changes"}`;
}

export function notMadeSentence(rows: readonly PlanRow[], plan: ChangePlan): string | undefined {
  const failed = rows.filter((row) => row.state === "failed");
  if (failed.length === 0) return undefined;
  const named = failed.map((row) => partsText(rowView(row, plan, {}).sentence));
  const again = failed.every((row) => row.retry === true);
  if (failed.length === 1) {
    return `Not made: ${named[0]}.${again ? " Ask for it again to try it." : ""}`;
  }
  return `Not made, ${failed.length} changes: ${named.join("; ")}.${again ? " Ask for them again to try them." : ""}`;
}
