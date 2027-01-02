export interface DropRow {
  readonly id: string;
  readonly depth: number;
  readonly parent: string | null;
  readonly top: number;
  readonly bottom: number;
}

export interface DropAim {
  readonly parent: string | null;
  readonly above: string | null;
  readonly depth: number;
  readonly y: number;
}

function withoutBranch(rows: readonly DropRow[], dragged: string): readonly DropRow[] {
  const at = rows.findIndex((row) => row.id === dragged);
  if (at === -1) return rows;
  const depth = rows[at]?.depth ?? 0;
  let end = at + 1;
  while (end < rows.length && (rows[end]?.depth ?? 0) > depth) end += 1;
  return [...rows.slice(0, at), ...rows.slice(end)];
}

export function dropAim(
  drawn: readonly DropRow[],
  dragged: string,
  pointY: number,
  wanted: number
): DropAim | undefined {
  const rows = withoutBranch(drawn, dragged);
  if (rows.length === 0) return undefined;
  const gap = rows.findIndex((row) => (row.top + row.bottom) / 2 > pointY);
  const at = gap === -1 ? rows.length : gap;
  const prev = rows[at - 1];
  const next = rows[at];
  const lowest = next?.depth ?? rows[0]?.depth ?? 0;
  const deepest = prev === undefined ? lowest : prev.depth + 1;
  if (lowest > deepest) return undefined;
  const depth = Math.min(Math.max(wanted, lowest), deepest);
  const y = prev?.bottom ?? next?.top ?? 0;
  if (prev === undefined) return { above: null, depth, parent: next?.parent ?? null, y };
  if (depth === prev.depth + 1) return { above: null, depth, parent: prev.id, y };
  const byId = new Map(rows.map((row) => [row.id, row]));
  let standing: DropRow | undefined = prev;
  while (standing !== undefined && standing.depth > depth) {
    standing = standing.parent === null ? undefined : byId.get(standing.parent);
  }
  if (standing === undefined || standing.depth !== depth) return undefined;
  return { above: standing.id, depth, parent: standing.parent, y };
}
