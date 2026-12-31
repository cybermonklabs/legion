import { type ReactNode, useState } from "react";

import {
  TableBody,
  TableCell,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../../components/TableShell";
import { occurrenceKeys } from "../../../lib/occurrence-keys";
import { borderDefault, linkHoverText, linkText } from "../../../theme/shell-classes";
import { PriorityValue } from "../../going/PriorityValue";
import { issuePriorityOf } from "../../issue/issue-priority";
import { ItemChip } from "../../refs/ItemChip";
import { buildReferencePath } from "../../refs/routes";
import { type BlockOf, cellText, columnText, columnWords } from "./block-cells";

export const TABLE_ROWS = 8;

const SHORT_CELL = 24;

const ISSUE_KEY = /^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$/u;

function issueKeyOf(value: unknown): string | undefined {
  return typeof value === "string" && ISSUE_KEY.test(value) ? value : undefined;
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
  const columns = block.spec.columns;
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
  return (
    <div className="space-y-1">
      <div className={`overflow-hidden rounded-lg border ${borderDefault}`}>
        <div data-testid="going-block-table">
          <TableShell
            className={whole ? undefined : "max-h-80"}
            fadeTrailing
            holdsControls={holdsLinks}
            label={block.title === "" ? "Table" : block.title}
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
                    const value = row[column];
                    const issue = at === 0 ? issueKeyOf(value) : undefined;
                    const priority = column === "priority" ? issuePriorityOf(row) : undefined;
                    let cell: ReactNode = columnText(column, value);
                    if (issue !== undefined) {
                      cell = (
                        <a
                          className="inline-flex max-w-64"
                          data-testid="going-block-item"
                          href={buildReferencePath({ key: issue, kind: "issue" })}
                        >
                          <ItemChip issue={issue} titled={titled} />
                        </a>
                      );
                    } else if (priority !== undefined && priority.level !== null) {
                      cell = <PriorityValue priority={priority} />;
                    }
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
