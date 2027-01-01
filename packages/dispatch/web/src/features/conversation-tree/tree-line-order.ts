import type { Line } from "./tree-lines";

/** The lines with the line `key` moved to its new place and changed: first of the lines that stand
 *  after the same row, or where it stood when no line stands there. */
export function placedFirst(
  lines: readonly Line[],
  key: string,
  place: { readonly parent: string | null; readonly after: string },
  change: Partial<Line>
): readonly Line[] {
  const line = lines.find((each) => each.key === key);
  if (line === undefined) return lines;
  const moved: Line = { ...line, ...change, after: place.after, parent: place.parent };
  const rest = lines.filter((each) => each.key !== key);
  const at = rest.findIndex((each) => each.after === place.after);
  if (at === -1) return lines.map((each) => (each.key === key ? moved : each));
  return [...rest.slice(0, at), moved, ...rest.slice(at)];
}

/** The lines with a newly opened line first of those that stand after the same row. */
export function withOpened(lines: readonly Line[], line: Line): readonly Line[] {
  const at = line.after === null ? -1 : lines.findIndex((each) => each.after === line.after);
  return at === -1 ? [...lines, line] : [...lines.slice(0, at), line, ...lines.slice(at)];
}

/** The lines with the line `key` moved to `place`: a line that stood right after it takes its old
 *  place, so only the moved line moves, and it goes first of the lines that stand after the same
 *  row (placed first under its parent, it goes last here, as those are drawn from the last). */
export function movedLine(
  lines: readonly Line[],
  key: string,
  place: { readonly parent: string | null; readonly after: string | null }
): readonly Line[] {
  const line = lines.find((each) => each.key === key);
  if (line === undefined) return lines;
  const rest = lines
    .filter((each) => each.key !== key)
    .map((each) =>
      each.after === key ? { ...each, after: line.after, parent: line.parent } : each
    );
  const moved: Line = { ...line, after: place.after, parent: place.parent };
  const at = place.after === null ? -1 : rest.findIndex((each) => each.after === place.after);
  return at === -1 ? [...rest, moved] : [...rest.slice(0, at), moved, ...rest.slice(at)];
}

/** The lines without the line `key`; a line that stood after or under it takes its place. */
export function withoutLine(lines: readonly Line[], key: string): readonly Line[] {
  const gone = lines.find((each) => each.key === key);
  if (gone === undefined) return lines;
  return lines
    .filter((each) => each.key !== key)
    .map((each) => {
      if (each.after === key) return { ...each, after: gone.after, parent: gone.parent };
      if (each.parent !== key) return each;
      return { ...each, after: each.after ?? gone.after, parent: gone.parent };
    });
}
