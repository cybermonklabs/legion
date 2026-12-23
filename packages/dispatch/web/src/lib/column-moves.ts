import { thePageLeftItAtThisTop, whereThePageLeftIt } from "./readers-offset";

export interface ColumnMove {
  readonly by: number;
  readonly clamped: boolean;
}

export function columnMoves(
  column: HTMLElement,
  at = column.scrollTop
): () => ColumnMove | undefined {
  let stood = at;
  let left = whereThePageLeftIt(column);
  return () => {
    const top = column.scrollTop;
    const record = whereThePageLeftIt(column);
    const before = record !== undefined && record !== left ? record : stood;
    stood = top;
    left = record;
    if (top === before || thePageLeftItAtThisTop(column)) {
      return undefined;
    }
    return {
      by: top - before,
      clamped: top < before && top >= column.scrollHeight - column.clientHeight - 1,
    };
  };
}
