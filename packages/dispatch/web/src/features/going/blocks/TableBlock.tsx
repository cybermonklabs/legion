import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";

import {
  TableBody,
  TableCell,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../../components/TableShell";
import { occurrenceKeys } from "../../../lib/occurrence-keys";
import {
  borderDefault,
  linkHoverText,
  linkText,
  textMutedOnSurface,
} from "../../../theme/shell-classes";
import { PriorityValue } from "../../going/PriorityValue";
import { issuePriorityOf } from "../../issue/issue-priority";
import { ItemChip } from "../../refs/ItemChip";
import { issueKeyPattern } from "../../refs/page-routes";
import { buildReferencePath } from "../../refs/routes";
import { type BlockOf, cellText, columnText, columnWords } from "./block-cells";

export const TABLE_ROWS = 8;

const SHORT_CELL = 24;

const COLUMN_ROOM = 128;

const ISSUE_KEY = new RegExp(`^${issueKeyPattern}$`, "u");

function issueKeyOf(value: unknown): string | undefined {
  return typeof value === "string" && ISSUE_KEY.test(value) ? value : undefined;
}

function useWidth(): [RefObject<HTMLDivElement | null>, number] {
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const node = box.current;
    if (node === null) return;
    const measure = () => setWidth(node.getBoundingClientRect().width);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const watcher = new ResizeObserver(measure);
    watcher.observe(node);
    return () => watcher.disconnect();
  }, []);
  return [box, width];
}

function issueLink(issue: string, titled: boolean, wide: string): ReactNode {
  return (
    <a
      className={`inline-flex ${wide}`}
      data-testid="going-block-item"
      href={buildReferencePath({ key: issue, kind: "issue" })}
    >
      <ItemChip issue={issue} titled={titled} />
    </a>
  );
}

function cellOf(column: string, row: Readonly<Record<string, unknown>>): ReactNode {
  const priority = column === "priority" ? issuePriorityOf(row) : undefined;
  return priority !== undefined && priority.level !== null ? (
    <PriorityValue priority={priority} />
  ) : (
    columnText(column, row[column])
  );
}

export function TableBlock({
  block,
  onShowAll,
  whole = false,
}: {
  readonly block: BlockOf<"table">;
  readonly onShowAll?: () => void;
  readonly whole?: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [box, width] = useWidth();
  const columns = block.spec.columns;
  const label = block.title === "" ? "Table" : block.title;
  const stacked = width > 0 && width < columns.length * COLUMN_ROOM;
  const all = whole || open || block.rows.length <= TABLE_ROWS;
  const rows = all ? block.rows : block.rows.slice(0, TABLE_ROWS);
  const first = columns[0];
  const itemColumn =
    first !== undefined &&
    block.rows.length > 0 &&
    block.rows.every((row) => issueKeyOf(row[first]) !== undefined);
  const keys = occurrenceKeys(
    rows,
    (row) =>
      (first === undefined ? undefined : issueKeyOf(row[first])) ??
      JSON.stringify(columns.map((column) => cellText(row[column])))
  );
  const titled = !columns.includes("title");
  const long = new Set(
    columns.filter((column) =>
      rows.some((row) => columnText(column, row[column]).length > SHORT_CELL)
    )
  );
  const holdsLinks = rows.some((row) => {
    if (first !== undefined && issueKeyOf(row[first]) !== undefined) return true;
    if (!columns.includes("priority")) return false;
    const { from, level } = issuePriorityOf(row);
    return level !== null && from !== null;
  });
  const shown = stacked ? (
    <ul aria-label={label} className={`overflow-hidden rounded-lg border ${borderDefault}`}>
      {rows.map((row, index) => {
        const lead = first === undefined ? undefined : row[first];
        const issue = itemColumn ? issueKeyOf(lead) : undefined;
        const facts = columns.filter(
          (column, at) =>
            at > 0 && !(issue !== undefined && column === "title") && cellOf(column, row) !== ""
        );
        return (
          <li
            className={`flex min-w-0 flex-col gap-1 border-b px-3 py-2 last:border-b-0 ${borderDefault}`}
            key={keys[index]}
          >
            {issue === undefined ? (
              <span className="min-w-0 break-words text-sm font-medium">
                {first === undefined ? "" : columnText(first, lead)}
              </span>
            ) : (
              issueLink(issue, true, "max-w-full")
            )}
            {facts.length === 0 ? null : (
              <dl className="flex min-w-0 flex-wrap gap-x-3 gap-y-0.5 text-xs">
                {facts.map((column) => (
                  <div className="flex min-w-0 max-w-full gap-1" key={column}>
                    <dt className={`shrink-0 ${textMutedOnSurface}`}>{columnWords(column)}</dt>
                    <dd className="min-w-0 break-words">{cellOf(column, row)}</dd>
                  </div>
                ))}
              </dl>
            )}
          </li>
        );
      })}
    </ul>
  ) : (
    <div className={`overflow-hidden rounded-lg border ${borderDefault}`}>
      <div data-testid="going-block-table">
        <TableShell
          className={whole ? undefined : "max-h-80"}
          fadeTrailing
          holdsControls={holdsLinks}
          label={label}
          size="dense"
          stickyHead
        >
          <TableHead>
            {columns.map((column, at) => (
              <TableHeadCell key={column}>
                {at === 0 && itemColumn ? "Issue" : columnWords(column)}
              </TableHeadCell>
            ))}
          </TableHead>
          <TableBody>
            {rows.map((row, index) => (
              <TableRow key={keys[index]}>
                {columns.map((column, at) => {
                  const issue = at === 0 ? issueKeyOf(row[column]) : undefined;
                  const cell =
                    issue === undefined
                      ? cellOf(column, row)
                      : issueLink(issue, titled, "max-w-64");
                  return issue === undefined && long.has(column) ? (
                    <TableCell key={column} wrap="words">
                      <div className="min-w-48">{cell}</div>
                    </TableCell>
                  ) : (
                    <TableCell key={column} wrap="nowrap">
                      {cell}
                    </TableCell>
                  );
                })}
              </TableRow>
            ))}
          </TableBody>
        </TableShell>
      </div>
    </div>
  );
  return (
    <div className="space-y-1" ref={box}>
      {shown}
      {all ? null : (
        <button
          className={`text-xs ${linkText} ${linkHoverText}`}
          data-testid="going-block-show-all"
          onClick={() => (onShowAll === undefined ? setOpen(true) : onShowAll())}
          type="button"
        >
          Show all {block.rows.length} ›
        </button>
      )}
    </div>
  );
}
