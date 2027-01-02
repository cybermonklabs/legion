import type { PlacedRow } from "../../components/list-pane/selection-place";
import { issueFieldWrite } from "../issue/issue-field-writes";
import { isLive, type Write } from "../writes/write-rows";
import { ofKind } from "../writes/write-store";
import type { InboxGroup } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";

/** The rows of one band, with each held row - one the server no longer lists here, or lists in
 *  another band, while the reader is still on it or a write of theirs on it is still out - kept
 *  after the nearest row above it that is still drawn here, so it does not move while they
 *  finish. `held` is in the order the reader last saw the rows, so of two held rows the lower is
 *  kept after the upper. */
export function withHeld(
  rows: readonly InboxListRow[],
  held: readonly InboxListRow[],
  previous: readonly PlacedRow<InboxListRow>[]
): readonly InboxListRow[] {
  let banded = rows;
  for (const row of held) {
    const heldId = rowId(row);
    const ids = banded.map((each) => rowId(each));
    let at = -1;
    for (
      let index = previous.findIndex((placed) => rowId(placed.row) === heldId) - 1;
      index >= 0 && at === -1;
      index -= 1
    ) {
      const above = previous[index];
      at = above === undefined ? -1 : ids.indexOf(rowId(above.row));
    }
    banded = [...banded.slice(0, at + 1), row, ...banded.slice(at + 1)];
  }
  return banded;
}

/** `bands` with an empty band for each key of `kept` that none of them has, headed as the reader
 *  last saw it (`previous`, the bands as last drawn) and drawn after the nearest band before it
 *  there that is still drawn: the band a write out keeps its row in, or the reader's hand keeps
 *  a moved or dropped row in, once every other row the list holds has left it. */
export function withHeldBands(
  bands: readonly InboxGroup[],
  kept: ReadonlySet<string>,
  previous: readonly Omit<InboxGroup, "rows">[]
): readonly InboxGroup[] {
  let drawn = bands;
  for (const [at, heading] of previous.entries()) {
    if (!kept.has(heading.key) || drawn.some(({ key }) => key === heading.key)) continue;
    let after = -1;
    for (let index = at - 1; index >= 0 && after === -1; index -= 1) {
      const before = previous[index];
      after = before === undefined ? -1 : drawn.findIndex(({ key }) => key === before.key);
    }
    drawn = [...drawn.slice(0, after + 1), { ...heading, rows: [] }, ...drawn.slice(after + 1)];
  }
  return drawn;
}

/** The issue of a Priority pick made on this page, or undefined for any other write: only such a
 *  pick can take a row on the reader's behalf, and a resumed write has no press on this page to
 *  hand on. */
export function priorityPickHere(write: Write): string | undefined {
  const pick = ofKind(write, issueFieldWrite);
  return pick?.detail.field === "priority" && !pick.resumed ? pick.detail.issueKey : undefined;
}

/** The issues of the Priority picks made on this page that are still out (`priorityPickHere`). */
export function priorityPicksOut(writes: readonly Write[]): string[] {
  const issues = new Set<string>();
  for (const write of writes) {
    const issue = isLive(write) ? priorityPickHere(write) : undefined;
    if (issue !== undefined) issues.add(issue);
  }
  return [...issues].sort();
}
