import type { TranscriptMessage } from "./use-send-rows";

export function sameValue(left: unknown, right: unknown): boolean {
  if (Object.is(left, right)) return true;
  if (typeof left !== "object" || typeof right !== "object" || left === null || right === null) {
    return false;
  }
  if (left instanceof Date || right instanceof Date) {
    return left instanceof Date && right instanceof Date && left.getTime() === right.getTime();
  }
  if (Array.isArray(left) !== Array.isArray(right)) return false;
  const keys = Object.keys(left);
  return (
    keys.length === Object.keys(right).length &&
    keys.every(
      (key) =>
        Object.hasOwn(right, key) &&
        sameValue((left as Record<string, unknown>)[key], (right as Record<string, unknown>)[key])
    )
  );
}

export function keepDrawnRows(
  drawn: readonly TranscriptMessage[] | undefined,
  rows: readonly TranscriptMessage[]
): readonly TranscriptMessage[] {
  if (drawn === undefined) return rows;
  let byId: Map<string, TranscriptMessage> | undefined;
  let kept: TranscriptMessage[] | undefined;
  for (const [index, row] of rows.entries()) {
    let before: TranscriptMessage | undefined = drawn[index];
    if (before?.id !== row.id) {
      byId ??= new Map(drawn.map((each) => [each.id, each]));
      before = byId.get(row.id);
    }
    if (before === undefined || before === row || !sameValue(before, row)) continue;
    kept ??= [...rows];
    kept[index] = before;
  }
  return kept ?? rows;
}
