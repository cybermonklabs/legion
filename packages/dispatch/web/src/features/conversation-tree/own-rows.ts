import { type AssembledTree, type TreeRow, wroteBy } from "./assemble";
import {
  cannotBeSent,
  type FrozenCreate,
  type Line,
  type LineWords,
  nodeRowOf,
  rowHolds,
  rowLine,
  storedRowId,
} from "./tree-lines";

function levelOf(parent: string | null): string | null {
  return parent === null ? null : nodeRowOf(parent);
}

function rowsAlike(tree: AssembledTree, words: LineWords): readonly string[] {
  return [...tree.rows.values()].filter((row) => rowHolds(row, words)).map(({ id }) => id);
}

export function sentAmong(
  parent: string | null,
  words: LineWords,
  tree: AssembledTree,
  lines: readonly Line[]
): NonNullable<FrozenCreate["among"]> {
  const stored = lines.flatMap((line) =>
    line.stored === undefined ? [] : [storedRowId(line.stored)]
  );
  return { level: levelOf(parent), rows: [...new Set([...rowsAlike(tree, words), ...stored])] };
}

function ownRow(
  line: Line,
  tree: AssembledTree,
  reader: string,
  taken: ReadonlySet<string>
): TreeRow | undefined {
  const { create, kind } = line;
  if (create?.among === undefined || cannotBeSent(line)) return undefined;
  const { level, rows } = create.among;
  for (const row of tree.rows.values()) {
    if (
      row.kind === kind &&
      !taken.has(row.id) &&
      !rows.includes(row.id) &&
      wroteBy(row, reader) &&
      levelOf(row.parent) === level &&
      rowHolds(row, create)
    ) {
      return row;
    }
  }
  return undefined;
}

export function linesWithOwnRows(
  lines: readonly Line[],
  tree: AssembledTree,
  reader: string
): readonly Line[] {
  if (lines.every(({ create, stored }) => create === undefined || stored !== undefined)) {
    return lines;
  }
  const taken = new Set(
    lines.flatMap(({ stored }) => (stored === undefined ? [] : [storedRowId(stored)]))
  );
  return lines.map((line) => {
    const row = line.stored === undefined ? ownRow(line, tree, reader, taken) : undefined;
    const stored = row === undefined ? undefined : rowLine(row)?.stored;
    if (stored === undefined) return line;
    taken.add(storedRowId(stored));
    return { ...line, stored };
  });
}
